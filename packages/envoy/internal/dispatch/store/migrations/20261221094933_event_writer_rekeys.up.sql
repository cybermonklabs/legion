-- The key may change with placement. The event's stored writer proof never changes with it.
create or replace function public.dispatch_rekey_document_events(document uuid, key_project text, key_owner text, key_parties text[])
returns void language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.events e set subject_project = key_project, subject_owner = key_owner,
    subject_parties = case when e.writer_generation is not null and e.writer_person is not null
      then public.dispatch_author_parties(key_parties, e.writer_person) else key_parties end
  where (e.artifact_id = document or public.dispatch_document_reference_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = document)
    and (e.subject_project, e.subject_owner, e.subject_parties) is distinct from
      (key_project, key_owner, case when e.writer_generation is not null and e.writer_person is not null
        then public.dispatch_author_parties(key_parties, e.writer_person) else key_parties end);
  update public.outbox_role_copy_expiries x set project_key = e.subject_project, owner = e.subject_owner, parties = e.subject_parties
  from public.events e where x.event_id = e.id
    and (e.artifact_id = document or public.dispatch_document_reference_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = document)
    and (x.project_key, x.owner, x.parties) is distinct from (e.subject_project, e.subject_owner, e.subject_parties);
end $$;

create or replace function public.dispatch_rekey_session_subject_events(session text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.events e set subject_project = k.project_key, subject_owner = k.owner,
    subject_parties = case when e.writer_generation is not null and e.writer_person is not null
      then public.dispatch_author_parties(k.parties, e.writer_person) else k.parties end
  from public.dispatch_session_owner(session) k
  where public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = session
    and (e.subject_project, e.subject_owner, e.subject_parties) is distinct from
      (k.project_key, k.owner, case when e.writer_generation is not null and e.writer_person is not null
        then public.dispatch_author_parties(k.parties, e.writer_person) else k.parties end);
  update public.outbox_role_copy_expiries x set project_key = e.subject_project, owner = e.subject_owner, parties = e.subject_parties
  from public.events e where x.event_id = e.id
    and public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = session
    and (x.project_key, x.owner, x.parties) is distinct from (e.subject_project, e.subject_owner, e.subject_parties);
end $$;
