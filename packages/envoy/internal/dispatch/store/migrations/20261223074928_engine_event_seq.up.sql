-- A project cursor stays locked to commit, so engine replay follows commit order, not event ID.
CREATE TABLE project_event_seq (
    project text PRIMARY KEY REFERENCES projects(key) ON DELETE CASCADE,
    last bigint NOT NULL
);

-- Only owner projections refer to the ordinary event log. Internal facts use a separate ID namespace.
CREATE TABLE engine_events (
    event_id text PRIMARY KEY,
    owner_event_id bigint UNIQUE REFERENCES events(id) ON DELETE CASCADE,
    project text NOT NULL REFERENCES project_event_seq(project) ON DELETE CASCADE,
    issue_key text,
    event_seq bigint NOT NULL,
    type text NOT NULL,
    payload jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    published_at timestamptz,
    next_attempt_at timestamptz,
    publish_error text,
    attempt_count bigint NOT NULL DEFAULT 0,
    CONSTRAINT engine_events_owner_check CHECK (owner_event_id IS NOT NULL OR issue_key IS NOT NULL),
    CONSTRAINT engine_events_event_seq_check CHECK (event_seq > 0)
);

CREATE INDEX engine_events_pending ON engine_events (project, event_seq)
WHERE published_at IS NULL;

CREATE SEQUENCE engine_internal_event_id_seq;
ALTER SEQUENCE engine_internal_event_id_seq OWNED BY engine_events.event_id;

-- Build the common identity once. An architect-only envelope takes the ordinary owner sequence.
CREATE FUNCTION record_engine_event(
    owner_id bigint, subject_issue text, owner_project text, owner_revision integer,
    event_type text, body jsonb
) RETURNS jsonb LANGUAGE plpgsql AS $$
DECLARE
    event_project text := owner_project;
    issue_revision integer := owner_revision;
    engine_seq bigint;
    event_key text;
    event_at timestamptz;
    identity jsonb;
BEGIN
    IF subject_issue IS NOT NULL THEN
        SELECT i.project_key, coalesce(owner_revision, i.last_seq)
        INTO STRICT event_project, issue_revision FROM issues i WHERE i.key = subject_issue;
    END IF;
    IF body IS NOT NULL THEN
        INSERT INTO project_event_seq (project, last) VALUES (event_project, 1)
        ON CONFLICT (project) DO UPDATE SET last = project_event_seq.last + 1
        RETURNING last INTO engine_seq;
    END IF;
    IF owner_id IS NOT NULL THEN
        event_key := 'dispatch-' || owner_id;
    ELSE
        event_key := 'dispatch-' || (9223372036854775807::numeric + nextval('engine_internal_event_id_seq'));
    END IF;
    event_at := clock_timestamp();
    identity := jsonb_build_object(
        'event_id', event_key,
        'event_seq', coalesce(engine_seq, issue_revision),
        'type', event_type,
        'issue_key', subject_issue,
        'project', event_project,
        'revision', issue_revision,
        'committed_at', to_char(event_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
    );
    IF body IS NOT NULL THEN
        INSERT INTO engine_events (event_id, owner_event_id, project, issue_key, event_seq, type, payload, created_at)
        VALUES (event_key, owner_id, event_project, subject_issue, engine_seq, event_type, body || identity, event_at);
        PERFORM pg_notify('dispatch_engine_events', '');
    END IF;
    RETURN identity;
END
$$;
