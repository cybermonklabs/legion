-- replaces: 20261128062654_embeddings_enqueue_issue_spec_latest.up.sql sha256:107e83b5c8d89517fd490613647185825136957fabe4f525e951088237237018
-- replaces: 20261128062654_embeddings_enqueue_issue_spec_latest.up.sql sha256:e0e6ec58588bcf07fc0079c787372818a4905301c948c9db402d4f6c7a54a349
create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;
