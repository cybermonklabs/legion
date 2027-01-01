-- 20270101052003_artifacts_decisions_role_cleared.up.sql
--
-- A document of the role decisions at the slug decisions-md loses the role, which artifacts_role_check (20270101052004) no
-- longer admits. Each read that looks for an issue's decisions document takes one at that slug with no role
-- (decisions_documents, refs.DecisionsDocumentShape), so the document stays what it was, and a start of the release
-- converts it. Production held no such document of 519,702 on 1 January 2027, and no build that can serve beside this one
-- writes the role.
--
-- Its own migration, since an update of artifacts leaves deferred triggers to its commit, and no ALTER TABLE runs on a
-- table with those pending.
--
-- Locks: ROW EXCLUSIVE on artifacts, which no read and no write waits on, and each row it changes.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

update public.artifacts set role = null where role = 'decisions' and slug = 'decisions-md';
