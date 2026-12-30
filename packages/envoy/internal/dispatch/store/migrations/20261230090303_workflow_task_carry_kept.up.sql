-- carry_kept marks a carry row whose joined approval is withdrawn while the carry of its receipt
-- still stands (INFRA-4843, R41). After a merge of the base, a check that CI does not run holds no
-- result at the new head until its decider records a new result or a carry. When such a check
-- loses its result there after the joined approval, the gate withdraws the approval
-- (joined_withdrawn) but keeps the carry of the receipts, which rests on its own proof, so the
-- merger still gets its task to decide while the protected write waits. Every other withdrawal
-- (a failure, a plan change) clears it, and the carry counts for nothing.
--
-- The read of an open pull request's carries (workflowstore taskPullEvidenceQuery) counts a row
-- that is not joined_withdrawn or is carry_kept. The release before this one neither reads nor
-- writes the column, so the two roll side by side (docs/site/src/content/docs/dispatch/server/
-- processes.md, "Two builds at once"): that release reads a kept carry as withdrawn, which holds
-- its merger. A row that release writes and this one never marked keeps the default false. Its
-- withdrawals select only rows that are not joined_withdrawn, so a failure or a plan change it
-- handles leaves a row this release kept as it was, until a process of this release withdraws it
-- (for a failure, its next read of the gate at that head): in that time a reader of this release
-- still counts the carry, so the merger can launch while the gate fails the check and the
-- protected write waits, and a reader of that release does not, so the merger stays held. A plain
-- add with a constant default is a catalog change that rewrites no row.
alter table workflow_task_carried_heads add column carry_kept boolean not null default false;

-- The read role reads it with the carry's other columns.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (carry_kept) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
end
$$;
