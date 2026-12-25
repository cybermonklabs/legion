-- pgmigrate:supersedes 20991231235950_supersede_old_note.up.sql sha256:9051c0161a3f804661103845f1253f98aad95359f327fc65fc1a2356ea569a22
create table public.supersede_notes (project_key text primary key, note text);
