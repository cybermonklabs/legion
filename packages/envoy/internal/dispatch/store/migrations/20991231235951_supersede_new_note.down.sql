do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
alter table public.projects alter column supersede_old_note drop default;
end if;
end $$;
drop table if exists public.supersede_notes;
delete from public.schema_migrations where version = 20991231235951;
