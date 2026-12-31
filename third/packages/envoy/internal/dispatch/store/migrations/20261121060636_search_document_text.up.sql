-- replaces: 20261121060636_search_document_text.up.sql sha256:c600e664daa8e8862d2aa73b79f96ee4632d61215a177872df8654d04ff572f5
-- replaces: 20261121060636_search_document_text.up.sql sha256:a8bd64298373eb6b53cb3ea352474a546263e5fb2b5a61ae99c8ba7a2f623a94
-- replaces: 20261121060636_search_document_text.up.sql sha256:4db67e6d22e4f74fd9797abe0a69151b0b1a7d49359400f9a811923a4ae3585a
create function search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select search_text(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))
$$;

create or replace function artifact_versions_search() returns trigger language plpgsql as $$
begin
  new.search := search_vector('', search_document_text(new.markdown));
  return new;
end $$;

create or replace function issue_search_vector(p_key text, p_title text, p_spec text) returns tsvector
language plpgsql immutable as $$
declare
  head tsvector := setweight(search_vector(search_text(p_key), search_text(p_title)), 'A');
  body text := search_document_text(coalesce(p_spec, ''));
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
