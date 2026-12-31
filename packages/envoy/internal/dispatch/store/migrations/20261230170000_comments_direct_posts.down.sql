-- 20261230170000_comments_direct_posts.down.sql
--
-- The rollback an operator runs by hand, after those of 20261230170100, 20261230170002 and
-- 20261230170001, whose indexes read these columns. It adds comments_one_owner back as 0009 made
-- it, which reads every comment and refuses where one has no issue and no document: delete such a
-- post first. No code of this release writes one. It deletes this migration's version row, so the
-- next start of a build that holds the migration adds the columns again.
alter table comments add constraint comments_one_owner check ((issue_key is null) <> (artifact_id is null));
alter table comments drop constraint comments_one_owner_or_session;
alter table comments drop column broadcast_position;
alter table comments drop column broadcast_id;
alter table comments drop column direct_session_id;
delete from public.schema_migrations where version = 20261230170000;
