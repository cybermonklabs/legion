-- 20261217015906_search_items_slash_words.up.sql — the words of a slash-joined token, and a URL
-- without the punctuation the parser took into it, in the text and the vector of each search_items
-- row, added by a trigger on every insert, and the record of the pass that rewrites the rows
-- written before them.
--
-- Postgres's default parser reads a run such as `Dispatch/Legion/Envoy`, `cybermonklabs/legion`
-- or `packages/envoy/internal/search.go` as one `file` token, which the english configuration
-- keeps whole, so a search for `legion` never matched a row that wrote it so. And it takes the
-- punctuation that follows a URL into the `url` token, so a URL that closes a markdown link or a
-- sentence (`[the PR](https://github.com/x/y/pull/42)`, `…/pull/42.`) is stored as
-- `github.com/x/y/pull/42)` and a query of the URL never matched it. A search table keeps each
-- token as written and adds its words beside it, as a word-delimiter filter that preserves the
-- original does: the trigger appends search_token_words of a row's text to that text, which the
-- bm25 indexes tokenize, and its lexemes to the row's vector, which the conditions and the count
-- read (search_vector_with_words). The token stays, so a query that writes it whole still
-- matches it.
--
-- search_items_refresh. One row, in search_items_fill's shape (20261201082431): the walk that
-- writes every item's row again through the same read and upsert as the fill, so that a row
-- written before a change to what a row holds takes the new form. Unlike the fill it gates no
-- search: a row it has not reached yet still answers in the form it was written in. The server
-- runs it after the fill, under the fill's lease (api.RunSearchItemsRefresh). A database that
-- holds no search item records it done here and never runs a pass; a later change to what a row
-- holds reopens it with `update search_items_refresh set kind = '', id = '', done = false,
-- completed_at = null`.
--
-- During a roll the release before keeps `/` in a typed name, so its title list misses a name with
-- a `/` that the trigger split; this build splits `/` in a typed name from the moment it serves, so
-- its title list misses a row written before this migration until the refresh reaches it. In both
-- the body list still finds the row by the whole token.
--
-- The trigger parses each inserted text that holds a `/`, on every write, a row the upsert then
-- leaves as it is included. On the CI image, over legion's own markdown (2,893 documents and
-- 23,805 of their paragraphs as comments), a worker batch of 500 rows that all changed took 0.77 to
-- 0.87 s at the median with the trigger and 0.60 to 0.69 s without it, 1.25 to 1.28 s at p95, and a
-- batch of 500 unchanged rows 0.19 s against 0.06 s: about 0.2 to 0.4 ms a row, so a write's way to
-- its row (bounded at 2 s at p95, the worker's one-second tick inside it) grows by about that much.
--
-- The rows the refresh rewrites stay counted twice in the bm25 indexes' statistics until a
-- pg_repack of search_items copies them to a new heap; the order is the refresh done
-- (search_items_refresh.done), then the deployment's repack, and a repack begun before the record
-- reads done leaves the rows the refresh rewrites after it counted twice again. No REINDEX stands
-- in: a bm25 build over a heap with HOT chains drops terms from pg_textsearch 1.5.1's multi-term
-- scores, and a REINDEX reads the same heap. store/README.md holds this order.
--
-- The trigger takes SHARE ROW EXCLUSIVE on search_items, which waits for the table's open writers
-- (the worker's and the fill's batches, the release before's included) and holds new ones while
-- this transaction runs; searches read on. No search_items row is read but by the probe of the
-- refresh's record, which stops at its first row, and none is locked or rewritten. lock_timeout
-- bounds the wait, and the runner tries again.
set local lock_timeout = '500ms';

-- The trigger below and the functions it calls run in the transaction of whatever writes the row,
-- so each table and function in them is named with its schema, as 20261213074229's are: a
-- data-only restore loads with search_path empty (pg_dump's set_config), and a trigger it fires
-- resolves no unqualified one. coalesce and substring … from are SQL forms, not functions, and
-- take no schema.

-- The added words of body, in the order body writes their tokens, each token's on a line of its
-- own: of each token Postgres's default parser reads as a file path and that holds a slash, its
-- words split at each slash and joined by spaces, leaving out a word with no letter (the `1` and
-- `2` of `1/2`) and the empty words a leading or doubled slash makes; and of each URL token that
-- ends in punctuation the parser took into it, the URL without it, which the parser reads again as
-- the URL, its host and its path. The parser's tokens, not a split of the text, so a hyphenated
-- word and a dotted name add nothing. It reads body through search_text's bound on underscore
-- runs, as every caller hands it a text search_text has already made.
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

-- vector with the english lexemes of words after it, eight empty positions before each line's, or
-- vector alone where the two would pass Postgres's 1 MB limit of a tsvector: search_vector already
-- bounds the longest texts' vectors near that limit, and a row whose words do not fit is still
-- found by its whole tokens. `||` gives the right vector's first word the position after the left
-- one's last, so with no gap the text's last word and the first word added, and one token's last
-- word and the next one's first, would match a quoted phrase the item never writes, and with a
-- gap of one position such a phrase with one stop word between (`"bravo and charlie"`). An
-- english stop word holds a position and adds no lexeme, so eight `the` before each line leave
-- eight positions, and a phrase that runs across one must write eight stop words or more in a row
-- there; the words of one token stay side by side. Each line so takes eight positions more toward
-- 16,383, the last position a tsvector counts, past which every word shares that position. Its
-- exception block is a subtransaction, which a parallel worker cannot start, so it is parallel
-- unsafe, Postgres's default.
create function public.search_vector_with_words(vector tsvector, words text) returns tsvector
language plpgsql stable strict as $$
begin
  return vector || pg_catalog.to_tsvector('pg_catalog.english',
    pg_catalog.repeat('the ', 8) || pg_catalog.replace(words, E'\n', E'\n' || pg_catalog.repeat('the ', 8)));
exception when program_limit_exceeded then
  return vector;
end $$;

-- A name the release before wrote, as this build writes it, and any other name as it is. It is
-- the release before's alone: that release's store.SearchNameWords keeps `/` inside a word, which
-- this build's reads as a space, so its names hold the one character this build's never do, and
-- a later migration that drops this function with the trigger's call to it, once no process of
-- that release can run, changes no name this build writes.
--
-- Read as a space, `/` gives this build's words, with one exception. The release before never
-- reads the slug of a document named with `/` as the name's words, and writes them a second time:
-- `Dispatch/Legion` with the slug `dispatch-legion` is `dispatch/legion dispatch legion` there and
-- `dispatch legion` in store.SearchNameOfDocument. So such a name that, once `/` is a space, is
-- two equal halves keeps one where its second half is the slug's words, with the name's extension
-- left off their end as SearchNameOfDocument leaves it. Both come from the first line of the
-- row's text, which a document's source writes as its name and then its slug (store's
-- searchItemSources): the slug is that line's last word, which holds no space, and the extension
-- is what follows the name's last `.`, 1 to 10 ASCII letters or digits with a letter in them
-- (store's documentNameExtension). A name of two equal halves whose second is not that is this
-- build's name as well, and keeps both.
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

-- The row an insert into search_items writes, with its text's words added to its text and its
-- vector, and its name as this build writes it (search_items_name_of_the_release_before). The
-- table adds them, not a writer's statement, so that every writer's row holds them: the release
-- before this one keeps writing during a roll and after a rollback, with an upsert that adds no
-- words and a name that keeps `/`, and a row it wrote after the refresh passed it would never
-- take them. An insert alone: every writer writes through one upsert, whose `excluded` row is the
-- row this made, so its update sets words already added and compares the row in the form it
-- stores, and a trigger on the update would add them a second time. Every token that adds words
-- holds a `/`, a file token by search_token_words' own test and a URL token in its path, so a text
-- with none, most comments and messages, is not parsed.
--
-- It leaves a row that already holds its words as it is, so a stored row inserted again, as a
-- data-only restore into this schema inserts it, is stored as it was. The words of such a text are
-- its words again: a line of words holds no `/`, and a URL's line no punctuation at its end, so
-- neither adds words of its own, and a text that ends with its words on lines of their own takes
-- none. A name with no `/`, every name this build makes and every name this trigger has stored, is
-- left as it is.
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
