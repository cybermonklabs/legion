-- Keep each issue's close decision inputs and outcome together with the latest basis revision.
CREATE TABLE issue_close_basis (
    issue_key text PRIMARY KEY REFERENCES issues(key) ON DELETE CASCADE,
    basis_revision bigint NOT NULL,
    work_record_revision bigint NOT NULL,
    verification_version bigint NOT NULL,
    holds boolean NOT NULL,
    unmet jsonb NOT NULL
);

-- Both projections must agree on identity. Run after assign_engine_event_seq.
CREATE FUNCTION attach_architect_event_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    new.payload := (new.engine_payload - 'payload') || new.payload;
    RETURN new;
END
$$;

CREATE TRIGGER attach_architect_event_identity BEFORE INSERT ON events
FOR EACH ROW WHEN (new.engine_payload IS NOT NULL AND new.payload ? 'payload')
EXECUTE FUNCTION attach_architect_event_identity();
