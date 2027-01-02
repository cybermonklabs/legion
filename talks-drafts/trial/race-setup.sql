set client_min_messages = error;
set search_path = public;
drop table if exists race_log, race_roots, race_seen cascade;
insert into agent_sessions (id, project_key, placed_by_broker) values ('s0',null,true),('s1',null,true),('s2',null,true) on conflict do nothing;
update key_fills set done_at = now();
delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments;
create table race_log(n bigint generated always as identity primary key, root uuid not null, at timestamptz, who text not null);
create table race_seen(n bigint generated always as identity primary key, login text, reply uuid not null, who text not null);
insert into comments (id, author, body, direct_session_id, created_at)
select gen_random_uuid(), jsonb_build_object('kind','user','id','p'||p||'@x.dev'), 'root', 's'||(r % 3), clock_timestamp() - interval '1 hour'
from generate_series(1,2) p, generate_series(1,3) r;
create table race_roots as select row_number() over (order by id) as i, id, author ->> 'id' as login, direct_session_id as session_id from comments;
alter table race_roots add primary key (i);

create or replace function pick() returns race_roots language sql volatile as $f$ select * from race_roots where i = (select (1 + floor(random() * 6))::int) $f$;
create or replace function person_lock(login text, alone boolean) returns void language plpgsql as $f$
begin if alone then perform pg_advisory_xact_lock(1095914059, hashtext(login)); else perform pg_advisory_xact_lock_shared(1095914059, hashtext(login)); end if; end $f$;
create or replace function two_roots(r race_roots) returns uuid[] language sql volatile as $f$
  select array_agg(id order by random()) from (select id from race_roots where login = r.login order by random() limit 2) x $f$;
create or replace function lock_roots(ids uuid[]) returns void language plpgsql as $f$ begin perform 1 from comments where id = any(ids) order by id for update; end $f$;
create or replace function note(ids uuid[], t timestamptz, who text) returns void language sql as $f$ insert into race_log(root, at, who) select unnest(ids), t, who $f$;

-- older build: dismiss and restore. Dismissal holds the shared lock and the roots. Restore holds the lock alone and no root.
create or replace function older_dismiss() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[] := two_roots(r); t timestamptz; begin
  perform person_lock(r.login, false); perform lock_roots(ids); t := clock_timestamp();
  perform 1 from user_agent_comment_thread_dismissed where login = r.login and comment_id = any(ids) order by comment_id for no key update;
  insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) select x, r.login, t from unnest(ids) x order by x on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at;
  perform note(ids, t, 'older dismiss'); end $f$;
create or replace function older_restore() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[] := two_roots(r); gone uuid[]; begin
  perform person_lock(r.login, false);
  perform 1 from user_agent_comment_thread_dismissed where login = r.login and comment_id = any(ids) order by comment_id for no key update;
  with d as (delete from user_agent_comment_thread_dismissed where login = r.login and comment_id = any(ids) returning comment_id) select array_agg(comment_id) into gone from d;
  perform note(gone, null, 'older restore'); end $f$;
create or replace function unread_now(r race_roots, root uuid) returns table(id uuid, at timestamptz) language sql volatile as $f$
  select c.id, c.created_at from comments c where c.reply_to = root and c.author ->> 'kind' = 'session'
  and not exists (select from user_agent_reply_read l where l.login = r.login and l.reply_id = c.id) order by c.created_at, c.id $f$;
create or replace function older_read() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[]; begin
  perform person_lock(r.login, random() < 0.5);
  select array_agg(id) into ids from unread_now(r, r.id);
  insert into user_agent_reply_read (login, session_id, reply_id) select r.login, r.session_id, x from unnest(ids) x on conflict do nothing;
  insert into race_seen(login, reply, who) select r.login, x, 'older' from unnest(ids) x; end $f$;
