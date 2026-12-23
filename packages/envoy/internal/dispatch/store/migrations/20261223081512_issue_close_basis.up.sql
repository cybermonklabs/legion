-- Keep each issue's close decision inputs and outcome together with the latest basis revision.
CREATE TABLE issue_close_basis (
    issue_key text PRIMARY KEY REFERENCES issues(key) ON DELETE CASCADE,
    basis_revision bigint NOT NULL,
    work_record_revision bigint NOT NULL,
    verification_version bigint,
    holds boolean NOT NULL,
    unmet jsonb NOT NULL
);

-- Both projections must agree on identity. Run after assign_engine_event_seq.
CREATE FUNCTION attach_architect_event_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF new.engine_payload IS NOT NULL THEN
        new.payload := (new.engine_payload - 'payload') || new.payload;
    ELSE
        new.payload := (new.payload - '_engine_architect_only') || jsonb_build_object(
            'event_id', 'dispatch-' || new.id,
            'event_seq', new.seq,
            'type', new.type,
            'issue_key', new.issue_key,
            'project', (select project_key from issues where key = new.issue_key),
            'revision', new.seq,
            'committed_at', to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
        );
    END IF;
    RETURN new;
END
$$;

CREATE TRIGGER attach_architect_event_identity BEFORE INSERT ON events
FOR EACH ROW WHEN ((new.engine_payload IS NOT NULL AND new.payload ? 'payload') OR new.payload ? '_engine_architect_only')
EXECUTE FUNCTION attach_architect_event_identity();
