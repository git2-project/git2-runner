# Software Test Report: CI lane (Pipelines)

The CI lane's section of the Software Test Report (WBS-18.7, due 21 Dec 2026, git2#87).

- **Author:** Osman Yahya Akıncı, the Pipelines owner.
- **Editor:** Ceyda Akın.
- **What it covers:** the tests of ci-svc and git2-runner as of 12 Dec 2026: `main` at release `v0.5.0` plus #67 and #69 (health and metrics), and the tests that #73 planned (#74–#78).
- **Updated 12 Dec** with those tests and the restore drill (#22). The final update is due Fri 18 Dec, when the sections are merged.

Headings are numbered from 1 here; the editor renumbers them into the report.

## 1. Scope

**Under test:**
- **ci-svc**, the control plane: pipelines, the job queue, runners, CI secrets, events, artifacts, health and metrics.
- **git2-runner**, the agent on build hosts, with its Docker executor.
- The **`ci.v1`** gRPC contract.
- The **`.git2-ci.yml`** parser and its JSON schema.
- Our **migrations** in git2 (003, 006, 007, 013), as ci-svc uses them.

**Requirements covered** (Requirements Specification):

| Kind | IDs |
|---|---|
| Functional | FR-07 (ci-svc's part), FR-50 to FR-57, FR-60 to FR-62, FR-66, FR-67 |
| Non-functional | NFR-03 (runner tokens), NFR-06, NFR-07, NFR-13, NFR-14 (ci-svc's part), NFR-20, NFR-21, NFR-22, NFR-26, NFR-32 (metrics) |

**Not in this section:**
- FR-58 and FR-59, the pipeline and merge request pages: Dash section, and the E2E tests of WBS-17.2.
- FR-63, caches: optional and not built (git2-runner#71).
- FR-68, the audit log, and the console screens: Admin section.
- Compose, Helm and git2ctl smoke tests: Platform section.
- The Kubernetes executor (git2-runner#32): not built.

## 2. Approach

### 2.1 Test levels

| Level | What it checks | Size (12 Dec) | Where it runs |
|---|---|---|---|
| Unit | Pure logic, with fakes: the parser, the log masker, retry and backoff, the error-code mapping, the runner's job loop | 124 test functions | Every PR (GitHub Actions) |
| Integration, PostgreSQL | ci-svc against a real PostgreSQL 17 with the schema from our migrations. Each test runs twice, in pgx's direct mode and in the pooler (exec) mode | 29 test functions | Every PR |
| Integration, Docker | The executor against a real Docker Engine: containers, networks and volumes, isolation and limits, leftovers after a crash. Artifacts on an S3-compatible server (SeaweedFS) in a container | 10 test functions | Every PR (job "tests with Docker") |
| Race | Every package with Go's race detector | the whole suite | Every PR |
| Static | golangci-lint, `buf lint` and `buf format` on the contract | the whole repo | Every PR |
| System (E2E) | A script drives the full stack from git2-deploy's Compose: git2 core, git-svc, ci-svc, a runner, PostgreSQL, Redis and the bucket volume. It uses a real `git push` and checks results in the API, the database and Docker | 30 checks in 12 scenarios | Before milestones, on demand |
| Timed | NFR-13 and NFR-14 against a live ci-svc with an idle runner (build tag `timing`, [test-evidence/timing.md](test-evidence/timing.md)) | 2 test functions | Before milestones, on demand |
| Acceptance | The milestone demos (M1 to M4), at the Friday integration check (WBS-17.1) | per milestone | Fridays |

Each test function has table cases or subtests. Counted with them, the suite ran 338 test cases on 12 Dec (283 on 6 Dec).

### 2.2 Environments and tools

**Tools:**
- `go test`;
- the repo's `testdb` helper: a throwaway PostgreSQL that gets our migrations;
- miniredis, a Redis in memory, and the Docker Engine API;
- GitHub Actions, with 5 jobs on every PR: lint and proto, race tests with PostgreSQL, tests with Docker, and the two image builds.

**Machines:**
- the devcontainer, or Docker Desktop on a developer laptop;
- for the system tests, the Compose stack on one host, with the runner on the same host for the test.

The production layout, a separate build VM, is covered by the M4 test (section 5).

**Test data:**
- Every test makes its own random IDs and deletes its own rows.
- Tests that lease jobs give their jobs and runners tags of their own, so parallel tests never take each other's jobs.
- No test uses the shared development database.

### 2.3 Entry and exit criteria

- **Entry:** a PR is open, and the code builds and passes lint.
- **Exit for a PR:** all 5 CI jobs are green, and one human review approved it (the repo's rule).
- **Exit for this report:**
  - every Must requirement in section 1 has at least one passing test;
  - the E2E run passes on the current release;
  - no defect found by these tests is still open.

## 3. Test cases and traceability

Each row is one test case. The tests are Go test functions in `app/`, or E2E checks (S0 to S11, section 4.2). "Pass" means it passed on 12 Dec, in CI, in a local run, or in the 6 Dec E2E run.

| ID | Req. | What is checked → expected result | Level | Tests | Status |
|---|---|---|---|---|---|
| TC-CI-01 | FR-50 | Valid files and the guide's examples parse; the JSON schema accepts them and rejects bad ones | Unit | `TestParseExample`, `TestSchema`, `TestGuideExamplesAreValid` | Pass |
| TC-CI-02 | FR-50 | A file over 256 KiB or a YAML "merge bomb" is refused, not parsed | Unit | `TestParseTooLarge`, `TestParseMergeBomb` | Pass |
| TC-CI-03 | FR-52 | An invalid file gives a FAILED pipeline with every error and its line, and no jobs | Unit, Integration, E2E | `TestParseReportsEveryError`, `TestConfigErrors`, S4 | Pass |
| TC-CI-04 | FR-51 | One push with two branches gives two pipelines; a deleted branch gives none; an annotated tag runs its commit | Integration, E2E | `TestEventSinkPushStartsPipelines`, `TestAnnotatedTagRecordsTheCommit`, S5 | Pass |
| TC-CI-05 | FR-51, NFR-20 | A push event delivered twice starts one pipeline. An event whose delivery mark was lost is delivered again. A subscriber that is down gets it later | Integration, Unit | `TestEventSinkPushStartsPipelines` (redelivery), `TestEventSinkRetriesAndSkips`, `TestEventIsDeliveredAgainWhenMarkingWasLost`, `TestRetryableAnswerKeepsTheEventsAndBacksOff` | Pass |
| TC-CI-06 | FR-53 | Three stages run in order, the jobs of a stage in parallel, and a failure skips the later stages | Integration, E2E | `TestPipelineLifecycle`, S1, S2 | Pass |
| TC-CI-07 | FR-53, FR-55 | A job starts with the pushed commit's files in `/workspace`; a broken or oversized archive fails the job | Integration, Unit, E2E | `TestGetJobSource`, `TestRunWithSource`, `TestRunJobSourceFailures`, S1 | Pass |
| TC-CI-08 | FR-54 | With many runners asking at once, every job is leased exactly once | Integration | `TestConcurrentLease` | Pass |
| TC-CI-09 | FR-54, NFR-21 | With Redis down, wake-ups fall back to polling and pipelines still finish | Unit, E2E | `TestRedisDown`, S7 | Pass |
| TC-CI-10 | FR-54 | ci-svc is restarted in the middle of a job; the job still finishes | E2E | S8 | Pass |
| TC-CI-11 | FR-55 | Each job gets a fresh container, network and volume, all removed afterwards; a restarted runner removes what a crash left | Integration, E2E | `TestRun`, `TestRemoveLeftovers`, `TestRunLabelsWithRunnerID`, S6, S9 | Pass |
| TC-CI-12 | NFR-07 | The job container is not privileged, has no added capabilities, has `no-new-privileges`, its own network and volume, and the runner's CPU, memory and process limits (`docker inspect`, and the container's own cgroup) | Integration (Docker) | `TestJobContainerIsUnprivilegedAndLimited` (#74) | Pass |
| TC-CI-13 | FR-56 | The log streams while the job runs and is stored whole. After a lost answer the runner resends from the confirmed offset. Secret values appear as `[MASKED]` | Unit, E2E | `TestLogShipperResendsAtConfirmedOffset`, `TestRunJobShipsWholeMaskedLog`, `TestMasker`, S1 | Pass |
| TC-CI-14 | FR-57 | Artifacts are stored, listed and downloaded with a matching SHA-256. An archive over the limit is refused and nothing is kept. Expired ones are deleted | Integration, Unit, E2E | `TestStoreListOpenAndReplace`, `TestStoreRefusesTooLargeAndKeepsNothing`, `TestExpireDeletesBytesAndRow`, `TestArtifacts`, `TestRunJobStopsCollectingPastTheLimit`, S1 | Pass |
| TC-CI-15 | FR-60 | Cancel stops queued jobs at once and running ones within about 15 s. Cancel racing with a result ends in one final state. Retry makes a new attempt in the same pipeline | Integration, E2E | `TestCancelAndReaper`, `TestCancelRacesWithResults`, `TestRetryJob`, S3, S6 | Pass |
| TC-CI-16 | FR-61 | Failure reasons: `script_failure` (with the exit code), `timeout`, `image_pull_failure`, `runner_lost` and `runner_system_failure` | Integration, Unit, E2E | `TestRunJobResult`, `TestRunTimeout`, `TestRunMissingImage`, `TestRunJobLost`, `TestCancelAndReaper` (reaper), `TestRunJobSourceFailures`, S2, S9 | Pass |
| TC-CI-17 | FR-62, NFR-06 | Secrets are write-only: no API returns a value, and the database holds only ciphertext. ci-svc refuses to start with another key | Integration, Unit | `TestSecretsAPI`, `TestSealOpen`, `TestWrongKey` | Pass |
| TC-CI-18 | FR-66, NFR-03 | A registration token works once and a reused one fails; runner tokens are stored as hashes | Integration, Unit | `TestRunnerAuthAndAdmin`, `TestToken` | Pass |
| TC-CI-19 | FR-66 | An expired registration token fails, creates no runner and stays unused | Integration | `TestExpiredRegistrationToken` (#75) | Pass |
| TC-CI-20 | FR-67 | Runners are listed by status; a paused runner gets no job while one waits; a deleted runner's token stops working at once | Integration, E2E | `TestRunnerAuthAndAdmin`, `TestMonitoring`, S10, S11 | Pass |
| TC-CI-21 | NFR-22 | A database fault during a runner's call answers `UNAVAILABLE`, never `UNAUTHENTICATED`, so the runner keeps its token; an admin call too | Unit | `TestDatabaseFaultIsNeverUnauthenticated`, `TestIsUnavailable` (#76) | Pass, after a fix (4.6) |
| TC-CI-22 | NFR-26 | Artifacts work with a directory bucket (`file://`) | Unit, Integration, E2E | `TestOpenUsesTheCIPrefix`, `TestFileURLsWriteTheirTemporaryFilesInTheBucket`, artifact tests, S1 | Pass |
| TC-CI-23 | NFR-26 | Artifacts work with an S3-compatible bucket, with a key limited to `<prefix>ci/*` and no `s3:ListBucket`: health check, store, list, download, expire | Integration (Docker) | `TestArtifactsOnAnS3Bucket` on SeaweedFS (#77). MinIO no longer publishes images; NFR-26 names SeaweedFS | Pass |
| TC-CI-24 | FR-07 | The health report lists PostgreSQL, Redis and the bucket. Stopping Redis shows it `down` (HTTP 503), while ci-svc keeps serving | Unit, manual | `TestReportFollowsTheChecks`, `TestCheckWritesTheMarkerOnce`, `TestHealthServiceFlag`; by hand on 8 Dec (Redis stopped → 503 within 10 s) | Pass (#69) |
| TC-CI-25 | NFR-32 | `/metrics` exports the queue, job durations, failures by reason, runners and requests; the database numbers are correct | Unit, Integration | `TestExportsTheStats`, `TestStats`, `TestInterceptorsCountRequests` | Pass (#69). Traces: #70, not built |
| TC-CI-26 | NFR-13 | A job queued on an idle runner starts within 5 s | E2E (timed) | `TestJobStartLatency` (build tag `timing`), 20 jobs: queued to leased at most 9 ms; to the job's first output stored, container start included, at most 518 ms (4.3) | Pass |
| TC-CI-27 | NFR-14 | A log line reaches ci-svc's log stream within 2 s; with Dash, it reaches the browser within 2 s | E2E (timed) | `TestLiveLogLatency` (build tag `timing`): within 241 ms to a `StreamJobLog` follower. Through the gateway and dash-api's live-log stream, as Dash reads it, on the full Compose stack: within 514 ms (4.3) | Pass (drawing in the browser not timed) |
| TC-CI-28 | R-09, M4 | A restore onto a new server: ci-svc starts with the restored secrets key and refuses another; pipelines, logs, secrets and artifacts are readable; a job running at the snapshot fails as `runner_lost`; a pending one runs; runners registered before reconnect, later ones must register again. With faults on the restored server | System | Restore and fault drill, [`test-evidence/restore-drill.sh`](test-evidence/restore-drill.sh), 35 checks (4.4). The same checks again with `git2ctl restore` when it exists (git2-deploy FR-75) | Pass (drill, 12 Dec) |

## 4. Results (as of 12 Dec)

### 4.1 Automated suite

- **CI:** every PR runs the 5 jobs. `main` is green after #69 and #72 (`847ffca`).
- **Local run on 12 Dec**, with the tests of #74–#78:
  - 338 test cases (163 test functions and their subtests) in 21 packages, PostgreSQL in both modes and the Docker tests included, none skipped;
  - `-race` on every package with PostgreSQL;
  - lint with 0 issues, the `integration` and `timing` tags included.
- **Local runs on 6 Dec:**
  - 283 test cases in 19 packages, PostgreSQL in both modes, 4 clean full runs;
  - the Docker tests with 25 cases;
  - `-race` on every package;
  - lint with 0 issues.

### 4.2 System test on the Compose stack (6 Dec): 30 of 30 checks passed

- **Stack:** git2 `dev/main`, git-svc `v0.4.0`, ci-svc from `main`, one runner.
- **Script and full output:** [`test-evidence/e2e-scenarios.sh`](test-evidence/e2e-scenarios.sh), [`test-evidence/e2e-results-2026-12-06.txt`](test-evidence/e2e-results-2026-12-06.txt).

| Scenario | Checks | Result |
|---|---|---|
| S0 setup | ci-svc publishes only 9091 and refuses to start without its key; health subcommand; registration token; runner registers | 6/6 |
| S1 happy path | push → two stages → green in **5 s**, the commit's files, secret masked, artifact stored and downloaded, events in the outbox, push through the inbox | 11/11 |
| S2 failure | `script_failure` with exit code 3, the next stage skipped | 1/1 |
| S3 retry | attempt 2 in the same pipeline | 1/1 |
| S4 invalid file | FAILED with the line, no jobs | 1/1 |
| S5 two branches | two green pipelines | 1/1 |
| S6 cancel | running job canceled in **17 s**, container gone | 2/2 |
| S7 Redis down | pipeline green in 3 s without Redis | 1/1 |
| S8 ci-svc restart | job finishes after the restart | 1/1 |
| S9 runner killed | `runner_lost` after **64 s**; leftovers removed by the restarted runner | 3/3 |
| S10 monitoring | runner online with a health report | 1/1 |
| S11 delete runner | the runner stops and is told to register again | 1/1 |

### 4.3 Timed runs (12 Dec)

One idle runner, ci-svc with Redis, images pulled beforehand. The setup, the raw output and how to rerun it are in [`test-evidence/timing.md`](test-evidence/timing.md).

| Case | Measured | Runs | p50 | p95 | Max | Limit |
|---|---|---|---|---|---|---|
| TC-CI-26, NFR-13 | queued to leased (`started_at − queued_at`) | 20 jobs | 3 ms | 9 ms | 9 ms | 5 s |
| TC-CI-26, NFR-13 | queued to the job's first output stored (container start and the runner's 500 ms log flush included) | 20 jobs | 507 ms | 513 ms | 518 ms | 5 s |
| TC-CI-27, NFR-14 | printed in the job to received by a `StreamJobLog` follower | 30 lines | 222 ms | 239 ms | 241 ms | 2 s |
| TC-CI-27, NFR-14 | the same through the gateway and dash-api's live-log stream (server-sent events), as Dash reads it, on the full Compose stack | 29 lines | 453 ms | 508 ms | 514 ms | 2 s |

### 4.4 Restore and fault drill (12 Dec): 35 of 35 checks passed

`git2ctl restore` does not exist yet, so the drill restores the way a snapshot is made (git2-deploy `snapshot-format.md`). The script and full output are [`test-evidence/restore-drill.sh`](test-evidence/restore-drill.sh) and [`test-evidence/restore-drill-results-2026-12-12.txt`](test-evidence/restore-drill-results-2026-12-12.txt).
- **What is restored:** the whole database as `pg_dump --format=custom`, and the same `GIT2_CI_SECRETS_KEY`.
- **What is not:** the bucket stays, as an S3 bucket outlives a server.
- **Where it runs:** onto a new PostgreSQL with a new Redis.

| Step | Checked | Result |
|---|---|---|
| Old server | P1 succeeded with a masked secret and an artifact. P2 was running and P3 was pending when the snapshot was taken. After the snapshot, both finished there, and runner C registered | 9/9 |
| Restore | `pg_restore` worked; ci-svc refused to start with another key, naming both key IDs; it started with the restored key | 3/3 |
| After the restore | P1 still a success; its log readable, with the secret `[MASKED]` and never in clear; the secret's name listed; the artifact downloads. P2 failed as `runner_lost` **31 s** after ci-svc started. P3 ran **again**. Runner A reconnected by itself; runner C was told to register again and stopped | 11/11 |
| Faults on the restored server | Redis stopped mid-job: the job finished, and a new pipeline ran without Redis. ci-svc restarted mid-job: the job finished. Runner killed mid-job: `runner_lost` after **69 s**, its container left behind until the restarted runner removed it, then the next job ran | 12/12 |

**One thing the drill made clear:** a job pending at backup time runs again, even if it already ran on the old server after the backup. The restore docs now say so (`config.md`, `deploy.md`, `running-ci.md`).

### 4.5 The M3 flow on the full Compose stack (12 Dec)

- **Stack:** git2-deploy's Compose file with git2 `dev/main` (Dash's pipeline and merge request APIs), git-svc `v0.6.0`, ci-svc from this branch and one runner.
- **Driver:** the D-08 acceptance of git2-mcp (git2#122) drove it, through the gateway with a personal access token.
- **Result:** 24 of 24 checks passed.

| Step | Result |
|---|---|
| `git push` of `main` with a `.git2-ci.yml` (two stages, an artifact) | pipeline `success` **15 s** after the push |
| Artifacts through dash-api | listed, and `artifacts.tar.gz` downloaded (gzip) |
| Live log through dash-api | the job's log as server-sent events, ending with `end` |
| Push of a branch, merge request into `main` | the branch's pipeline `success`; the merge request shows it (FR-59) |
| Retry through dash-api | a new pipeline |

**Found on the way:** `compose.yaml` gives git2 core neither `GIT_SVC_GRPC_ADDR` nor `CI_SVC_GRPC_ADDR`. Without them, Dash's repository and pipeline routes answer 503. The run added both in an override; git2-deploy has to add them for real (git2-deploy#38 covers the second).

### 4.6 Defects found by testing and fixed

| Found by | Defect | Fixed in |
|---|---|---|
| CI, #64 | A test closed a bucket that its prefixed view already owned ("Bucket has been closed"), so a test passed for the wrong reason | #64 (the checks now really look) |
| Parallel test packages | Two packages applying migrations at once deadlocked in PostgreSQL | #64 (`testdb` records applied migrations) |
| `-race` under load | `TestRunJobLost` and `TestRunJobCanceled` could cancel before the executor started | #64 |
| Review of #64 | With a tmpfs `/tmp`, the directory bucket's temporary files sit on another mount, and moving them into the bucket would fail | #64 (`no_tmp_dir`) |
| TC-CI-21 (#76), 12 Dec | A database ci-svc could not reach answered `INTERNAL`, where the API docs promise `UNAVAILABLE`. Safe for runners (never `UNAUTHENTICATED`), but wrong for clients that retry only `UNAVAILABLE` | `871a481` |
| Review, #69 | The bucket check needed `s3:ListBucket`, which the documented policy does not grant, so the bucket would show as down. TC-CI-23 now runs it with such a key | #69 (`017388c`) |
| Review of #49 (19 Nov) | An annotated tag's pipeline recorded the tag object, not the commit | #49 |
| Agent tests (#35) | A busy loop on a stalled log, and a false heartbeat warning | #41 |

Open defects from these tests: none.

## 5. Still to test, by Fri 18 Dec

Tracked in #73:

1. **TC-CI-28 with `git2ctl restore`**, once git2-deploy has it (FR-75): the drill's checks after the Platform lane's restore. #22.
2. Rerun the E2E script and the M3 flow on the release used for the demo, and update section 4.

## 6. How to rerun

```sh
cd app
go test ./...                                   # unit tests
TEST_POSTGRES_DSN=postgres://… go test ./...    # plus PostgreSQL (a throwaway database)
go test -tags integration ./...                 # plus the Docker tests (a Docker daemon)
go test -race ./...
go test -tags timing ./internal/timing/ -v       # timed runs, against a live ci-svc (test-evidence/timing.md)
```

The restore and fault drill: `BIN=<dir> WORK=<empty dir> docs/reports/test-evidence/restore-drill.sh` (its header lists what `BIN` holds).

The E2E script runs against a Compose stack started with git2-deploy's `compose_smoke.sh --with-git-svc --with-ci --keep`. It needs Docker, `git` and a `git2-runner` binary; `psql` and `grpcurl` run in containers. It was written for Git Bash on Windows (`cygpath`, `git2-runner.exe`); on Linux, drop `cygpath` and use the Linux binary.
