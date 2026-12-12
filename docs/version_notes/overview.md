# Version notes overview

One line per CI-lane change that touches another lane, **newest first**.
Open the linked note for the details, and use this page to check what your
lane has and hasn't done yet.

| Tag | Meaning |
|---|---|
| 🔴 Breaking | Something your lane already built stops working until you change it. |
| 🟠 Action | Nothing breaks, but your lane must build or change something. |
| 🟢 New | New RPC, field, event or option. Use it when you're ready. |
| ⚪ FYI | Inside the CI lane only. Nothing to do. |

**Affects** names the lanes with something to read or do: Dash (Bilge),
Console (Beste), Codeplane (Apo), Deploy (Ceyda).

Notes live in `<year>/<month>/<day>_<month>.md`. When you add one, put it in
the right month folder and add a line at the top of that month's table below.

---

## 2026 · December

| Date | What changed | Affects | Tag |
|---|---|---|---|
| [12 Dec](2026/12/12_12.md) | A database ci-svc cannot reach answers `UNAVAILABLE` (was `INTERNAL`), as the API docs said; never `UNAUTHENTICATED`. Tests for the Test Specification's planned cases: job container isolation, expired registration tokens, database faults, artifacts on an S3-compatible bucket without `s3:ListBucket`, and timed runs for NFR-13 and NFR-14. A restore and fault drill passed; after a restore, a job pending at backup time runs again (now in the restore docs). The M3 flow passed on the Compose stack; Deploy: give `git2` its git-svc and ci-svc addresses in `compose.yaml`. | Deploy, Dash, Console | 🟠 Action |
| [8 Dec](2026/12/08_12.md) | First release `v0.5.0`: images `ci-svc:0.5.0` and `git2-runner:0.5.0`. `GIT2_CISVC_ARTIFACT_MAX_MB` defaults to 10 (was 100), the largest download Dash serves. Migration 013 (git2#80) gets a `sha256` check and a corrected header. New port 9092: `/healthz` with PostgreSQL, Redis and bucket states (FR-07, for the console's health dashboard) and Prometheus `/metrics` (NFR-32). Deploy: pin `:0.5.0`, leave the limit unset, set `CI_SVC_GRPC_ADDR` on `git2`, expose 9092. Console: read `/healthz` for FR-69. | Deploy, Console, Dash | 🟠 Action |
| [6 Dec](2026/12/06_12.md) | The deploy manual, `docs/api/deploy.md`: everything Deploy needs for the install and admin guide in one place, with the open items. Merged on 6 Dec: migration 007 and #59–#64; the first images are on GHCR. Ends with the week 6 status. | Deploy | 🟢 New |
| [5 Dec](2026/12/05_12.md) | **Artifacts:** jobs keep `artifacts.paths` in the instance bucket under `ci/`; new `ListArtifacts`, `DownloadArtifact` (Dash builds the download link) and the runner's `UploadArtifact`; git2 migration 013 (git2#80; without it artifacts are off); `GIT2_CISVC_BUCKET_URL`, `GIT2_CISVC_ARTIFACT_MAX_MB`. Guides for users and admins in `docs/guide/` with example pipelines (Dash's user guide links them). `ci-svc registration-token` for operators without the console. Images on GHCR: `ghcr.io/git2-project/ci-svc` and `git2-runner`, `:main` and `:sha-…` from every merge, `:X.Y.Z` from release tags, amd64 and arm64 (Deploy can pull instead of build; Helm uses them). `ci-svc health`: a container health check without a shell or `grpc_health_probe` (Deploy switches to it after git2-deploy#34). Delivered events leave `ci_svc.outbox` after 7 days. The runner asks a busy git-svc for a job's files for about 90 s, with jitter (git2-codeplane#36). | Dash, Deploy, Codeplane | 🟠 Action |

## 2026 · November

| Date | What changed | Affects | Tag |
|---|---|---|---|
| [29 Nov](2026/11/29_11.md) | Jobs start with the pushed commit's files in `/workspace`: ci-svc reads them with git-svc's `GetArchive` (codeplane `v0.4.0`) and streams them over the new runner RPC `GetJobSource`; files belong to the image's user. New `GIT2_CISVC_SOURCE_MAX_MB` (default 256). A commit the runner cannot use fails its job as `RUNNER_SYSTEM_FAILURE`, with the reason in the log. Deploy points `GIT_SVC_GRPC_ADDR` at git-svc `v0.4.0`+. Also: ci-svc's events are delivered by a relay to `events.v1.EventSink` subscribers in `GIT2_CISVC_EVENT_SINKS`; Dash serves `EventSink`, then Deploy adds it. Ends with the week 5 status. | Deploy, Dash | 🟠 Action |
| [19 Nov](2026/11/19_11.md) | Monitoring: runners report their Docker host and job-container use; `Runner.health`, new `ListRunningJobs` and `GetOverview` on `RunnerAdminService`. Console builds the screens; Deploy applies migration 007. | Console, Deploy | 🟠 Action |
| [18 Nov](2026/11/18_11.md) | A push starts its pipelines: ci-svc serves `events.v1.EventSink`, stores each `RepositoryPushed` in `ci_svc.inbox`, and starts one pipeline per pushed branch or tag (key `"<event_id>:<ref>"`, retried until it works). Tested end to end with git-svc `v0.3.0` and a runner. Deploy sets `GIT2_GITSVC_EVENT_SINKS=ci-svc:9090=git.v1.RepositoryPushed` on git-svc. Also: a restarting runner removes its crashed jobs' containers, networks and volumes (label `io.git2.runner-id`); A-04 answered by codeplane's `GetArchive`; our outbox relay is #48. | Deploy, Dash | 🟠 Action |
| [15 Nov](2026/11/15_11.md) | `RetryJob`: run one finished job again as a new attempt in the same pipeline; `Job` gets `attempt` and `retry_of_id`. `PipelineFinished` can now arrive again for a retried pipeline (keep the latest `occurredAt`). Migration 006 adds job attempts and the `ci_svc.inbox` table. Images for ci-svc and git2-runner build for amd64 and arm64 (not published yet). Dash adds a Retry button and attempt history; Deploy applies 006 and adds ci-svc to Compose. Ends with the week 3 status. | Dash, Deploy | 🟠 Action |
| [9 Nov](2026/11/09_11.md) | ci-svc reads `.git2-ci.yml` from git-svc (`GetBlob`): new variable `GIT_SVC_GRPC_ADDR` (Compose: `git-svc:9090`). A `.git2-ci.yml` that is a directory, symlink, LFS pointer, binary or over 256 KiB now gives a `FAILED` pipeline with that reason. Deploy sets the variable when ci-svc joins Compose. | Deploy, Dash | 🟠 Action |
| [8 Nov](2026/11/08_11.md) | Agreed with codeplane (ADR 0010): each producer's relay pushes its outbox to `events.v1.EventSink.Deliver`. ci-svc records `RepositoryPushed` and starts the pipelines itself, so nobody calls `TriggerPipeline` for pushes. Codeplane publishes `events.v1` and builds the relay; Dash plans an `EventSink` for `PipelineFinished`; Deploy wires relay subscribers. Also: retrying a whole pipeline is a `TriggerPipeline` call with a new key; `RetryJob` comes in W4. | Codeplane, Dash, Deploy | 🟠 Action |

## 2026 · October

| Date | What changed | Affects | Tag |
|---|---|---|---|
| [31 Oct](2026/10/31_10.md) | Review fixes before PR #28 merges: `idempotency_key` takes 1–512 bytes of UTF-8 so `"<event_id>:<ref>"` fits every ref; how pushes reach `TriggerPipeline` and how events leave the outbox are now "to be agreed" in WBS-1.3; a lock-order fix in ci-svc. Codeplane agrees the delivery path with Osman in W2. Also three runner fixes found by new unit tests (no action). | Codeplane | 🟠 Action |
| [29 Oct](2026/10/29_10.md) | First `ci.v1` contract and working code: `PipelineService` (trigger, list, cancel, live logs, validate), `RunnerAdminService`, `SecretService`, three outbox events, `.git2-ci.yml` v0 with JSON schema. `ci_svc` migration on git2 branch `feat/ci-svc-schema`. git2 merges the migration; Dash and console plan views; codeplane builds file and archive RPCs; deploy adds ci-svc, its two ports and the secrets key to the backup. | All | 🟠 Action |
| [26 Oct](2026/10/26_10.md) | Decided: ci-svc lives in git2-runner, and one Redis is shared by all services. The CI lane keeps its state in Postgres and uses Redis only for signals, with keys starting `ci:`. Deploy adds the shared Redis; git2's README should point `ci-svc` here; everyone prefixes their Redis keys. | All | 🟠 Action |
| [25 Oct](2026/10/25_10.md) | git2-runner repo opened. ci-svc (pipelines, job queue, logs, artifacts, CI secrets) is planned to live here next to the runner. Nothing to build yet, but please check the assumptions about your repo. | All | ⚪ FYI |
