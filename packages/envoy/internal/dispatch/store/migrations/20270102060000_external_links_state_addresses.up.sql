-- 20270102060000_external_links_state_addresses.up.sql: what a build writes into issue_external_links becomes a has_address link of
-- the graph, from the issue to the address.
--
-- The release before deletes all addresses of an issue at each save and adds them again. So the trigger waits for the commit, and
-- appends only what is different then. A save that changed no address appends nothing.
--
-- The link takes its writer and its number from the event of that save. The event stands in the same transaction, and its time is
-- the one at which the transaction began. A write without such an event is the system's.
--
-- The next file carries the other direction. Both triggers go with the table.
set local lock_timeout = '500ms';

create function public.issue_external_links_state_address() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select 'issue', written.issue_key, 'has_address', 'url', written.url, now(),
    coalesce(save.actor, '{"kind": "system", "id": "dispatch"}'), coalesce(save.id, 0), written.held
  from (
    select changed.issue_key, changed.url,
      exists (select from public.issue_external_links l where l.issue_key = changed.issue_key and l.url = changed.url) as held
    from (values (old.issue_key, old.url), (new.issue_key, new.url)) changed (issue_key, url)
    where changed.issue_key is not null
    group by changed.issue_key, changed.url
  ) written
  left join lateral (
    select e.id, e.actor from public.events e
    where e.issue_key = written.issue_key and e.type in ('issue.created', 'issue.updated', 'issue.closed')
      and e.created_at = now() and e.payload -> 'changed' ? 'external_links'
    order by e.seq desc limit 1
  ) save on true
  where written.held <> exists (
    select from public.stated_links s
    where s.from_kind = 'issue' and s.from_id = written.issue_key and s.kind = 'has_address' and s.to_kind = 'url' and s.to_id = written.url
  );
  return null;
end
$$;
revoke execute on function public.issue_external_links_state_address() from public;

create constraint trigger issue_external_links_state_address
  after insert or delete or update of issue_key, url on public.issue_external_links
  deferrable initially deferred
  for each row execute function public.issue_external_links_state_address();
