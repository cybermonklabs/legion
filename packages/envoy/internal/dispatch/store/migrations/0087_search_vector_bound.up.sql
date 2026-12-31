-- replaces: 0087_search_vector_bound.up.sql sha256:de9b2ffcfb59b7824519e8177cc5a7d821c1c35a4104df7d371aa4400e990868
-- replaces: 0087_search_vector_bound.up.sql sha256:5e8bc19c1fe261e5c3556898176a87e198d796ce3b9440e08088f00ea8a7ed84
-- replaces: 0087_search_vector_bound.up.sql sha256:7e3d7275c00194c3352af7488d190d12b25364ac1a2c5f119f9a52d8f2475bc0
-- replaces: 0087_search_vector_bound.up.sql sha256:77855fe0a1fa0c4d9bc1d8ae6b5ecc2f57d81e3fbb6b7c626275e146e726e12d
create function search_vector(head text, body text) returns tsvector
language plpgsql immutable strict as $$
declare
  head_vector tsvector := to_tsvector('english', head);
  kept integer := length(body);
  part text := body;
begin
  loop
    begin
      return head_vector || to_tsvector('english', part);
    exception when program_limit_exceeded then
      if kept = 0 then
        raise;
      end if;
      kept := kept / 2;
      -- One character past the cut, so a word that runs past it is dropped whole.
      part := regexp_replace(left(body, kept + 1), '\S*$', '');
    end;
  end loop;
end $$;

create or replace function artifact_versions_search() returns trigger language plpgsql as $$
begin
  new.search := search_vector('', regexp_replace(search_text(new.markdown), '(?s):::ask\{.*?:::', '', 'g'));
  return new;
end $$;

create or replace function comments_search() returns trigger language plpgsql as $$
begin
  new.search := search_vector('', search_text(new.body));
  return new;
end $$;

create or replace function asks_search() returns trigger language plpgsql as $$
begin
  new.search := search_vector('', search_text(new.question || ' ' || ask_search_suffix(new.options, new.answer)));
  return new;
end $$;

create or replace function messages_search() returns trigger language plpgsql as $$
begin
  new.search := search_vector('', search_text(new.body));
  return new;
end $$;
