-- Keep each issue's close decision inputs and outcome together with the latest basis revision.
CREATE TABLE issue_close_basis (
    issue_key text PRIMARY KEY REFERENCES issues(key) ON DELETE CASCADE,
    basis_revision bigint NOT NULL,
    work_record_revision bigint NOT NULL,
    verification_version bigint,
    holds boolean NOT NULL,
    unmet jsonb NOT NULL
);
