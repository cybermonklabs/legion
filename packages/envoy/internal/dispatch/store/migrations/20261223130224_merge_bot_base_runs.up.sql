-- Old verdicts used no base evidence. Adding a constant default does not rewrite the table.
alter table merge_bot_run_causes add column base_runs jsonb not null default '[]'::jsonb;
