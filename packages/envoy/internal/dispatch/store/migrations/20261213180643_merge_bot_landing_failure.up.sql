-- A failed landing retains its reason while its accepted entries are removed.
alter table merge_bot_stagings add column landing_failure text not null default '';
