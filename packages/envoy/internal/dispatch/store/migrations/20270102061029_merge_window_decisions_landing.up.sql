-- The window's decision journal records, of each pull request, what the merge bot may land it on and
-- whether the window still waits for the conflict worker's answer for it (mergewindow.JournalDecisions).
-- Two passes that decide differently wrote the same head, verdict and conflict result before: a pull
-- request unread for another cause, a place under the queue cap given to another pull request, a
-- conflict answer found while the pull request stays unread. The merge bot compares these columns
-- too before it trusts an evaluation that a later pass may have superseded.
--
-- admission_decided_at is the decided_at of the last pass that wrote these columns. A writer of an
-- earlier build updates decided_at and leaves the columns as they were, so while the two differ the
-- merge bot reads every row's admission as unknown. A row written before this migration reads '',
-- which no pass writes.
set local lock_timeout = '3s';
alter table merge_window_decisions
    add column admission text not null default '',
    add column conflict_read_pending boolean not null default false;
alter table merge_window_decision_inputs add column admission_decided_at timestamptz;
do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (admission, conflict_read_pending) on public.merge_window_decisions to dispatch_reader;
        grant select (admission_decided_at) on public.merge_window_decision_inputs to dispatch_reader;
    end if;
end $$;
