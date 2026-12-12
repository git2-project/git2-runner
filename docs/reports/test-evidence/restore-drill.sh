#!/usr/bin/env bash
#
# restore-drill.sh: the CI lane's restore and fault drill (git2-runner #22,
# TC-CI-28). Results: restore-drill-results-*.txt next to this file.
#
# It restores ci-svc the way a git2 snapshot is made (git2-deploy
# docs/api/snapshot-format.md): the whole database as
# `pg_dump --format=custom`, the instance's GIT2_CI_SECRETS_KEY, and the
# bucket, which is outside the snapshot and survives the server. git2ctl
# restore does not exist yet; when it does, the Platform lane's restore test
# replaces the dump and restore steps here, and the checks stay the same.
#
# The steps:
# 1. An "old server": PostgreSQL, Redis and ci-svc, and runner A on this
#    machine. P1 finishes with a masked secret and an artifact; P2 is
#    running and P3 is pending when the snapshot is taken.
# 2. As with a nightly snapshot, the old server goes on: P2 and P3 finish
#    there, and runner C registers after the snapshot.
# 3. The old server is lost. A new server restores the dump, with an empty
#    database and a new Redis, and the same bucket.
# 4. The checks of TC-CI-28 and config.md "After a restore".
# 5. The fault drill on the new server: Redis down, ci-svc restarted, and
#    the runner killed, each in the middle of a job.
#
# Needs: Docker, python, and in $BIN: ci-svc-linux (GOOS=linux build of
# cmd/ci-svc), git2-runner.exe and grpcurl.exe (from app/tools.mod). Written
# for Git Bash on Windows, like e2e-scenarios.sh; on Linux, drop the .exe,
# cygpath and taskkill.
#
#   BIN=<dir> WORK=<empty dir> docs/reports/test-evidence/restore-drill.sh
set -uo pipefail

BIN=${BIN:?set BIN to the directory with ci-svc-linux, git2-runner.exe and grpcurl.exe}
WORK=${WORK:?set WORK to an empty directory}
ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
RUNNER="$BIN/git2-runner.exe"
GRPCURL="$BIN/grpcurl.exe"
export MSYS_NO_PATHCONV=1
INTERNAL=127.0.0.1:59190 # ci-svc's internal port, published for this drill only
RUNNER_URL=http://127.0.0.1:59191
SECRET=drill-s3cr3t-value-7f3a

pass=0
fail=0
ok() { echo "PASS $*"; pass=$((pass + 1)); }
bad() { echo "FAIL $*"; fail=$((fail + 1)); }
check() {
	local what=$1
	shift
	if "$@"; then ok "$what"; else bad "$what"; fi
}
section() { echo "== $*"; }
note() { echo "     $*"; }

gc() { "$GRPCURL" -plaintext -max-time 30 -d "$2" "$INTERNAL" "$1"; }

# stream.py prints the decoded `data` of a grpcurl stream of messages.
cat >"$WORK/stream.py" <<'PY'
import base64, json, sys
text, out, dec, i = sys.stdin.read(), bytearray(), json.JSONDecoder(), 0
while True:
    while i < len(text) and text[i].isspace():
        i += 1
    if i >= len(text):
        break
    obj, i = dec.raw_decode(text, i)
    out += base64.b64decode(obj.get("data", ""))
sys.stdout.buffer.write(bytes(out))
PY
# job.py prints one field of a pipeline's first job, or the pipeline's.
cat >"$WORK/job.py" <<'PY'
import json, sys
p = json.load(sys.stdin)["pipeline"]
field = sys.argv[1]
if field.startswith("pipeline."):
    print(p.get(field[len("pipeline."):], ""))
else:
    jobs = [j for s in p.get("stages", []) for j in s.get("jobs", [])]
    print(jobs[0].get(field, "") if jobs else "")
PY

