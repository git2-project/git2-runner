-- ci-svc: job artifacts kept in the instance bucket (git2-runner #21, WBS-10.4)
-- One row per stored artifact of a job attempt. The bytes are in the bucket
-- under ci-svc's prefix, at object_key (relative to "ci/", never a URL), so
-- moving to another bucket is a copy and a setting. A row may outlive its
-- object (expired, or written after the last snapshot): ci-svc then
-- answers NOT_FOUND. The source of truth for this file is git2's
-- migrations/. git2-runner keeps an identical copy for its tests.
CREATE TABLE IF NOT EXISTS ci_svc.artifacts (
    id          UUID        PRIMARY KEY,
    job_id      UUID        NOT NULL REFERENCES ci_svc.jobs (id) ON DELETE CASCADE,
    name        TEXT        NOT NULL,
    object_key  TEXT        NOT NULL,
    size_bytes  BIGINT      NOT NULL,
    sha256      TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    CONSTRAINT artifacts_job_name_key UNIQUE (job_id, name),
    CONSTRAINT artifacts_size_check CHECK (size_bytes >= 0)
);

-- Lets the expiry sweep find what to delete without scanning the table.
CREATE INDEX IF NOT EXISTS artifacts_expires_at_idx
    ON ci_svc.artifacts (expires_at);
