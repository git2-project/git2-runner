# Pipelines, jobs and logs: `ci.v1.PipelineService`

On ci-svc's **internal port** (`:9090`). For dash-api (pipeline views, logs, the "run pipeline" and "cancel" buttons) and for whoever delivers codeplane's push events. ci-svc does not check permissions: **dash-api checks that the user can read the repository** (and, for trigger and cancel, write to it) before calling. Conventions and error codes: [overview.md](overview.md). Proto: [`pipeline.proto`](../../app/proto/ci/v1/pipeline.proto).

| RPC | Input → output | Errors |
|---|---|---|
| [`TriggerPipeline`](#triggerpipeline) | repository, ref, commit, trigger, idempotency key → `pipeline`, `created` | `INVALID_ARGUMENT`, `NOT_FOUND` (no `.git2-ci.yml`), `ALREADY_EXISTS`, `UNAVAILABLE` |
| [`GetPipeline`](#getpipeline-and-listpipelines) | `id` → `pipeline` with jobs | `INVALID_ARGUMENT`, `NOT_FOUND` |
| [`ListPipelines`](#getpipeline-and-listpipelines) | `repository_id`, optional `ref`, page → `pipelines`, `next_page_token` | `INVALID_ARGUMENT` |
| [`CancelPipeline`](#cancelpipeline) | `id` → `pipeline` | `INVALID_ARGUMENT`, `NOT_FOUND` |
| [`RetryJob`](#retryjob) | `job_id`, idempotency key → new attempt `job`, `pipeline`, `created` | `INVALID_ARGUMENT`, `NOT_FOUND`, `FAILED_PRECONDITION`, `ALREADY_EXISTS` |
| `GetJob` | `id` → `job` (any attempt) | `INVALID_ARGUMENT`, `NOT_FOUND` |
| [`StreamJobLog`](#streamjoblog) | `job_id`, `offset`, `follow` → stream of `offset` + `data` | `INVALID_ARGUMENT`, `NOT_FOUND` |
| [`ValidateConfig`](#validateconfig) | `content` → `valid`, `errors` | `INVALID_ARGUMENT` (over 256 KiB) |
| [`ListArtifacts`](#artifacts) | `job_id` → `artifacts` | `INVALID_ARGUMENT`, `NOT_FOUND` |
| [`DownloadArtifact`](#artifacts) | `job_id`, `name` → stream of `data` | `INVALID_ARGUMENT`, `NOT_FOUND`, `FAILED_PRECONDITION`, `UNAVAILABLE` |

## Pipelines and jobs

A pipeline is one run of [`.git2-ci.yml`](ci-yaml.md) for one commit. Its jobs are grouped into stages; a stage starts when every job of the previous stage succeeded.

```
PipelineStatus:  PENDING ──► RUNNING ──► SUCCESS | FAILED | CANCELED
JobStatus:       CREATED ──► PENDING ──► RUNNING ──► SUCCESS | FAILED | CANCELED
                    └────────────────────────────► SKIPPED | CANCELED
```

| JobStatus | Meaning | Show as |
|---|---|---|
| `CREATED` | Waiting for an earlier stage | "created", grey |
| `PENDING` | Queued, waiting for a runner | "pending" |
| `RUNNING` | A runner is running it | spinner |
| `SUCCESS` | Script exited 0 | green ✓ |
| `FAILED` | See `failure_reason` | red ✗ |
| `CANCELED` | Canceled by a user | grey ⊘ |
| `SKIPPED` | Never ran because an earlier stage failed | grey, struck through |

Dash's draft OpenAPI has five statuses (`pending, running, success, failed, canceled`). For pipelines they map one to one. For jobs, map `CREATED` to `pending` and `SKIPPED` to `canceled`, or add the two values; we suggest adding them.

`JobFailureReason` says why a job failed: `SCRIPT_FAILURE` (non-zero exit; `exit_code` is set), `TIMEOUT`, `RUNNER_LOST` (the runner stopped reporting for 60 s, also after a restore from a backup), `IMAGE_PULL_FAILURE`, `RUNNER_SYSTEM_FAILURE`.

`Pipeline` fields: `id`, `repository_id`, `ref` (full, `refs/heads/main`), `commit_sha`, `status`, `trigger` (`PUSH` or `MANUAL`), `triggered_by_id` (user ID or empty), `error_message` (set when `.git2-ci.yml` is invalid; safe to show), `stages[]` (`name`, `jobs[]`), `created_at`, `started_at`, `finished_at`, `updated_at`.

`Job` fields: `id`, `pipeline_id`, `name`, `stage`, `status`, `failure_reason`, `exit_code` (optional), `runner_id`, `image`, `log_size` (bytes), `created_at`, `started_at`, `finished_at`.

## TriggerPipeline

Starts a pipeline for one commit. **Idempotent on `idempotency_key`**: the same key returns the first pipeline with `created = false`, so at-least-once event delivery never runs a pipeline twice.

| Field | Rule |
|---|---|
| `repository_id` | git-svc repository ID. Required |
| `ref` | `refs/heads/<branch>` or `refs/tags/<tag>`, at most 255 bytes. Required |
| `commit_sha` | 40 or 64 lowercase hex characters. Required. An annotated tag object is accepted: the pipeline records the commit it points to |
| `trigger` | `PIPELINE_TRIGGER_PUSH` or `PIPELINE_TRIGGER_MANUAL`. Required |
| `triggered_by_id` | auth-svc user ID, or empty |
| `idempotency_key` | 1–512 bytes of UTF-8 text without control characters, so `"<event_id>:<ref>"` fits every valid ref (refs may be non-ASCII, up to 255 bytes). Required. For a push: `"<event_id>:<ref>"`. For a button: a UUID made when the user clicks, reused on retry |

**For pushes, nobody calls `TriggerPipeline`.** codeplane's relay delivers `git.v1.RepositoryPushed` to ci-svc's `events.v1.EventSink` ([ADR 0010](../decisions/0010-events-delivered-by-eventsink-push.md)), and ci-svc starts the pipelines itself.
- `EventSink.Deliver` only stores the event in `ci_svc.inbox` and answers `OK`; a repeat of the same `event_id` changes nothing. It answers `INVALID_ARGUMENT` for a type other than `git.v1.RepositoryPushed`, or a payload that is not one.
- A worker then runs the same trigger once per entry of `ref_updates` that is a branch or tag (`refs/heads/*`, `refs/tags/*`) whose `new_sha` is not all zeros, with `commit_sha = new_sha` (an annotated tag's `new_sha` is its tag object; the pipeline records the commit it points to), `triggered_by_id = pusher_id` and the idempotency key `"<event_id>:<ref>"`. The pipeline's `trigger` is `PIPELINE_TRIGGER_PUSH`.
- Deleted refs, `refs/notes/*`, other namespaces and refs over 255 bytes start nothing.
- A commit without `.git2-ci.yml` starts nothing.
- **A push is never lost on our side.** If git-svc or the database cannot be reached, the event stays in the inbox and is tried again after 5 s, 10 s, 20 s and so on, at most every 5 minutes, until it works. Handled events are deleted after 7 days; the pipelines keep their keys, so even a late redelivery starts nothing twice.
- From push to pipeline usually takes under a second: the relay polls its outbox, and our worker wakes on the delivery.

`TriggerPipeline` is for manual runs (dash-api's "run pipeline") and for development. Treat `NOT_FOUND` as "this repository has no CI" (do not retry). Retry `UNAVAILABLE`.

**Where the file comes from.** ci-svc reads `.git2-ci.yml` at `commit_sha` from git-svc with `CommitService.GetBlob` (`GIT_SVC_GRPC_ADDR`, [config.md](config.md)).

| git-svc says | The trigger |
|---|---|
| the file | parses it; an invalid file gives a `FAILED` pipeline with the errors in `error_message` |
| `NOT_FOUND` (no file, no commit, no repository) | answers `NOT_FOUND`: no CI for this commit |
| a file that cannot be a pipeline | creates a `FAILED` pipeline; `error_message` is `.git2-ci.yml is invalid: ` and then one of: `it is not a regular file` (a directory or submodule), `it is a symbolic link`, `it is stored in Git LFS`, `it is a binary file`, `the file is larger than 256 KiB` |
| anything else, or no answer in 10 s | answers `UNAVAILABLE`; retry |

```sh
grpcurl -plaintext -d '{
  "repository_id": "<repository-id>", "ref": "refs/heads/main",
  "commit_sha": "9fceb02d0ae598e95dc970b74767f19372d61af8",
  "trigger": "PIPELINE_TRIGGER_PUSH", "idempotency_key": "<event-id>:refs/heads/main"
}' localhost:9090 ci.v1.PipelineService/TriggerPipeline
```

```json
{
  "pipeline": {
    "id": "01a187f8-8576-7395-915b-2aff2b0f5d02",
    "repositoryId": "<repository-id>", "ref": "refs/heads/main",
    "commitSha": "9fceb02d0ae598e95dc970b74767f19372d61af8",
    "status": "PIPELINE_STATUS_PENDING", "trigger": "PIPELINE_TRIGGER_PUSH",
    "stages": [
      {"name": "build", "jobs": [{"id": "…", "name": "build", "stage": "build", "status": "JOB_STATUS_PENDING", "image": "golang:1.26", …}]},
      {"name": "test",  "jobs": [{"id": "…", "name": "test",  "stage": "test",  "status": "JOB_STATUS_CREATED", …}]}
    ],
    "createdAt": "2026-10-29T14:02:53.700Z", "updatedAt": "2026-10-29T14:02:53.700Z"
  },
  "created": true
}
```

ci-svc reads the file at that commit from git-svc (`CommitService.GetBlob`, set with `GIT_SVC_GRPC_ADDR`). In development, `GIT2_CISVC_DEV_CONFIG_DIR` serves files from a local directory instead ([config.md](config.md)).

## GetPipeline and ListPipelines

`GetPipeline` returns one pipeline with all its jobs, grouped by stage in run order, jobs sorted by name. A retried job appears once, as its **newest attempt** (see [RetryJob](#retryjob)).

`ListPipelines` returns a repository's pipelines, **newest first**, each with its jobs. `ref` filters by full ref name (`refs/heads/main`); empty means all refs. `page_size` 0 means 20.

```go
resp, err := pipelines.ListPipelines(ctx, &civ1.ListPipelinesRequest{
	RepositoryId: repoID, Ref: "refs/heads/main", PageSize: 20,
})
for _, p := range resp.GetPipelines() { /* p.GetStatus(), p.GetStages() … */ }
next := resp.GetNextPageToken() // "" on the last page
```

For the ✓/✗ next to a commit or merge request, take the newest pipeline of the commit's ref, or listen to [`PipelineFinished`](events.md).

## CancelPipeline

Cancels every unfinished job. Waiting jobs (`CREATED`, `PENDING`) become `CANCELED` at once. `RUNNING` jobs are stopped by their runner within about 15 seconds and then show `CANCELED`; until then the response still shows them `RUNNING`. Canceling a finished pipeline is not an error and changes nothing.

## Retrying

**A whole pipeline** (the "Retry" button on a pipeline, git2-mcp's `retry_pipeline`): call [`TriggerPipeline`](#triggerpipeline) with the old pipeline's `repository_id`, `ref` and `commit_sha`, `trigger: PIPELINE_TRIGGER_MANUAL`, your user's `triggered_by_id`, and a **new** `idempotency_key`: a UUID made when the user clicks and reused if you retry the call. ci-svc reads `.git2-ci.yml` at that commit again and creates a new pipeline. The old pipeline stays as it was.

**One job** (the "Retry" button on a failed job): call [`RetryJob`](#retryjob).

## RetryJob

Runs a finished job again **as a new attempt in the same pipeline**, like GitLab's job retry. The earlier attempt keeps its status and its log.

| Field | Meaning |
|---|---|
| `job_id` | The job to run again: the newest attempt of its name. Required |
| `idempotency_key` | A UUID made when the user clicks "Retry", reused if you retry the call. Same rules as `TriggerPipeline`'s. Required |
| `triggered_by_id` | The user who clicked. Optional |

The response has the new attempt (`job`), its `pipeline` after the retry, and `created` (false when an earlier call with the same key made the attempt).

What happens:
- The new attempt has the same name, stage and spec, `attempt` one higher (the first run is `1`), and `retry_of_id` = the job you retried. It starts as `PENDING`.
- Jobs of **later stages that never ran** (`SKIPPED`, or `CANCELED` before they started) get new attempts too, as `CREATED`, so the pipeline continues past the retried job. Jobs that already ran keep their result.
- The pipeline becomes `RUNNING` (or `PENDING`) again, and [`PipelineFinished`](events.md#civ1pipelinefinished) is published **again** when it ends.
- `GetPipeline` and `ListPipelines` show only the newest attempt of each job. `GetJob` and `StreamJobLog` still serve every attempt: follow `retry_of_id` to list earlier attempts and their logs.

| Code | When |
|---|---|
| `INVALID_ARGUMENT` | `job_id` or `triggered_by_id` is not a UUID, or `idempotency_key` is empty, too long or has control characters |
| `NOT_FOUND` | No job has this ID |
| `FAILED_PRECONDITION` | The pipeline has not finished yet; or the job is not the newest attempt of its name; or the job was `SKIPPED` (retry the failed job of the earlier stage); or a job of an earlier stage did not succeed |
| `ALREADY_EXISTS` | The `idempotency_key` was used to retry another job |

```go
resp, err := pipelines.RetryJob(ctx, &civ1.RetryJobRequest{
	JobId: jobID, IdempotencyKey: clickID, TriggeredById: userID,
})
// resp.GetJob().GetAttempt() == 2, resp.GetJob().GetRetryOfId() == jobID
```

Show the button only on the newest attempt of a `FAILED`, `CANCELED` or `SUCCESS` job of a finished pipeline; ci-svc refuses the other cases anyway. dash-api checks that the user may write to the repository, as for cancel.

## StreamJobLog

Sends a job's log as raw bytes from `offset` on. Each message has `offset` (position of its first byte) and `data` (never empty).

- `follow = false`: sends what is stored now, then ends.
- `follow = true`: keeps sending new output, usually under a second after the job prints it, and **ends when the job has finished and every byte was sent**. That end is dash-api's `event: end`.
- To resume after a broken connection, call again with `offset` = last message's `offset` + length of its `data`.
- The bytes are what the job printed: usually UTF-8 with ANSI colour codes (render them, or strip `\x1b[…m`). A message can end in the middle of a UTF-8 character, so decode across messages, not per message.
- Secret values are already `[MASKED]`. A log stops at 4 MiB with a notice line.

```go
stream, err := pipelines.StreamJobLog(ctx, &civ1.StreamJobLogRequest{JobId: jobID, Offset: offset, Follow: true})
for {
	msg, err := stream.Recv()
	if errors.Is(err, io.EOF) { break }        // job finished, everything sent
	if err != nil { /* reconnect from offset */ }
	sse.Send(msg.GetData())
	offset = msg.GetOffset() + int64(len(msg.GetData()))
}
```

Logs are kept in the database for now; when artifacts arrive (W6), finished logs move to the instance bucket. The API does not change.

## ValidateConfig

Checks a `.git2-ci.yml` with the same rules as `TriggerPipeline`, without running anything. For an editor or a "lint" button.

```sh
grpcurl -plaintext -d '{"content": "build:\n  image: alpine\n  scrpt: make\n"}' \
  localhost:9090 ci.v1.PipelineService/ValidateConfig
```

```json
{
  "errors": [
    {"path": "build", "line": 1, "column": 1, "message": "script is required"},
    {"path": "build.scrpt", "line": 3, "column": 3, "message": "unknown key; a job has stage, image, script, variables, tags, timeout, artifacts and cache"}
  ]
}
```

`valid` is true (and `errors` empty) for a valid file. Error messages are safe to show.

## Artifacts

A job whose `.git2-ci.yml` has `artifacts.paths` keeps the matching files of its workspace **when its script succeeded** ([ci-yaml.md → Artifacts](ci-yaml.md#artifacts)). In v0 that is one file per job attempt, `artifacts.tar.gz`: a gzip-compressed tar with paths relative to the workspace. ci-svc keeps it in the instance bucket until `expires_at`.

**`ListArtifacts`** (`job_id`) returns the attempt's artifacts that have not expired, sorted by name: an empty list when the job kept none (no `artifacts.paths`, the script failed, nothing matched, or ci-svc has no bucket).

`Artifact`: `job_id`, `name`, `size_bytes`, `sha256` (lowercase hex), `created_at`, `expires_at`.

**`DownloadArtifact`** (`job_id`, `name`) streams the bytes in pieces of at most 64 KiB. The download is complete only when the stream ends `OK`.

| Code | When |
|---|---|
| `INVALID_ARGUMENT` | `job_id` is not a UUID, or `name` is empty |
| `NOT_FOUND` | no such job or artifact, it expired, or its bytes are gone from the bucket (for example after a restore onto an older bucket) |
| `FAILED_PRECONDITION` | ci-svc has no bucket configured (`GIT2_CISVC_BUCKET_URL`) |
| `UNAVAILABLE` | the bucket could not be read; try again |

```sh
grpcurl -plaintext -d '{"job_id": "<job-id>"}' localhost:9090 ci.v1.PipelineService/ListArtifacts
```

```json
{"artifacts": [{"jobId": "<job-id>", "name": "artifacts.tar.gz", "sizeBytes": "48213",
  "sha256": "9f86d0…", "createdAt": "2026-12-05T14:02:53Z", "expiresAt": "2027-01-04T14:02:53Z"}]}
```

**For Dash:** show a "Download artifacts" link on a job when `ListArtifacts` is not empty, with the size and the expiry. dash-api checks that the user may read the repository, then streams `DownloadArtifact` to the browser as `application/gzip` with `Content-Disposition: attachment; filename="<job name>-artifacts.tar.gz"`. Each attempt of a retried job has its own artifacts: list them by the attempt's `job_id`.
