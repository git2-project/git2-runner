# Software Design Report: CI lane (Pipelines)

The CI lane's section of the Software Design Report (WBS-18.6, due 7 Dec 2026). Author: Osman Yahya Akıncı (Pipelines owner). Editor: Abdullah Akcan. It describes the design **as built** in git2-runner on 5 Dec 2026; the requirements it meets are FR-51 to FR-68 and UC-21, UC-22, UC-23 and UC-28 of the Requirements Specification.

Headings are numbered from 1 here; the editor renumbers them into the report.

## 1. Purpose and scope

The CI lane turns a push into a **pipeline**: the jobs described in the repository's `.git2-ci.yml`, run stage by stage, each in a fresh container on a build machine, with a live log and a final status that Dash shows on merge requests. The lane owns two programs, both in the git2-runner repository:

- **ci-svc**, the control plane, runs next to the other git2 services;
- **git2-runner**, the agent, runs on build hosts.

Out of scope here: the pipeline pages in Dash (WBS-10.5, Dash lane) and the runner screens in the console (WBS-11.1, Admin lane). They are clients of the interfaces in section 4.

## 2. Architecture

### 2.1 Components

```mermaid
flowchart LR
  subgraph instance["git2 instance (Compose or Kubernetes)"]
    gitsvc["git-svc<br/>(Git core)"]
    dash["dash-api"]
    admin["admin-api"]
    ci["ci-svc<br/>:9090 internal<br/>:9091 runners"]
    pg[("PostgreSQL<br/>schema ci_svc")]
    redis[("Redis<br/>keys ci:*")]
  end
  subgraph build["build host (separate VM)"]
    runner["git2-runner"]
    docker["Docker Engine<br/>one container per job"]
  end
  gitsvc -- "EventSink.Deliver<br/>RepositoryPushed" --> ci
  ci -- "GetBlob, GetArchive" --> gitsvc
  dash -- "PipelineService" --> ci
  admin -- "RunnerAdminService<br/>SecretService" --> ci
  ci --> pg
  ci -. "signals only" .-> redis
  runner -- "RunnerService over TLS<br/>(the runner dials out)" --> ci
  runner --> docker
```

| Component | Responsibility | State it holds |
|---|---|---|
| ci-svc | Reads `.git2-ci.yml`, creates pipelines and jobs, queues jobs, leases them to runners, stores logs, results and encrypted CI secrets, publishes events | None of its own: everything is in PostgreSQL. It runs as one or more identical replicas |
| git2-runner | Asks for a job, fetches the commit's files, runs the script in a container, streams the log with secrets masked, reports the result | Only its runner token, in a 0600 config file |
| PostgreSQL, schema `ci_svc` | Source of truth: pipelines, jobs, the job queue, logs, runners, secrets, the event inbox and outbox | Backed up nightly with the rest of git2 |
| Redis (shared) | Wake-up signals for waiting runners and live-log followers, rate-limit counters | Nothing durable: it may be empty at any time |

### 2.2 Why two programs

A build host runs code that any pusher wrote. If it held the database password or the secrets key, one malicious `.git2-ci.yml` could read every secret of every repository. So only ci-svc has them, and a runner holds nothing but its own token (git2-runner ADR 0002). A compromised build host leaks at most the secrets of the jobs it ran. The split also lets runners go wherever there is build capacity, with outbound network access only, and keeps all state behind ci-svc, where the backup covers it. GitLab and GitHub Actions use the same split.

### 2.3 Two ports

| Port | Services | Who reaches it | Authentication |
|---|---|---|---|
| 9090, internal | `PipelineService`, `RunnerAdminService`, `SecretService`, `events.v1.EventSink` | dash-api, admin-api and git-svc, on the instance network only. Never behind the public gateway | None at ci-svc: the calling API checks the user's permissions first, as git-svc trusts its callers |
| 9091, runners | `RunnerService` | build hosts | TLS, and a per-runner bearer token on every call except registration |

Browsers never call ci-svc; they go through dash-api and admin-api.

### 2.4 Main design decisions

ADR numbers here are git2-runner's (`docs/decisions/`), not git2-codeplane's.

