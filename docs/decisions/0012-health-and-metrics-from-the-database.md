# 0012. Health of the dependencies, and metrics read from the database

- Status: Accepted
- Date: 2026-12-08
- For: FR-07 and FR-69 (each service reports its PostgreSQL and Redis; the console's health dashboard), NFR-32 (Prometheus metrics)

## Context

ci-svc had only the gRPC health service, `SERVING` while it serves. FR-07 asks every service for an unauthenticated health endpoint that reports PostgreSQL and Redis, and the console's health dashboard (FR-69, Beste, W8) will read it. NFR-32 asks for Prometheus metrics. Neither existed in any git2 service on 8 Dec.

ci-svc can run as several replicas, any of them can restart at any time (restore promise), and its domain packages know nothing about transport.

## Decision

1. **One more port, plain HTTP, `:9092`** (`GIT2_CISVC_METRICS_ADDR`, `off` to turn it off): `GET /healthz` and `GET /metrics`. HTTP because Prometheus and the other services' health endpoints are HTTP, and admin-api can read it with one request. Instance network only, no token, like 9090.
2. **Dependencies are checked in the background** every 10 s with a 2 s timeout: PostgreSQL always, Redis and the bucket when configured. The bucket check reads a small object, `ci/.healthz`, and writes it when missing; it never lists, because S3 credentials limited to `ci/*` have no `s3:ListBucket` (Apo's review). `/healthz` answers from the latest results (200 all up, 503 otherwise) and never runs a check, so it cannot be used to load them. The same results go to the gRPC health service under the names `postgres`, `redis` and `bucket`, and to `git2_ci_dependency_up`. Error text stays in the log.
3. **A dependency that is down does not make ci-svc unready.** The gRPC health service's overall status (`""`), which probes use, stays as it was: a restart would not bring PostgreSQL back. `/healthz` is for people and the dashboard, not probes.
4. **Most metrics are read from PostgreSQL when Prometheus scrapes**, with one read reused for 10 s (`pipeline.Stats`): runners, the queue, pipelines by status, finished jobs by status and reason, and job duration and queue wait as histograms over every job. They are the same on every replica and survive restarts, and the job code did not change. Dashboards take `max()` across replicas.
5. **Only gRPC requests are counted in the process**, by an interceptor that runs before logging, recovery and runner authentication, so it sees every final code.

## Options not taken

- **Counting job events in the process** (at lease, finish, reap): each replica would see only its share, counts would reset on restart, and the queue code would need a metrics hook in each transaction.
- **Making ci-svc unready when PostgreSQL is down:** Kubernetes would restart it in a loop and Compose would mark it unhealthy for something it can't fix.
- **A ci.v1 RPC for the dashboard:** a contract change for what `/healthz` already says, and admin-api would need ci.v1 for health alone.

## Consequences

- Deploy exposes 9092 on the instance network and scrapes it (git2-deploy, Helm).
- The console reads `http://<ci-svc>:9092/healthz` for FR-69.
- One scrape costs a few aggregate queries over `ci_svc.jobs`, at most every 10 s per replica. On a very large table this may need a time window; not needed at our scale.
- The runner has no metrics port; its state is in ci-svc's metrics.
- `git2_ci_jobs_finished_total` and the two histograms count rows. Nothing deletes jobs or pipelines today; if that ever comes, they drop, and Prometheus reads the drop as a counter reset. That feature must say so.
