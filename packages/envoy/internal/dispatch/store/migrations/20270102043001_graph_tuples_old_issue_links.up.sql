-- 20270102043001_graph_tuples_old_issue_links.up.sql: a wait of an issue that stands in the graph stands in issue_links too.
--
-- This release keeps an issue that waits for an issue as the link needs of graph_tuples, and reads it from stated_links.
-- The release before serves beside it during a rollout, and after a rollback, and it reads and writes issue_links alone.
-- So this trigger carries each row of graph_tuples into issue_links at once, and that of 20270102043002 carries each write
-- of issue_links into graph_tuples. Each does nothing where the other side holds the change already, so neither starts the
-- other a second time.
--
-- Three functions of the database still read issue_links in both releases: issue_blocker_deliveries,
-- delivery_rank_order_projects and delivery_rank_queue_inputs. The release before calls them in the transaction that wrote
-- the table, before its commit brings the write to the graph. A write of this release reaches the table at once, so they
-- answer right in both.
--
-- The name sorts before stated_links_keep, and triggers run in the order of their names. A save of the release before holds
-- its row of issue_links when its commit writes stated_links, so a save of this release takes the two in that order too.
--
-- Locks: SHARE ROW EXCLUSIVE on graph_tuples alone, for this short transaction. A try gives up after half a second, with
-- nothing applied, and the runner tries again. The function comes first, so that the table is not locked while it is made.
set local lock_timeout = '500ms';

create function public.graph_link_old_issue_links() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.asserted then
    insert into public.issue_links (issue_key, kind, target_key, created_at)
    values (new.from_id, 'blocked_by', new.to_id, new.at)
    on conflict (issue_key, kind, target_key) do nothing;
  else
    delete from public.issue_links held
    where held.issue_key = new.from_id and held.kind = 'blocked_by' and held.target_key = new.to_id;
  end if;
  return null;
end
$$;

revoke execute on function public.graph_link_old_issue_links() from public;

create trigger graph_link_old_issue_links
  after insert on public.graph_tuples
  for each row
  when (new.from_kind = 'issue' and new.kind = 'needs' and new.to_kind = 'issue')
  execute function public.graph_link_old_issue_links();