| git2-runner ADR | Decision | Main reason |
|---|---|---|
| 0001 | ci-svc lives in git2-runner, not in git2 core | One owner and one release for both ends of the runner protocol |
| 0002 | Control plane and runner are separate programs | Build hosts are untrusted (2.2) |
| 0003 | PostgreSQL holds all state; Redis only carries signals | Redis is not backed up. Everything must survive a restore from last night's snapshot |
| 0004 | A job gets its source as an archive through ci-svc | Build hosts need no Git credentials and no route to git-svc |
| 0005 | Runners long-poll for jobs (`RequestJob`, up to 25 s) | Works through proxies and load balancers, and any replica can answer |
| 0006 | The job queue is a PostgreSQL table with leases | No broker to deploy and back up; our load is far below what one indexed table handles |
| 0007 | CI secrets live in ci-svc, encrypted with AES-256-GCM | One key outside the database; values are write-only |
| 0008 | The runner drives Docker through the Engine API | No CLI parsing; volumes instead of bind mounts, so remote daemons work |
| 0009 | The schema's source of truth is git2's `migrations/` | One migration runner for all services; ci-svc only checks its tables |
| 0010 | Events travel by gRPC push to an `EventSink` | No broker; at-least-once delivery from each service's outbox |
| 0011 | Artifacts: one archive per job, uploaded through ci-svc to the instance bucket | Build hosts never get bucket credentials; one download per job |

## 3. Data design

### 3.1 Schema `ci_svc`

Created by git2's migrations `003_ci_pipelines.sql`, `006_ci_inbox_and_attempts.sql`, `007_ci_runner_health.sql` and `013_ci_artifacts.sql`. ci-svc refuses to start when a table or column is missing, and never changes the schema itself.

```mermaid
erDiagram
  PIPELINES ||--o{ JOBS : "has"
  JOBS ||--o{ JOB_LOG_CHUNKS : "log"
  JOBS ||--o{ ARTIFACTS : "keeps"
  JOBS |o--o| JOBS : "retry_of"
  RUNNERS |o--o{ JOBS : "runs"
  REGISTRATION_TOKENS |o--o| RUNNERS : "registered"
  PIPELINES {
    uuid id PK
    uuid repository_id
    text ref
    text commit_sha
    text trigger "push | manual"
    text idempotency_key UK
    text status
    text error_message
  }
  JOBS {
    uuid id PK
    uuid pipeline_id FK
    text stage
    int stage_index
    text name
    jsonb spec
    text_array tags
    text status
    uuid runner_id FK
    timestamptz lease_expires_at
    int attempt
    uuid retry_of FK
    text failure_reason
    int exit_code
  }
  JOB_LOG_CHUNKS {
    uuid job_id PK
    bigint offset PK
    bytea data
  }
  RUNNERS {
    uuid id PK
    text name
    text_array labels
    text token_sha256 UK
    bool paused
    timestamptz last_seen_at
    jsonb health
  }
  REGISTRATION_TOKENS {
    uuid id PK
    text token_sha256 UK
    timestamptz expires_at
    timestamptz used_at
  }
  SECRETS {
    uuid id PK
    text scope "instance | repository"
    uuid scope_id
    text name
    bytea ciphertext
    text key_id
  }
  ARTIFACTS {
    uuid id PK
    uuid job_id FK
    text name
    text object_key "relative to ci/"
    bigint size_bytes
    text sha256
    timestamptz expires_at
  }
  OUTBOX {
    bigint id PK
    uuid event_id UK
    text event_type
    jsonb payload
    timestamptz published_at
  }
  INBOX {
    uuid event_id PK
    text event_type
    jsonb payload
    timestamptz processed_at
    int attempts
  }
```

- **Repositories and users are referenced by ID only** (`repository_id`, `triggered_by`). Their names live in other services, so a rename never touches CI data.
- **Tokens are stored as SHA-256 hashes.** A database leak gives no usable runner token.
- **Secrets** are ciphertext plus the ID of the key that encrypted them. At startup ci-svc compares `key_id` with its key and refuses to start on a mismatch, so a database restored without its key is caught at once.
- **Logs** are chunks at byte offsets. A runner may resend a chunk after a timeout; the primary key `(job_id, offset)` makes that harmless. A log stops at 4 MiB.
- **Attempts:** `RetryJob` adds a row with `attempt + 1` and `retry_of`; the earlier attempt keeps its status and log.
- **Inbox and outbox:** every incoming event is stored once by `event_id` before it is handled; every outgoing event is written in the same transaction as the change it describes. Handled and delivered rows are deleted after 7 days.

### 3.2 `.git2-ci.yml`

