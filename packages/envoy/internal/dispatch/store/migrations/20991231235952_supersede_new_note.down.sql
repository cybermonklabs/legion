do $$ begin
if exists (select 1 from public.schema_migrations where version = 20991231235950 and applied_checksum <> '9051c0161a3f804661103845f1253f98aad95359f327fc65fc1a2356ea569a22') then
alter table public.projects drop column if exists supersede_old_note;
end if;
end $$;
drop table if exists public.supersede_notes;
delete from public.schema_migrations where version = 20991231235952;
