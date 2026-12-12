#!/usr/bin/env bash
# End-to-end CI scenarios against a kept git2-deploy smoke stack (deploy #34)
# built from git2-runner feat/artifacts (#64), git2 #80 (migrations 007+013)
# and git2-codeplane v0.4.0. Results go to results.txt, one line each.
set -uo pipefail

E2E="$(cygpath -m "$(cd "$(dirname "$0")" && pwd)")"
P="$(docker ps --format '{{.Names}}' | sed -n 's/^\(git2-smoke-[0-9]*\)-ci-svc-1$/\1/p' | head -1)"
[ -n "$P" ] || { echo "no smoke stack running"; exit 1; }
BASE="http://127.0.0.1:18080"
RUNNER_URL="http://127.0.0.1:18083"
NET="${P}_default"
RUNNER="$E2E/git2-runner.exe"
CFG="$E2E/runner.json"
CI_PROTO="$E2E/runner/app/proto"
GIT_PROTO="$E2E/codeplane/proto"
RESULTS="$E2E/results.txt"
: >"$RESULTS"
export GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export MSYS_NO_PATHCONV=1

pass=0 failn=0
ok()   { pass=$((pass + 1)); echo "PASS $*" | tee -a "$RESULTS"; }
bad()  { failn=$((failn + 1)); echo "FAIL $*" | tee -a "$RESULTS"; }
note() { echo "     $*" | tee -a "$RESULTS"; }
check() { if eval "$2"; then ok "$1"; else bad "$1"; fi; }

psql() { docker exec -i "$P-postgres-1" psql -U git2 -d git2 -tAc "$1"; }
cigrpc() { # service/method json
	docker run --rm --network "$NET" -v "$CI_PROTO:/proto:ro" fullstorydev/grpcurl:v1.9.3 -plaintext \
		-import-path /proto -proto ci/v1/pipeline.proto -proto ci/v1/secret.proto -proto ci/v1/runner_admin.proto \
		-d "$2" ci-svc:9090 "$1"
}
uuid() { python3 -c 'import uuid; print(uuid.uuid4())'; }
jget() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval("d"+sys.argv[1]))' "$1"; }

# wait_pipeline SHA REF [TIMEOUT]: prints id and final status
wait_pipeline() {
	local sha="$1" ref="$2" t="${3:-240}" row
	for _ in $(seq 1 "$t"); do
		row="$(psql "SELECT id||' '||status FROM ci_svc.pipelines WHERE commit_sha='$sha' AND ref='$ref' ORDER BY created_at DESC LIMIT 1")"
		case "$row" in *" success"|*" failed"|*" canceled") echo "$row"; return 0 ;; esac
		sleep 1
	done
	echo "$row timeout"
	return 1
}
job() { # pipeline name -> "id status reason exit attempt" of the newest attempt
	psql "SELECT id||' '||status||' '||coalesce(nullif(failure_reason,''),'-')||' '||coalesce(exit_code::text,'-')||' '||attempt FROM ci_svc.jobs WHERE pipeline_id='$1' AND name='$2' ORDER BY attempt DESC LIMIT 1"
}
joblog() { psql "SELECT convert_from(string_agg(data, ''::bytea ORDER BY \"offset\"), 'UTF8') FROM ci_svc.job_log_chunks WHERE job_id='$1'"; }
wait_job_status() { # job_id status timeout
	for _ in $(seq 1 "$3"); do
		[ "$(psql "SELECT status FROM ci_svc.jobs WHERE id='$1'")" = "$2" ] && return 0
		sleep 1
	done
	return 1
}
running_job() { # pipeline -> id of a running job, waiting up to 120 s
	local id
	for _ in $(seq 1 120); do
		id="$(psql "SELECT id FROM ci_svc.jobs WHERE pipeline_id IN (SELECT id FROM ci_svc.pipelines WHERE commit_sha='$1') AND status='running' LIMIT 1")"
		[ -n "$id" ] && { echo "$id"; return 0; }
		sleep 1
	done
	return 1
}

