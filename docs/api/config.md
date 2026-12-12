# Configuration, deployment and backup

For the Deploy lane (Ceyda). Two programs come out of this repo:

| Program | Runs where | Needs |
|---|---|---|
| `ci-svc` | next to the other git2 services; stateless, 1 or more replicas | PostgreSQL (schema `ci_svc`), the shared Redis (optional but recommended), the secrets key |
| `git2-runner` | on build hosts, ideally another VM than git2 | Docker Engine, outbound access to ci-svc's runner port. Nothing else. See [runners.md](runners.md#installing-a-runner) |

Both log JSON to stdout and stop gracefully on SIGTERM (ci-svc within 20 s; the runner after its current job).

## ci-svc environment variables

| Variable | Default | Meaning |
|---|---|---|
| `POSTGRES_DSN` | required | PostgreSQL connection string, the same variable as git2's other services. Supabase's transaction pooler (port 6543) works. Secret |
| `POSTGRES_MAX_CONNS` | `10` | Connection pool size, 1 to 1000 |
| `REDIS_ADDR` | empty | The instance's shared Redis, `host:port`. Empty: no Redis, which is fine for **one** replica only (wake-ups then reach only that replica; the others poll every few seconds) |
| `REDIS_PASSWORD` | empty | Secret |
| `GIT2_CI_SECRETS_KEY` | required | 32 random bytes in base64 (`openssl rand -base64 32`). Encrypts every CI secret. **Secret, and must be in every backup** (below) |
| `GIT2_CISVC_GRPC_ADDR` | `:9090` | Internal port: pipelines, runner admin, secrets. Expose only inside the instance network |
| `GIT2_CISVC_RUNNER_ADDR` | `:9091` | Runner port: the only port build hosts reach |
| `GIT2_CISVC_METRICS_ADDR` | `:9092` | Metrics port, plain HTTP: `/metrics` for Prometheus and `/healthz` with each dependency's state, for the console's health dashboard ([observability.md](observability.md)). Instance network only, like 9090. `off` turns it off |
| `GIT2_CISVC_RUNNER_TLS_CERT`, `GIT2_CISVC_RUNNER_TLS_KEY` | empty | PEM files for TLS on the runner port. Set both, or neither and terminate TLS in front of the port (an ingress that passes HTTP/2 through) |
| `GIT2_CISVC_DEV` | `false` | Development only: gRPC reflection, and allows `GIT2_CISVC_DEV_CONFIG_DIR` |
| `GIT_SVC_GRPC_ADDR` | empty | git-svc's gRPC address, `host:port` (Compose: `git-svc:9090`). ci-svc reads `.git2-ci.yml` there at the pushed commit, with `CommitService.GetBlob`, and each job's files with `CommitService.GetArchive` (git2-codeplane `v0.4.0` or later). The same variable name as git2's gateway. **Empty: pushes cannot start pipelines**, and ci-svc logs a warning at startup; delivered pushes wait in `ci_svc.inbox` and start their pipelines once it is set. git-svc being down never stops ci-svc: a trigger then answers `UNAVAILABLE`, and a delivered push is retried |
| `GIT2_CISVC_DEV_CONFIG_DIR` | empty | Development only: read `.git2-ci.yml` from `<dir>/<repository_id>/.git2-ci.yml` instead of git-svc, and give jobs the files of `<dir>/<repository_id>/` as their workspace. Set this or `GIT_SVC_GRPC_ADDR`, not both |
| `GIT2_CISVC_EVENT_SINKS` | empty | Who receives ci-svc's events ([events.md](events.md#delivery)): `host:port=type|type`, comma-separated, for example `dash-api:9090=ci.v1.PipelineFinished|ci.v1.JobFinished`. The same format as git-svc's `GIT2_GITSVC_EVENT_SINKS`. Types are `ci.v1.PipelineCreated`, `ci.v1.PipelineFinished` and `ci.v1.JobFinished`; anything else stops ci-svc at startup. Each address must serve `events.v1.EventSink` on the instance network. **Empty: the relay is off**, and events wait in the outbox until it is set |
| `GIT2_CISVC_SOURCE_MAX_MB` | `256` | Largest commit, in MiB (1 to 10240), that ci-svc streams to a runner for a job's workspace. A larger one fails the job before its script runs. The archive passes through ci-svc piece by piece, so the limit costs ci-svc no memory; the runner keeps it in a temporary file while it copies it into the job's volume |
| `GIT2_CISVC_BUCKET_URL` | empty | The instance bucket, for job artifacts. `file:///var/lib/git2/bucket` (a directory, one machine) or `s3://<bucket>?region=<region>&endpoint=<url>&use_path_style=true` (any S3-compatible store, MinIO included; credentials from `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`). ci-svc writes only under the prefix `ci/` (A-06), in `ci/artifacts/<job_id>/`. With `file://`, ci-svc creates the directory if missing and writes its temporary files inside it, so a read-only or tmpfs `/tmp` is fine. **Empty: jobs keep no artifacts**; their runners log a warning and the jobs still succeed. ci-svc refuses to start if the bucket can't be opened. **S3 credentials:** ci-svc's code stays under `ci/`, but the credentials are what limits it: give them a bucket policy for `ci/*` only (get, put and delete objects; no `s3:ListBucket` needed), so ci-svc can never touch the backups in the same bucket. Besides artifacts, ci-svc keeps one small object, `ci/.healthz`, for its health check. **Sharing a bucket under a prefix:** gocloud's `prefix` parameter moves ci-svc's part, so `s3://<bucket>?prefix=git2/&region=…` writes under `git2/ci/`, next to backup-svc's `git2/backups/` (git2-deploy#46) |
| `GIT2_CISVC_ARTIFACT_MAX_MB` | `10` | Largest artifact of one job, in MiB (1 to 10240), counted compressed. A larger one fails its job with the reason in the log. It streams through ci-svc to the bucket, so the limit costs no memory. The default is the largest download Dash serves today; raise it only for clients that read `DownloadArtifact` themselves |
| `GIT2_CISVC_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

ci-svc lists every invalid variable at once and exits with code 1. It never logs the DSN, the Redis password or the key.

## Startup, health and readiness

At startup ci-svc:

1. connects to PostgreSQL and **refuses to start if a `ci_svc` table or column is missing**: git2's `003_ci_pipelines.sql`, `006_ci_inbox_and_attempts.sql` or `007_ci_runner_health.sql` has not been applied. Without `013_ci_artifacts.sql` it starts with **artifacts off** and logs a warning; apply it and restart ci-svc to turn them on;
2. **refuses to start if stored CI secrets were encrypted with a different key** than `GIT2_CI_SECRETS_KEY`, naming both key IDs (`k1:…`): you restored a database without its key;
3. connects to Redis if configured. An unreachable Redis is only a warning; ci-svc keeps retrying and works without it;
4. checks PostgreSQL, Redis and the bucket once, then serves both gRPC ports and the metrics port.

Health: the standard gRPC health service on both ports (`grpc.health.v1.Health/Check`, service `""`), `SERVING` while ci-svc serves, `NOT_SERVING` during shutdown. Use it for liveness and readiness probes. An outage of PostgreSQL, Redis or the bucket never makes ci-svc unready: it keeps serving and recovers when they are back.

What each dependency is doing is reported separately, every 10 s: on the internal port under the service names `postgres`, `redis` and `bucket`, and on the metrics port as `GET /healthz` ([observability.md](observability.md#health-of-the-dependencies-fr-07)). Those are for the console's health dashboard and for people, not for probes.

- **In a container:** `ci-svc health` asks that service at `127.0.0.1` on the port of `GIT2_CISVC_GRPC_ADDR` (default 9090) and exits 0 only for `SERVING`, within 3 s. It reads no other variable, so the check never fails on a setting only the service needs. `-addr host:port` checks another address; `-service postgres` (or `redis`, `bucket`) checks one dependency instead, for a person at a shell, not for the container's health check. The image has no shell, so write the check in exec form:
  ```yaml
  healthcheck:
    test: ["CMD", "/usr/local/bin/ci-svc", "health"]
    interval: 10s
    timeout: 5s
    retries: 6
    start_period: 10s
  ```
- **Registration tokens:** `ci-svc registration-token` prints one, for an operator without the console ([runners.md → Installing a runner](runners.md#installing-a-runner)).
- **In Kubernetes:** the native gRPC probe on 9090 (`grpc: {port: 9090}`), or `exec: {command: [/usr/local/bin/ci-svc, health]}`.
- `grpc_health_probe -addr=:9090` works too, in an image that has it.

## Database

- Schema `ci_svc`, created by `003_ci_pipelines.sql` and extended by `006_ci_inbox_and_attempts.sql`, `007_ci_runner_health.sql` and `013_ci_artifacts.sql` in [git2's `migrations/`](https://github.com/git2-project/git2/tree/dev/main/migrations), applied like the other services' migrations. ci-svc never changes the schema.
- ci-svc's runtime role needs `USAGE` on the schema, `SELECT, INSERT, UPDATE, DELETE` on its tables, and `USAGE` on `ci_svc.outbox_id_seq`.
- No session state: it works through transaction poolers.

## Redis

Only ci-svc connects, never runners. Keys and channels all start with `ci:`: the channels `ci:jobs:wake` and `ci:log:<job_id>`, and short-lived counters `ci:rl:register:<ip>`. Nothing in Redis is needed after a restart: **do not back it up**, and flushing it is harmless.

## Kubernetes and Compose notes

- ci-svc: a Deployment with 2 or more replicas, a Service for `:9090` (cluster-internal) and one for `:9091` (reachable by runners). No volume.
- Runner: a static binary with a systemd unit on a VM, or a container with access to a Docker daemon (`DOCKER_HOST`). The runner never bind-mounts host paths into jobs, so a remote daemon or Docker-in-Docker works.
- Images: see [Images](#images) below.

## Images

[`app/Dockerfile`](../../app/Dockerfile) builds both programs for `linux/amd64` and `linux/arm64`. CI builds them on every pull request, and [`images.yml`](../../.github/workflows/images.yml) **publishes them to GitHub Container Registry** (WBS-13.4, #40):

| When | Tags | Use it for |
|---|---|---|
| every push to `main` | `:main`, `:sha-<7-char sha>` | integration and development instances; `:sha-…` pins one build |
| every release tag `vX.Y.Z` | `:X.Y.Z`, `:X.Y`, `:sha-<7-char sha>`, and `:latest` unless it is a pre-release (`vX.Y.Z-rc.1`) | installs: pin `:X.Y.Z` |

All tags of one push are the same image, for both platforms (one manifest list). A runner built from a release reports its version (`0.5.0`); one built from `main` reports `main-<7-char sha>`. The packages are public, so pulling needs no login: GitHub creates a package as private on its first publish, and an org owner switches it to public once (the organization must allow public packages).

**A release is two tags on the same commit.** `vX.Y.Z` publishes the images. `app/vX.Y.Z` is the Go module's version: the module lives in `app/`, so Go counts only `app/…` tags. git2 imports `ci.v1` from it, as `github.com/git2-project/git2-runner/app vX.Y.Z`.

```sh
git tag -a vX.Y.Z <commit> -m "vX.Y.Z: <summary>"
git tag -a app/vX.Y.Z <commit> -m "app/vX.Y.Z: the Go module of vX.Y.Z"
git push origin vX.Y.Z app/vX.Y.Z
```

Never move or reuse a tag: the Go module proxy keeps the first one forever. The first release was `v0.5.0` and `app/v0.5.0`, on `78c4460` (8 Dec 2026).

| Target | Name | Runs as | Ports | Volumes |
|---|---|---|---|---|
| `ci-svc` | `ghcr.io/git2-project/ci-svc` | user 65532 (distroless `nonroot`) | `9090` internal, `9091` runner | none: ci-svc is stateless |
| `git2-runner` | `ghcr.io/git2-project/git2-runner` | user 65532 | none (it dials out) | `/etc/git2-runner` for `config.json`, which holds the runner token |

```sh
cd app
docker pull ghcr.io/git2-project/ci-svc:main
docker pull ghcr.io/git2-project/git2-runner:main
# or build them yourself:
docker buildx build --target ci-svc --platform linux/amd64,linux/arm64 -t ci-svc .
docker buildx build --target git2-runner --build-arg VERSION=0.1.0 -t git2-runner --load .
```

- Both are static Go binaries on `gcr.io/distroless/static-debian12:nonroot`: no shell, about 6–10 MB. The CA certificates for a TLS connection to PostgreSQL are included.
- ci-svc takes everything from the environment variables above. In Compose:

```yaml
ci-svc:
  image: ghcr.io/git2-project/ci-svc:main   # or a release, :X.Y.Z
  environment:
    POSTGRES_DSN: ${POSTGRES_DSN}
    REDIS_ADDR: redis:6379
    GIT_SVC_GRPC_ADDR: git-svc:9090
    GIT2_CI_SECRETS_KEY: ${GIT2_CI_SECRETS_KEY}
  # 9090 stays on the instance network. Publish 9091 only to the build hosts.
