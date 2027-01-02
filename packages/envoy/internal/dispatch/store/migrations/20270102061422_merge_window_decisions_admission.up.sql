-- The window's decision journal records, of each pull request, the kind of the admission the last
-- pass gave it at its head, or 'none' where the pass gave it none (mergewindow.JournalDecisions). A
-- reviewer who requests changes takes the admission away and leaves the verdict free, so the merge
-- bot compares the admission too before it trusts an evaluation that a later pass may have
-- superseded. A row written before this column, or by an earlier build, reads '', which no pass
-- writes: the merge bot does not trust it, and the repository's next judgement writes the column.
set local lock_timeout = '3s';
alter table merge_window_decisions add column admission text not null default '';
do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (admission) on public.merge_window_decisions to dispatch_reader;
    end if;
end $$;