A small subset of GitLab CI: `stages`, `variables`, and per job `stage`, `image`, `script`, `variables`, `tags`, `timeout`, `artifacts` and `cache`. YAML anchors give templates. Every unknown key is rejected with its line number, so nothing is silently ignored. A JSON schema is published for editors, and the same parser serves `ValidateConfig`. The parsed job is stored as `jobs.spec`, so a job always runs what the file said at the time of the push.

## 4. Interface design

`ci.v1` is a gRPC contract (`app/proto/ci/v1/`), documented for the other lanes in `docs/api/`. Every RPC has its own request and response message, IDs are UUID strings, and list RPCs paginate the same way as git-svc's (AIP-158).

| Service (port) | RPCs | Client |
|---|---|---|
| `PipelineService` (9090) | `TriggerPipeline`, `GetPipeline`, `ListPipelines`, `CancelPipeline`, `RetryJob`, `GetJob`, `StreamJobLog` (server stream, follows a running job), `ValidateConfig`, `ListArtifacts`, `DownloadArtifact` (server stream) | dash-api; git2-mcp |
| `RunnerAdminService` (9090) | `CreateRegistrationToken`, `ListRunners`, `GetRunner`, `UpdateRunner` (pause), `DeleteRunner`, `ListRunningJobs`, `GetOverview` | admin-api (console) |
| `SecretService` (9090) | `SetSecret`, `ListSecrets` (names only), `DeleteSecret` | admin-api (instance), dash-api (repository) |
| `events.v1.EventSink` (9090) | `Deliver` | git-svc's relay: `git.v1.RepositoryPushed` |
| `RunnerService` (9091) | `RegisterRunner`, `RequestJob`, `UpdateJob` (heartbeat and result), `AppendLog`, `GetJobSource` (server stream), `UploadArtifact` (client stream) | git2-runner |

**Events out** (`ci_svc.outbox` → `EventSink` subscribers): `ci.v1.PipelineCreated`, `ci.v1.PipelineFinished` (drives the status on merge requests) and `ci.v1.JobFinished`. Payloads are canonical protobuf JSON; delivery is at least once, so receivers drop duplicates by `event_id`.

**Errors** are standard gRPC codes with messages safe to show. Clients never see SQL, paths, secrets or Docker errors. A database fault is `UNAVAILABLE`, never `UNAUTHENTICATED`, because a runner that receives `UNAUTHENTICATED` discards its token.

## 5. Dynamic behaviour

### 5.1 From a push to a result

```mermaid
sequenceDiagram
  autonumber
  participant U as Developer
  participant G as git-svc
  participant C as ci-svc
  participant DB as PostgreSQL
  participant R as git2-runner
  participant D as Docker
  participant A as dash-api
  U->>G: git push
  G->>G: git updates the refs
  G->>DB: RepositoryPushed in git_svc.outbox (right after the refs, not one transaction)
  G->>C: EventSink.Deliver(RepositoryPushed)
  C->>DB: store in ci_svc.inbox (by event_id)
  C-->>G: OK
  C->>G: GetBlob(.git2-ci.yml at the pushed commit)
  C->>DB: pipeline + jobs + PipelineCreated (one transaction, key "event_id:ref")
  C--)R: wake (Redis signal)
  R->>C: RequestJob (long poll)
  C->>DB: lease the oldest pending job whose tags match (SKIP LOCKED, 60 s)
  C-->>R: job: image, script, variables, secrets
  R->>C: GetJobSource
  C->>G: GetArchive(commit)
  C-->>R: tar stream
  R->>D: pull image, create container + volume, copy files into /workspace
  loop while the script runs
    R->>C: AppendLog(offset, masked bytes)
    R->>C: UpdateJob(RUNNING) every 15 s: heartbeat, extends the lease
  end
  R->>C: UpdateJob(SUCCESS or FAILED, exit code)
  C->>DB: job done, next stage queued or pipeline finished, events in the outbox
  C->>A: EventSink.Deliver(PipelineFinished)
```

