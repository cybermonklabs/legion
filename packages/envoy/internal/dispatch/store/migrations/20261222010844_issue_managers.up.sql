-- Keep the authority that a takeover transfers separate from the issue's parent link.
create table issue_managers (
    issue_key text primary key references issues(key) on delete cascade,
    tree text not null,
    authority_parent text,
    revision bigint not null check (revision > 0),
    operation uuid not null,
    replaced_sessions text[] not null default '{}'
);

create index issue_managers_operation on issue_managers (operation);

-- Earlier servers can move a parent too. Keep its authority link current without
-- discarding the revision or receipt needed by a later takeover.
create function move_issue_authority_parent() returns trigger language plpgsql as $$
begin
    update issue_managers set authority_parent = new.parent_key where issue_key = new.key;
    return null;
end;
$$;

create trigger move_issue_authority_parent
    after update of parent_key on issues
    for each row when (old.parent_key is distinct from new.parent_key)
    execute function move_issue_authority_parent();
