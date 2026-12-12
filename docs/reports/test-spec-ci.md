# Software Test Report: CI lane (Pipelines)

The CI lane's section of the Software Test Report (WBS-18.7, due 21 Dec 2026, git2#87).

- **Author:** Osman Yahya Akıncı, the Pipelines owner.
- **Editor:** Ceyda Akın.
- **What it covers:** the tests of ci-svc and git2-runner as of 11 Dec 2026: `main` at release `v0.5.0` plus #67, and #69 (health and metrics), which is in review.
- **Draft for the TA meeting on 12 Dec.** The results in sections 4 and 5 will be updated by Fri 18 Dec, when the sections are merged.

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

| Level | What it checks | Size (11 Dec, `main`) | Where it runs |
|---|---|---|---|
| Unit | Pure logic, with fakes: the parser, the log masker, retry and backoff, the error-code mapping, the runner's job loop | 107 test functions | Every PR (GitHub Actions) |
| Integration, PostgreSQL | ci-svc against a real PostgreSQL 17 with the schema from our migrations. Each test runs twice, in pgx's direct mode and in the pooler (exec) mode | 27 test functions | Every PR |
| Integration, Docker | The executor against a real Docker Engine: containers, networks and volumes, non-root images, leftovers after a crash | 8 test functions | Every PR (job "tests with Docker") |
| Race | Every package with Go's race detector | the whole suite | Every PR |
| Static | golangci-lint, `buf lint` and `buf format` on the contract | the whole repo | Every PR |
| System (E2E) | A script drives the full stack from git2-deploy's Compose: git2 core, git-svc, ci-svc, a runner, PostgreSQL, Redis and the bucket volume. It uses a real `git push` and checks results in the API, the database and Docker | 30 checks in 12 scenarios | Before milestones, on demand |
| Acceptance | The milestone demos (M1 to M4), at the Friday integration check (WBS-17.1) | per milestone | Fridays |

#69 adds 16 test functions, among them a PostgreSQL test of the metrics queries and the health checks' tests.

Each test function has table cases or subtests. Counted with them, the suite ran 283 test cases on 6 Dec.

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

