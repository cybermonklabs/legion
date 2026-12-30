-- replaces: 20261105145242_issues_search_spec.up.sql sha256:5ca9dcc554480198bf8de2e51c85bc81c22bc2e6f8590c721e7bb08ea3f5cb0a
-- replaces: 20261105145242_issues_search_spec.up.sql sha256:b7cf0e2650f93ce0769f39a686e5ce624763a2247fdca913b545f5625520f5d7
-- replaces: 20261105145242_issues_search_spec.up.sql sha256:b8e1d297d46fac783982c7b0dd786b2b97e6cdea4e09696a6d63a6e16b6d1a1d
create function issue_search_vector(p_key text, p_title text, p_spec text) returns tsvector
language plpgsql immutable as $$
declare
  head tsvector := setweight(search_vector(search_text(p_key), search_text(p_title)), 'A');
  body text := regexp_replace(search_text(coalesce(p_spec, '')), '(?s):::ask\{.*?:::', '', 'g');
  kept integer := length(body);
  part text := body;
begin
  loop
    begin
      return head || setweight(to_tsvector('english', part), 'C');
    exception when program_limit_exceeded then
      if kept = 0 then
        raise;
      end if;
      kept := kept / 2;
      -- One character past the cut, so a word that runs past it is dropped whole (0087).
      part := regexp_replace(left(body, kept + 1), '\S*$', '');
    end;
  end loop;
end $$;

create or replace function issues_search() returns trigger language plpgsql as $$
begin
  new.search := issue_search_vector(new.key, new.title, issue_embedding_spec(new.key));
  new.title_lexemes := title_lexemes(new.title);
  return new;
end $$;

update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
 where issue_embedding_spec(key) ~ '[^[:space:]]';
