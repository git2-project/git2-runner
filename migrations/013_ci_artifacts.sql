-- ci-svc: job artifacts kept in the instance bucket (git2-runner #21, WBS-10.4)
-- One row per stored artifact of a job attempt. The bytes are in the bucket
-- under ci-svc's prefix, at object_key (relative to "ci/", never a URL), so
-- moving to another bucket is a copy and a setting.
--
-- Rows and objects can part ways, because snapshots hold the database but
-- not the bucket:
--   - A row outlives its object when the expiry sweep stops between deleting
--     the bytes and the row, or when a restore uses an empty or different
--     bucket. ci-svc then answers NOT_FOUND for it.
--   - An object outlives its row when it was written after the last
--     snapshot, when ci-svc stopped between writing the object and its row,
--     or when the job's row is deleted (ON DELETE CASCADE removes only the
--     row). The sweep never sees these; a bucket lifecycle rule on
--     ci/artifacts/ (365 days, git2-runner ADR 0011) removes them. Whoever
--     adds job deletion should delete the objects too.
--
-- The source of truth for this file is git2's migrations/. git2-runner
-- keeps an identical copy for its tests.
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
    CONSTRAINT artifacts_size_check CHECK (size_bytes >= 0),
    -- Lowercase hex, as ci-svc writes it.
    CONSTRAINT artifacts_sha256_check CHECK (sha256 ~ '^[0-9a-f]{64}$')
);

-- Lets the expiry sweep find what to delete without scanning the table.
CREATE INDEX IF NOT EXISTS artifacts_expires_at_idx
    ON ci_svc.artifacts (expires_at);
