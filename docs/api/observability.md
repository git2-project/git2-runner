# Health and metrics

What ci-svc reports about itself, for the console's health dashboard (FR-07, FR-69, Console) and for Prometheus and Grafana (NFR-32, Deploy).

ci-svc serves both on its **metrics port**, plain HTTP, `:9092` by default (`GIT2_CISVC_METRICS_ADDR`, `off` turns it off). Like the internal port 9090, it belongs on the instance network only: never publish it, never route it through the gateway. It needs no token.

| Path | For | Answer |
|---|---|---|
| `GET /healthz` | the console's health dashboard (admin-api), operators | the state of each dependency, JSON; 200 or 503 |
| `GET /metrics` | Prometheus | the metrics below, in Prometheus text format |

The runner (`git2-runner`) has no metrics port. Its state is in ci-svc's metrics and in [runners.md → Monitoring](runners.md#monitoring-for-the-console).

## Health of the dependencies (FR-07)

Every 10 seconds ci-svc checks what it depends on, each with a 2-second timeout:

| Name | Check | Listed |
|---|---|---|
| `postgres` | a ping on its pool | always |
| `redis` | `PING` | when `REDIS_ADDR` is set |
| `bucket` | reads the small object `ci/.healthz`, and writes it when it is missing. It never lists the bucket, so credentials limited to `ci/*` are enough | when `GIT2_CISVC_BUCKET_URL` is set |

`GET /healthz` answers from the latest results; a request never runs a check itself.

```http
GET /healthz HTTP/1.1
Host: ci-svc:9092

HTTP/1.1 503 Service Unavailable
Content-Type: application/json

{"status":"unhealthy","checks":{"postgres":"up","redis":"down"},"checked_at":"2026-12-08T11:43:43Z"}
```

- `status` is `ok` (HTTP 200) when every listed dependency is `up`, otherwise `unhealthy` (HTTP 503).
- `checks` has each dependency's state, `up` or `down`. A dependency that is not configured is not listed.
- `checked_at` is when the oldest of these results was taken. It is at most about 10 s old while ci-svc runs.
- The first round of checks runs before ci-svc starts serving, so every answer has results.
- The answer never contains error text or host names. ci-svc logs `dependency is down`, with the error, when a dependency goes down, and `dependency is up again` when it comes back.

**A dependency that is down does not stop ci-svc.** It keeps serving, and recovers on its own when the dependency is back:
- without PostgreSQL every call fails with `UNAVAILABLE` until it is back;
- without Redis, wake-ups and live logs fall back to polling;
- without the bucket, artifacts can't be stored or downloaded.

