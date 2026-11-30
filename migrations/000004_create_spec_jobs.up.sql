-- Status of writing the spec for a discovery run. The API inserts a
-- "queued" row when it puts a job on the Redis stream; the Python worker
-- moves it to running, then succeeded (with the spec) or failed.
CREATE TABLE spec_jobs (
    run_id     bigint      PRIMARY KEY REFERENCES discovery_runs (id) ON DELETE CASCADE,
    status     text        NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    error      text        NOT NULL DEFAULT '',
    spec_id    bigint      REFERENCES specs (id) ON DELETE SET NULL,
    attempts   integer     NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
