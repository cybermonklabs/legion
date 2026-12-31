-- replaces: 20261230090303_workflow_task_carry_kept.up.sql sha256:24bb28097a4d589eb38f25867bc55cd20fe8bb40b220f6b94b8737b77ea7cb84
-- carry_kept marks a carry row that the gate keeps at a merge of the base while a check waits for
-- its decider (INFRA-4843, R41), only with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on. After a merge
-- of the base, a check that CI does not run holds no result at the new head until its decider
-- records a new result or a carry. The gate then records the carry of the producer's receipt, which
-- rests on its own proof, ends a joined approval recorded there, and keeps the row with no joined
-- scopes and not joined_withdrawn, so the merger still gets its task to decide while the protected
-- write waits. A failure leaves the row, as it leaves any carry with no joined scopes. A plan change
-- of its task ends a kept row that held a joined approval while its pull request is open
-- (joined_withdrawn, carry_kept false).
--
-- The read of an open pull request's carries (workflowstore taskPullEvidenceQuery) counts a row
-- that is not joined_withdrawn or is carry_kept. The release before this one neither reads nor
-- writes the column, so the two roll side by side (docs/site/src/content/docs/dispatch/server/
-- processes.md, "Two builds at once"): that release reads a kept row as a carry with no joined
-- approval. A withdrawal by that release leaves the mark, so this release counts the row as kept
-- until it reads the gate again; the check that caused the withdrawal holds the merger until then.
-- A plain add with a constant default is a catalog change that rewrites no row.
alter table workflow_task_carried_heads add column carry_kept boolean not null default false;

-- The read role reads it with the carry's other columns.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (carry_kept) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
end
$$;
