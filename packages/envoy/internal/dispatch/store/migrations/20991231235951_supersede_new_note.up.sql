-- pgmigrate:supersedes 20991231235950_supersede_old_note.up.sql sha256:8a78c26ea42d0b325044b916c73ddbe5548a953d9e1be81cb959adb0fe1407f1
create table public.supersede_notes (project_key text primary key, note text);
do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
execute 'insert into public.supersede_notes select key, supersede_old_note from public.projects where supersede_old_note = ''named''';
end if;
end $$;
