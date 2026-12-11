-- 0091_artifacts_project_documents.up.sql
-- replaces: 0091_artifacts_project_documents.up.sql sha256:c76fbf221bc7b5c7defc0a0dd553212f33161f75cb375898bd03209475f3c469
-- A project's unlinked documents: the artifacts with neither an issue nor an agent conversation.
-- Settlement of a project document looks up the other documents of its project whose asks a copied
-- ask block may have come from, and the copies of an ask it retracts, on every settlement of a
-- document holding a block no ask of its own indexes (docs.ownerDocuments). Without this index each
-- such settlement scans artifacts; the issue branch already reads artifacts_issue_key. The index
-- predicate is the query's own, so the planner can use it.
--
-- The partial index `artifacts_project_documents` is on `artifacts (project_key)` where `issue_key`
-- and `session_id` are null. The answer and resolve routes use the same lookup for copies of the
-- ask they close (`docs.Service.SettleCopiesOf`). Building the index takes `SHARE` on
-- replaces: 0091_artifacts_project_documents.up.sql sha256:a8ed1837342302711ffed52bdf6220a26aed8e1fc3c912b392d905dfc366a7a0
-- `artifacts`; the migration refuses and rewrites no row.
create index artifacts_project_documents
  on artifacts (project_key)
  where issue_key is null and session_id is null;