# commit_push BRANCH FILE_CONTENT...: commits .git2-ci.yml (and README) on a
# new branch from main and pushes it; prints the commit SHA.
SRC="$E2E/src"
commit_push() {
	local branch="$1" yml="$2"
	git -C "$SRC" checkout -q -B "$branch" main
	printf '%s\n' "$yml" >"$SRC/.git2-ci.yml"
	git -C "$SRC" add -A
	git -C "$SRC" -c user.name=e2e -c user.email=e2e@example.test commit -q -m "e2e $branch" --allow-empty
	git -C "$SRC" push -q -f "$REMOTE" "$branch" >/dev/null 2>&1 || { echo "push failed"; return 1; }
	git -C "$SRC" rev-parse HEAD
}
start_runner() {
	"$RUNNER" run -config "$CFG" >>"$E2E/runner.log" 2>&1 &
	RUNNER_PID=$!
	sleep 2
}

echo "== setup (stack $P)" | tee -a "$RESULTS"
user="e2e$RANDOM"; pw="E2e-test-pw-1"
curl -sS -o /dev/null -X POST "$BASE/api/auth/register" -H 'Content-Type: application/json' \
	--data "{\"email\":\"$user@example.test\",\"username\":\"$user\",\"password\":\"$pw\"}"
token="$(curl -sS -D - -o /dev/null -X POST "$BASE/api/auth/login" -H 'Content-Type: application/json' \
	--data "{\"email\":\"$user@example.test\",\"password\":\"$pw\"}" | sed -n 's/^[Xx]-[Aa]ccess-[Tt]oken: *//p' | tr -d '\r')"
uid="$(curl -sS "$BASE/api/auth/me" -H "Authorization: Bearer $token" | jget "['id']")"
repo="$(docker run --rm --network "$NET" -v "$GIT_PROTO:/proto:ro" fullstorydev/grpcurl:v1.9.3 -plaintext \
	-import-path /proto -proto git/v1/repository.proto -d "{\"owner_id\":\"$uid\",\"name\":\"e2e\"}" \
	git-svc:9090 git.v1.RepositoryService/CreateRepository | jget "['repository']['id']")"
REMOTE="http://$user:$pw@127.0.0.1:18080/$user/e2e.git"
note "user $user, repository $repo"
SECRET="s3cr3t-$RANDOM-value"
cigrpc ci.v1.SecretService/SetSecret "{\"scope\":\"SECRET_SCOPE_REPOSITORY\",\"scope_id\":\"$repo\",\"name\":\"E2E_SECRET\",\"value\":\"$SECRET\"}" >/dev/null
pub="$(docker inspect -f '{{range $p, $b := .NetworkSettings.Ports}}{{range $b}}{{$p}}@{{.HostIp}} {{end}}{{end}}' "$P-ci-svc-1")"
check "S0 ci-svc publishes only 9091 on 127.0.0.1 ($pub)" '[ "$pub" = "9091/tcp@127.0.0.1 " ]'
nokey="$(docker run --rm -e POSTGRES_DSN=postgres://x@127.0.0.1/x ghcr.io/git2-project/ci-svc:smoke 2>&1)"
check "S0 ci-svc refuses to start without GIT2_CI_SECRETS_KEY" 'grep -q GIT2_CI_SECRETS_KEY <<<"$nokey"'
check "S0 ci-svc started with the bucket (artifacts on)" 'docker logs "$P-ci-svc-1" 2>&1 | grep -q "artifacts kept in the bucket"'
check "S0 ci-svc health subcommand in the container" "docker exec $P-ci-svc-1 /usr/local/bin/ci-svc health"
regtok="$(docker exec "$P-ci-svc-1" /usr/local/bin/ci-svc registration-token -description e2e 2>/dev/null)"
check "S0 ci-svc registration-token prints a g2rt_ token" '[[ "$regtok" == g2rt_* ]]'
rm -f "$E2E/runner.json"; : >"$E2E/runner.log"
"$RUNNER" register -url "$RUNNER_URL" -token "$regtok" -config "$CFG" -labels linux,docker -name e2e-host >>"$E2E/runner.log" 2>&1
check "S0 runner registers over the published runner port" '[ -s "$E2E/runner.json" ]'
start_runner
rm -rf "$SRC"; git init -q -b main "$SRC"; echo "hello from the commit" >"$SRC/README"
git -C "$SRC" add README; git -C "$SRC" -c user.name=e2e -c user.email=e2e@example.test commit -q -m base

