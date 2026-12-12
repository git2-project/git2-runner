# Deploying CI: the manual for Deploy

**Audience:** Deploy (Ceyda) and her coding agent, for git2's install and admin guide, Compose, `git2ctl` and the Helm chart.
**Scope:** everything needed to install, run, upgrade, back up and check the CI lane: **ci-svc** on the git2 instance and **git2-runner** on build hosts.
**State:** as on git2-runner `main` on 6 Dec 2026 (after #59, #60, #62, #64). The variable-by-variable reference stays in [config.md](config.md) and [runners.md](runners.md); this page gives the order, the values to use and the reasons.

Every section ends with what is **done** in git2-deploy, what is **open**, and the issue that tracks it.

---

## 1. At a glance

| | ci-svc | git2-runner |
|---|---|---|
| What it is | CI control plane: pipelines, job queue, logs, CI secrets, artifacts, runner admin | The agent that runs jobs in Docker containers |
| Where | the git2 instance, next to the other services; 1 or more replicas | build hosts: **separate VMs**, never the git2 instance |
| Image | `ghcr.io/git2-project/ci-svc` | `ghcr.io/git2-project/git2-runner` (or the static binary) |
| Runs as | uid 65532, read-only root, no capabilities | uid 65532 in the image; a `git2-runner` user with the `docker` group as a binary |
| Ports | **9090** internal gRPC; **9091** runner gRPC; **9092** metrics and `/healthz` (HTTP) | none: it dials out to 9091 |
| State | none on disk. Everything is in PostgreSQL (`ci_svc`) and the bucket (`ci/`) | only its token, in `/etc/git2-runner/config.json` (0600) |
| Needs | PostgreSQL, the secrets key, git-svc `v0.4.0`+; Redis (needed for 2+ replicas); a bucket (for artifacts) | Docker Engine, outbound access to 9091 and to image registries |
| Health | `ci-svc health` (exit 0 = serving) or the gRPC health service on 9090; each dependency on `:9092/healthz` | its log; `Runner.status` in the console |

```
                          instance network (Compose / cluster)
 browser ─► gateway :443 ─► git2 core (dash-api, admin-api) ──► ci-svc :9090 ◄── git-svc relay (push events)
                                                                   │   │   │
                                                PostgreSQL ◄───────┘   │   └──► bucket (ci/ prefix)
                                                Redis      ◄───────────┘
                                                                ci-svc :9091 (TLS)
                                                                      ▲
 build host VM:  git2-runner ──────── dials out, runner token ────────┘
                     │
                 Docker Engine ─► one container + network + volume per job
```

**Who may reach what** (use it for firewalls and NetworkPolicies):

| From | To | Port | Why |
|---|---|---|---|
| dash-api, admin-api | ci-svc | 9090 | pipelines, logs, artifacts, runners, secrets |
| git-svc (relay) | ci-svc | 9090 | `events.v1.EventSink`: push events |
| ci-svc | git-svc | 9090 | `.git2-ci.yml` (`GetBlob`) and commit archives (`GetArchive`) |
| ci-svc | PostgreSQL, Redis, bucket | 5432, 6379, 443 | state, signals, artifacts |
| ci-svc (relay) | dash-api | its gRPC port | `ci.v1.PipelineFinished` and job events (once Dash serves `EventSink`) |
| build hosts | ci-svc | 9091 | the runner protocol; **the only port a build host needs** |
| admin-api, Prometheus | ci-svc | 9092 | `/healthz` for the health dashboard (FR-69), `/metrics` (NFR-32) |
| build hosts | image registries | 443 | pulling job images |
| anyone else | ci-svc | — | nothing. 9090 and 9092 are never published and never behind the gateway; browsers never call ci-svc |

---

## 2. Before installing

1. **Migrations in git2** (applied by the `migrate` service before ci-svc starts):

   | File | Required | State on 6 Dec |
   |---|---|---|
   | `003_ci_pipelines.sql` | yes | on `dev/main` |
   | `006_ci_inbox_and_attempts.sql` | yes | on `dev/main` |
   | `007_ci_runner_health.sql` | yes | on `dev/main` since 6 Dec (git2#53) |
   | `013_ci_artifacts.sql` | no: without it ci-svc runs with **artifacts off** and logs a warning | in review, git2#80 (waits for 008–012) |

   ci-svc refuses to start when a required table or column is missing and names it in the log.
2. **git-svc `v0.4.0` or later** (`GetArchive`). git2-deploy#34 makes `v0.4.0` git2ctl's default source.
3. **The CI secrets key**: 32 random bytes in base64 (`openssl rand -base64 32`). Generate it once per instance and keep it in the backup (section 9).
4. **A bucket**, if jobs should keep artifacts: the instance bucket, under the prefix `ci/` (A-06).
5. **Build hosts**: at least one VM with a current Docker Engine (the 6 Dec run used 28.4), reachable outbound to the instance's port 9091.

---

## 3. ci-svc settings

The full reference is [config.md](config.md). These are the values to use per environment.

| Variable | Compose | Helm | Notes |
|---|---|---|---|
| `POSTGRES_DSN` | the shared `*postgres-dsn` | Secret | the same DSN as the other services; the Supabase pooler (6543) works |
| `POSTGRES_MAX_CONNS` | unset (10) | value | per replica |
| `REDIS_ADDR` | `redis:6379` | the Redis Service | optional with one replica; **required with two or more** |
| `REDIS_PASSWORD` | unset | Secret | if Redis has one |
| `GIT2_CI_SECRETS_KEY` | from `.env` (`git2ctl` writes it) | Secret | **required**; must be in every backup |
| `GIT_SVC_GRPC_ADDR` | `git-svc:9090` | `<git-svc service>:9090` | empty: pushes start nothing (ci-svc warns) |
| `GIT2_CISVC_EVENT_SINKS` | empty for now | empty for now | later `dash-api:<port>=ci.v1.PipelineFinished\|ci.v1.JobFinished`, once Dash serves `EventSink` |
| `GIT2_CISVC_BUCKET_URL` | `file:///var/lib/git2/bucket` | `s3://<bucket>?region=…&endpoint=…&use_path_style=true` | empty: no artifacts. With `file://`, ci-svc creates the directory and keeps temporary files inside it |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | only with `s3://` | Secret | scope them with a bucket policy to `ci/*` only: get, put and delete objects. ci-svc never lists the bucket, so no `s3:ListBucket` |
| `GIT2_CISVC_ARTIFACT_MAX_MB` | unset (10) | value | largest artifact of one job; Dash downloads at most 10 MiB |
| `GIT2_CISVC_SOURCE_MAX_MB` | unset (256) | value | largest commit a job gets |
| `GIT2_CISVC_RUNNER_TLS_CERT`, `_KEY` | with `compose.tls.yaml` (section 7) | Secret mounted as files | or terminate TLS in front of 9091 |
| `GIT2_CISVC_GRPC_ADDR`, `GIT2_CISVC_RUNNER_ADDR`, `GIT2_CISVC_METRICS_ADDR` | unset (`:9090`, `:9091`, `:9092`) | unset | |
| `GIT2_CISVC_LOG_LEVEL` | unset (`info`) | value | |
| `GIT2_CISVC_DEV`, `GIT2_CISVC_DEV_CONFIG_DIR` | **never** | **never** | development only (reflection, local files) |

And on **git-svc**: `GIT2_GITSVC_EVENT_SINKS=ci-svc:9090=git.v1.RepositoryPushed`, so a push reaches ci-svc.

ci-svc exits with code 1 at startup and lists every problem when:
- a variable is invalid;
- the key is missing;
- a required migration is missing;
- the key doesn't match the stored secrets: you restored a database without its key, and the log names both key IDs;
- the bucket URL can't be opened.

It never logs the DSN, passwords, the key or the bucket URL.

---

## 4. Compose

**Done in git2-deploy#34** (approved 6 Dec, not merged yet): service `ci-svc` under profile `ci`, built from git2-runner (`RUNNER_SRC`):
- 9090 on the Compose network, 9091 published on `127.0.0.1`;
- hardened like the other services, `stop_grace_period: 30s`;
- a health check, `GIT2_CI_SECRETS_KEY` from `.env`, git-svc's event sink.

It was tested end to end on 6 Dec (section 12).

**Recommended service, with the open items applied:**

```yaml
ci-svc:
  profiles: [ci]
  image: ghcr.io/git2-project/ci-svc:${GIT2_TAG:-main}   # pull; build from RUNNER_SRC only as a fallback
  <<: *hardening
  restart: unless-stopped
  environment:
    POSTGRES_DSN: *postgres-dsn
    REDIS_ADDR: redis:6379
    GIT_SVC_GRPC_ADDR: git-svc:9090
    GIT2_CI_SECRETS_KEY: ${GIT2_CI_SECRETS_KEY:-}
    GIT2_CISVC_BUCKET_URL: file:///var/lib/git2/bucket
  volumes:
    - bucket:/var/lib/git2/bucket          # owned by uid 65532 (see below)
  stop_grace_period: 30s                   # ci-svc drains for 20 s
  depends_on:
    postgres: {condition: service_healthy}
    redis: {condition: service_healthy}
    migrate: {condition: service_completed_successfully}
  expose: ["9090", "9092"]   # 9092: /metrics and /healthz, instance network only
  ports:
    - "${GIT2_RUNNER_BIND:-127.0.0.1}:${GIT2_RUNNER_PORT:-9091}:9091"
  healthcheck:
    test: ["CMD", "/usr/local/bin/ci-svc", "health"]   # no grpc_health_probe needed
    interval: 10s
    timeout: 5s
    retries: 6
    start_period: 10s
```

- **Health check:** `ci-svc health` asks the gRPC health service on 127.0.0.1 at the port of `GIT2_CISVC_GRPC_ADDR` and exits 0 only for `SERVING`. It exits 1 otherwise, never 2, which Docker reserves. Our published image has no `grpc_health_probe`, so switch to this before pulling it.
- **Bucket volume ownership:** a new named volume is owned by root, and ci-svc runs as 65532. Either create the directory with the right owner in an image that ci-svc's volume is seeded from, or add a one-shot init service (the e2e run on 6 Dec used this):
  ```yaml
  ci-bucket-init:
    profiles: [ci]
    image: alpine:3.20
    command: ["chown", "65532:65532", "/b"]
    volumes: [bucket:/b]
  # and in ci-svc: depends_on: {ci-bucket-init: {condition: service_completed_successfully}}
  ```
  With backup-svc's bucket (git2-deploy#31), point ci-svc at the same bucket instead; it keeps to `ci/`.
- **Required variables:** keep `${GIT2_CI_SECRETS_KEY:-}` rather than `:?`. Compose checks `:?` for every service, also those in an inactive profile. ci-svc itself exits when the key is empty.
- **Default:** git2#53 is merged, so the `ci` profile can be on by default (`git2ctl install --with-ci` by default).

Open: health check switch, image pull, bucket volume, CI on by default → git2-deploy#35 items 1, 2, 4, 6.

---

## 5. git2ctl

**Done in #34** (approved, not merged yet):
- `install --with-ci` (needs `--with-git-svc`): starts the profile, checks port 9091 in preflight, waits for ci-svc to be healthy.
- `secrets.ci_secrets_key` is written on every install, and `upgrade` adds it to an older `git2.yaml`.
- `source.runner`, with a default codeplane of `v0.4.0`.

**Open:**
- [ ] `--with-ci` on by default (#35 item 4).
- [ ] After install, print how to add the first runner:
  ```
  docker compose -p git2 exec ci-svc /usr/local/bin/ci-svc registration-token -description build-01
  ```
  It prints a one-time token (valid 1 h, `-expires-in` up to `168h`) until the console has its runners screen (git2#36).
- [ ] `git2.yaml` gets the bucket for CI (`ci_bucket_url`, or the backup target reused) and writes `GIT2_CISVC_BUCKET_URL`.
- [ ] Install from images instead of sources once we tag `v0.5.0` (NFR-15, your finding 6). Until then, `:main` or `:sha-<7>`.
- [ ] Warn when CI is turned on for an existing instance: git-svc then delivers every push still pending in `git_svc.outbox`, and each one with a `.git2-ci.yml` starts a pipeline. Count them first:
  ```sql
  SELECT count(*) FROM git_svc.outbox WHERE published_at IS NULL AND event_type = 'git.v1.RepositoryPushed';
  ```

---

## 6. Kubernetes (Helm, git2-deploy#33)

ci-svc is stateless: a Deployment with one or more replicas. Runners stay **out of the chart**: they need a Docker daemon and run other people's code (R-05).

```yaml
# values.yaml (sketch)
ciSvc:
  enabled: true
  image: {repository: ghcr.io/git2-project/ci-svc, tag: "0.5.0"}
  replicas: 2                      # >1 needs REDIS_ADDR
  env:
    REDIS_ADDR: git2-redis:6379
    GIT_SVC_GRPC_ADDR: git2-git-svc:9090
    GIT2_CISVC_BUCKET_URL: s3://git2?region=eu-central-1&endpoint=https://s3.example.com&use_path_style=true
  secretEnv:                       # from one Secret
    - POSTGRES_DSN
    - GIT2_CI_SECRETS_KEY
    - AWS_ACCESS_KEY_ID
    - AWS_SECRET_ACCESS_KEY
  runnerPort:
    service: LoadBalancer          # or NodePort, or an Ingress with gRPC (HTTP/2) passthrough
    tlsSecret: git2-ci-runner-tls  # mounted; sets GIT2_CISVC_RUNNER_TLS_CERT/_KEY
```

| Object | Settings |
|---|---|
| Deployment | `securityContext: {runAsNonRoot: true, runAsUser: 65532, readOnlyRootFilesystem: true, allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}`; `terminationGracePeriodSeconds: 30`. No measured sizes yet: ci-svc streams job files and artifacts piece by piece, so its memory stays flat; set requests and limits from `kubectl top` after a trial run |
| Probes | `readinessProbe` and `livenessProbe`: `grpc: {port: 9090}` (or `exec: [/usr/local/bin/ci-svc, health]`) |
| Service `ci-svc` | ClusterIP, ports 9090 (`grpc`) and 9092 (`metrics`). Never an Ingress. A `ServiceMonitor` on `metrics`, or `prometheus.io/scrape` annotations |
| Service `ci-svc-runner` | port 9091 for build hosts, with TLS (section 7) |
| NetworkPolicy | ingress to 9090 only from dash-api, admin-api, git-svc; 9092 from admin-api and Prometheus; 9091 from the build hosts' addresses |
| git-svc | `GIT2_GITSVC_EVENT_SINKS=<ci-svc service>:9090=git.v1.RepositoryPushed` |
| Migrations | the chart's migrate Job runs before ci-svc (ci-svc refuses to start otherwise) |

If the bucket is `file://` in Kubernetes, it has to be a ReadWriteMany volume shared by all replicas. Prefer `s3://`.

---

## 7. The runner port (9091) and TLS

Runners send their token on every call, so 9091 must not cross an untrusted network in clear text.

- **ci-svc terminates TLS:** set `GIT2_CISVC_RUNNER_TLS_CERT` and `GIT2_CISVC_RUNNER_TLS_KEY` (PEM paths). ci-svc loads them at startup: **restart ci-svc after a certificate renewal.**
- **Or a proxy terminates TLS** and passes HTTP/2 (gRPC) through to 9091 in clear text on the instance network.
- **Runners** register with `-url https://<host>:9091` and verify the certificate against the build host's system CAs (no custom CA flag). For a private CA, install it in the build host's trust store. `http://` is for development only.

**Compose proposal** (git2-deploy#35 item 3), in `compose.tls.yaml`:

```yaml
ci-svc:
  volumes:
    - ${GIT2_TLS_DIR}:/etc/git2/tls:ro          # the gateway's certificate; readable by uid 65532
  environment:
    GIT2_CISVC_RUNNER_TLS_CERT: /etc/git2/tls/fullchain.pem
    GIT2_CISVC_RUNNER_TLS_KEY: /etc/git2/tls/privkey.pem
  ports:
    - "${GIT2_RUNNER_BIND:-0.0.0.0}:${GIT2_RUNNER_PORT:-9091}:9091"
```

Without TLS, keep 9091 on `127.0.0.1` (a runner on the instance, for tests only) or on a private network to the build hosts.

---

## 8. Build hosts

**Requirements:** a Linux VM with Docker Engine, the `git2-runner` binary (amd64 or arm64) or its image, outbound access to the instance's 9091 and to the registries jobs pull from. No inbound ports. It never gets the DSN, Redis, the key or bucket credentials.

**Install, as a binary with systemd** (the unit is [`deploy/systemd/git2-runner.service`](../../deploy/systemd/git2-runner.service)):

```sh
# on the instance: a one-time token
docker compose exec ci-svc /usr/local/bin/ci-svc registration-token -description build-01

# on the build host
sudo useradd --system --create-home --home-dir /var/lib/git2-runner git2-runner
sudo install -d -o git2-runner -g git2-runner -m 0700 /etc/git2-runner
sudo install -m 0755 git2-runner /usr/local/bin/git2-runner
sudo -u git2-runner GIT2_RUNNER_REGISTRATION_TOKEN=<token> \
  git2-runner register -url https://<instance>:9091 -labels linux,docker
sudo cp git2-runner.service /etc/systemd/system/ && sudo systemctl enable --now git2-runner
```

**Or as a container:**

```sh
docker volume create git2-runner
docker run --rm -v git2-runner:/etc/git2-runner ghcr.io/git2-project/git2-runner:<tag> \
  register -url https://<instance>:9091 -token <token> -labels linux,docker
docker run -d --name git2-runner --restart unless-stopped \
  -v git2-runner:/etc/git2-runner -v /var/run/docker.sock:/var/run/docker.sock \
  --group-add "$(stat -c %g /var/run/docker.sock)" ghcr.io/git2-project/git2-runner:<tag> run
```

| Topic | What to write in the guide |
|---|---|
| Labels | A job with `tags: [x]` runs only on runners labelled `x`. Suggest `linux,docker` everywhere, plus `arm64`, `deploy`, `gpu` for special hosts |
| Capacity | One job at a time per runner. More parallel jobs: more runners (more VMs, or several registrations on a big host, each with its own config). **Never two runners with the same config** |
| Job limits | `config.json` → `docker`: `memory_mb` (2048), `cpus` (2), `pids_limit` (1024) per job container |
| Disk | job containers, networks and volumes are removed after each job; images stay. Prune weekly: `docker image prune -a --filter until=168h` |
| Stopping | SIGTERM lets the current job finish (`TimeoutStopSec=1h` in the unit; `docker stop -t 3600` for the container) |
| Upgrading | any time, one runner at a time; old and new runners work with the same ci-svc |
| Removing | delete it in the console (`DeleteRunner`); the runner stops with "register the runner again" |
| Crash | the job fails as `runner_lost` about a minute later; on restart the runner removes its leftover containers, networks and volumes by label |
| Security | the `docker` group is root-equivalent on that host, which is why runners never run on the git2 instance |

---

## 9. Backup and restore (A-05, A-06, R-09)

| What | Where it must be | If it is missing |
|---|---|---|
| `ci_svc` schema | the database dump | no pipelines, runners or secrets |
| `GIT2_CI_SECRETS_KEY` | the snapshot's secrets (`git2ctl` keeps it in `git2.yaml`) | every CI secret is unreadable; ci-svc refuses to start with another key |
| bucket prefix `ci/` | the bucket itself (kept, or copied by a bucket migration) | artifacts answer "not found"; nothing else breaks. `ci/cache/` may be skipped |
| build hosts | nothing | — |

**Restore order:**
1. Database.
2. `git2.yaml` (with the key).
3. The bucket (kept or copied).
4. `migrate`.
5. ci-svc.
6. Runners: nothing to do.

**After a restore:**
- Jobs that were running at backup time fail as `runner_lost` within about a minute. Pending jobs run. A job that was pending at backup time runs **again** even if it ran on the old server after the backup, because the database does not know it did: watch out for jobs that deploy.
- Runners registered before the backup reconnect by themselves. Later ones get `UNAUTHENTICATED` and are registered again.
- Redis starts empty and nothing is lost.

**The CI part of the weekly restore test** (M4, runner #22):
1. Run a pipeline with a secret and an artifact.
2. Snapshot, then restore onto a fresh VM.
3. Check that the pipeline history and logs are there, and the secret still masks in a new job (the key matched).
4. Check that the artifact still downloads, and that an existing runner reconnects and runs a new job.

---

## 10. Images, versions, upgrades

| Tag | Built from | Use |
|---|---|---|
| `:main`, `:sha-<7>` | every merge to `main` | integration and dev instances; `:sha-…` pins a build |
| `:X.Y.Z`, `:X.Y`, `:sha-<7>`, `:latest` (not for pre-releases) | release tags `vX.Y.Z` | installs: pin `:X.Y.Z` |

- amd64 and arm64 in one manifest list. Packages are created private; an org owner makes them public once.
- The first release tag will be `v0.5.0` (soon after 6 Dec).

**Upgrade order:**
1. `migrate` applies new migrations. They are forward-only, with no down migrations, so a downgrade needs a database restored from before the upgrade.
2. ci-svc, with a rolling restart. It drains for 20 s, and runners retry.
3. Runners, whenever convenient.

A ci-svc that needs a migration that isn't there refuses to start and says which.

---

## 11. Health, logs, monitoring

- **Health:**
  - `ci-svc health`, or the gRPC health service on 9090 (and 9091), service `""`;
  - `SERVING` while ci-svc serves, `NOT_SERVING` while it shuts down;
  - a Redis outage never makes ci-svc unready.
- **Dependencies and metrics:** `GET http://ci-svc:9092/healthz` says whether PostgreSQL, Redis and the bucket answer (200 or 503, JSON), for the console's health dashboard; `ci-svc health -service redis` checks one by hand. `GET /metrics` on the same port is for Prometheus: queue, waits, job durations, failures by reason, runners, events, requests. The list and starter queries are in [observability.md](observability.md).
- **Logs:** JSON on stdout. Startup lines to look for:
  - `database ready` (with `secrets_key_id`);
  - `reading .git2-ci.yml from git-svc`;
  - `artifacts kept in the bucket`, or the warning that artifacts are off;
  - `event relay started` or `event relay off`;
  - `serving gRPC` (with both ports and `runner_tls`), and `serving /metrics and /healthz`;
  - `dependency is down` / `dependency is up again`, with the dependency's name.
- **Console** (git2#36, git2#54): runner status, each runner's Docker host health, running jobs with CPU and memory, and an overview. Through admin-api; see [runners.md → Monitoring](runners.md#monitoring-for-the-console).
- **Read-only SQL** while Dash's pages are missing:
  ```sql
  SELECT p.created_at, p.ref, left(p.commit_sha, 8), p.status, j.name, j.status, j.failure_reason
  FROM ci_svc.pipelines p JOIN ci_svc.jobs j ON j.pipeline_id = p.id
  ORDER BY p.created_at DESC LIMIT 20;
  SELECT name, labels, last_seen_at, paused FROM ci_svc.runners;
  SELECT event_type, processed_at, last_error FROM ci_svc.inbox ORDER BY received_at DESC LIMIT 5;
  ```
  Never write to `ci_svc` by hand.

---

## 12. Checking an install

After `--with-ci`, in this order. Steps 1–3 are the smoke test's check 11. Steps 4–8 are what we ran on 6 Dec against #34's stack: **30 of 30 checks passed**.

1. ci-svc is `healthy`, publishes only 9091, and refuses to start without the key.
2. Its log shows `artifacts kept in the bucket` (if a bucket is set).
3. A push reaches `ci_svc.inbox`.
4. `ci-svc registration-token` → `git2-runner register` → `run`: the runner shows online.
5. Push this `.git2-ci.yml`:
   ```yaml
   stages: [build, test]
   build:
     stage: build
     image: alpine:3.20
     script:
       - mkdir -p bin && echo "binary of $CI_COMMIT_SHA" > bin/app
     artifacts:
       paths: [bin/]
   test:
     stage: test
     image: alpine:3.20
     script: echo "secret is $E2E_SECRET"   # set E2E_SECRET as a repository secret first
   ```
   Expect a successful pipeline within seconds, `[MASKED]` in the test log, and `ci/artifacts/<job>/artifacts.tar.gz` in the bucket.
6. A failing script: the next stage is skipped. An invalid file: a failed pipeline with the line number.
7. Cancel a `sleep 300` job: it is canceled in about 15–20 s.
8. Faults:
   - stop Redis: pipelines still run;
   - restart ci-svc mid-job: the job finishes;
   - kill the runner mid-job: `runner_lost` after about 60–70 s, and leftovers are removed when it restarts.

The script we used, with its results, can be shared on request. It drives a kept smoke stack with plain `docker` commands. **One Windows nit in `compose_smoke.sh`:** under Git Bash, check 8's `-import-path /proto` is rewritten by MSYS; `MSYS_NO_PATHCONV=1` on that `docker run` fixes it.

---

## 13. Troubleshooting

| Symptom | Cause and fix |
|---|---|
| ci-svc restarts at once | its log lists the problem: a missing migration (run `migrate`), a missing or wrong key (a database restored without its key), an invalid variable, or an unopenable bucket |
| A push starts no pipeline | git-svc lacks `GIT2_GITSVC_EVENT_SINKS` (its log says `event relay off`, and pending rows sit in `git_svc.outbox`); or `GIT_SVC_GRPC_ADDR` is unset on ci-svc; or the commit has no `.git2-ci.yml`. `ci_svc.inbox.last_error` says which |
| Jobs stay pending | no online, unpaused runner has all the job's tags |
| A runner logs "register the runner again" and stops | it was deleted, or registered after the backup that was restored: register it again |
| A runner can't connect | 9091 not reachable from the build host; `https://` vs `http://` mismatch; a certificate the build host doesn't trust |
| Jobs fail as `runner_system_failure` before the script | the log says why: git-svc busy for over 90 s, the commit over `GIT2_CISVC_SOURCE_MAX_MB`, or artifacts over `GIT2_CISVC_ARTIFACT_MAX_MB` |
| Jobs warn "ci-svc keeps no artifacts" | no `GIT2_CISVC_BUCKET_URL`, or migration 013 not applied (then restart ci-svc) |
| `image pull failure` | the build host can't reach the registry, or the image is private (not supported in v0) |

---

## 14. Security checklist for the guide

- [ ] 9090 and 9092 are never published and never routed by the gateway.
- [ ] 9091 is TLS, or on loopback or a private network only.
- [ ] Runners run on separate VMs; the `docker` group there is root-equivalent.
- [ ] `GIT2_CI_SECRETS_KEY` lives only in `.env`/`git2.yaml` (0600) and the encrypted snapshot, never in logs or images.
- [ ] S3 credentials for ci-svc are limited to `ci/*` by a bucket policy, so they can't touch `backups/`.
- [ ] `GIT2_CISVC_DEV` is never set in production (it turns on gRPC reflection).
- [ ] Runner tokens: `config.json` is 0600, and a deleted runner is revoked at once.

---

## 15. Open items for Deploy (checklist)

| Item | Issue |
|---|---|
| Health check → `ci-svc health`; drop `grpc_health_probe` | git2-deploy#35 item 1, done in #37 |
| Pull `ghcr.io/git2-project/ci-svc` instead of building; pin `:0.5.0` | #35 item 2, done in #37 (pins `:sha-95e6ae8`) |
| TLS on 9091 in `compose.tls.yaml`; smoke test checks it | #35 item 3, done in #37 |
| `--with-ci` on by default | #35 item 4, done in #37 |
| `CI_SVC_GRPC_ADDR=ci-svc:9090` on the `git2` service with `--profile ci`, for Dash's pipeline pages (git2#83) | asked on git2-deploy#37 |
| Expose 9092 on the Compose network; scrape it if the stack has Prometheus; Helm `metrics` port | this page, section 11; [observability.md](observability.md) |
| Helm: ci-svc Deployment, two Services, probes, Secret, NetworkPolicy | #35 item 5, #33 |
| Bucket for ci-svc (volume with uid 65532, or the backup bucket); S3 policy for `ci/*` | #35 item 6, volume done in #37 |
| Print the `registration-token` command after `install --with-ci` | section 5, done in #37 |
| Warn about the push backlog when CI is turned on later | section 5, done in #37 |
| Review migration 013 | git2#80, approved |
| S3 lifecycle rule: delete `ci/artifacts/` objects older than 365 days | 8 Dec note |
| CI part of the restore test (M4) | runner #22, with you |

## Canonical references

- [config.md](config.md): every variable, startup checks, health, images, backup.
- [runners.md](runners.md): the runner, installing, monitoring, the runner protocol.
- [events.md](events.md): events and delivery.
- [ci-yaml.md](ci-yaml.md): `.git2-ci.yml`.
- [Running CI](../guide/running-ci.md): the admin guide written for people, which the install guide can link to or reuse.