-- newer build: the person's lock (race_mode), then the roots, then user_threads.
create table if not exists race_mode(alone boolean, roots boolean); delete from race_mode; insert into race_mode values (true, true);
create or replace function new_lock(login text, ids uuid[]) returns void language plpgsql as $f$ declare m race_mode; begin
  select * into m from race_mode; perform person_lock(login, m.alone); if m.roots then perform lock_roots(ids); end if; end $f$;
create or replace function reads_of(p_login text, p_roots uuid[], p_shown uuid[]) returns table(root_id uuid, session_id text, at timestamptz) language sql volatile as $f$
  with root as (
    select root.id, root.direct_session_id as session_id, held.read_through
    from comments root left join user_threads held on held.login = p_login and held.thread_id = root.id
    where root.id = any(p_roots) and root.direct_session_id is not null and root.reply_to is null
      and root.author->>'kind' = 'user' and lower(root.author->>'id') = p_login
  ), reply as (
    select root.id as root_id, root.session_id, reply.created_at,
           reply.author->>'id' = root.session_id as own,
           reply.id <> all(p_shown) and not exists (select from user_agent_reply_read l where l.login = p_login and l.reply_id = reply.id) as unseen
    from root join comments reply on reply.reply_to = root.id
    where reply.author->>'kind' = 'session' and reply.created_at > coalesce(root.read_through, '-infinity')
  ), walked as (
    select root_id, session_id, created_at, unseen, bool_or(unseen and own) over (partition by root_id order by created_at) as after_gap from reply
  )
  select root_id, session_id, max(created_at) from walked where not after_gap and not unseen group by root_id, session_id $f$;
create or replace function read_to(p_login text, p_roots uuid[], p_shown uuid[]) returns void language sql volatile as $f$
  insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through)
  select p_login, reads.root_id, 'comment', reads.session_id, reads.at from reads_of(p_login, p_roots, p_shown) reads order by reads.root_id
  on conflict (login, thread_id) do update set read_through = excluded.read_through where held.read_through < excluded.read_through $f$;
create or replace function newer_dismiss() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[] := two_roots(r); t timestamptz; begin
  perform new_lock(r.login, ids); t := clock_timestamp();
  insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at) select r.login, c.id, 'comment', c.direct_session_id, c.created_at, t from comments c where c.id = any(ids) order by c.id
  on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at where held.dismissed_at is null or held.dismissed_at < excluded.dismissed_at;
  perform note(ids, t, 'newer dismiss'); end $f$;
create or replace function newer_restore() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[] := two_roots(r); gone uuid[]; begin
  perform new_lock(r.login, ids);
  with d as (update user_threads set dismissed_at = null where login = r.login and thread_id = any(ids) and dismissed_at is not null returning thread_id) select array_agg(thread_id) into gone from d;
  perform note(gone, null, 'newer restore'); end $f$;
create or replace function newer_read() returns void language plpgsql as $f$ declare r race_roots := pick(); ids uuid[]; begin
  perform new_lock(r.login, array[r.id]);
  select array_agg(c.id) into ids from comments c where c.reply_to = r.id and c.author ->> 'kind' = 'session' and not exists (select from user_agent_reply_read l where l.login = r.login and l.reply_id = c.id)
    and c.created_at > coalesce((select read_through from user_threads where login = r.login and thread_id = r.id), '-infinity');
  perform read_to(r.login, array[r.id], coalesce(ids, '{}'));
  insert into race_seen(login, reply, who) select r.login, x, 'newer' from unnest(ids) x; end $f$;
-- an agent's reply, with a start before its commit, so that replies commit out of order
create or replace function agent_reply() returns void language plpgsql as $f$ declare r race_roots := pick(); t timestamptz := clock_timestamp(); begin
  if random() < 0.3 then perform pg_sleep(random() * 0.01); end if;
  insert into comments (author, body, direct_session_id, reply_to, created_at) values (jsonb_build_object('kind','session','id',r.session_id), 'reply', r.session_id, r.id, t);
  perform note(array[r.id], null, 'reply'); end $f$;
