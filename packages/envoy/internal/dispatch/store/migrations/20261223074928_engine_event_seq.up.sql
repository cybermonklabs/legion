-- The engine log orders facts across all issues of one project. The row updated by the
-- trigger stays locked to commit, so an earlier global event id may take a later sequence.
CREATE TABLE project_event_seq (
    project text PRIMARY KEY REFERENCES projects(key) ON DELETE CASCADE,
    last bigint NOT NULL
);

ALTER TABLE events
    ADD COLUMN event_seq bigint,
    ADD COLUMN engine_project text,
    ADD COLUMN engine_payload jsonb,
    ADD COLUMN engine_issue_key text,
    ADD COLUMN architect_envelope boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT events_engine_only_has_no_legacy_owner CHECK (
        engine_issue_key IS NULL OR (
            engine_payload IS NOT NULL AND num_nonnulls(issue_key, artifact_id, project_key) = 0
        )
    ) NOT VALID;

CREATE FUNCTION assign_engine_event_seq() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    subject_issue text := coalesce(new.engine_issue_key, new.issue_key);
    issue_revision integer := new.seq;
    event_project text;
    event_identity jsonb;
BEGIN
    IF new.engine_issue_key IS NOT NULL THEN
        SELECT project_key, last_seq INTO STRICT event_project, issue_revision
        FROM issues WHERE key = subject_issue;
    ELSE
        event_project := coalesce(new.project_key, (select project_key from issues where key = subject_issue));
    END IF;
    IF new.engine_payload IS NOT NULL THEN
        new.engine_project := event_project;
        INSERT INTO project_event_seq (project, last) VALUES (event_project, 1)
        ON CONFLICT (project) DO UPDATE SET last = project_event_seq.last + 1
        RETURNING last INTO new.event_seq;
    END IF;

    -- Architect-only events have an owner sequence, not a place in the engine stream.
    event_identity := jsonb_build_object(
        'event_id', 'dispatch-' || new.id,
        'event_seq', coalesce(new.event_seq, new.seq),
        'type', new.type,
        'issue_key', subject_issue,
        'project', event_project,
        'revision', issue_revision,
        'committed_at', to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
    );
    IF new.engine_payload IS NOT NULL THEN
        new.engine_payload := new.engine_payload || event_identity;
    END IF;
    IF new.architect_envelope THEN
        new.payload := new.payload || event_identity;
    END IF;
    RETURN new;
END
$$;

CREATE TRIGGER assign_engine_event_seq BEFORE INSERT ON events
FOR EACH ROW WHEN (new.engine_payload IS NOT NULL OR new.architect_envelope)
EXECUTE FUNCTION assign_engine_event_seq();
