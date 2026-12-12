# Timed runs: job start (NFR-13) and live logs (NFR-14)

Evidence for TC-CI-26 and TC-CI-27 of the Test Specification ([test-spec-ci.md](../test-spec-ci.md)), git2-runner #78.

## Results, 12 Dec 2026

Raw output: [timing-results-2026-12-12.txt](timing-results-2026-12-12.txt).

| Requirement | What was measured | Runs | p50 | p95 | Max | Limit |
|---|---|---|---|---|---|---|
| NFR-13 | A job's `started_at − queued_at` in `ci_svc.jobs`: from queued to leased by the idle runner | 20 jobs | 3 ms | 9 ms | 9 ms | 5 s |
| NFR-13, with the container | From queued until the job's own output (`started`) was stored: container created and started, script run, and the runner's 500 ms log flush | 20 jobs | 507 ms | 513 ms | 518 ms | 5 s |
| NFR-14, up to ci-svc | From the moment a job printed `tick <time>` until the line reached a `StreamJobLog` follower | 30 lines | 222 ms | 239 ms | 241 ms | 2 s |
| NFR-14, the browser's path | The same, through the gateway and dash-api's live-log stream (server-sent events, `GET /api/repos/{owner}/{repo}/jobs/{id}/log`), as Dash reads it | 29 lines | 453 ms | 508 ms | 514 ms | 2 s |

- **Metrics agree:** `git2_ci_job_queue_wait_seconds` counted every wait in its first bucket (≤ 1 s).
- **The browser's path of NFR-14** was measured on the full Compose stack (git2 `dev/main` with Dash's pipeline pages, git-svc `v0.6.0`, ci-svc from this branch):
  - a reader on the Compose network followed the job's log through the gateway exactly as Dash's live-log page does;
  - the reader is a small script, [`sse_timing.py`](sse_timing.py);
  - only drawing the line in the browser is not included.
- **What the job-start numbers mean:** the runner long-polls, and ci-svc wakes it through Redis when a job is queued. So the lease takes milliseconds. Most of the second number is the runner's log flush, every 500 ms.

## Setup

- **Machine:** a Windows 11 laptop. Docker Desktop 28.4.0 on WSL2 (kernel 6.6), 20 CPUs, 16 GB.
- **Instance:** one Docker network with:
  - ci-svc, built from this branch, in dev mode (`GIT2_CISVC_DEV_CONFIG_DIR`, so no git-svc);
  - PostgreSQL 17;
  - Redis 7.
- **The runner:** one, native on Windows. It reached the published runner port and ran jobs on the same Docker Desktop.
- **Images:** pre-pulled, so a pull never counts.
- **The two `.git2-ci.yml` files:**

  ```yaml
  # job start
  stages: [build]
  quick:
    stage: build
    image: alpine:3.20
    script: echo started
  ```

  ```yaml
  # live log
  stages: [build]
  ticks:
    stage: build
    image: debian:bookworm-slim
    script: for i in $(seq 1 30); do echo "tick $(date +%s.%N)"; sleep 1; done
  ```

- **Run:** the measurements are Go tests with the build tag `timing`, in `app/internal/timing/`. They ran in a `golang:1.26.10` container on the same Docker network.
- **One clock:** the job containers and the test both run on Docker Desktop's VM, so the time a job prints and the time a line arrives come from the same clock.
- **Order:**
  - Pipelines run one after another, 2 s apart, so the runner is idle each time.
  - The live-log test follows its job's log from offset 0.

## The browser's path, 12 Dec

- **Stack:** git2-deploy's Compose file with the `git-svc` and `ci` profiles. git2 core also needs `GIT_SVC_GRPC_ADDR=git-svc:9090` and `CI_SVC_GRPC_ADDR=ci-svc:9090`, which `compose.yaml` does not set yet.
- **Job:** one, printing `tick <time>` every second for 30 s, on one idle runner.
- **Reader:** [`sse_timing.py`](sse_timing.py), in a `python:3.13-slim` container on the stack's network. It started when the job did and counted only lines printed after it connected:

  ```sh
  docker run --rm --network <project>_default -v <dir>:/s:ro python:3.13-slim \
    python /s/sse_timing.py http://gateway:8000 <personal access token> <owner> <repo> <job id>
  ```

## How to run it again

1. Start PostgreSQL and Redis, apply `migrations/*.sql`, and start ci-svc with the following settings:
   - `GIT2_CISVC_DEV=true` and `GIT2_CISVC_DEV_CONFIG_DIR=<dir>`;
   - `<dir>/<repository_id>/.git2-ci.yml` holds each of the two files above, under its own repository ID;
   - `REDIS_ADDR` set;
   - the metrics port on.
2. Register one runner and start it (`git2-runner register`, `git2-runner run`). Pull `alpine:3.20` and `debian:bookworm-slim` on its Docker host.
3. On the Docker host, from `app/`:

   ```sh
   TIMING_CISVC_ADDR=<ci-svc>:9090 \
   TIMING_METRICS_URL=http://<ci-svc>:9092/metrics \
   TIMING_POSTGRES_DSN='postgres://<user>:<password>@<host>:5432/<db>?sslmode=disable' \
   TIMING_START_REPO=<repository_id of the job-start file> \
   TIMING_LOG_REPO=<repository_id of the live-log file> \
   go test -tags timing ./internal/timing/ -count=1 -v
   ```

   `TIMING_PIPELINES` changes the number of job-start runs (20 by default). A test fails when its maximum is over the limit.
