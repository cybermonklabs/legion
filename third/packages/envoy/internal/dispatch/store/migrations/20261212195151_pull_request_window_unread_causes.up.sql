-- replaces: 20261212195151_pull_request_window_unread_causes.up.sql sha256:c0ed34a516a04775b25578a3dce4e68c0d360d5d8d5fb314a872f427db78a8a0
-- replaces: 20261212195151_pull_request_window_unread_causes.up.sql sha256:cd2ad202c1d3e6e34b5b9acbc350d53367b519d1fc47c3656a1f63bc0a358d2a
alter table pull_request_window_facts
    add column unread_causes jsonb;

create function pull_request_window_unread_causes() returns trigger language plpgsql as $$
begin
    if new.unread_causes is not null
       and new.unread_causes is not distinct from old.unread_causes then
        new.unread_causes := old.unread_causes - array(
            select k from jsonb_object_keys(old.unread_causes) k
            where (k = any(old.unread)) <> (k = any(new.unread))
        );
    end if;
    return new;
end;
$$;

create trigger pull_request_window_unread_causes before update of unread on pull_request_window_facts
    for each row execute function pull_request_window_unread_causes();