```

- Health: the images have no shell, so there is no `HEALTHCHECK` in the image. In Compose use `ci-svc health` in exec form ([above](#startup-health-and-readiness)); in Kubernetes the native gRPC probe on `9090`.
- The runner image is described in [runners.md → In a container](runners.md#in-a-container).

## Backup and restore

What the backup must contain for CI:

| What | Where | Why |
|---|---|---|
| The `ci_svc` schema | the database dump | pipelines, jobs, logs, runners (token hashes), encrypted secrets, outbox |
| `GIT2_CI_SECRETS_KEY` | the snapshot's secrets, next to the other instance secrets | without it, every CI secret is unreadable; ci-svc refuses to start with the wrong one |
| The bucket prefix `ci/` | the bucket itself (the snapshot keeps using it, or a bucket migration copies it) | job artifacts under `ci/artifacts/`; rows in `ci_svc.artifacts` name them by key, never by URL. `ci/cache/` may be skipped |

What happens after a restore:

- Jobs that were **running** at backup time fail as `RUNNER_LOST` within about a minute, and their pipelines finish. Pending jobs simply run. A job that was pending at backup time runs **again** even if it ran on the old server after the backup, because the database does not know it did: watch out for jobs that deploy.
- Runners registered before the backup reconnect by themselves. Runners registered after it get `UNAUTHENTICATED` and must be registered again.
- Redis starts empty; nothing is lost.
- An artifact whose row is in the database but whose bytes are not in the bucket (written after the bucket was copied) answers `NOT_FOUND`; nothing breaks. Expired artifacts are deleted hourly, bytes first, then the row.
