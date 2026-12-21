-- 20261221045305_comments_direct_posts.down.sql
--
-- The rollback an operator runs by hand, after 20261221045307's and 20261221045306's. It adds
-- comments_one_owner back as 0009 made it, which reads every comment and refuses where one has no
-- issue and no document: delete such a post first. Dropping broadcast_id drops its foreign key with
-- it.
alter table comments add constraint comments_one_owner check ((issue_key is null) <> (artifact_id is null));
alter table comments drop constraint comments_one_owner_or_session;
alter table comments drop column carried_role;
alter table comments drop column broadcast_position;
alter table comments drop column broadcast_id;
alter table comments drop column direct_session_id;
