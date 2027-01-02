-- 20270101210626_merge_window_not_read_since.up.sql
--
-- The time of the first merge-window pass that found the repository not read yet: no read of
-- GitHub renewed its read_at, or no read of its GitHub readiness facts listed every open pull
-- request (github_readiness_complete_at). The window gives way 15 minutes after it, and a pass that
-- finds the repository read clears it. Null while the repository is read.
--
-- Additive: the release before names its columns of merge_window_passes. A nullable column with no
-- default is a catalog change that rewrites no row.
--
-- Locks: ACCESS EXCLUSIVE on merge_window_passes, which each merge-window pass writes.
set local lock_timeout = '3s';

alter table public.merge_window_passes add column not_read_since timestamptz;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (not_read_since) on public.merge_window_passes to dispatch_reader;
    end if;
end $$;
