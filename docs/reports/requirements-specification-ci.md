# Requirements Specification 2.0: the CI lane's parts (WBS-18.5)

**For:** Beste (editor) and Apo, who keeps the combined draft ([git2 #51](https://github.com/git2-project/git2/issues/51)). **From:** Osman, Pipelines lane. **Issue:** git2-runner #36.
**Draft:** git2-codeplane `docs/reports/Requirements_Analysis_Template.md` on `docs/requirement-analysis-git-core` (`b28ed81`).

Each block below replaces or adds one part of the draft; the heading says where. Every block starts with `<!-- CI -->`, as Git core's do. Text in the draft that is not listed here stays as it is.

> **Beste's editor draft (29 Nov, version 2.0)** has its own 5.1.3, 5.2 and 5.3.4, where our process is **5** and our store is **D4**. Use those, with the corrections we sent her. The 5.x blocks below stay only as the reference those corrections were checked against. The blocks for Sections 2 and 3 apply to her draft unchanged.

**Words**, counted as on #51 (no Mermaid code, no table borders, no table header rows the draft already has):

| Part | In the draft | Here |
|---|---|---|
| FR rows: FR-50–FR-63, FR-66, FR-67, FR-87–FR-90 | 494 | 426 |
| NFR-06, -07, -13, -14 | 76 | 76 (unchanged) |
| Diagram notes 3.3.7 and 3.3.12 | 97 | 63 |
| UC-21, UC-22, UC-23, UC-28 | 997 | 575 |
| New: Change Log rows, 5.1, 5.2, 5.3.3 | — | 328 |
| **Total** | **1,664** | **1,468** |

The parts that were already in the draft lose 524 words (31%); the new sections add 328.

**Choices:**
- **The use cases have no `Use case ID` and `Use case name` rows** (#51, point 1); the heading has both. If the editor keeps them elsewhere, add them back here too (12 words each).
- **No use cases merged.** UC-21 (the system runs a push) and UC-22 (a person follows the run) have different actors and goals, and Dash's screens and UC-30 link to both. Merging them would save about 50 more words, if the editor needs them.
- **Flows that only repeated an FR are gone:** no free runner, a dropped log stream, defining secrets (still in the 3.3.7 diagram), code search, and git2-mcp's other tools (FR-88 lists them). Every job failure is one exception, E2 of UC-21, with FR-61's reasons.
- **The only content changes are what was built since v1.1:** jobs get the commit's files (FR-55, UC-21), and one job can be retried as a new attempt (FR-60, UC-22). Both are in the Change Log rows.
- **No screens from us.** The pipeline screens are Dash's (FR-58, UC-22), and the runner screens are the console's (FR-66, FR-67, UC-23).

---

## Change Log: add these rows

<!-- CI -->
| Version | Date | Author(s) | Section(s) affected | Change type | Description of change |
|---|---|---|---|---|---|
| 2.0 | 2026-11-29 | Osman Yahya Akıncı | 2.1, 3.3, 3.4 (CI, MCP) | Updated | Shortened. FR-55, UC-21: jobs get the commit's files. FR-60, UC-22: one job can be retried. |
| 2.0 | 2026-11-29 | Osman Yahya Akıncı | 5 (CI) | Added | `ci_svc` data model, CI data formats, Level 2 DFD of process C. |

## 2.1 Functional Requirements: replace these rows

<!-- CI -->
| Requirement ID | Related task ID(s) | Related deliverable ID(s) | Functional requirement (natural language) | Priority | Verification / acceptance condition |
|---|---|---|---|---|---|
| FR-50 | T-10 | D-04 | Pipelines shall come from `.git2-ci.yml`, with a published JSON schema. | Must | Examples pass; bad files fail. |
| FR-51 | T-10, T-01 | D-04 | The system shall create one pipeline per created or updated ref that has `.git2-ci.yml` when a push arrives. | Must | Two refs: two; repeated event: none. |
| FR-52 | T-10 | D-04, D-02 | An invalid file shall fail the pipeline, showing why. | Must | Error visible. |
| FR-53 | T-10 | D-04 | Stages shall run in order, jobs in parallel; a failure skips later stages. | Must | Three-stage test (M3). |
| FR-54 | T-10, T-11 | D-04 | Each job shall run once on a matching unpaused runner, surviving Redis or ci-svc restarts. | Must | A restart loses no job. |
| FR-55 | T-10 | D-04 | Each job shall run in a fresh, unprivileged, limited container with the commit's files, removed afterwards. | Must | `docker inspect`; none remain. |
| FR-56 | T-10 | D-04, D-02 | Job logs shall stream live and be stored. | Must | Byte-identical (NFR-14). |
| FR-57 | T-10 | D-04, D-02 | Artifacts shall be stored and downloadable by Read users. | Must | Checksums match. |
| FR-58 | T-10 | D-02 | Dash shall show pipeline lists, stage graphs and jobs. | Must | E2E (M3). |
| FR-59 | T-10, T-08 | D-02 | MRs shall show the latest pipeline status and warn at merge if it failed. | Must | E2E. |
| FR-60 | T-10 | D-04, D-02 | The system shall cancel or retry a pipeline, or retry one job, when a Write user requests it. | Must | Tests; FR-88 uses it. |
| FR-61 | T-10 | D-04 | Failed jobs shall show `script_failure`, `timeout`, `image_pull_failure`, `runner_system_failure` or `runner_lost`. | Should | One test per reason. |
| FR-62 | T-10 | D-04, D-02, D-03 | The system shall store a secret CI variable when a Maintain user (repository) or admin (instance) defines it: write-only, encrypted, injected at job start. | Should | Not readable back. |
| FR-63 | T-10 | D-04 | Declared caches shall restore per branch. | Could (optional, WBS-10.6) | Second run finds it. |
| FR-66 | T-11, T-10 | D-03, D-04 | The system shall issue a one-time expiring runner token when an admin requests one, stored hashed. | Must | Reused or expired: refused. |
| FR-67 | T-11, T-10 | D-03, D-04 | The system shall list runners (online, offline, paused) and pause, resume or remove one when an admin requests it. | Must | A paused runner gets no new job. |
| FR-87 | T-15 | D-08 | git2-mcp shall run over stdio, set by `GIT2_URL`, `GIT2_TOKEN`, `GIT2_READ_ONLY`. | Must | Runs in Claude Code. |
| FR-88 | T-15 | D-08 | git2-mcp shall offer `list_repositories`, `read_file`, `search_code`, `list_issues`, `create_issue`, `comment_on_issue`, `open_merge_request`, `review_merge_request`, `get_pipeline_status`, `retry_pipeline`. | Must | Tools work in Claude Code. |
| FR-89 | T-15 | D-08 | Read-only mode shall hide and refuse the write tools. | Must | No API request logged. |
| FR-90 | T-15 | D-08 | API refusals (401, 403, 404, 429) shall become tool errors. | Should | Revoked token, missing repo. |

## 2.2 Non-functional Requirements

NFR-06, NFR-07, NFR-13 and NFR-14 stay as they are.

## 3.3.7 CI/CD Pipelines: replace the lines under the diagram

The diagram stays.

<!-- CI -->
**Functionality covered:** T-10, parts of T-01 and T-11 / FR-04, FR-50–FR-63, FR-66, FR-67 / UC-21–UC-23  
**Diagram notes:**

- Secrets and cache extend UC-21 only when defined. Artifacts go to object storage (FR-57).
- UC-23 is shown because no job runs without a runner.

## 3.3.12 AI Agent Integration (MCP): replace the notes

<!-- CI -->
**Functionality covered:** T-15 / FR-87–FR-90 / UC-28  
**Diagram notes:**

- Each tool call uses the scoped PAT (UC-08) through UC-09, so normal permissions apply.

## 3.4.22 UC-21: replace the subsection

<!-- CI -->
#### 3.4.22 UC-21: Run a Pipeline on Push

| Field | Description |
|---|---|
| **Goal / Purpose** | Build and test every pushed commit in clean containers. |
| **Actor(s)** | UT-01: Software developer (primary); UT-07: CI runner |
| **Related Project Plan task(s)** | T-10, T-01 |
| **Related functional requirement(s)** | FR-04, FR-50–FR-57, FR-61–FR-63 |

**Pre-condition(s):**
- `.git2-ci.yml` in the commit; a matching runner (UC-23).

**Main success flow:**

1. **Developer:** Pushes (UC-11).
2. **System:** Gets `repo.pushed` (FR-04); checks `.git2-ci.yml`; creates a pipeline per pushed ref (FR-50, FR-51).
3. **Runner:** Runs each job of the next stage in a fresh container with the commit's files and secrets; streams logs; uploads artifacts (FR-53–FR-57, FR-62).
4. **System:** Records results until the last stage succeeds.

**Alternative flows:**

- **A1: Event repeated, or no file (step 2):** No pipeline (FR-51).
- **A2: Cache, optional (step 3):** Restored per branch (FR-63).

**Exception / error flows (if applicable):**

- **E1: Invalid file (step 2):** Pipeline failed with the error (FR-52).
- **E2: A job fails (step 3):** Failed with its reason; later stages skipped (FR-53, FR-61).
- **E3: Redis or ci-svc restart:** Nothing lost (NFR-21).

**Post-condition(s):**
- Results shown in Dash and merge requests (UC-22).

## 3.4.23 UC-22: replace the subsection

<!-- CI -->
#### 3.4.23 UC-22: Follow a Pipeline

| Field | Description |
|---|---|
| **Goal / Purpose** | Watch a pipeline, find failures, cancel or retry. |
| **Actor(s)** | UT-01: Software developer (primary); UT-08: Object storage |
| **Related Project Plan task(s)** | T-10 |
| **Related functional requirement(s)** | FR-56–FR-60 |

**Pre-condition(s):**
- Pipeline exists (UC-21); Write to cancel or retry.

**Main success flow:**

1. **Developer:** Opens a job, from **Pipelines** or a merge request (FR-58, FR-59).
2. **System:** Shows stages, jobs and the live log (FR-56, NFR-14).
3. **Developer:** Downloads an artifact (FR-57).

**Alternative flows:**

- **A1: Cancel or retry (step 2):** Jobs stop, or the pipeline or one job runs again (FR-60).

**Exception / error flows (if applicable):**

- **E1: No Write role (A1):** 403.
- **E2: Storage down (step 3):** 503.

**Post-condition(s):**
- Viewing changes nothing; A1 changes the pipeline.

## 3.4.24 UC-23: replace the subsection

<!-- CI -->
#### 3.4.24 UC-23: Register and Manage Runners

| Field | Description |
|---|---|
| **Goal / Purpose** | Connect build hosts and control which take jobs. |
| **Actor(s)** | UT-03: Instance administrator (primary); UT-07: CI runner |
| **Related Project Plan task(s)** | T-11, T-10 |
| **Related functional requirement(s)** | FR-66–FR-68 |

**Pre-condition(s):**
- Signed in to Admin; a Linux host with Docker (NFR-07).

**Main success flow:**

1. **Administrator:** Creates a registration token, shown once (FR-66).
2. **Administrator:** Registers git2-runner with it, a name and labels.
3. **System:** Uses up the token; lists the runner online; audits (FR-67, FR-68).

**Alternative flows:**

- **A1: Pause, resume or remove (step 3):** A paused runner gets no new jobs (FR-67).

**Exception / error flows (if applicable):**

- **E1: Token used or expired (step 3):** Refused.
- **E2: Runner silent (after step 3):** Offline; its job fails as `runner_lost`.

**Post-condition(s):**
- Runner listed; actions audited.

## 3.4.29 UC-28: replace the subsection

<!-- CI -->
#### 3.4.29 UC-28: Use git2 from an AI Agent Through MCP

| Field | Description |
|---|---|
| **Goal / Purpose** | Let an AI agent use git2 with only its token's access. |
| **Actor(s)** | UT-05: AI coding agent (primary); UT-01: Software developer |
| **Related Project Plan task(s)** | T-15 |
| **Related functional requirement(s)** | FR-87–FR-90 |

**Pre-condition(s):**
- Scoped PAT (UC-08); an MCP client.

**Main success flow:**

1. **Developer:** Configures git2-mcp with the URL, token and read-only flag (FR-87).
2. **Agent:** Calls a tool, for example `read_file` (FR-88).
3. **System:** Calls the REST API as the token's owner (UC-09); returns the result.

**Alternative flows:**

- **A1: Read-only (step 2):** Write tools refused without an API call (FR-89).

**Exception / error flows (if applicable):**

- **E1: API refuses or is unreachable (step 3):** A tool error (FR-90).

**Post-condition(s):**
- Changes are the token owner's.

## 5.1 General Data Model: add after Git core's part

<!-- CI -->
**CI entities (schema `ci_svc`).**

```mermaid
erDiagram
    REPOSITORY ||--o{ PIPELINE : "is built by"
    REPOSITORY ||--o{ SECRET : "has (repository scope)"
    INBOX_EVENT ||--o{ PIPELINE : starts
    PIPELINE ||--o{ JOB : has
    JOB |o--o| JOB : "retried as"
    RUNNER |o--o{ JOB : runs
    JOB ||--o{ JOB_LOG_CHUNK : "logs to"
    REGISTRATION_TOKEN |o--o| RUNNER : registers
    PIPELINE ||--o{ OUTBOX_EVENT : "is the subject of"
    REPOSITORY {
        uuid id PK "git_svc repository"
    }
    INBOX_EVENT {
        uuid event_id PK "a repeat changes nothing"
        text event_type "git.v1.RepositoryPushed"
        jsonb payload
        timestamptz processed_at "null until handled"
    }
    PIPELINE {
        uuid id PK "UUIDv7, time-ordered"
        uuid repository_id "REPOSITORY id, no database FK"
        text ref
        text commit_sha
        text trigger "push or manual"
        text status "pending to success, failed or canceled"
        text idempotency_key UK "one pipeline per event and ref"
    }
    JOB {
        uuid id PK
        uuid pipeline_id FK
        text stage
        text name "unique per pipeline and attempt"
        int attempt "1, then one more per retry"
        uuid retry_of FK "earlier attempt"
        jsonb spec "image, script, variables, timeout"
        text status "created, pending, running, then final"
        uuid runner_id FK "null until leased"
        timestamptz lease_expires_at "extended by heartbeats"
        text failure_reason
    }
    JOB_LOG_CHUNK {
        uuid job_id PK, FK
        bigint offset PK "byte position in the log"
        bytea data
    }
    RUNNER {
        uuid id PK
        text name
        text labels "array"
        text token_sha256 UK "hash of the runner token"
        boolean paused
        timestamptz last_seen_at "online while recent"
        jsonb health "last host report"
    }
    REGISTRATION_TOKEN {
        uuid id PK
        text token_sha256 UK
        timestamptz expires_at
        timestamptz used_at "set once"
        uuid runner_id "RUNNER id, no database FK"
    }
    SECRET {
        uuid id PK
        text scope "instance or repository"
        uuid scope_id "REPOSITORY id, or nil for the instance"
        text name "unique per scope"
        bytea ciphertext "AES-256-GCM"
        text key_id
    }
    OUTBOX_EVENT {
        bigint id PK "relay reading order"
        uuid event_id UK "consumers drop repeats"
        text aggregate_type "pipeline or job"
        uuid aggregate_id
        text event_type "for example ci.v1.PipelineFinished"
        jsonb payload "protobuf JSON"
        timestamptz published_at "null until delivered"
    }
```

- **PIPELINE, JOB:** one pipeline per pushed ref, one job row per attempt. Pending jobs are the queue; a runner leases one and keeps it with heartbeats (FR-51, FR-54, FR-60).
- **RUNNER, REGISTRATION_TOKEN, SECRET:** tokens are stored as hashes, and secrets as ciphertext whose key is outside the database (FR-66, NFR-06).
- **INBOX_EVENT, OUTBOX_EVENT:** incoming events are stored once per `event_id`; ours are written with the change (NFR-20). IDs from other schemas have no FK (NFR-31).

## 5.2 Important Data Considerations: add these rows and the line under the table

<!-- CI -->
| Interface or data exchange | Format or mechanism | Reason for choice | Validation or compatibility constraints |
|---|---|---|---|
| Repository → ci-svc | `.git2-ci.yml` (YAML, JSON schema) | Readable; editors check it | Errors name lines (FR-52) |
| git-svc → ci-svc | `EventSink` events; files and tar archives over `git.v1` | Shared contracts (NFR-28) | Repeats dropped; ≤ 256 MiB |
| ci-svc ↔ git2-runner | gRPC `ci.v1`, TLS, long poll | Runners only call out | Runner token; log offsets make retries safe |
| dash-api, admin-api ↔ ci-svc | gRPC `ci.v1`; events over `EventSink` | Typed contract | Callers check permissions |
| AI agent ↔ git2-mcp | MCP over stdio, then REST | Agents' standard (FR-87) | Read-only refused locally |

<!-- CI -->
**CI data exchange.** Build hosts need no open port; CI event consumers must drop repeats.

## 5.3.3 Level 2: add after Git core's part

<!-- CI -->
**Level 2 of process C — Run pipelines (CI).**

```mermaid
flowchart LR
    G["Host Git repositories<br/>(git-svc, G)"]
    DA["Review and browse<br/>(dash-api)"]
    AA["Administer<br/>(admin-api)"]
    RN["UT-07 CI runner"]
    OS["UT-08 Object storage"]

    C1(("C.1 Start<br/>pipelines"))
    C2(("C.2 Assign<br/>jobs"))
    C3(("C.3 Supply<br/>source"))
    C4(("C.4 Track<br/>jobs"))
    C5(("C.5 Serve<br/>pipelines"))
    C6(("C.6 Manage runners<br/>and secrets"))
    C7(("C.7 Deliver<br/>events"))
    C8(("C.8 Store artifacts<br/>(planned)"))

    D5[("D5 Pipelines and jobs")]
    D6[("D6 Job logs")]
    D7[("D7 Runners and tokens")]
    D8[("D8 CI secrets")]
    D9[("D9 CI event outbox")]

    G -->|"RepositoryPushed"| C1
    C1 -->|".git2-ci.yml request"| G
    G -->|".git2-ci.yml"| C1
    C1 -->|"pipeline and jobs"| D5
    C1 -->|"pipeline event"| D9

    RN -->|"job request"| C2
    D7 -->|"labels, paused"| C2
    D5 -->|"queued job"| C2
    D8 -->|"secrets"| C2
    C2 -->|"lease"| D5
    C2 -->|"job: image, script, variables"| RN

    RN -->|"source request"| C3
    C3 -->|"archive request"| G
    G -->|"commit archive"| C3
    C3 -->|"commit files"| RN

    RN -->|"status, heartbeat, log bytes"| C4
    C4 -->|"status, next stage"| D5
    C4 -->|"log"| D6
    C4 -->|"job and pipeline events"| D9
    C4 -->|"cancel flag"| RN

    DA -->|"list, log, cancel, retry"| C5
    D5 -->|"pipelines, jobs"| C5
    D6 -->|"log"| C5
    C5 -->|"cancel, new pipeline or attempt"| D5
    C5 -->|"pipelines, jobs, live log"| DA

    AA -->|"token, pause, remove, secret"| C6
    RN -->|"registration"| C6
    C6 -->|"runner, token hash"| D7
    C6 -->|"ciphertext"| D8
    C6 -->|"runner token"| RN
    C6 -->|"runners, secret names"| AA

    D9 -->|"pending events"| C7
    C7 -->|"PipelineFinished, JobFinished"| DA
    C7 -->|"published mark"| D9

    RN -.->|"artifact files"| C8
    C8 -.->|"files"| OS
    OS -.->|"artifact"| C5
```

Parent: Level 1 process C. Stores, after Git core's D1–D4: D5 `pipelines`, `jobs`, `inbox`; D6 `job_log_chunks`; D7 `runners`, `registration_tokens`; D8 `secrets`; D9 `outbox`.

| Subprocess | Does | Stores |
|---|---|---|
| C.1 | Turns pushes into pipelines (UC-21) | D5, D9 |
| C.2 | Leases jobs to runners (UC-21) | D5, D7, D8 |
| C.3 | Sends commit files (UC-21) | none |
| C.4 | Records status, logs, next stage (UC-21) | D5, D6, D9 |
| C.5 | Lists, streams, cancels, retries (UC-22) | D5, D6 |
| C.6 | Runners and secrets (UC-23) | D7, D8 |
| C.7 | Delivers CI events (FR-59) | D9 |
| C.8 | Artifacts *(planned, FR-57)* | none |

All Level 1 flows of C appear. git2-mcp calls the REST API like any client, so it is outside C.
