-- One discovery run over one event log. Results live in the tables below
-- and are written in a single transaction when the run succeeds.
CREATE TABLE discovery_runs (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    log_id      bigint      NOT NULL REFERENCES event_logs (id) ON DELETE CASCADE,
    status      text        NOT NULL DEFAULT 'queued'
                CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    error       text        NOT NULL DEFAULT '',
    case_count  integer     NOT NULL DEFAULT 0,
    event_count integer     NOT NULL DEFAULT 0,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);

CREATE INDEX discovery_runs_log_idx ON discovery_runs (log_id, id DESC);

-- In every results table, "position" keeps the order the engine produced
-- (1 = first), so reads return exactly what discovery computed.

CREATE TABLE dfg_edges (
    run_id         bigint           NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    position       integer          NOT NULL,
    from_activity  text             NOT NULL,
    to_activity    text             NOT NULL,
    count          integer          NOT NULL,
    avg_seconds    double precision NOT NULL,
    median_seconds double precision NOT NULL,
    PRIMARY KEY (run_id, from_activity, to_activity)
);

CREATE TABLE variants (
    run_id       bigint           NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    position     integer          NOT NULL,
    variant_hash text             NOT NULL,
    activities   text[]           NOT NULL,
    case_count   integer          NOT NULL,
    share        double precision NOT NULL,
    PRIMARY KEY (run_id, variant_hash)
);

CREATE TABLE step_stats (
    run_id             bigint           NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    position           integer          NOT NULL,
    activity           text             NOT NULL,
    occurrences        integer          NOT NULL,
    cases              integer          NOT NULL,
    repeat_occurrences integer          NOT NULL,
    rework_rate        double precision NOT NULL,
    avg_wait_seconds   double precision NOT NULL,
    p90_wait_seconds   double precision NOT NULL,
    wait_by_weekday    jsonb            NOT NULL,
    PRIMARY KEY (run_id, activity)
);

CREATE TABLE findings (
    run_id           bigint           NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    position         integer          NOT NULL,
    kind             text             NOT NULL,
    description      text             NOT NULL,
    affected_cases   integer          NOT NULL,
    applicable_cases integer          NOT NULL,
    share            double precision NOT NULL,
    sample_case_ids  text[]           NOT NULL,
    PRIMARY KEY (run_id, kind)
);

-- Share of cases containing an activity per range of a numeric attribute
-- (for example Finance approval per amount bucket).
CREATE TABLE attribute_patterns (
    run_id    bigint  NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    position  integer NOT NULL,
    attribute text    NOT NULL,
    activity  text    NOT NULL,
    buckets   jsonb   NOT NULL,
    PRIMARY KEY (run_id, attribute, activity)
);
