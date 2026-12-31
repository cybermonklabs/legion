-- 20261231100060_direct_posts_fill.up.sql: the key fill and a release pass give the direct posts that are stored already their
-- keys.
--
-- key_fills gets the row direct_posts, unfinished, so that no build takes the key fill for done before that step has run.
-- A step that has ended passes by the rows that wait for a comment without a project. So the steps of comments and of each
-- table that takes keys from one begin again where such a comment stands. The key fill then waits until somebody lets it go
-- on, because nobody watches one that had ended.
--
-- moved_post_writers_copy holds one row. done says that no message, and no attempt of one, knows something about its writer
-- that its comment or its attempt lacks (store.CopyMovedPostWriters). It is false until the release that stores messages as
-- comments has copied them all. Whoever drops the message tables reads it first. No request reads it.
--
-- The release before reads neither the table nor the row. Rolling back past this file is an image rollback.
set local lock_timeout = '500ms';

create table moved_post_writers_copy (
  singleton boolean primary key default true check (singleton),
  done boolean not null default false
);
insert into moved_post_writers_copy default values;
alter table only "public"."moved_post_writers_copy" enable row level security;
create policy dispatch_row_security on "public"."moved_post_writers_copy" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."moved_post_writers_copy" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."moved_post_writers_copy" from dispatch_app;

insert into key_fills (table_name) values ('direct_posts') on conflict (table_name) do nothing;

do $$
begin
  if not exists (select from key_fills where done_at is not null)
    or not exists (select from comments where project_key is null and owner is null) then
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null
  where done_at is not null and table_name in (@@TABLES@@);
  update key_fill_control set paused = true;
end
$$;
