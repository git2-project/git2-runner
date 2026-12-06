# Events

ci-svc publishes domain events through its outbox, in the team's format (the same as git-svc's, codeplane ADR 0007). Proto: [`events.proto`](../../app/proto/ci/v1/events.proto).

## Delivery

- Each event is written to `ci_svc.outbox` **in the same transaction** as the change it describes: an event exists if and only if the change happened.
- **How rows leave the outbox** ([ADR 0010](../decisions/0010-events-delivered-by-eventsink-push.md), agreed with codeplane on 8 Nov):
  - ci-svc's relay calls `events.v1.EventSink.Deliver` on every service subscribed to an event type. `events.v1` is defined in git2-codeplane, with a pointer in git2's `contracts/events/`.
  - To receive our events, serve `EventSink` on your internal port and ask Osman to add you as a subscriber: Deploy adds `<your host>:<port>=<type>|<type>` to `GIT2_CISVC_EVENT_SINKS` ([config.md](config.md)). You receive only the types you list.
  - Answer `OK` once you have stored the event, and do the work afterwards.
  - Answer `INVALID_ARGUMENT` (or `FAILED_PRECONDITION`) only for an event you can never handle, such as a type you do not handle. The relay then gives up on it for you.
  - Any other code is retried later, with a growing pause, and never dropped. That includes `UNKNOWN` (a plain Go error) and `UNIMPLEMENTED`, which gRPC also answers when your service does not serve `EventSink` yet.
  - The relay polls the outbox every second, with a 10 s deadline per `Deliver` call. A subscriber that fails is paused for 1 s, doubling up to 1 minute, and its later events wait meanwhile; other subscribers carry on. An event nobody subscribed to is marked delivered at once.
  - Every ci-svc replica runs a relay. They claim disjoint rows (`FOR UPDATE SKIP LOCKED`), so replicas don't send the same event twice. Duplicates still happen after a crash or while one of several subscribers keeps failing.
  - With `GIT2_CISVC_EVENT_SINKS` empty, the relay is off and events wait in `ci_svc.outbox`. Nothing is lost: the backlog goes out once a subscriber is configured.
  - Delivery is **at least once**: you may see an event twice, so drop duplicates by `event_id`.
  - **Delivered events are deleted after 7 days**, once an hour, in batches of 1,000, as the inbox deletes events it handled a week ago. An event that was never delivered stays, however old. So `ci_svc.outbox` is not a history: read pipelines and jobs through `PipelineService`.
- Order is not guaranteed across pipelines. Within one pipeline, `PipelineCreated` is written before any `JobFinished`, and `PipelineFinished` after the last `JobFinished`, but delivery may still reorder them. Use `occurred_at` and the status, not arrival order.

| Column | Content |
|---|---|
| `id` | `BIGSERIAL`, the order rows were written |
| `event_id` | `UUID`, the event's own ID |
| `aggregate_type` | `pipeline` or `job` |
| `aggregate_id` | the pipeline or job ID |
| `event_type` | full proto message name, e.g. `ci.v1.PipelineFinished` |
| `payload` | the message in canonical protobuf JSON (`jsonb`): lowerCamelCase fields, enums as names |
| `created_at`, `published_at` | when written; `NULL` until the event has been delivered |

Decode with `protojson.Unmarshal` into the type named by `event_type`.

## `ci.v1.PipelineCreated`

When `TriggerPipeline` creates a pipeline (not when it returns an existing one).

```json
{"pipelineId": "<id>", "repositoryId": "<id>", "ref": "refs/heads/main",
 "commitSha": "9fceb02d0ae598e95dc970b74767f19372d61af8",
 "trigger": "PIPELINE_TRIGGER_PUSH", "occurredAt": "2026-10-29T14:02:53.700Z"}
```

## `ci.v1.PipelineFinished`

Each time a pipeline reaches `SUCCESS`, `FAILED` or `CANCELED`. This is the kickoff deck's `pipeline.finished`: **Dash uses it for the ✓/✗ on commits and merge requests**, and for "pipeline failed" notifications.

Usually once per pipeline. After [`RetryJob`](pipelines.md#retryjob) the pipeline runs again and finishes again, so **the same `pipelineId` can arrive more than once, with a new `eventId` each time**: keep the status with the latest `occurredAt`.

```json
{"pipelineId": "<id>", "repositoryId": "<id>", "ref": "refs/heads/main",
 "commitSha": "9fceb02d0ae598e95dc970b74767f19372d61af8",
 "status": "PIPELINE_STATUS_FAILED", "occurredAt": "2026-10-29T14:03:10.120Z"}
```

A pipeline whose `.git2-ci.yml` is invalid is created and finished at once (`FAILED`), so it produces both events.

## `ci.v1.JobFinished`

Once per job attempt, when it reaches `SUCCESS`, `FAILED`, `CANCELED` or `SKIPPED`. A retried job is a new attempt with its own `jobId`.

```json
{"jobId": "<id>", "pipelineId": "<id>", "repositoryId": "<id>", "name": "unit",
 "status": "JOB_STATUS_FAILED", "failureReason": "JOB_FAILURE_REASON_SCRIPT_FAILURE",
 "occurredAt": "2026-10-29T14:03:09.900Z"}
```

`failureReason` is absent unless the job failed (protobuf JSON leaves out default values).
