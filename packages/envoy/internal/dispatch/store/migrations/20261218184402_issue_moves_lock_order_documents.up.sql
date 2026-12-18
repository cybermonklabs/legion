-- 20261218184402_issue_moves_lock_order_documents.up.sql — a move of an issue to another project
-- takes the locks of the document tables it re-keys before it takes any issue row's lock.
--
-- A move cascades to the issue's documents (artifacts_issue_project_fkey, 20261218184332), whose
-- rows artifacts_rekey_children (20261218184400) re-keys, and each document table's key trigger
-- reads its document `for key share` (20261218184331): the shape of the issue-keyed tables, whose
-- locks issues_move_lock_order (20261217063012) takes first. No writer of these tables takes a
-- table lock that conflicts with ROW EXCLUSIVE today, as the issue_sessions fill does there, so this
-- closes no cycle that exists now; it holds the document tables to the order
-- store.TestAnIssueMoveLocksEveryTableAKeyTriggerLocksItsIssueFrom holds every key trigger's table
-- to, so a writer that comes to take such a lock meets a move at the table, before the move holds
-- an issue row. It takes the ROW EXCLUSIVE lock of artifacts and of each of its 25 tables, in one
-- fixed order; ROW EXCLUSIVE does not conflict with itself, so an ordinary write of any of them
-- waits for nothing here. It is a trigger of its own rather than a change to
-- dispatch_issue_move_lock_order, which another key slice can be changing at the same time.
--
-- This makes a function and a trigger. Making the trigger takes SHARE ROW EXCLUSIVE on issues for
-- its catalog write and reads no row. It rewrites and refuses no row, and the release before moves
-- no issue, so it fires for no statement of that release. Rollback is an image rollback; the
-- trigger stays.
create function public.dispatch_issue_move_lock_order_documents() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  lock table
    public.artifact_deletions,
    public.artifact_retirements,
    public.artifact_reviews,
    public.artifact_versions,
    public.artifacts,
    public.block_refs,
    public.decision_keeps,
    public.doc_ask_block_authors,
    public.doc_checkpoints,
    public.doc_closed_edit_sources,
    public.doc_conditional_edit_queue,
    public.doc_pending_authors,
    public.doc_retired_clients,
    public.doc_snapshots,
    public.doc_updates,
    public.document_block_texts,
    public.document_block_versions,
    public.document_blocks,
    public.document_edit_notices,
    public.document_indexed_versions,
    public.document_search,
    public.question_document_revisions,
    public.question_version_revisions,
    public.reference_excerpt_freshness,
    public.reference_excerpt_owed,
    public.user_document_reads
  in row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_issue_move_lock_order_documents() from public;
grant execute on function public.dispatch_issue_move_lock_order_documents() to dispatch_app;

create trigger issues_move_lock_order_documents before update of project_key on public.issues
	for each statement execute function public.dispatch_issue_move_lock_order_documents();
