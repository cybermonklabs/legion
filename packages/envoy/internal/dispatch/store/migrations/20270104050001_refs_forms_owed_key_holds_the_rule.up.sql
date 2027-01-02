-- refs_forms_owed holds one row for each text and rule. So a write of this release, which owes rule 1,
-- leaves what a later rule owes for the same text, and a build of that rule still finds it.
--
-- Each write of a text writes this table and waits behind this file's lock, so one try waits a quarter of a
-- second at most. The runner tries again after a pause.
set local lock_timeout = '250ms';
-- squawk-ignore ban-drop-constraint, adding-serial-primary-key-field
alter table public.refs_forms_owed
  drop constraint refs_forms_owed_pkey,
  add constraint refs_forms_owed_pkey primary key (kind, id, rule);