Each row is one test case. The tests are Go test functions in `app/`, or E2E checks (S0 to S11, section 4.2). "Pass" means it passed on 11 Dec, in CI or in the 6 Dec E2E run.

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
| TC-CI-12 | NFR-07 | The job container is not privileged, has `no-new-privileges`, and has CPU, memory and process limits (`docker inspect`) | Integration | to add: a Docker test that inspects the running container (#74) | **Planned** |
| TC-CI-13 | FR-56 | The log streams while the job runs and is stored whole. After a lost answer the runner resends from the confirmed offset. Secret values appear as `[MASKED]` | Unit, E2E | `TestLogShipperResendsAtConfirmedOffset`, `TestRunJobShipsWholeMaskedLog`, `TestMasker`, S1 | Pass |
| TC-CI-14 | FR-57 | Artifacts are stored, listed and downloaded with a matching SHA-256. An archive over the limit is refused and nothing is kept. Expired ones are deleted | Integration, Unit, E2E | `TestStoreListOpenAndReplace`, `TestStoreRefusesTooLargeAndKeepsNothing`, `TestExpireDeletesBytesAndRow`, `TestArtifacts`, `TestRunJobStopsCollectingPastTheLimit`, S1 | Pass |
| TC-CI-15 | FR-60 | Cancel stops queued jobs at once and running ones within about 15 s. Cancel racing with a result ends in one final state. Retry makes a new attempt in the same pipeline | Integration, E2E | `TestCancelAndReaper`, `TestCancelRacesWithResults`, `TestRetryJob`, S3, S6 | Pass |
| TC-CI-16 | FR-61 | Failure reasons: `script_failure` (with the exit code), `timeout`, `image_pull_failure`, `runner_lost` and `runner_system_failure` | Integration, Unit, E2E | `TestRunJobResult`, `TestRunTimeout`, `TestRunMissingImage`, `TestRunJobLost`, `TestCancelAndReaper` (reaper), `TestRunJobSourceFailures`, S2, S9 | Pass |
| TC-CI-17 | FR-62, NFR-06 | Secrets are write-only: no API returns a value, and the database holds only ciphertext. ci-svc refuses to start with another key | Integration, Unit | `TestSecretsAPI`, `TestSealOpen`, `TestWrongKey` | Pass |
| TC-CI-18 | FR-66, NFR-03 | A registration token works once and a reused one fails; runner tokens are stored as hashes | Integration, Unit | `TestRunnerAuthAndAdmin`, `TestToken` | Pass |
| TC-CI-19 | FR-66 | An expired registration token fails | Integration | to add to `TestRunnerAuthAndAdmin` (#75) | **Planned** |
| TC-CI-20 | FR-67 | Runners are listed by status; a paused runner gets no job while one waits; a deleted runner's token stops working at once | Integration, E2E | `TestRunnerAuthAndAdmin`, `TestMonitoring`, S10, S11 | Pass |
| TC-CI-21 | NFR-22 | A database fault during a runner's call answers `UNAVAILABLE`, never `UNAUTHENTICATED`, so the runner keeps its token | Unit | to add: the runner-auth interceptor with a failing store (#76) | **Planned** |
| TC-CI-22 | NFR-26 | Artifacts work with a directory bucket (`file://`) | Unit, Integration, E2E | `TestOpenUsesTheCIPrefix`, `TestFileURLsWriteTheirTemporaryFilesInTheBucket`, artifact tests, S1 | Pass |
| TC-CI-23 | NFR-26 | Artifacts work with an S3-compatible bucket (MinIO) | Integration | to add: one artifact round trip against MinIO in a container (#77) | **Planned** |
| TC-CI-24 | FR-07 | The health report lists PostgreSQL, Redis and the bucket. Stopping Redis shows it `down` (HTTP 503), while ci-svc keeps serving | Unit, manual | `TestReportFollowsTheChecks`, `TestCheckWritesTheMarkerOnce`, `TestHealthServiceFlag`; by hand on 8 Dec (Redis stopped → 503 within 10 s) | Pass (#69) |
| TC-CI-25 | NFR-32 | `/metrics` exports the queue, job durations, failures by reason, runners and requests; the database numbers are correct | Unit, Integration | `TestExportsTheStats`, `TestStats`, `TestInterceptorsCountRequests` | Pass (#69). Traces: #70, not built |
| TC-CI-26 | NFR-13 | A job queued on an idle runner starts within 5 s | E2E (timed) | S1 bounds it (push to green pipeline in 5 s). To add: queued-to-started from the job's timestamps over 20 runs, and the `git2_ci_job_queue_wait_seconds` histogram (#78) | **Planned** |
| TC-CI-27 | NFR-14 | A log line reaches ci-svc's log stream within 2 s; with Dash, it reaches the browser within 2 s | E2E (timed) | To add: timestamped `echo` in a job against `StreamJobLog`. With Dash's pages (git2#83) for the browser part (#78) | **Planned** |
| TC-CI-28 | R-09, M4 | A restore onto a new server: ci-svc starts with the restored secrets key; pipelines, logs and secrets are readable; runners work again | System | git2-runner#22, with the Platform lane's restore test | **Planned (18 Dec)** |

## 4. Results (as of 11 Dec)

### 4.1 Automated suite

- **CI:** every PR runs the 5 jobs. `main` is green after #67 (`6acba20`), and so is #69's branch (`017388c`).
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

### 4.3 Defects found by testing and fixed

| Found by | Defect | Fixed in |
|---|---|---|
| CI, #64 | A test closed a bucket that its prefixed view already owned ("Bucket has been closed"), so a test passed for the wrong reason | #64 (the checks now really look) |
| Parallel test packages | Two packages applying migrations at once deadlocked in PostgreSQL | #64 (`testdb` records applied migrations) |
| `-race` under load | `TestRunJobLost` and `TestRunJobCanceled` could cancel before the executor started | #64 |
| Review of #64 | With a tmpfs `/tmp`, the directory bucket's temporary files sit on another mount, and moving them into the bucket would fail | #64 (`no_tmp_dir`) |
| Review, #69 | The bucket check needed `s3:ListBucket`, which the documented policy does not grant, so the bucket would show as down | #69 (`017388c`) |
| Review of #49 (19 Nov) | An annotated tag's pipeline recorded the tag object, not the commit | #49 |
| Agent tests (#35) | A busy loop on a stalled log, and a false heartbeat warning | #41 |

Open defects from these tests: none.

## 5. Still to test, by Fri 18 Dec

Tracked in #73, one sub-issue each:

1. **TC-CI-12**, NFR-07: a Docker test that inspects the job container (privileges, limits). #74.
2. **TC-CI-19, TC-CI-21:** an expired registration token (#75), and a database fault that must not read as `UNAUTHENTICATED` (#76).
3. **TC-CI-23**, NFR-26: an artifact round trip against MinIO. #77.
4. **TC-CI-26, TC-CI-27**, NFR-13 and NFR-14: timed runs; the browser half needs Dash's pages, which wait on git2#103. #78.
5. **TC-CI-28**, the M4 restore test, and a fault test on a separate build VM (git2-runner#22).
6. Rerun the E2E script on the release used for the demo, and update section 4.

## 6. How to rerun

```sh
cd app
go test ./...                                   # unit tests
TEST_POSTGRES_DSN=postgres://… go test ./...    # plus PostgreSQL (a throwaway database)
go test -tags integration ./...                 # plus the Docker tests (a Docker daemon)
go test -race ./...
```

The E2E script runs against a Compose stack started with git2-deploy's `compose_smoke.sh --with-git-svc --with-ci --keep`. It needs Docker, `git` and a `git2-runner` binary; `psql` and `grpcurl` run in containers. It was written for Git Bash on Windows (`cygpath`, `git2-runner.exe`); on Linux, drop `cygpath` and use the Linux binary.
