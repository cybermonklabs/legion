-- 20261231100100_direct_posts_fill.up.sql: the key fill and a release pass give the direct posts that are stored already their
-- keys.
--
-- key_fills gets the row direct_posts, unfinished, so that no build takes the key fill for done before that step has run.
-- A step that has ended never comes back to a direct post that is stored already. So the step of comments begins again where
-- such a post stands, and a comment that gets its first keys passes them on to the rows below it. The steps of the tables
-- that copy keys from a comment, which no change of the comment stamps again, begin again too, with the two steps for the
-- errors of attempts. The steps of direct posts find the events and the kept answers by the comment. The key fill then waits
-- until somebody lets it go on, because nobody watches one that had ended.
--
-- moved_post_writers_copy holds one row, which store.CopyMovedPostWriters writes. caught_up says that no message, and no
-- attempt of one, knows something about its writer that its comment or its attempt lacks. The step direct_posts reads it.
-- done says that, and that every message has its comment. It is false until the release that stores messages as comments has
-- copied them all. Whoever drops the message tables reads it first. No request reads the row.
--
-- The release before reads neither the table nor the row. Rolling back past this file is an image rollback.
set local lock_timeout = '500ms';

create table moved_post_writers_copy (
  singleton boolean primary key default true check (singleton),
  caught_up boolean not null default false,
  done boolean not null default false
);
insert into moved_post_writers_copy default values;
alter table only "public"."moved_post_writers_copy" enable row level security;
create policy dispatch_row_security on "public"."moved_post_writers_copy" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."moved_post_writers_copy" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."moved_post_writers_copy" from dispatch_app;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, caught_up, done) on public.moved_post_writers_copy to dispatch_reader;
  end if;
end
$$;

insert into key_fills (table_name) values ('direct_posts') on conflict (table_name) do nothing;

do $$
begin
  if not exists (select from key_fills where done_at is not null)
    or not exists (select from comments where direct_session_id is not null and project_key is null and owner is null) then
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null
  where done_at is not null and table_name in ('comment_deliveries', 'comment_deliveries_error_author', 'comment_deliveries_error_receipts', 'comments', 'delivery_intents', 'post_body_history', 'request_keys');
  update key_fill_control set paused = true;
end
$$;
