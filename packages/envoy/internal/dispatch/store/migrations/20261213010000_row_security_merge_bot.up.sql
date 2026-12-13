-- The report inputs follow their repository, as the merge window's inputs do. The
-- complete-reader admission belongs to the HTTP handlers; these policies also guard
-- every direct request-role read. Only the bot and evaluator use the bookkeeping.
--
-- Policies are not forced: the owner, older builds and read logins keep their access.
-- These catalog changes rewrite no rows. The runner bounds every lock wait and retries
-- a lock timeout. An image rollback needs no schema rollback.
alter table public.merge_bot_groups enable row level security;
create policy viewer on public.merge_bot_groups for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_groups.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_groups.repo));

alter table public.merge_bot_outcomes enable row level security;
create policy viewer on public.merge_bot_outcomes for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_outcomes.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_outcomes.repo));

alter table public.merge_bot_queue_reads enable row level security;
create policy viewer on public.merge_bot_queue_reads for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_queue_reads.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_queue_reads.repo));

alter table public.merge_bot_run_causes enable row level security;
create policy viewer on public.merge_bot_run_causes for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_run_causes.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_bot_run_causes.repo));

-- The role's default privileges cover new tables and standalone sequences too.
revoke all on table public.merge_bot_judgements, public.merge_bot_outcome_claims from dispatch_app;
revoke all on sequence public.merge_window_judgements from dispatch_app;

-- The queue-entry reader keeps the JSON containment and partial indexes through
-- owner-run candidate lookups, like the merge window's head lookup. Each applies
-- the table's existing repository rule and returns primary keys alone. The caller
-- re-reads the keys under row security; no JSON, rank or issue detail leaves either.
-- Both functions are stable and write no table, so PUBLIC retains EXECUTE as for
-- the other read-only owner lookups. The role's existing grants cover all N tables,
-- including server_process_mergeable_barriers, and the four R-repo tables above.
create function public.dispatch_merge_bot_queue_head_reads(repository text, pull_number integer, head text)
returns table (repo text, read_at timestamptz)
language sql stable security definer set search_path = pg_catalog, public
as $$
    select q.repo, q.read_at from public.merge_bot_queue_reads q
    where q.repo = $1 and q.groups @> jsonb_build_array(jsonb_build_object(
        'entries', jsonb_build_array(jsonb_build_object('number', $2::integer, 'head', $3::text))))
        and ((select public.dispatch_caller_reads_every_row()) or public.dispatch_repo_visible(q.repo))
$$;

create function public.dispatch_merge_bot_queue_unnamed_reads(repository text)
returns table (repo text, read_at timestamptz)
language sql stable security definer set search_path = pg_catalog, public
as $$
    select q.repo, q.read_at from public.merge_bot_queue_reads q
    where q.repo = $1
        and jsonb_path_exists(q.groups, '$[*].entries[*] ? (!exists(@.number) || @.number == null || @.number == 0 || !exists(@.head) || @.head == null || @.head == "")')
        and ((select public.dispatch_caller_reads_every_row()) or public.dispatch_repo_visible(q.repo))
$$;
