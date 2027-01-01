-- 20270101023956_check_states_owed_close_input.up.sql: a mark of check_states_owed can name an input of the close check
-- that a write changed (store.OweCloseInputs). The check-states settler wakes the issue's refused close for such a mark.
-- A mark with no close_input owes the issue's check states alone, as before.
alter table check_states_owed add column close_input text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (close_input) on check_states_owed to dispatch_reader;
  end if;
end
$$;
