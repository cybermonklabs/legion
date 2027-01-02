-- 20270101045900_refs_forms_owed_rule.up.sql — refs_forms_owed says which rule owes each row, takes a
-- document's scope, and relays nothing.
--
-- rule: a build settles only the rows of a rule that it knows (refs.RefsFormsRule), so a row of a later
-- rule waits for a build that has that rule. The four relays did this work before, one table for each
-- rule: they copied each deleted row into a queue that the older build did not know. Each build that can
-- serve beside this one indexes a text by rule 1, the default, so nothing it settles is owed again.
--
-- scope: a document whose questions changed, so each text that can name one of them by its `#id` is read
-- again (refs.ScopeSources).
--
-- Each write of a text writes refs_forms_owed and waits behind this file's lock, so one try waits a quarter
-- of a second at most. The runner tries again after a pause. The files up to 20270101050009 run one after
-- the other, and a write can wait behind several of them, so these short waits add up.
set local lock_timeout = '250ms';
drop trigger refs_forms_owed_decisions_relay on refs_forms_owed;
drop trigger refs_forms_owed_store_relay on refs_forms_owed;
drop trigger refs_forms_owed_result_relay on refs_forms_owed;
drop trigger refs_forms_owed_one_source_relay on refs_forms_owed;
-- squawk-ignore ban-drop-function
drop function refs_decisions_forms_relay();
-- squawk-ignore ban-drop-function
drop function refs_store_forms_relay();
-- squawk-ignore ban-drop-function
drop function refs_result_forms_relay();
-- squawk-ignore ban-drop-function
drop function refs_one_source_relay();

alter table refs_forms_owed add column rule bigint not null default 1;
-- squawk-ignore ban-drop-constraint
alter table refs_forms_owed drop constraint refs_forms_owed_kind_check;
-- squawk-ignore constraint-missing-not-valid
alter table refs_forms_owed add constraint refs_forms_owed_kind_check
  check (kind in ('comment', 'ask', 'message', 'artifact', 'scope'));

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (rule) on public.refs_forms_owed to dispatch_reader;
  end if;
end
$$;
