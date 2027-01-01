-- replaces: 20261124034909_artifact_versions_issues_search_latest.up.sql sha256:87fd7c44a9c87ff2c788999a582e4da0e2a63d24468c5f71a43334f4a4378919
-- replaces: 20261124034909_artifact_versions_issues_search_latest.up.sql sha256:fc07141debc0ca2733166d59b8ca5d19440219fe619fd0b9b25cde2e8308028d
create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number and v.markdown is not null
  ) then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;
