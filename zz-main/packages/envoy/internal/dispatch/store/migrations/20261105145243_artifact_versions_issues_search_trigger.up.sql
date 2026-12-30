-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:44baf1b23bde4c5fe03b56922cbcf298d485dc0c7213070cb844714be94ff1cb
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:5e968714153006d090fc3c3f6dfc8aa596bd0a9a21e2d106279d74e74bbb9b16
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:2baf01f4827ff4cbd38726ec79c546799836958e26fd2763d19a826d0c54b69b
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:205041653a31de68a515bfbd721030de3ecdbd10f7ac04e62f44e21f85c6701d
create function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;
create trigger artifact_versions_issues_search after insert on artifact_versions
  for each row when (new.markdown is not null) execute function artifact_versions_issues_search();
