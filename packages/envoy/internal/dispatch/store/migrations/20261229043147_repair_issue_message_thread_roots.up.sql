-- Fold marks left under intermediate issue messages into their real roots.
-- The trigger no longer creates such rows. Lock only the affected issue owners before reading
-- their marks again, so an older server's mark or reply can commit on either side of the repair.
-- Keep each person's latest read and reply. A newer reply from a branch still in the Inbox
-- supersedes a plain dismissal on another branch, while a mute survives any reply.
-- A merged version must differ from either old draw, including one already keyed to the root.
do $$
declare
  affected_issues text[];
begin
  select array_agg(distinct m.issue_key) into affected_issues
  from messages m
  where m.issue_key is not null and m.in_reply_to is not null
    and exists (
      select 1 from user_threads u
      where u.thread_id = m.id and u.issue_key = m.issue_key and u.kind = 'message'
      offset 0
    );
  if affected_issues is null then
    return;
  end if;

  perform public.owner_lock('exclusive', x'4f574e52'::integer,
    array(select 'issue:' || issue_key from unnest(affected_issues) as affected(issue_key)), 0, 0);

  with aliases as materialized (
    select m.id, m.issue_key, inbox_message_root(m.in_reply_to) as root_id
    from messages m
    where m.issue_key = any(affected_issues) and m.in_reply_to is not null
      and exists (
        select 1 from user_threads u
        where u.thread_id = m.id and u.issue_key = m.issue_key and u.kind = 'message'
        offset 0
      )
  ), moved as (
    delete from user_threads u
    using aliases a, messages root
    where u.thread_id = a.id and u.issue_key = a.issue_key and u.kind = 'message'
      and root.id = a.root_id and root.issue_key = a.issue_key
    returning u.login, u.issue_key, a.root_id, u.read_through, u.replied_at, u.last_reply_id,
              u.dismissed_at, u.version, u.muted
  ), destinations as (
    select distinct login, issue_key, root_id from moved
  ), marks as (
    select * from moved
    union all
    select u.login, u.issue_key, d.root_id, u.read_through, u.replied_at, u.last_reply_id,
           u.dismissed_at, u.version, u.muted
    from destinations d
    join user_threads u on u.login = d.login and u.thread_id = d.root_id
  ), merged as (
    select login, issue_key, root_id, max(read_through) as read_through,
           max(dismissed_at) filter (where muted) as muted_at,
           max(dismissed_at) as dismissed_at,
           max(replied_at) filter (where dismissed_at is null) as inbox_reply_at,
           max(version) + case when count(*) > 1 then 1 else 0 end as version
    from marks group by login, issue_key, root_id
  ), latest_replies as (
    select distinct on (login, issue_key, root_id) login, issue_key, root_id, replied_at, last_reply_id
    from marks
    order by login, issue_key, root_id, replied_at desc nulls last, last_reply_id desc nulls last
  )
  insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at,
                            last_reply_id, dismissed_at, version, muted)
  select m.login, m.root_id, 'message', i.project_key, i.key,
         case when m.muted_at is not null then greatest(m.read_through, r.replied_at) else m.read_through end,
         r.replied_at, r.last_reply_id,
         coalesce(m.muted_at, case when m.inbox_reply_at > m.dismissed_at then null else m.dismissed_at end),
         m.version, m.muted_at is not null
  from merged m join latest_replies r using (login, issue_key, root_id)
  join issues i on i.key = m.issue_key
  order by m.login, m.root_id
  on conflict (login, thread_id) do update set
    project_key = excluded.project_key,
    read_through = excluded.read_through,
    replied_at = excluded.replied_at,
    last_reply_id = excluded.last_reply_id,
    dismissed_at = excluded.dismissed_at,
    version = excluded.version,
    muted = excluded.muted;
end;
$$;