pipeline_field() { gc ci.v1.PipelineService/GetPipeline "{\"id\":\"$1\"}" 2>/dev/null | python "$WORK/job.py" "$2" 2>/dev/null; }
pipeline_is() { [ "$(pipeline_field "$1" pipeline.status)" = "$2" ]; }
job_is() { [ "$(pipeline_field "$1" status)" = "$2" ]; }
wait_for() {
	local secs=$1
	shift
	local end=$((SECONDS + secs))
	while [ $SECONDS -lt $end ]; do
		"$@" && return 0
		sleep 1
	done
	return 1
}
trigger() {
	local sha
	sha=$(python -c "import secrets; print(secrets.token_hex(20))")
	gc ci.v1.PipelineService/TriggerPipeline "{\"repository_id\":\"$1\",\"ref\":\"refs/heads/main\",\"commit_sha\":\"$sha\",\"trigger\":\"PIPELINE_TRIGGER_MANUAL\",\"idempotency_key\":\"drill-$(python -c 'import uuid; print(uuid.uuid4())')\"}" |
		python -c "import json,sys; print(json.load(sys.stdin)['pipeline']['id'])"
}
job_log() { gc ci.v1.PipelineService/StreamJobLog "{\"job_id\":\"$1\"}" | python "$WORK/stream.py"; }
healthy() { gc grpc.health.v1.Health/Check '{}' 2>/dev/null | grep -q SERVING; }
token() { docker exec "drill-$1-cisvc" /ci-svc registration-token -description "drill" 2>/dev/null | tail -1; }
# runner_pids prints the Windows PIDs of the git2-runner started with
# runner-$1.json (Git Bash's $! is not the Windows PID of a native program).
runner_pids() {
	powershell -NoProfile -Command "(Get-CimInstance Win32_Process -Filter \"Name='git2-runner.exe'\" | Where-Object { \$_.CommandLine -like '*runner-$1.json*' }).ProcessId" | tr -d '\r'
}

start_db() { # $1: old | new
	docker network create "git2-drill-$1" >/dev/null
	docker run -d --name "drill-$1-pg" --network "git2-drill-$1" -e POSTGRES_USER=git2 -e POSTGRES_PASSWORD=git2 -e POSTGRES_DB=git2 postgres:17-alpine >/dev/null
	docker run -d --name "drill-$1-redis" --network "git2-drill-$1" redis:7-alpine >/dev/null
	wait_for 60 docker exec "drill-$1-pg" pg_isready -U git2 -d git2 >/dev/null
	sleep 2
}
start_cisvc() { # $1: old | new, $2: secrets key
	docker run -d --name "drill-$1-cisvc" --network "git2-drill-$1" \
		-p "$INTERNAL:9090" -p 127.0.0.1:59191:9091 \
		-v "$(cygpath -w "$BIN/ci-svc-linux")":/ci-svc:ro -v "$(cygpath -w "$WORK/cfg")":/cfg:ro -v git2-drill-bucket:/bucket \
		-e POSTGRES_DSN="postgres://git2:git2@drill-$1-pg:5432/git2?sslmode=disable" -e REDIS_ADDR="drill-$1-redis:6379" \
		-e GIT2_CI_SECRETS_KEY="$2" -e GIT2_CISVC_DEV=true -e GIT2_CISVC_DEV_CONFIG_DIR=/cfg \
		-e GIT2_CISVC_BUCKET_URL=file:///bucket alpine:3.20 /ci-svc >/dev/null
}
run_runner() { # $1: a | c
	"$RUNNER" run -config "$WORK/runner-$1.json" >>"$WORK/runner-$1.log" 2>&1 &
	sleep 2
}
kill_runner() { # MSYS_NO_PATHCONV=1 is set, so taskkill's switches take one slash
	local pid
	for pid in $(runner_pids "$1"); do taskkill /F /PID "$pid" >/dev/null 2>&1; done
	wait_for 15 eval "! runner_running $1"
}
runner_running() { [ -n "$(runner_pids "$1")" ]; }

