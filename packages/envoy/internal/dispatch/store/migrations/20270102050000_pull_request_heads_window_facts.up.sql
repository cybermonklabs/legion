-- The row of a pull request in pull_request_heads gets the facts that only the merge window or the merge bot's claims hold:
-- the commit at which the window saw it closed, and the issue that its text names, with the commit and the event of that
-- text. 20270102050001 to 20270102050012 fill the columns and keep them equal to the old places, which the release before
-- this one goes on to read and write. A rollback to that release needs no step.
--
-- named_issue_key is '' where the text names no issue, and null where nobody has read the text.
set local lock_timeout = '1s';
alter table public.pull_request_heads
    add column closed_seen_head_sha text,
    add column named_issue_key text,
    add column named_issue_head_sha text,
    add column named_issue_event_at timestamptz,
    add constraint pull_request_heads_named_issue_key_check check (octet_length(named_issue_key) <= 21) not valid;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (closed_seen_head_sha, named_issue_key, named_issue_head_sha, named_issue_event_at) on public.pull_request_heads to dispatch_reader;
    end if;
end
$$;
