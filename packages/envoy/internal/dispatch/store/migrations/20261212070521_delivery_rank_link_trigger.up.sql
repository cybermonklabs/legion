set local lock_timeout = '500ms';

create function delivery_rank_link_revision() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' then
    if (old.issue_key, old.kind, old.target_key) is not distinct from (new.issue_key, new.kind, new.target_key) then
      return new;
    end if;
    if old.kind = 'blocked_by' then
      update issues set rank_revision = rank_revision + 1 where key = old.issue_key;
    end if;
    if new.kind = 'blocked_by' and (old.kind <> 'blocked_by' or new.issue_key <> old.issue_key) then
      update issues set rank_revision = rank_revision + 1 where key = new.issue_key;
    end if;
    return new;
  end if;
  if tg_op = 'DELETE' then
    if old.kind = 'blocked_by' then
      update issues set rank_revision = rank_revision + 1 where key = old.issue_key;
    end if;
    return old;
  end if;
  if new.kind = 'blocked_by' then
    update issues set rank_revision = rank_revision + 1 where key = new.issue_key;
  end if;
  return new;
end $$;

create trigger delivery_rank_link_revision after insert or update or delete on issue_links
  for each row execute function delivery_rank_link_revision();