cleanup() {
	for r in a c; do kill_runner "$r"; done
	for s in old new; do
		docker rm -f "drill-$s-cisvc" "drill-$s-pg" "drill-$s-redis" >/dev/null 2>&1
		docker network rm "git2-drill-$s" >/dev/null 2>&1
	done
	docker ps -aq --filter "name=git2-job-" | xargs -r docker rm -f >/dev/null 2>&1
	docker volume rm git2-drill-bucket >/dev/null 2>&1
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
section "setup: the old server"
docker pull -q alpine:3.20 >/dev/null
docker volume create git2-drill-bucket >/dev/null
start_db old
for f in "$ROOT"/migrations/*.sql; do
	docker exec -i drill-old-pg psql -q -v ON_ERROR_STOP=1 -U git2 -d git2 <"$f" >/dev/null || bad "migration $(basename "$f")"
done
KEY=$(python -c "import os,base64; print(base64.b64encode(os.urandom(32)).decode())")
R1=$(python -c "import uuid; print(uuid.uuid4())") # secret and artifact
R2=$(python -c "import uuid; print(uuid.uuid4())") # running at the snapshot
R3=$(python -c "import uuid; print(uuid.uuid4())") # pending at the snapshot
R4=$(python -c "import uuid; print(uuid.uuid4())") # 20 s, for the faults
mkdir -p "$WORK/cfg/$R1" "$WORK/cfg/$R2" "$WORK/cfg/$R3" "$WORK/cfg/$R4"
printf 'stages: [build]\nbuild:\n  stage: build\n  image: alpine:3.20\n  script:\n    - echo "secret is $DRILL_TOKEN"\n    - mkdir -p out && echo hello > out/a.txt\n  artifacts:\n    paths: [out/]\n' >"$WORK/cfg/$R1/.git2-ci.yml"
printf 'stages: [build]\nslow:\n  stage: build\n  image: alpine:3.20\n  script: sleep 20\n' >"$WORK/cfg/$R2/.git2-ci.yml"
printf 'stages: [build]\nquick:\n  stage: build\n  image: alpine:3.20\n  script: echo pending-ran\n' >"$WORK/cfg/$R3/.git2-ci.yml"
printf 'stages: [build]\nsteps:\n  stage: build\n  image: alpine:3.20\n  script: for i in $(seq 1 20); do echo step $i; sleep 1; done\n' >"$WORK/cfg/$R4/.git2-ci.yml"
start_cisvc old "$KEY"
check "old ci-svc serving" wait_for 60 healthy
"$RUNNER" register -config "$WORK/runner-a.json" -url "$RUNNER_URL" -token "$(token old)" -labels linux -name drill-a >/dev/null 2>&1
check "runner A registered" test -s "$WORK/runner-a.json"
run_runner a
check "runner A running" runner_running a
gc ci.v1.SecretService/SetSecret "{\"scope\":\"SECRET_SCOPE_REPOSITORY\",\"scope_id\":\"$R1\",\"name\":\"DRILL_TOKEN\",\"value\":\"$SECRET\"}" >/dev/null
P1=$(trigger "$R1")
check "P1 (secret, artifact) succeeded on the old server" wait_for 120 pipeline_is "$P1" PIPELINE_STATUS_SUCCESS
J1=$(pipeline_field "$P1" id)
P2=$(trigger "$R2")
check "P2 running on runner A" wait_for 60 job_is "$P2" JOB_STATUS_RUNNING
P3=$(trigger "$R3")
sleep 3
check "P3 pending while runner A is busy" job_is "$P3" JOB_STATUS_PENDING

section "snapshot: pg_dump of the whole database, as backup-svc makes it"
docker exec drill-old-pg pg_dump -U git2 -d git2 --format=custom >"$WORK/git2.dump"
check "dump written ($(wc -c <"$WORK/git2.dump") bytes)" test -s "$WORK/git2.dump"

section "after the snapshot, the old server goes on"
check "P2 finished on the old server" wait_for 90 pipeline_is "$P2" PIPELINE_STATUS_SUCCESS
check "P3 ran on the old server" wait_for 60 pipeline_is "$P3" PIPELINE_STATUS_SUCCESS
"$RUNNER" register -config "$WORK/runner-c.json" -url "$RUNNER_URL" -token "$(token old)" -labels linux -name drill-c >/dev/null 2>&1
check "runner C registered after the snapshot" test -s "$WORK/runner-c.json"

section "the old server is lost"
docker rm -f drill-old-cisvc drill-old-pg drill-old-redis >/dev/null
docker network rm git2-drill-old >/dev/null
note "runner A keeps running and retries; the bucket volume survives, as an S3 bucket would"

section "restore onto a new server: empty database, new Redis, the same key and bucket"
start_db new
docker exec -i drill-new-pg pg_restore -U git2 -d git2 --no-owner --exit-on-error <"$WORK/git2.dump"
check "pg_restore of the dump" test $? -eq 0
WRONG=$(python -c "import os,base64; print(base64.b64encode(os.urandom(32)).decode())")
start_cisvc new "$WRONG"
sleep 6
check "ci-svc refuses to start with another secrets key" test "$(docker inspect -f '{{.State.Running}}' drill-new-cisvc)" = false
note "$(docker logs drill-new-cisvc 2>&1 | grep -i -m1 'key' | cut -c1-200)"
docker rm -f drill-new-cisvc >/dev/null
start_cisvc new "$KEY"
RESTORED_AT=$SECONDS
check "ci-svc starts with the restored key" wait_for 60 healthy

section "checks after the restore (TC-CI-28)"
check "P1 is still a success" pipeline_is "$P1" PIPELINE_STATUS_SUCCESS
LOG1=$(job_log "$J1")
check "P1's log is readable and shows the secret masked" grep -q 'secret is \[MASKED\]' <<<"$LOG1"
check "P1's log never shows the secret" test "$(grep -c "$SECRET" <<<"$LOG1")" -eq 0
check "the secret's name is listed after the restore" grep -q DRILL_TOKEN <<<"$(gc ci.v1.SecretService/ListSecrets "{\"scope\":\"SECRET_SCOPE_REPOSITORY\",\"scope_id\":\"$R1\"}")"
gc ci.v1.PipelineService/DownloadArtifact "{\"job_id\":\"$J1\",\"name\":\"artifacts.tar.gz\"}" | python "$WORK/stream.py" >"$WORK/a.tar.gz"
check "P1's artifact downloads from the surviving bucket" python -c "import tarfile,sys; t=tarfile.open(sys.argv[1]); sys.exit(0 if any(m.name.endswith('out/a.txt') for m in t) else 1)" "$WORK/a.tar.gz"
check "P2, running at the snapshot, fails as runner_lost" wait_for 120 job_is "$P2" JOB_STATUS_FAILED
note "P2 failure reason: $(pipeline_field "$P2" failureReason), $((SECONDS - RESTORED_AT)) s after ci-svc started"
check "P2's reason is runner_lost" test "$(pipeline_field "$P2" failureReason)" = JOB_FAILURE_REASON_RUNNER_LOST
check "P3, pending at the snapshot, runs again on runner A" wait_for 120 pipeline_is "$P3" PIPELINE_STATUS_SUCCESS
check "runner A reconnected by itself and is online" grep -q RUNNER_STATUS_ONLINE <<<"$(gc ci.v1.RunnerAdminService/ListRunners '{}' | python -c "import json,sys; print([r.get('status') for r in json.load(sys.stdin).get('runners',[]) if r.get('name')=='drill-a'])")"
run_runner c
sleep 8
check "runner C, registered after the snapshot, is told to register again" grep -qi 'register' "$WORK/runner-c.log"
check "runner C stopped by itself" wait_for 20 eval '! runner_running c'
note "runner C: $(grep -i -m1 'register' "$WORK/runner-c.log" | cut -c1-200)"

section "faults on the new server"
P=$(trigger "$R4")
check "F1: job running" wait_for 60 job_is "$P" JOB_STATUS_RUNNING
docker stop drill-new-redis >/dev/null
check "F1: Redis stopped mid-job, the pipeline still succeeds" wait_for 90 pipeline_is "$P" PIPELINE_STATUS_SUCCESS
P=$(trigger "$R4")
check "F1: with Redis still down, a new pipeline runs" wait_for 90 pipeline_is "$P" PIPELINE_STATUS_SUCCESS
docker start drill-new-redis >/dev/null
P=$(trigger "$R4")
check "F2: job running" wait_for 60 job_is "$P" JOB_STATUS_RUNNING
docker restart drill-new-cisvc >/dev/null
check "F2: ci-svc restarted mid-job, the job finishes" wait_for 120 pipeline_is "$P" PIPELINE_STATUS_SUCCESS
P=$(trigger "$R4")
check "F3: job running" wait_for 60 job_is "$P" JOB_STATUS_RUNNING
J=$(pipeline_field "$P" id)
check "F3: runner A killed" kill_runner a
KILLED_AT=$SECONDS
check "F3: runner killed mid-job, the job fails as runner_lost" wait_for 150 job_is "$P" JOB_STATUS_FAILED
note "F3: $(pipeline_field "$P" failureReason) after $((SECONDS - KILLED_AT)) s"
check "F3: the job's container is left behind while the runner is down" test -n "$(docker ps -aq --filter "name=git2-job-$J")"
run_runner a
check "F3: the restarted runner removes the leftovers" wait_for 60 test -z "$(docker ps -aq --filter "name=git2-job-$J")"
P=$(trigger "$R4")
check "F3: the restarted runner runs the next job" wait_for 90 pipeline_is "$P" PIPELINE_STATUS_SUCCESS

section "done: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
