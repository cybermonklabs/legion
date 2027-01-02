-- A text can be owed by more than one rule at a time: a build settles only the rows of a rule that it knows, so the row of a
-- later rule must not take the place of the row that this build reads.
--
-- Each write of a text writes refs_forms_owed and waits behind this file's lock, so one try waits a quarter of a second at
-- most, and the runner tries again. The table is a queue that is empty most of the time, so its new index takes no longer.
set local lock_timeout = '250ms';
alter table public.refs_forms_owed
  -- squawk-ignore ban-drop-constraint
  drop constraint refs_forms_owed_pkey,
  -- squawk-ignore adding-serial-primary-key-field
  add constraint refs_forms_owed_pkey primary key (kind, id, rule);
