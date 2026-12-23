-- Roll back the reader before removing its recorded base-run references.
alter table merge_bot_run_causes drop column base_runs;
