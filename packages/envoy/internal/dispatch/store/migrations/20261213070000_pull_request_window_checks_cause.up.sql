-- 20261213070000_pull_request_window_checks_cause.up.sql
--
-- A transaction's start time cannot tell whether its answer committed during a CI record read.
-- A sequence-backed write version lets that read compare under the checks row's lock instead.
-- Both builds name their columns, so the nullable column needs no backfill or default.
-- Every write, including the preceding build's, gets a fresh token; deleting and reinserting a
-- head's row cannot recreate a token a read captured.
--
-- Checks reasons stay on the facts row, also before a checks row exists. A clean answer clears
-- only its head's reason, so the preceding build's later mark cannot revive an earlier failure.
-- An insert may be uncommitted when a failed read writes its no-row reason. The clearing trigger
-- therefore runs at commit, locks the facts row in one statement, and removes the key in the next:
-- filtering for the key before waiting would miss an uncommitted reason and never take its lock.
-- Both settlements and failed reads lock checks before facts; a no-row read locks only facts.
-- Neither the mark nor the reason write moves updated_at.
--
-- Adding the nullable column takes ACCESS EXCLUSIVE on the checks table, bounded by the runner's
-- five-second lock_timeout. No existing row is read or rewritten.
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
