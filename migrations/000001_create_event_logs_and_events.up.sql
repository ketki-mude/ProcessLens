-- An event log is one uploaded dataset (for example, one export of an
-- invoice system). Every event belongs to exactly one log.
CREATE TABLE event_logs (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text        NOT NULL CHECK (name <> ''),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE events (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    log_id     bigint      NOT NULL REFERENCES event_logs (id) ON DELETE CASCADE,
    -- COLLATE "C": sort case IDs by plain byte order, independent of the
    -- server's locale, so ORDER BY case_id is predictable and uses the index.
    case_id    text        COLLATE "C" NOT NULL CHECK (case_id <> ''),
    activity   text        NOT NULL CHECK (activity <> ''),
    ts         timestamptz NOT NULL,
    resource   text        NOT NULL DEFAULT '',
    attributes jsonb       NOT NULL DEFAULT '{}'
);

-- Discovery reads one log's events case by case in time order.
CREATE INDEX events_log_case_ts_idx ON events (log_id, case_id, ts);
