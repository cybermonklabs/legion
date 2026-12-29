-- replaces: 0140_issue_embedding_spec.up.sql sha256:10d7bcbada474e05e39a9033143ce513994a29b593f2a487d455f19f84c892ea
-- replaces: 0140_issue_embedding_spec.up.sql sha256:e16e589694d3628d3157da0f17215bc9c6db3ba4cb5e42d1d7548906e0aa3b4a
-- replaces: 0140_issue_embedding_spec.up.sql sha256:b26b68c854549854113d8dd4d3a5f28365aa5c033358a531c1310e75f8607279
create function issue_embedding_text(title text, spec text) returns text
language sql immutable parallel safe as $$
  select case when spec is null or spec !~ '[^[:space:]]' then title else title || E'\n\n' || spec end
$$;

-- The markdown of the latest version of the issue's primary document, null when it has none.
create function issue_embedding_spec(p_issue_key text) returns text
language sql stable as $$
  select v.markdown
  from artifacts a join artifact_versions v on v.artifact_id = a.id
  where a.issue_key = p_issue_key and a.is_primary
  order by v.number desc
  limit 1
$$;

create or replace function embeddings_enqueue_issue() returns trigger language plpgsql as $$
begin
  perform embeddings_enqueue('issue', new.key, issue_embedding_text(new.title, issue_embedding_spec(new.key)));
  return new;
end;
$$;

-- artifacts.is_primary is set when the artifact is created and never changed, so a new version of
-- a primary document is the only write besides the issue's own that changes the issue's text.
create function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found then
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;
create trigger artifact_versions_issue_embeddings_enqueue after insert on artifact_versions
  for each row execute function embeddings_enqueue_issue_spec();
