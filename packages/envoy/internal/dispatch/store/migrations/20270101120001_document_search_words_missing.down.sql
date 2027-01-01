-- Run by hand once no process serves a build that stores a version without its words. It makes the words that are
-- missing, then reads document_search whole under ACCESS EXCLUSIVE, which holds up every save and search for that time.
update public.artifact_versions v
   set search = public.document_version_words(coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number), ''))
 where v.search is null and v.mime is null;
update public.document_search d
   set search = v.search
  from public.artifact_versions v
 where d.search is null and v.artifact_id = d.artifact_id and v.number = d.number;
alter table public.document_search alter column search set not null;
