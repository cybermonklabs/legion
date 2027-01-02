-- Keep the controller's status authority apart from its optional P0 grant.
-- Copy the live binding and the last daemon intent separately so a manual clear
-- stays cleared and a retry at the same revision still compares the same intent.
-- The table has at most one row per project. The previous image does not read
-- the added columns and can run without a schema rollback.
alter table project_controllers
  add column status_session text,
  add column published_status_session text;

update project_controllers
set status_session = session, published_status_session = published_session
where session is not null or published_session is not null;
