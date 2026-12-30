-- replaces: 20261213070000_pull_request_window_checks_cause.up.sql sha256:16bec0434b1f423d10cc93aba25fcce57e88163a30db7c5541da5692ee3cafab
-- replaces: 20261213070000_pull_request_window_checks_cause.up.sql sha256:ceec174f0d54b6c344da64331ed4717b8cb3b32956a02f9d13b5d2e2d9f480c5
create sequence pull_request_window_checks_versions as bigint;

alter table pull_request_window_checks add column version bigint;

create function pull_request_window_checks_version() returns trigger language plpgsql as $$
begin
    new.version = nextval('pull_request_window_checks_versions');
    return new;
end;
$$;

create trigger pull_request_window_checks_version before insert or update on pull_request_window_checks
    for each row execute function pull_request_window_checks_version();

create function pull_request_window_checks_cause() returns trigger language plpgsql as $$
begin
    perform from pull_request_window_facts
    where repo = new.repo and number = new.number for update;
    update pull_request_window_facts f
    set unread_causes = f.unread_causes - ('checks@' || new.head_sha)
    where f.repo = new.repo and f.number = new.number
        and f.unread_causes ? ('checks@' || new.head_sha);
    return null;
end;
$$;

create constraint trigger pull_request_window_checks_cause_insert after insert on pull_request_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_window_checks_cause();
create constraint trigger pull_request_window_checks_cause_update after update of unread on pull_request_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_window_checks_cause();
