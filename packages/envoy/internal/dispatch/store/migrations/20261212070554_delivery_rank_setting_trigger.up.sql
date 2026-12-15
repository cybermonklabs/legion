set local lock_timeout = '500ms';

-- A project with no row reads priority_first, so an insert of priority_first, or a delete of it,
-- changes no setting. An insert's old and a delete's new read as null. No writer moves a row's
-- project_key, the table's primary key.
create function delivery_rank_setting_revision() returns trigger language plpgsql as $$
begin
  if coalesce(old.rank_order, 'priority_first') is distinct from coalesce(new.rank_order, 'priority_first') then
    perform delivery_rank_advance_project(coalesce(new.project_key, old.project_key));
  end if;
  return null;
end $$;

create trigger delivery_rank_setting_revision after insert or update or delete on project_rank_orders
  for each row execute function delivery_rank_setting_revision();
