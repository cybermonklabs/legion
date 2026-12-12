set local lock_timeout = '500ms';

create function delivery_rank_setting_revision() returns trigger language plpgsql as $$
declare
  previous text := 'priority_first';
  current_setting text := 'priority_first';
  owner_key text;
begin
  if tg_op = 'UPDATE' and old.project_key is distinct from new.project_key then
    if coalesce(old.rank_order, 'priority_first') <> 'priority_first' then
      insert into delivery_rank_project_revisions (project_key, revision) values (old.project_key, 1)
      on conflict (project_key) do update set revision = delivery_rank_project_revisions.revision + 1;
    end if;
    if coalesce(new.rank_order, 'priority_first') <> 'priority_first' then
      insert into delivery_rank_project_revisions (project_key, revision) values (new.project_key, 1)
      on conflict (project_key) do update set revision = delivery_rank_project_revisions.revision + 1;
    end if;
    return new;
  end if;
  if tg_op <> 'INSERT' then
    previous := coalesce(old.rank_order, 'priority_first');
    owner_key := old.project_key;
  end if;
  if tg_op <> 'DELETE' then
    current_setting := coalesce(new.rank_order, 'priority_first');
    owner_key := new.project_key;
  end if;
  if previous is distinct from current_setting then
    insert into delivery_rank_project_revisions (project_key, revision) values (owner_key, 1)
    on conflict (project_key) do update set revision = delivery_rank_project_revisions.revision + 1;
  end if;
  return coalesce(new, old);
end $$;

create trigger delivery_rank_setting_revision after insert or update or delete on project_rank_orders
  for each row execute function delivery_rank_setting_revision();
