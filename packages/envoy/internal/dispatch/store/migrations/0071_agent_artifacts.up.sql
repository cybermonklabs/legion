-- replaces: 0071_agent_artifacts.up.sql sha256:b66ee152de62ea5585248a20ec5766ffbc6c16038ca2697b63aadd03ce5eb01a
-- replaces: 0071_agent_artifacts.up.sql sha256:6ef3a6bade826f66ff837965b9730e66f82d8451c54dae6d2f53044d13baf05d
-- replaces: 0071_agent_artifacts.up.sql sha256:39cbd11f066362b11dc681d49c0c63e02d060f1c74d6812251941b2a9ce1a087
alter table artifacts add column session_id text;
alter table artifacts alter column project_key drop not null;
alter table artifacts alter column ref_key drop expression;
create function artifacts_ref_key() returns trigger language plpgsql as $$
begin
  new.ref_key := coalesce(new.issue_key, new.project_key, 'agent/' || new.session_id) || '/' || new.slug;
  return new;
end $$;
create trigger artifacts_ref_key before insert or update of issue_key, project_key, session_id, slug, ref_key on artifacts
  for each row execute function artifacts_ref_key();
alter table artifacts add constraint artifacts_one_owner check (
  case
    when session_id is null then project_key is not null
    else session_id <> '' and issue_key is null and project_key is null
  end
);
create index artifacts_session_id on artifacts (session_id, created_at) where session_id is not null;
