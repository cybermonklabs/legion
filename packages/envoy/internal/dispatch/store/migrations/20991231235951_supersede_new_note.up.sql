-- pgmigrate:supersedes 20991231235950_supersede_old_note.up.sql sha256:a4789108a1e4820a4dd77d1ab936f82394d9e3fd7a913d1b5cf849a0f833277a
create table public.supersede_notes (project_key text primary key, note text);
do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
execute 'insert into public.supersede_notes select key, supersede_old_note from public.projects where supersede_old_note is not null';
end if;
end $$;
