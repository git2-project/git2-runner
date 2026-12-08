# 0011. Artifacts v0: one archive per job, through ci-svc, in the instance bucket

- Status: Accepted
- Date: 2026-12-05
- Builds on: ADR 0002 (build hosts hold no credentials), A-06 (one bucket, prefix `ci/`, agreed with Deploy)

## Context

`.git2-ci.yml` has accepted `artifacts.paths` and `artifacts.expire_in` since v0 (W1), but nothing was kept (WBS-10.4, #21). We had to decide how files leave a job container, where they are stored, and what Dash downloads.

## Decision

1. **Only after success.** The runner collects artifacts only when the script exited 0, like GitLab's default `when: on_success`. A failed job keeps nothing.
2. **Copied out by the runner, through Docker's API.** After the container exits, the runner calls `CopyFromContainer` on `/workspace`; the volume is still mounted. It never reads the volume from the host.
3. **Matched on the runner.** A path is kept if a pattern matches it or one of its parent directories (`path.Match`, so `*` never crosses `/`; `.` keeps everything). Regular files, directories and symlinks are kept, other types dropped. No `**` in v0.
4. **One archive per job attempt**, `artifacts.tar.gz` (gzip tar, paths relative to the workspace). One download for Dash, one row and one object per attempt. The `name` field leaves room for several later.
5. **Through ci-svc, not to the bucket directly.** `RunnerService.UploadArtifact` is a client stream; ci-svc writes it to the bucket. A build host never gets bucket credentials (ADR 0002, R-05), and ci-svc enforces the size limit.
6. **The instance bucket under `ci/`** (A-06), through `gocloud.dev/blob` with the `file://` and `s3://` drivers. Rows store keys relative to `ci/`, never URLs, so a bucket migration is a copy and a setting. Without a bucket, artifacts are off: the job still succeeds and its log says why.
7. **Expiry by a sweep.** `expires_at` = upload time + `expire_in`. Every ci-svc replica deletes expired artifacts hourly, bytes first, then the row. A row without bytes answers `NOT_FOUND`.
8. **The limit travels with the job.** ci-svc sends `artifact_max_bytes` in the assignment, and the runner stops collecting once the compressed archive passes it, so `paths: [.]` on a large workspace never fills the build host's temporary directory.
9. **Optional table.** ci-svc starts without `ci_svc.artifacts` (migration 013), with artifacts off and a warning, so this feature never blocks ci-svc while the migration waits in git2's queue.
10. **Upload failures fail the job** (`RUNNER_SYSTEM_FAILURE`) after the same ~90 s of retries as the job's files, and so does an artifact over `GIT2_CISVC_ARTIFACT_MAX_MB`. A missing bucket or an older ci-svc only warns.

## Consequences

- Artifacts pass through ci-svc, so one large upload uses one ci-svc stream. It streams to the bucket, so memory stays flat. The default limit keeps it small: 100 MiB at first, 10 MiB since 8 Dec, the largest download Dash serves (git2#83).
- Jobs of later stages do not get earlier jobs' artifacts yet (GitLab's `dependencies`). That would be a `GetJobArtifacts`-style RPC on the runner port and a key in `.git2-ci.yml`, later if needed.
- No failure reason of its own for "artifacts too large": v0's `failure_reason` CHECK has none, and the log says what happened. It can come with the next migration that touches `ci_svc.jobs`.
- A crash between writing the object and its row leaves an orphan object under `ci/artifacts/`. It is small, and a bucket lifecycle rule on `ci/artifacts/` older than 365 days would catch it.