echo "== S1 happy path: push -> 2 stages -> secret masked -> artifacts" | tee -a "$RESULTS"
t0=$(date +%s)
sha="$(commit_push main 'stages: [build, test]
variables:
  GREETING: hello
build:
  stage: build
  image: alpine:3.20
  script:
    - mkdir -p bin && echo "binary of $CI_COMMIT_SHA" > bin/app
    - echo "$GREETING from $CI_JOB_NAME on $CI_COMMIT_BRANCH"
    - cat README
  artifacts:
    paths: [bin/]
    expire_in: 1d
test:
  stage: test
  image: alpine:3.20
  script:
    - test -f README
    - echo "the secret is $E2E_SECRET"')"
read -r pid st < <(wait_pipeline "$sha" refs/heads/main)
t1=$(date +%s)
check "S1 pipeline success ($((t1 - t0)) s from push)" '[ "$st" = success ]'
read -r bid bst _ _ _ < <(job "$pid" build); read -r tid tst _ _ _ < <(job "$pid" test)
check "S1 both stages succeeded in order" '[ "$bst" = success ] && [ "$tst" = success ] && [ "$(psql "SELECT (SELECT finished_at FROM ci_svc.jobs WHERE id='"'"'$bid'"'"') <= (SELECT started_at FROM ci_svc.jobs WHERE id='"'"'$tid'"'"')")" = t ]'
blog="$(joblog "$bid")"; tlog="$(joblog "$tid")"
check "S1 job got the commit's files and variables" 'grep -q "hello from build on main" <<<"$blog" && grep -q "hello from the commit" <<<"$blog"'
check "S1 secret masked in the log" 'grep -q "the secret is \[MASKED\]" <<<"$tlog" && ! grep -q "$SECRET" <<<"$tlog"'
check "S1 artifact row stored" '[ "$(psql "SELECT count(*) FROM ci_svc.artifacts WHERE job_id='"'"'$bid'"'"'")" = 1 ]'
check "S1 runner log says what it uploaded" 'grep -q "Uploaded artifacts.tar.gz: 1 files" <<<"$blog"'
listed="$(cigrpc ci.v1.PipelineService/ListArtifacts "{\"job_id\":\"$bid\"}")"
check "S1 ListArtifacts returns artifacts.tar.gz" 'grep -q artifacts.tar.gz <<<"$listed"'
cigrpc ci.v1.PipelineService/DownloadArtifact "{\"job_id\":\"$bid\",\"name\":\"artifacts.tar.gz\"}" >"$E2E/dl.json"
python3 - "$E2E/dl.json" "$E2E/dl.tar.gz" <<'PY'
import base64, json, sys
raw = open(sys.argv[1]).read()
dec, i, out = json.JSONDecoder(), 0, b""
while i < len(raw):
    raw2 = raw[i:].lstrip()
    if not raw2: break
    obj, n = dec.raw_decode(raw2)
    out += base64.b64decode(obj.get("data", ""))
    i = len(raw) - len(raw2) + n