So **do not use `/healthz` as a liveness or readiness probe**: restarting ci-svc would not bring PostgreSQL back. Probes keep using the gRPC health service (service `""`, [config.md → Startup, health and readiness](config.md#startup-health-and-readiness)).

The same results are in the **gRPC health service on 9090**, each under its own service name: `grpc.health.v1.Health/Check` with `service: "postgres"`, `"redis"` or `"bucket"` answers `SERVING` or `NOT_SERVING`. A name that is not configured answers `NOT_FOUND`. By hand:

```sh
docker compose exec ci-svc /usr/local/bin/ci-svc health -service redis   # exit 0 when Redis answers
```

### For the console (Console)

The health dashboard (FR-69, WBS-11.2) can read ci-svc's state with one request from admin-api: `GET http://<ci-svc>:9092/healthz`. Show each entry of `checks`, and show ci-svc itself as down when the request fails or times out (use about 3 s). The answer is the same on every replica.

## Metrics (NFR-32)

Every name starts with `git2_ci_`. Most numbers are read from PostgreSQL when Prometheus scrapes, and the read is reused for 10 seconds, so several scrapers cost one read. **They are the same on every ci-svc replica and survive restarts**: in queries over several replicas, use `max()` for them, not `sum()`. The `grpc_*` metrics are counted in each process, and they do add up across replicas.

| Metric | Type | Labels | What |
|---|---|---|---|
| `git2_ci_stats_up` | gauge | | 1 when the numbers below were read; 0 when the database read failed, and then they are left out |
| `git2_ci_runners` | gauge | `state`: `online`, `offline`, `paused` | runners; online means it asked for work within 90 s and is not paused |
| `git2_ci_runners_docker_unreachable` | gauge | | online runners whose Docker daemon did not answer their last health check |
| `git2_ci_jobs` | gauge | `status`: `pending`, `running` | jobs waiting for a runner, and running now |
| `git2_ci_oldest_pending_job_age_seconds` | gauge | | how long the oldest waiting job has waited; 0 when none waits |
| `git2_ci_pipelines` | gauge | `status`: `pending`, `running`, `success`, `failed`, `canceled` | every pipeline by its status now; a retry moves a finished one back to `running` |
| `git2_ci_jobs_finished_total` | counter | `status`: `success`, `failed`, `canceled`, `skipped`; `failure_reason`: `none`, `script_failure`, `timeout`, `runner_lost`, `image_pull_failure`, `runner_system_failure` | finished job attempts; a retried job counts once per attempt |
| `git2_ci_job_duration_seconds` | histogram | | from start to finish, for finished jobs; buckets 5 s to 2 h |
| `git2_ci_job_queue_wait_seconds` | histogram | | from queued to started, for started jobs; buckets 1 s to 1 h |
| `git2_ci_events_pending` | gauge | `box`: `inbox`, `outbox` | pushes from git-svc not handled yet; our events not delivered yet |
| `git2_ci_dependency_up` | gauge | `dependency`: `postgres`, `redis`, `bucket` | the health checks above, 1 or 0 |
| `git2_ci_grpc_requests_total` | counter | `method` (full gRPC name), `code` | requests this process finished, health checks included |
| `git2_ci_grpc_request_duration_seconds` | histogram | `method` | how long unary requests took; streams (logs, long polls) are only counted |
| `go_*`, `process_*` | | | the Go runtime and the process, per replica |

**Cost:** one read is a few aggregate queries over `ci_svc.jobs` and `ci_svc.pipelines`, at most once per 10 seconds per replica.

### Queries to start a dashboard with

```promql
# Jobs waiting, and for how long the oldest has waited
max(git2_ci_jobs{status="pending"})
max(git2_ci_oldest_pending_job_age_seconds)

# Runners online; alert when a runner's Docker daemon is down
max(git2_ci_runners{state="online"})
max(git2_ci_runners_docker_unreachable) > 0

# Failed jobs in the last hour, by reason
max by (failure_reason) (increase(git2_ci_jobs_finished_total{status="failed"}[1h]))

# Median and 95th percentile job duration and queue wait over the last hour
histogram_quantile(0.5,  max by (le) (rate(git2_ci_job_duration_seconds_bucket[1h])))
histogram_quantile(0.95, max by (le) (rate(git2_ci_job_queue_wait_seconds_bucket[1h])))

# Pushes not turned into pipelines yet (git-svc delivered them)
max(git2_ci_events_pending{box="inbox"})

# A dependency down; ci-svc errors by method
min by (dependency) (git2_ci_dependency_up) == 0
sum by (method) (rate(git2_ci_grpc_requests_total{code=~"Internal|Unavailable|Unknown"}[5m]))
```

### Scraping (Deploy)

- **Compose:** `expose: ["9090", "9092"]` on ci-svc. A Prometheus in the same Compose network scrapes `ci-svc:9092`.
- **Helm:** a `metrics` port 9092 on the ClusterIP Service `ci-svc` (not on `ci-svc-runner`), and either a `ServiceMonitor` or the `prometheus.io/scrape: "true"`, `prometheus.io/port: "9092"` annotations. Allow 9092 in the NetworkPolicy from Prometheus and admin-api only.
- **Without Prometheus:** leave the port on; admin-api still needs `/healthz`. `GIT2_CISVC_METRICS_ADDR=off` turns both off.
