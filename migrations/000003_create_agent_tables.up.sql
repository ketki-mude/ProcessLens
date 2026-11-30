-- pgvector lives in the shared public schema so every schema can use it.
CREATE EXTENSION IF NOT EXISTS vector SCHEMA public;

-- What the agent and people did, in order. The application only ever
-- inserts; the triggers below make the database refuse anything else.
CREATE TABLE audit_log (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at      timestamptz NOT NULL DEFAULT now(),
    actor   text        NOT NULL CHECK (actor <> ''),
    action  text        NOT NULL CHECK (action <> ''),
    details jsonb       NOT NULL DEFAULT '{}'
);

CREATE INDEX audit_log_at_idx ON audit_log (at);

CREATE FUNCTION reject_audit_log_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only: % is not allowed', TG_OP;
END;
$$;

CREATE TRIGGER audit_log_no_update_or_delete
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION reject_audit_log_change();

-- Row triggers don't fire for TRUNCATE, so it needs its own trigger.
CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION reject_audit_log_change();

-- A process spec written from a discovery run. Every edit adds a new
-- version; rows are never overwritten.
CREATE TABLE specs (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id     bigint      NOT NULL REFERENCES discovery_runs (id) ON DELETE CASCADE,
    version    integer     NOT NULL CHECK (version >= 1),
    content_md text        NOT NULL,
    status     text        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'approved')),
    created_by text        NOT NULL CHECK (created_by <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (run_id, version)
);

-- Pieces of one spec version with their embeddings, for search_spec.
-- The vector size (768) must match EMBED_DIM.
CREATE TABLE spec_chunks (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    spec_id   bigint      NOT NULL REFERENCES specs (id) ON DELETE CASCADE,
    position  integer     NOT NULL,
    content   text        NOT NULL,
    embedding vector(768) NOT NULL,
    UNIQUE (spec_id, position)
);

CREATE INDEX spec_chunks_embedding_idx ON spec_chunks USING hnsw (embedding vector_cosine_ops);

-- A change someone (usually the agent) proposes for one section of a
-- spec. It never touches specs; only a person can approve it.
CREATE TABLE spec_change_proposals (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    spec_id     bigint      NOT NULL REFERENCES specs (id) ON DELETE CASCADE,
    section     text        NOT NULL CHECK (section <> ''),
    change_md   text        NOT NULL,
    reason      text        NOT NULL DEFAULT '',
    proposed_by text        NOT NULL CHECK (proposed_by <> ''),
    status      text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    decided_by  text,
    decided_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
