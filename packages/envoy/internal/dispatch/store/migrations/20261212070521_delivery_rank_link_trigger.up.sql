set local lock_timeout = '500ms';

-- A blocked_by link is an input of its dependent (issue_key) alone: the dependent's revision
-- advances when a link from it is added, removed or changed. The blocker's does not: a decision
-- that read the blocker and not the dependent goes stale on the dependent's new link through
-- the daemon's outside-blocker rule. An insert's old and a delete's new read as null. No Dispatch
-- writer updates a link; the update arm serves a writer in SQL.
create function delivery_rank_link_revision() returns trigger language plpgsql as $$
begin
  if (old.issue_key, old.kind, old.target_key) is not distinct from (new.issue_key, new.kind, new.target_key) then
    return null;
  end if;
  if old.kind = 'blocked_by' then
    perform delivery_rank_advance_issue(old.issue_key);
  end if;
  if new.kind = 'blocked_by' and (old.kind is distinct from 'blocked_by' or new.issue_key is distinct from old.issue_key) then
    perform delivery_rank_advance_issue(new.issue_key);
  end if;
  return null;
end $$;

create trigger delivery_rank_link_revision after insert or update or delete on issue_links
  for each row execute function delivery_rank_link_revision();