open(sys.argv[2], "wb").write(out)
PY
check "S1 DownloadArtifact gives a tar.gz with bin/app" 'tar -tz <"$E2E/dl.tar.gz" | grep -qx "bin/app" && tar -xzO bin/app <"$E2E/dl.tar.gz" | grep -q "binary of $sha"'
check "S1 bytes are in the bucket volume under ci/artifacts/" 'docker run --rm -v ${P}_ci-bucket:/b alpine:3.20 test -s /b/ci/artifacts/$bid/artifacts.tar.gz'
check "S1 events in ci_svc.outbox (created, 2x job finished, finished)" '[ "$(psql "SELECT count(*) FROM ci_svc.outbox WHERE aggregate_id='"'"'$pid'"'"' OR aggregate_id IN ('"'"'$bid'"'"','"'"'$tid'"'"')")" = 4 ]'
check "S1 the push went through ci_svc.inbox" '[ "$(psql "SELECT count(*) FROM ci_svc.inbox WHERE payload::text LIKE '"'"'%$sha%'"'"' AND processed_at IS NOT NULL")" -ge 1 ]'

echo "== S2 a failing script skips the next stage" | tee -a "$RESULTS"
sha2="$(commit_push fail 'stages: [build, test]
build:
  stage: build
  image: alpine:3.20
  script:
    - echo about to fail
    - exit 3
test:
  stage: test
  image: alpine:3.20
  script: echo never')"
read -r pid2 st2 < <(wait_pipeline "$sha2" refs/heads/fail)
read -r fb fbst fbr fbx fba < <(job "$pid2" build); read -r _ ftst _ _ _ < <(job "$pid2" test)
check "S2 pipeline failed; build script_failure exit 3; test skipped" '[ "$st2" = failed ] && [ "$fbst $fbr $fbx" = "failed script_failure 3" ] && [ "$ftst" = skipped ]'

echo "== S3 RetryJob makes attempt 2 in the same pipeline" | tee -a "$RESULTS"
cigrpc ci.v1.PipelineService/RetryJob "{\"job_id\":\"$fb\",\"idempotency_key\":\"$(uuid)\"}" >/dev/null
sleep 3
read -r _ st3 < <(wait_pipeline "$sha2" refs/heads/fail)
read -r rb rbst _ _ rba < <(job "$pid2" build)
check "S3 attempt 2 ran and failed again; pipeline final again" '[ "$rba" = 2 ] && [ "$rbst" = failed ] && [ "$st3" = failed ] && [ "$(psql "SELECT retry_of FROM ci_svc.jobs WHERE id='"'"'$rb'"'"'")" = "$fb" ]'

echo "== S4 an invalid .git2-ci.yml" | tee -a "$RESULTS"
sha4="$(commit_push invalid 'build:
  image: alpine:3.20
  scrpt: [make]')"
read -r pid4 st4 < <(wait_pipeline "$sha4" refs/heads/invalid)
msg4="$(psql "SELECT error_message FROM ci_svc.pipelines WHERE id='$pid4'")"
check "S4 pipeline failed with the line and no jobs" '[ "$st4" = failed ] && grep -q "unknown key" <<<"$msg4" && [ "$(psql "SELECT count(*) FROM ci_svc.jobs WHERE pipeline_id='"'"'$pid4'"'"'")" = 0 ]'
note "error_message: $msg4"

echo "== S5 one push, two branches -> two pipelines" | tee -a "$RESULTS"
git -C "$SRC" checkout -q main; git -C "$SRC" branch -f b1; git -C "$SRC" branch -f b2
git -C "$SRC" push -q -f "$REMOTE" b1 b2 >/dev/null 2>&1
read -r _ s51 < <(wait_pipeline "$sha" refs/heads/b1); read -r _ s52 < <(wait_pipeline "$sha" refs/heads/b2)
check "S5 b1 and b2 each got a successful pipeline" '[ "$s51" = success ] && [ "$s52" = success ]'

echo "== S6 cancel a running pipeline" | tee -a "$RESULTS"
sha6="$(commit_push slow 'slow:
  image: alpine:3.20
  script: sleep 300')"
