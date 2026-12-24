-- An acknowledgement is valid only for the claim and parent the source architect held.
create table work_handover_acknowledgements (
    issue_key text not null references issues(key) on delete cascade,
    receiving_parent text not null references issues(key) on delete cascade,
    previous_parent text,
    custodian_session text not null,
    claimed_at timestamptz not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    primary key (issue_key, receiving_parent)
);
