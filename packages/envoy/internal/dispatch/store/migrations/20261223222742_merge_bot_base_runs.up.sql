alter table merge_bot_run_causes add column base_runs jsonb not null default '[]'::jsonb;