j6="$(running_job "$sha6")"; p6="$(psql "SELECT pipeline_id FROM ci_svc.jobs WHERE id='$j6'")"
c0=$(date +%s); cigrpc ci.v1.PipelineService/CancelPipeline "{\"id\":\"$p6\"}" >/dev/null
wait_job_status "$j6" canceled 60; c1=$(date +%s)
check "S6 running job canceled in $((c1 - c0)) s; pipeline canceled" '[ "$(psql "SELECT status FROM ci_svc.jobs WHERE id='"'"'$j6'"'"'")" = canceled ] && [ "$(psql "SELECT status FROM ci_svc.pipelines WHERE id='"'"'$p6'"'"'")" = canceled ]'
check "S6 its container is gone" '[ -z "$(docker ps -aq --filter label=io.git2.job-id=$j6)" ]'

echo "== S7 Redis down: pipelines still run (polling fallback)" | tee -a "$RESULTS"
docker stop "$P-redis-1" >/dev/null
sha7="$(commit_push noredis 'quick:
  image: alpine:3.20
  script: echo works without redis')"
r0=$(date +%s); read -r _ st7 < <(wait_pipeline "$sha7" refs/heads/noredis); r1=$(date +%s)
check "S7 pipeline success without Redis ($((r1 - r0)) s)" '[ "$st7" = success ]'
docker start "$P-redis-1" >/dev/null

echo "== S8 ci-svc restarted mid-job: the job finishes" | tee -a "$RESULTS"
sha8="$(commit_push restart 'waits:
  image: alpine:3.20
  script:
    - sleep 25
    - echo survived the restart')"
j8="$(running_job "$sha8")"
docker restart "$P-ci-svc-1" >/dev/null
read -r _ st8 < <(wait_pipeline "$sha8" refs/heads/restart)
check "S8 pipeline success after a ci-svc restart" '[ "$st8" = success ] && grep -q "survived the restart" <<<"$(joblog "$j8")"'

echo "== S9 runner killed mid-job -> runner_lost; restart cleans up" | tee -a "$RESULTS"
sha9="$(commit_push lost 'lost:
  image: alpine:3.20
  script: sleep 300')"
j9="$(running_job "$sha9")"
kill -9 "$RUNNER_PID" 2>/dev/null; taskkill /F /IM git2-runner.exe >/dev/null 2>&1
l0=$(date +%s); wait_job_status "$j9" failed 150; l1=$(date +%s)
check "S9 job failed as runner_lost $((l1 - l0)) s after the kill" '[ "$(psql "SELECT status||'"'"' '"'"'||failure_reason FROM ci_svc.jobs WHERE id='"'"'$j9'"'"'")" = "failed runner_lost" ]'
check "S9 its container is still there before the runner restarts" '[ -n "$(docker ps -aq --filter label=io.git2.job-id=$j9)" ]'
start_runner; sleep 5
check "S9 the restarted runner removed the leftovers" '[ -z "$(docker ps -aq --filter label=io.git2.job-id=$j9)" ] && [ -z "$(docker volume ls -q --filter label=io.git2.job-id=$j9)" ]'

echo "== S10 monitoring: runner health and online status" | tee -a "$RESULTS"
runners="$(cigrpc ci.v1.RunnerAdminService/ListRunners '{}')"
check "S10 runner online with a health report" 'grep -q RUNNER_STATUS_ONLINE <<<"$runners" && grep -q dockerVersion <<<"$runners"'

echo "== S11 deleting a runner revokes it" | tee -a "$RESULTS"
rid="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["runner_id"])' "$E2E/runner.json")"
cigrpc ci.v1.RunnerAdminService/DeleteRunner "{\"id\":\"$rid\"}" >/dev/null
sleep 40
check "S11 the runner stopped with 'register the runner again'" 'grep -q "register the runner again" "$E2E/runner.log" && ! kill -0 $RUNNER_PID 2>/dev/null'

echo "== done: $pass passed, $failn failed" | tee -a "$RESULTS"
