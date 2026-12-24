-- PostgreSQL treats `Dispatch/Legion/Envoy` as one file token and can include trailing
-- punctuation in a URL token. Preserve the whole token for exact queries and add the
-- separately searchable forms.
--
-- Creating the trigger takes SHARE ROW EXCLUSIVE, which can wait for existing writers
-- and hold new ones. The migration does not rewrite any existing row.
set local lock_timeout = '500ms';

-- Qualify calls in the trigger and its helpers: pg_dump restores with an empty search_path.
-- Use the parser's token boundaries, not a split across all text, so a dotted filename
-- remains one word and a date or fraction such as `1/2` adds no words.
create function public.search_token_words(body text) returns text
language sql stable parallel safe strict as $$
  with tokens as (
    select p.tokid, p.token, p.at
      from pg_catalog.ts_parse('pg_catalog.default', body) with ordinality as p(tokid, token, at)
  ), kinds as (
    select t.alias, t.tokid from pg_catalog.ts_token_type('pg_catalog.default') t where t.alias in ('file', 'url')
  ), lines as (
    select k.at, pg_catalog.string_agg(s.word, ' ' order by s.at) as words
      from tokens k
      cross join lateral pg_catalog.string_to_table(k.token, '/') with ordinality as s(word, at)
     where k.tokid = (select tokid from kinds where alias = 'file')
       and pg_catalog.strpos(k.token, '/') > 0
       and s.word ~ '[[:alpha:]]'
     group by k.at
    union all
    select k.at, pg_catalog.rtrim(k.token, '.,;:!?)]}>''"')
      from tokens k
     where k.tokid = (select tokid from kinds where alias = 'url')
       and pg_catalog.rtrim(k.token, '.,;:!?)]}>''"') <> k.token
  )
  select coalesce(pg_catalog.string_agg(l.words, E'\n' order by l.at), '') from lines l
$$;

-- A gap prevents a short quoted phrase from matching across the end of the original
-- text or between two unrelated added tokens. English stop words occupy positions
-- without adding lexemes. Keep the whole-token vector if the appended lexemes exceed
-- PostgreSQL's 1 MiB vector limit. The exception block uses a subtransaction, so the
-- function cannot run in a parallel worker.
create function public.search_vector_with_words(vector tsvector, words text) returns tsvector
language plpgsql stable strict as $$
begin
  return vector || pg_catalog.to_tsvector('pg_catalog.english',
    pg_catalog.repeat('the ', 8) || pg_catalog.replace(words, E'\n', E'\n' || pg_catalog.repeat('the ', 8)));
exception when program_limit_exceeded then
  return vector;
end $$;

-- An older writer leaves slash-joined names whole and can repeat a document's slug as
-- separate words. For example, `Dispatch/Legion` with slug `dispatch-legion` yields
-- `dispatch/legion dispatch legion`. Compare the second half against the slug on the
-- first line of the source text, not just against the first half: real names can repeat.
-- Keep the extension handling in sync with store.SearchNameOfDocument.
create function public.search_items_name_of_the_release_before(item_kind text, written_name text, item_text text)
returns text language plpgsql immutable strict parallel safe as $$
declare
  words text[];
  half integer;
  first_line text;
  slug_words text;
  extension text;
begin
  if pg_catalog.strpos(written_name, '/') = 0 then
    return written_name;
  end if;
  words := pg_catalog.string_to_array(pg_catalog.btrim(pg_catalog.regexp_replace(
    pg_catalog.replace(written_name, '/', ' '), ' {2,}', ' ', 'g'), ' '), ' ');
  half := pg_catalog.cardinality(words) / 2;
  if item_kind = 'document' and half > 0 and pg_catalog.cardinality(words) = 2 * half
     and words[1:half] = words[half + 1:] then
    first_line := pg_catalog.split_part(item_text, E'\n', 1);
    slug_words := pg_catalog.btrim(pg_catalog.regexp_replace(
      pg_catalog.lower(substring(first_line from '\S+$')), '[-_.]+', ' ', 'g'));
    extension := pg_catalog.lower(substring(pg_catalog.regexp_replace(first_line, '\s*\S+$', '')
      from '\.([A-Za-z0-9]{1,10})$'));
    if extension ~ '[a-z]' and pg_catalog.right(slug_words, pg_catalog.length(extension) + 1) = ' ' || extension then
      slug_words := pg_catalog.left(slug_words, -pg_catalog.length(extension) - 1);
    end if;
    if pg_catalog.array_to_string(words[half + 1:], ' ') = slug_words then
      return pg_catalog.array_to_string(words[1:half], ' ');
    end if;
  end if;
  return pg_catalog.array_to_string(words, ' ');
end $$;

-- Both builds of a rolling release write through an upsert. A BEFORE INSERT trigger
-- ensures the upsert's excluded row has the final text, and the existing BM25 AFTER
-- triggers count that text. Do not append an existing suffix again when a data-only
-- restore reinserts rows that already hold it.
-- Skip parsing without a slash: no token we augment can occur in such text.
create function public.search_items_add_words() returns trigger
language plpgsql as $$
declare
  words text := case when pg_catalog.strpos(new.text, '/') > 0 then public.search_token_words(new.text) else '' end;
begin
  new.name := public.search_items_name_of_the_release_before(new.kind, new.name, new.text);
  if words <> '' and pg_catalog.right(new.text, pg_catalog.length(words) + 1) <> E'\n' || words then
    new.text := new.text || E'\n' || words;
    new.search := public.search_vector_with_words(new.search, words);
  end if;
  return new;
end $$;
create trigger search_items_words before insert on public.search_items
  for each row execute function public.search_items_add_words();

create table search_items_refresh (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  completed_at timestamptz
);
-- Inserted after the trigger, under its lock, so that a row written before the trigger is one the
-- probe sees.
insert into search_items_refresh (done, completed_at)
select not held.items, case when not held.items then now() end
  from (select exists (select from search_items) as items) held;
