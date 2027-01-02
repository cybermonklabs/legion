-- 20270102043002_issue_links_to_graph.up.sql: each write of issue_links by the release before reaches the graph.
--
-- It waits for the commit, because the release before writes the rows first and then the event of the save, whose number
-- and writer the link takes. That event is the newest one that states the issue, and it has the time at which this
-- transaction began. A write without such an event has the system as its writer and the event 0. The link takes the time of
-- its row, and a link that ends takes the time of the transaction.
--
-- It compares the one link of the written row, as it stands at the commit, and not all links of the issue. A link that a
-- save takes off and puts back changes nothing in the graph, and a row that the copy of the release still holds is left to
-- that copy.
--
-- A write of this release comes from graph_tuples (20270102043001), so the two sides are equal here and nothing happens.
-- The release pass stated-links-copy brings the rows that stood before this trigger.
--
-- An update that changes only the time or the keys of a row does not start it.
--
-- Locks: SHARE ROW EXCLUSIVE on issue_links alone, for this short transaction, so a save waits and a read does not. A try
-- gives up after half a second, with nothing applied, and the runner tries again.
set local lock_timeout = '500ms';

create function public.issue_links_to_graph() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select 'issue', written.issue_key, 'needs', 'issue', written.target_key, coalesce(written.created_at, now()),
    coalesce(saved.actor, '{"kind": "system", "id": "issue-links"}'), coalesce(saved.id, 0), written.held
  from (
    select pair.issue_key, pair.target_key, held.created_at, held.issue_key is not null as held
    from (select old.issue_key, old.target_key where tg_op <> 'INSERT'
      union select new.issue_key, new.target_key where tg_op <> 'DELETE') pair
    left join public.issue_links held
      on held.issue_key = pair.issue_key and held.kind = 'blocked_by' and held.target_key = pair.target_key
    left join public.stated_links stated
      on stated.from_kind = 'issue' and stated.from_id = pair.issue_key and stated.kind = 'needs'
        and stated.to_kind = 'issue' and stated.to_id = pair.target_key
    where (held.issue_key is null) <> (stated.from_id is null)
  ) written
  left join lateral (
    select event.id, event.actor, event.created_at from public.events event
    where event.issue_key = written.issue_key and event.type in ('issue.created', 'issue.updated', 'issue.closed')
    order by event.seq desc limit 1
  ) saved on saved.created_at = now();
  return null;
end
$$;

revoke execute on function public.issue_links_to_graph() from public;

create constraint trigger issue_links_to_graph
  after insert or delete or update of issue_key, kind, target_key on public.issue_links
  deferrable initially deferred
  for each row execute function public.issue_links_to_graph();
