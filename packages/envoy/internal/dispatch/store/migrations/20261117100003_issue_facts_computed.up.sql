-- replaces: 20261117100003_issue_facts_computed.up.sql sha256:f4643a7900da7f099483b0ad6b426103ea2ee63b0fd81b45f50d7f84c5d58fd8
-- replaces: 20261117100003_issue_facts_computed.up.sql sha256:0623ff5067c02fd06b9f490192e0ff56980d90ec3900010c631be1b8d7a3261e
-- replaces: 20261117100003_issue_facts_computed.up.sql sha256:9037d69ce9738ffd32363f541de252830c29a0da2321c795904bc5fc5568260e
create table issue_facts_computed (
    project_key text primary key,
    computed_at timestamptz not null,
    computed_rows integer not null,
    computed_build text
);
