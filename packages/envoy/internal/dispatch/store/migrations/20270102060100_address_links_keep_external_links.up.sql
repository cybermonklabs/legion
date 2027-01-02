-- 20270102060100_address_links_keep_external_links.up.sql: each has_address link that is added or ended in the graph changes
-- issue_external_links too, at once. So the release before reads the addresses that this one writes.
--
-- The name of the trigger begins with an a, because triggers run in the order of their names, and this one must run before the one
-- that writes stated_links. Then two saves of one address meet first in issue_external_links, whichever build runs each of them.
-- In the other order, two builds wait for each other, and PostgreSQL ends one save as a deadlock.
--
-- So while this trigger stands, an address that another issue holds is refused by issue_external_links_url.
--
-- kind is what the release before answers for the address. This release reads it from the address itself (model.ExternalLinkAt), and
-- the trigger writes the same word.
set local lock_timeout = '500ms';

create function public.address_links_keep_external_links() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  named text := (regexp_match(new.to_id,
    '^https?://github\.com/[a-z0-9][a-z0-9_-]{0,38}/(?!\.{1,2}/)[a-z0-9._-]+/(issues|pull)/[1-9][0-9]*/?(?:[?#]|$)', 'i'))[1];
begin
  if new.asserted then
    insert into public.issue_external_links (issue_key, url, kind)
    values (new.from_id, new.to_id, case lower(named) when 'pull' then 'github_pr' when 'issues' then 'github_issue' else 'url' end)
    on conflict (issue_key, url) do nothing;
  else
    delete from public.issue_external_links where issue_key = new.from_id and url = new.to_id;
  end if;
  return null;
end
$$;
revoke execute on function public.address_links_keep_external_links() from public;

create trigger address_links_keep_external_links
  after insert on public.graph_tuples
  for each row when (new.from_kind = 'issue' and new.kind = 'has_address' and new.to_kind = 'url')
  execute function public.address_links_keep_external_links();
