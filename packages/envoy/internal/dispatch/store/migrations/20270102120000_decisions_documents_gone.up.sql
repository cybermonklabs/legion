-- 20270102120000_decisions_documents_gone.up.sql: no program asks which documents hold an issue's decisions, or up to
-- which edit and version a document was retired.
--
-- decisions_documents() listed the decisions document of each issue. artifact_retirements.updates_through and
-- versions_through said up to where a document was retired, so that a later edit or version made it stand again. A
-- retired document takes no edit and no version, so its row alone says that it is retired, and no value is lost.
--
-- The release that stopped using them may run beside this migration, and no older release may.
--
-- No .down.sql: no release at or above the rollback floor reads or writes them.
set local lock_timeout = '1s';

-- squawk-ignore ban-drop-function
drop function public.decisions_documents();

alter table public.artifact_retirements
  -- RELEASE-OF-22930 stopped using artifact_retirements.updates_through.
  -- squawk-ignore ban-drop-column
  drop column updates_through,
  -- RELEASE-OF-22930 stopped using artifact_retirements.versions_through.
  -- squawk-ignore ban-drop-column
  drop column versions_through;