- **Merges are pushes.** Merging a merge request in Dash makes git-svc write the same `RepositoryPushed` for the target branch (git2-codeplane ADR 0017), so it starts that branch's pipeline through the same path.
- **Idempotency.** The push is stored by its `event_id` before it is handled, and each pipeline carries the key `"<event_id>:<ref>"`. A redelivered push never creates a second pipeline.
- **The queue.** `RequestJob` takes the oldest pending job whose tags are all among the runner's labels, in one `UPDATE … FOR UPDATE SKIP LOCKED`. Two runners never get the same job, and replicas need no coordination. Redis only shortens the wait; without it, runners find the job within 3 s.
- **Live logs.** `StreamJobLog` sends the stored log from an offset, then follows new chunks, woken by a Redis signal or a 1 s poll.
- **Secrets** are decrypted only when a job is leased, sent once to its runner, and masked in every log chunk before it leaves the build host.

### 5.2 A job's states

```mermaid
stateDiagram-v2
  [*] --> created: its stage waits
  [*] --> pending: first stage
  created --> pending: previous stage succeeded
  created --> skipped: previous stage failed
  pending --> running: leased by a runner
  running --> success: exit 0
  running --> failed: exit ≠ 0, timeout, image pull, runner lost
  pending --> canceled
  running --> canceled: CancelPipeline (runner stops it within ~15 s)
  success --> [*]
  failed --> [*]
  canceled --> [*]
  skipped --> [*]
```

A final state never changes. `RetryJob` creates a new attempt instead.

### 5.3 Failure and restore

Every process can die, including Redis, and the instance can be restored from last night's snapshot onto a new server. One mechanism covers most cases: **the lease**.

| What fails | What happens |
|---|---|
| A runner or its host dies mid-job | Heartbeats stop; within 60 s the reaper (every 15 s, in every replica) fails the job as `RUNNER_LOST`. On restart, the runner removes its leftover containers, networks and volumes by label |
| A ci-svc replica dies | Runners retry on another replica; leases and the queue are in PostgreSQL |
| Redis is down or emptied | Runners and log followers fall back to polling PostgreSQL. Nothing is lost |
| Every ci-svc replica is down | Push events wait in `git_svc.outbox`; git-svc's relay retries with backoff up to 1 minute and never drops them (git2-codeplane ADR 0014) |
| git-svc is down or busy after a push was delivered | The push waits in ci-svc's inbox and is retried with backoff; runners retry `GetJobSource` for up to about 90 s |
| A subscriber of our events is down | Its events wait in `ci_svc.outbox` and are retried; other subscribers carry on |
| Restore from a snapshot | Jobs that were running at backup time fail as `RUNNER_LOST` within a minute; pending jobs run. Runners registered before the snapshot reconnect by themselves; later ones get `UNAUTHENTICATED` and are registered again. ci-svc refuses to start if the restored secrets key doesn't match the stored secrets |

## 6. Quality attributes

| Attribute | How the design meets it |
|---|---|
| Security | Build hosts are untrusted: no DSN, key, bucket or Git credentials on them. Each job gets its own container, network and volume, never privileged, never the Docker socket. Runner tokens and registration tokens are stored hashed; secrets are encrypted at rest, write-only through the API, and masked in logs. Registration is rate-limited per address |
| Reliability | All state in PostgreSQL, so a restore needs nothing else. At-least-once events with idempotent receivers. Leases end jobs whose runner disappeared |
| Scalability | ci-svc is stateless and runs as several replicas; `SKIP LOCKED` lets them share the queue. Add build capacity by registering more runners anywhere with outbound network access |
| Operability | Standard gRPC health checks on both ports (`ci-svc health` in containers); JSON logs; runner and job-container monitoring through `RunnerAdminService`; images for amd64 and arm64 on GHCR |
| Maintainability | One contract (`ci.v1`) documented for every client, one version note per change, eleven ADRs, and tests against real PostgreSQL and Docker in CI |

## 7. Artifacts, and what is still to build

**Artifacts** (WBS-10.4, git2-runner ADR 0011, in review as git2-runner #64). After a job's script succeeds, the runner copies `/workspace` out of the stopped container and keeps the files that match `artifacts.paths`, as one `artifacts.tar.gz`. It streams the archive to ci-svc with `UploadArtifact`. ci-svc writes it to the instance bucket under `ci/artifacts/<job_id>/`, so a build host never holds bucket credentials, and records it in `ci_svc.artifacts` (migration 013) with a size limit and an expiry. An hourly sweep deletes expired artifacts. Dash lists and downloads them through dash-api.

Still to build:
- **Caches** (WBS-10.6, optional).
- **git2-mcp** (WBS-15.1): a read-mostly MCP server whose pipeline tools call `PipelineService` through dash-api.
