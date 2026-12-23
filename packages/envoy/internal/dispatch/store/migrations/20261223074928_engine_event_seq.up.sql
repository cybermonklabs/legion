-- The engine log orders facts across all issues of one project. The row updated by the
-- trigger stays locked to commit, so an earlier global event id may take a later sequence.
CREATE TABLE project_event_seq (
    project text PRIMARY KEY REFERENCES projects(key) ON DELETE CASCADE,
    last bigint NOT NULL
);

ALTER TABLE events
    ADD COLUMN event_seq bigint,
    ADD COLUMN engine_project text,
    ADD COLUMN engine_payload jsonb;

CREATE FUNCTION assign_engine_event_seq() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    new.engine_project := coalesce(new.project_key, (select project_key from issues where key = new.issue_key));
    INSERT INTO project_event_seq (project, last) VALUES (new.engine_project, 1)
    ON CONFLICT (project) DO UPDATE SET last = project_event_seq.last + 1
    RETURNING last INTO new.event_seq;

    new.engine_payload := new.engine_payload || jsonb_build_object(
        'event_id', 'dispatch-' || new.id,
        'event_seq', new.event_seq,
        'type', new.type,
        'issue_key', new.issue_key,
        'project', new.engine_project,
        'revision', new.seq,
        'committed_at', to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
    );
    RETURN new;
END
$$;

CREATE TRIGGER assign_engine_event_seq BEFORE INSERT ON events
FOR EACH ROW WHEN (new.engine_payload IS NOT NULL) EXECUTE FUNCTION assign_engine_event_seq();
