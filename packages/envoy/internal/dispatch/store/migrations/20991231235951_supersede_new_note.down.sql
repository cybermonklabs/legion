alter table public.projects alter column supersede_old_note drop default;
drop table if exists public.supersede_notes;
delete from public.schema_migrations where version = 20991231235951;
