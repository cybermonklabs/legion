-- Why GitHub gives the words of a pull request to nobody: item_refusal is 'refused', 'not_found', 'not_installed' or
-- 'commits_cut_off', and item_refused_at is when it last said so.
-- The reason holds only while item_claims_gone_since is set and not later than item_refused_at. The release before, and
-- settle_pull_request_item_claim_marks, set item_claims_gone_since and clear it alone, so a reason that this pair leaves out
-- belongs to a refusal that is over, or is not known.
-- Two nullable columns without a default rewrite no row, under ACCESS EXCLUSIVE on this one table for milliseconds.
-- An image rollback leaves them in place; no down migration is needed.
set local lock_timeout = '3s';
alter table public.pull_request_items
    add column item_refusal text,
    add column item_refused_at timestamptz;
do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (item_refusal, item_refused_at) on public.pull_request_items to dispatch_reader;
    end if;
end
$$;
