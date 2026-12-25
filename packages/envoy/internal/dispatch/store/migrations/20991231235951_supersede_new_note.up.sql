-- pgmigrate:supersedes 20991231235950_supersede_old_note.up.sql sha256:9051c0161a3f804661103845f1253f98aad95359f327fc65fc1a2356ea569a22
create table public.supersede_notes (project_key text primary key, note text);
do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
execute 'insert into public.supersede_notes select key, supersede_old_note from public.projects where supersede_old_note is not null';
end if;
end $$;
do $$ begin
if exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'projects' and column_name = 'supersede_old_note') then
alter table public.projects add constraint supersede_old_note_check check (supersede_old_note is null or supersede_old_note <> '') not valid;
end if;
end $$;
