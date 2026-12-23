alter table issues
    add column architect_authority_epoch bigint,
    add column architect_session_attempt uuid;
