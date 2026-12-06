# Runners

A runner (`git2-runner`) is the program that runs jobs on a build host. It connects out to ci-svc's runner port, so it needs only network access to the instance. Each job runs in its own Docker container.

- **Console (Beste):** [`RunnerAdminService`](#runneradminservice-for-the-console), to show runners and add, pause and delete them, and to [monitor](#monitoring-for-the-console) runners, their Docker hosts and the running job containers.
- **Deploy (Ceyda):** [installing a runner](#installing-a-runner).
- **Nobody outside this repo** calls [`RunnerService`](#runnerservice-the-runner-protocol); it is documented for completeness.

## RunnerAdminService (for the console)

On ci-svc's **internal port**. admin-api calls it and **checks that the user is an instance admin** first. Proto: [`runner_admin.proto`](../../app/proto/ci/v1/runner_admin.proto).

| RPC | Input → output | Errors |
|---|---|---|
| `CreateRegistrationToken` | optional `description` (≤ 200 chars), optional `expires_in` (default 1 h, 1 min to 7 days) → `token`, `expires_at` | `INVALID_ARGUMENT` |
| `ListRunners` | `page_size` (0 = 50), `page_token` → `runners` (oldest first), `next_page_token` | `INVALID_ARGUMENT` |
| `GetRunner` | `id` → `runner` | `INVALID_ARGUMENT`, `NOT_FOUND` |
| `UpdateRunner` | `id`, optional `paused`, optional `description` → `runner` | `INVALID_ARGUMENT`, `NOT_FOUND` |
| `DeleteRunner` | `id` → empty | `INVALID_ARGUMENT`, `NOT_FOUND` |
| `ListRunningJobs` | optional `runner_id`, `page_size`, `page_token` → `jobs` (oldest start first), `next_page_token` | `INVALID_ARGUMENT` |
| `GetOverview` | empty → counts of runners, jobs and the last day's pipelines | — |

**`Runner`**: `id`, `name` (host name, from the runner), `description` (admin's note), `labels`, `executor` (`docker`), `version`, `platform` (`linux/amd64`), `status`, `paused`, `last_seen_at`, `created_at`, `updated_at`, `health` ([below](#monitoring-for-the-console)).

| `status` | Meaning |
|---|---|
| `RUNNER_STATUS_ONLINE` | Asked for work, or sent a heartbeat for a running job, within the last 90 s |
| `RUNNER_STATUS_OFFLINE` | Not heard from for 90 s, or never |
| `RUNNER_STATUS_PAUSED` | An admin paused it: it finishes its current job, then takes no new ones |

**Adding a runner**, the console flow:

1. The admin clicks "New runner". admin-api calls `CreateRegistrationToken`.
2. Show the `token` **once**, with the command to run on the build host (below). ci-svc stores only a hash; the token cannot be shown again. It works once and expires at `expires_at`.
3. The runner registers and appears in `ListRunners`.

**Deleting** a runner stops its token at once. A job it was running fails as `RUNNER_LOST` within about a minute.

**After a restore** from a backup, runners registered before the backup keep working. A runner registered after the last backup must be registered again; say so on the Runners page if a runner reports `UNAUTHENTICATED`.

```sh
grpcurl -plaintext -d '{"description": "build-01", "expires_in": "3600s"}' \
  localhost:9090 ci.v1.RunnerAdminService/CreateRegistrationToken
# {"token": "g2rt_…", "expiresAt": "2026-10-29T15:02:53Z"}
```

Tokens start with `g2rt_` (registration) or `g2r_` (runner), so a leaked one is easy to recognise.

### Monitoring (for the console)

Runners check their build host and sample their job containers, and ci-svc keeps the latest report. Nothing is pushed: the console polls. Every 15–30 s is plenty, because that is how often runners report.

```
build host ── RequestJob + health (≤ 25 s) ─────────► ci-svc ──► ci_svc.runners.health
           ── UpdateJob RUNNING + health + container (15 s) ──► runners.health, jobs.container_stats
console ◄── admin-api ◄── GetRunner / ListRunningJobs / GetOverview
```

**`Runner.health`** (`RunnerHealth`): the runner's latest check. Unset until it sends one, which runners older than 19 Nov 2026 never do.

| Field | Meaning | Show it as |
|---|---|---|
| `docker_reachable` | The runner's Docker daemon answered | **Red "Docker down"** when false on an online runner: it takes jobs and fails them |
| `docker_version`, `docker_platform` | e.g. `29.0.1`, `linux/amd64` | text |
| `cpus`, `memory_bytes` | the daemon's host | "4 CPU · 16 GiB" |
| `job_containers` | this runner's job containers on the daemon | **Warning** when it is above 1, or 1 while the runner runs nothing: leftovers ([After a crash](#after-a-crash)) |
| `reported_at` | when ci-svc got it. Runners report with every request for work and every heartbeat, so it stays fresh during jobs too | "checked 12 s ago"; grey out the card when it is older than 2 minutes |

**`ListRunningJobs`**: what runs where. Each `RunningJob` has the job (`job_id`, `name`, `stage`, `attempt`), its pipeline (`pipeline_id`, `repository_id`, `ref`, `commit_sha`), the runner (`runner_id`, `runner_name`), `started_at` and `container` (`ContainerStats`):

| `container` field | Meaning |
|---|---|
| `cpu_percent` / `cpu_limit` | like `docker stats`: 100 = one full CPU. `cpu_limit` is the CPUs the container may use, so 150 with `cpu_limit` 2 is 75 % of it (0: no limit) |
| `memory_bytes` / `memory_limit_bytes` | in use (without page cache) / the limit; a bar, red near the limit (the job is killed there) |
| `pids` / `pids_limit` | processes and threads / the limit |
| `reported_at` | when ci-svc got it; unset `container` until the first heartbeat, about 15 s after the start |

**`GetOverview`**: the dashboard's numbers.

| Field | Meaning |
|---|---|
| `runners_online`, `runners_offline`, `runners_paused` | as `Runner.status` |
| `runners_docker_unreachable` | online runners whose Docker is down: look at these first |
| `jobs_pending`, `jobs_running` | the queue and what runs now |
| `oldest_pending_since` | when the longest-waiting job was queued. A long wait means no online runner has its tags |
| `pipelines_last_24h` | `pending`, `running`, `success`, `failed`, `canceled` of the pipelines created in the last 24 h |

```sh
grpcurl -plaintext -d '{"runner_id": "<runner-id>"}' localhost:9090 ci.v1.RunnerAdminService/ListRunningJobs
# {"jobs": [{"jobId": "…", "name": "build", "stage": "build", "attempt": 1, "runnerName": "build-01",
#   "startedAt": "2026-11-19T10:02:11Z",
#   "container": {"cpuPercent": 37.3, "memoryBytes": "67108864", "memoryLimitBytes": "2147483648",
#                 "pids": "3", "pidsLimit": "1024", "reportedAt": "2026-11-19T10:02:41Z"}}]}
grpcurl -plaintext localhost:9090 ci.v1.RunnerAdminService/GetOverview
```

As with the rest of this service, admin-api checks that the user is an instance admin first. The reports contain no secrets: only versions, counts and sizes.

## Installing a runner

First get a one-time **registration token** on the instance. The console will have a button for it (`CreateRegistrationToken`). Until then, ask the ci-svc container for one; only the token goes to stdout:

```sh
docker compose exec ci-svc /usr/local/bin/ci-svc registration-token -description build-01 [-expires-in 24h]
```

It calls `CreateRegistrationToken` on the ci-svc in that container (127.0.0.1, the port of `GIT2_CISVC_GRPC_ADDR`). `-expires-in` is 1 h by default, at most `168h`. Exit 1 with ci-svc's message if it refuses.

Then, on the build host, with Docker Engine running:

```sh
git2-runner register -url https://<instance>:9091 -token <registration-token> -labels linux,docker
git2-runner run
```

- `register` writes `/etc/git2-runner/config.json` (or `-config <path>`, or `GIT2_RUNNER_CONFIG`) with permissions 0600. It holds the runner token. `-name` defaults to the host name. The token can also come from `GIT2_RUNNER_REGISTRATION_TOKEN`, to keep it out of the shell history.
- `run` asks for jobs and runs them one at a time with the Docker daemon from `DOCKER_HOST`, or the local one. SIGTERM lets the current job finish, then exits.
- `-url` is `https://…` for TLS, or `http://…` without (development only).
- **Labels** decide which jobs a runner takes: a job runs only on a runner that has every one of the job's `tags`. A job without tags runs anywhere.
- The config file's `docker` section sets limits per job container: `memory_mb` (default 2048), `cpus` (2), `pids_limit` (1024).
- The build host needs nothing but outbound access to the runner port. It never gets the database, Redis or bucket credentials. Run runners on a different VM from the git2 instance in production: they run other people's code.

### As a systemd service

[`deploy/systemd/git2-runner.service`](../../deploy/systemd/git2-runner.service) is an example unit. On the build host:

```sh
sudo useradd --system --create-home --home-dir /var/lib/git2-runner git2-runner
sudo install -d -o git2-runner -g git2-runner -m 0700 /etc/git2-runner
sudo install -m 0755 git2-runner /usr/local/bin/git2-runner
sudo -u git2-runner GIT2_RUNNER_REGISTRATION_TOKEN=<registration-token>   git2-runner register -url https://<instance>:9091 -labels linux,docker
sudo cp git2-runner.service /etc/systemd/system/
sudo systemctl enable --now git2-runner
```

The unit runs as `git2-runner` with the `docker` group, which is root-equivalent on that host. That is one more reason to keep runners off the git2 instance.

### In a container

The `git2-runner` image ([config.md → Images](config.md#images)) runs as user 65532 and keeps its config in the `/etc/git2-runner` volume. It needs a Docker daemon for the jobs:

```sh
docker volume create git2-runner
# Register once
docker run --rm -v git2-runner:/etc/git2-runner ghcr.io/git2-project/git2-runner:<tag>   register -url https://<instance>:9091 -token <registration-token> -labels linux,docker
# Run, with the host's Docker socket and its group
docker run -d --name git2-runner --restart unless-stopped   -v git2-runner:/etc/git2-runner -v /var/run/docker.sock:/var/run/docker.sock   --group-add "$(stat -c %g /var/run/docker.sock)" ghcr.io/git2-project/git2-runner:<tag>
```

Instead of the socket you can set `DOCKER_HOST` to a Docker-in-Docker daemon. The runner never bind-mounts host paths into jobs, so both work.

### After a crash

Each job runs in a container, a bridge network and a volume, all named `git2-job-<job_id>`. They are removed when the job ends. If the runner or its host dies mid-job, they stay on the Docker daemon, and the container may still be running.

- **On ci-svc:** the job's lease runs out, and the job fails with `JOB_FAILURE_REASON_RUNNER_LOST`. Retry it with `RetryJob`.
- **On the build host:** everything a job creates carries the labels `io.git2.job-id` and `io.git2.runner-id`. When the same runner starts again (`git2-runner run` with the same config), it first removes every container, network and volume with its own runner ID, and logs their names. Another runner's jobs on the same daemon are never touched.
- **Never run two runners with the same config on one daemon.** Each would remove the other's running jobs at startup. Register a second runner instead.
- **What a runner cannot remove by itself:**
  - jobs started by a runner older than 18 Nov, which carry only `io.git2.job-id`;
  - jobs of a runner that was registered again (`git2-runner register -force` writes a new `runner_id`, so leftovers keep the old one).

  Remove them by hand. **Do not** remove everything with `io.git2.job-id`: on a shared daemon that also matches other runners' running jobs. List them with their runner ID first:

  ```sh
  docker ps -a --filter label=io.git2.job-id --format '{{.ID}} {{.Names}} {{.Label "io.git2.runner-id"}}'
  ```

  Remove only the rows with no runner ID or with the old one (`--filter label=io.git2.runner-id=<old id>`). The same `--format` works for `docker network ls` and `docker volume ls`. If unsure, stop every runner on that daemon first.

## RunnerService (the runner protocol)

On ci-svc's **runner port**. Every call except `RegisterRunner` carries `authorization: Bearer <runner token>`. Proto: [`runner.proto`](../../app/proto/ci/v1/runner.proto).

| RPC | What it does |
|---|---|
| `RegisterRunner` | One-time registration token + name, labels, executor, version, platform → `runner_id`, `runner_token`. `UNAUTHENTICATED` for a bad, used or expired token; `RESOURCE_EXHAUSTED` after 10 attempts a minute from one address |
| `RequestJob` | Long poll, up to about 25 s: returns a `JobAssignment` (image, script, variables with secrets marked `masked`, timeout) or nothing. Optional `health` (`RunnerHealth`): the runner's check of its Docker host, stored for [monitoring](#monitoring-for-the-console) |
| `UpdateJob` | `RUNNING` is the heartbeat (every 15 s; extends the 60 s lease); `SUCCESS` or `FAILED` (with `failure_reason`, and `exit_code` for `SCRIPT_FAILURE`) finishes the job. The reply's `cancel_requested` tells the runner to stop. A heartbeat may carry `container` (`ContainerStats`), a sample of the job container's CPU, memory and processes, and `health`, the host check; it also keeps the runner online |
| `AppendLog` | Appends masked log bytes at a byte offset; idempotent, so retries are safe. Returns the stored size and whether the 4 MiB limit was hit |
| `GetJobSource` | Server stream: the tar archive of a running job's commit, in pieces of at most 64 KiB, which the runner puts in `/workspace` before the script starts ([ci-yaml.md → The workspace](ci-yaml.md#the-workspace)). The archive is complete only when the stream ends `OK`: discard it otherwise. `NOT_FOUND` or `FAILED_PRECONDITION`: not this runner's job, the job finished, or its commit is gone. `RESOURCE_EXHAUSTED`: larger than `GIT2_CISVC_SOURCE_MAX_MB` (fail the job). `UNAVAILABLE`: git-svc failed or is busy (with git2-codeplane#36 it writes at most 8 archives at once), ask again. git2-runner asks 8 times, waiting a random time between half and all of a backoff that starts at 1 s and doubles up to 30 s, 45 to 91 s in all, then fails the job as `RUNNER_SYSTEM_FAILURE`. It does not extend the lease, so heartbeats keep going while it runs |
| `UploadArtifact` | Client stream: after the script exited 0, a gzip-compressed tar of the workspace files that match the assignment's `artifact_paths`, `job_id` in the first message and pieces of at most 64 KiB. Send it before the final `UpdateJob`; sending it again replaces it. The assignment's `artifact_max_bytes` is ci-svc's limit (0 when it keeps none): git2-runner stops collecting once the compressed archive passes it and fails the job without uploading. `NOT_FOUND`: not this runner's job. `FAILED_PRECONDITION`: the job finished, or ci-svc has no bucket (the job still succeeds). `RESOURCE_EXHAUSTED`: larger than `GIT2_CISVC_ARTIFACT_MAX_MB` (git2-runner fails the job). `UNAVAILABLE`: ask again; git2-runner retries as for `GetJobSource`, then fails the job as `RUNNER_SYSTEM_FAILURE`. Nothing matched: git2-runner warns in the log and sends nothing |
