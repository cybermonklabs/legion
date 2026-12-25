-- pgmigrate:supersedes 20991231235950_supersede_old_note.up.sql sha256:9051c0161a3f804661103845f1253f98aad95359f327fc65fc1a2356ea569a22
create table public.supersede_notes (project_key text primary key, note text, note_format text not null default 'text');
do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
execute 'insert into public.supersede_notes(project_key, note, note_format) select key, supersede_old_note, ''text'' from public.projects where supersede_old_note is not null';
end if;
end $$;
