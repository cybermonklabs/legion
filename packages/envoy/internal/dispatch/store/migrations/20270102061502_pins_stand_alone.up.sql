-- 20270102061502_pins_stand_alone.up.sql: the items that a person pinned on an issue stand in pinned_items, and no longer
-- in dismissed.
--
-- A build that does not know the column reads and writes dismissed, so a trigger keeps both columns equal: the one that a
-- write changes goes into the other. It names both columns, so the key fill does not run it.
--
-- Locks: ACCESS EXCLUSIVE on user_issue_state until commit. It holds the marks of persons on issues, so the copy reads few
-- rows.
set local lock_timeout = '500ms';
alter table user_issue_state add column pinned_items jsonb not null default '[]';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (pinned_items) on public.user_issue_state to dispatch_reader;
  end if;
end
$$;

update user_issue_state set pinned_items = dismissed where dismissed <> '[]';

create function user_issue_state_pins_agree() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    if new.pinned_items = '[]' then
      new.pinned_items := new.dismissed;
    else
      new.dismissed := new.pinned_items;
    end if;
  elsif new.pinned_items is distinct from old.pinned_items then
    new.dismissed := new.pinned_items;
  else
    new.pinned_items := new.dismissed;
  end if;
  return new;
end
$$;
revoke all on function user_issue_state_pins_agree() from public;

create trigger user_issue_state_pins_agree
  before insert or update of dismissed, pinned_items on user_issue_state
  for each row execute function user_issue_state_pins_agree();
