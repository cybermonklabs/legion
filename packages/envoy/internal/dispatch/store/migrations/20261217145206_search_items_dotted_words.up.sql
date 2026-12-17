-- 20261217145206_search_items_dotted_words.up.sql — the words of a run joined by dots or colons in
-- the text and the vector of each search_items row, and the refresh that writes the rows stored
-- before them again.
--
-- Postgres's default parser reads a run such as `R:DS-wq-queue.slub-flushwq-fallible.1` as `r`, the
-- host `ds-wq-queue.slub`, then `flushwq-fallible` and `1`, keeps `BankSourceCases.single` and
-- `node.js` as one host each, and keeps a URL's path, `/example/orrery/actions/runs/49755476314`,
-- as one token. A query of a part of such a run asks for tokens the row's vector never holds:
-- `"slub-flushwq-fallible.1"` is `slub-flushwq-fal` <-> `slub` <-> `flushwq` <-> `fallibl` <-> `1`,
-- and `slub` stands inside the host. Of the 133 searches of real callers that answered nothing on
-- 2026-12-16 and 2026-12-17 although an item held their words when they ran, 58 asked for a part
-- of a token the parser keeps whole this way.
--
-- search_token_words now adds, after the words of the slash-joined and URL tokens, the words of
-- each run between white space that holds a letter and a dot or a colon between two letters or
-- digits: the run without the punctuation at its ends, with every character but a letter, a digit,
-- `-` and `_` read as a space. The parser reads those words as a query of a part of the run reads
-- that part, so the part's tokens stand side by side in the row's vector, after the empty positions
-- search_vector_with_words leaves before each line. The run itself stays, so a query that writes
-- it whole still matches it. A run of numbers alone (`1.5.1`), a word a sentence's stop ends
-- (`done.`) and a run with no dot or colon inside it add nothing. A path the parser read whole as a
-- file token adds only what its slash words lack, the split of each dotted one (`search go` for
-- packages/envoy/internal/search.go), so a path's words count once in the text BM25 ranks by, as a
-- plain mention's do; its file name stays whole among its slash words, so `genv.py` still finds
-- `scripts/genv.py`; a path's directory and its file's stem are not adjacent words, as before. A
-- URL adds the split of its whole run. A path the parser starts after a `_` (`x_d1.v/f1.go`) adds
-- its words two or three times, which the words of a text that ends with its words need (below).
--
-- The trigger that calls the function runs under the advisory lock every search-table writer
-- takes, with no statement timeout, so its cost is the time every other search write waits, and a
-- text reaches 1 MiB. No step compares a run with every other run: the runs are told from the
-- token lines by two window aggregates, one sort each, and kept once by a grouping, so 40,000
-- paths or 32,000 distinct dotted runs take under a second where a comparison of each run with
-- each other one takes minutes. At 1 MiB the words take at most about 4 s: a single run of `a.b/`
-- 3.9 s, 89 times the parser's own pass over it, and paths about 15 times. Every run is read, with
-- no cap: a cap would leave a large document's words out, which is the zero-result defect this
-- change fixes.
--
-- search_items_add_words parsed only a text holding a `/`, since every token that added words held
-- one. A dotted run need not, so it now parses a text that holds a `/` or a dot or a colon between
-- two letters or digits, and leaves any other text unparsed.
--
-- The rows stored before this migration lack the new words until the refresh writes them again:
-- the migration reopens search_items_refresh, as 20261217015906 says a later change to what a row
-- holds does, on a database whose search table holds a row. Where 20261217015906 and this
-- migration run in one boot, the refresh has made no pass yet, and the one record they share is
-- open once: a single pass writes both changes. A database with no search item keeps the record
-- done and never runs a pass.
--
-- Replacing the two functions writes the catalog alone; the trigger calls the new body from the
-- next insert on, with no lock on search_items. The probe of search_items stops at its first row,
-- and the update writes the refresh's one row. Each table and function the trigger and the words
-- reach is named with its schema, as 20261217015906 says why.

-- The added words of body, each token's or run's on a line of its own: first, in the order body
-- writes them, the words of each token Postgres's default parser reads as a file path and that
-- holds a slash, split at each slash and joined by spaces, leaving out a word with no letter (the
-- `1` and `2` of `1/2`) and the empty words a leading or doubled slash makes, and each URL token
-- that ends in punctuation the parser took into it, without it; then, in the order they are written,
-- the words of each run between white space, in body and in those token lines, that holds a letter
-- and a dot or a colon between two letters or digits, the run without the punctuation at its ends
-- and with every character but a letter, a digit, `-` and `_` read as a space, each once, where it
-- is first written. A run that is a URL token's line adds nothing, as the URL's own run adds its
-- words; a run with no `://` whose slash words are a file token's line adds nothing, as that line
-- holds its words and the line's own runs add the split of its dotted ones.
--
-- The words of a text that ends with its words are those words again, by construction: the token
-- lines' runs are read the first time as well, a run's line holds no dot, colon or slash, and a
-- token line holds no file token with a slash nor a URL ending in punctuation. So the trigger leaves
-- such a row as it is, also where the parser starts a path or URL token after a `_` or a `--`
-- (`pkg.v2/handler.go` in `my_pkg.v2/handler.go`): `pkg v2` is among the words the first time.
--
-- It reads body through search_text's bound on underscore runs, as every caller hands it a text
-- search_text has already made.
create or replace function public.search_token_words(body text) returns text
language sql stable parallel safe strict as $$
  with tokens as (
    select p.tokid, p.token, p.at
      from pg_catalog.ts_parse('pg_catalog.default', body) with ordinality as p(tokid, token, at)
  ), kinds as (
    select t.alias, t.tokid from pg_catalog.ts_token_type('pg_catalog.default') t where t.alias in ('file', 'url')
  ), token_lines as (
    select 'file' as kind, k.at, pg_catalog.string_agg(s.word, ' ' order by s.at) as words
      from tokens k
      cross join lateral pg_catalog.string_to_table(k.token, '/') with ordinality as s(word, at)
     where k.tokid = (select tokid from kinds where alias = 'file')
       and pg_catalog.strpos(k.token, '/') > 0
       and s.word ~ '[[:alpha:]]'
     group by k.at
    union all
    select 'url', k.at, pg_catalog.rtrim(k.token, '.,;:!?)]}>''"')
      from tokens k
     where k.tokid = (select tokid from kinds where alias = 'url')
       and pg_catalog.rtrim(k.token, '.,;:!?)]}>''"') <> k.token
  ), runs as (
    -- A run's own test reads the run as written: trimming its ends takes off no letter and no
    -- dot or colon between two letters or digits, so only runs that pass are trimmed.
    select w.at, w.run, c.core,
           case when pg_catalog.strpos(c.core, '/') > 0 and pg_catalog.strpos(c.core, '://') = 0
                then (select pg_catalog.string_agg(s.word, ' ' order by s.at)
                        from pg_catalog.string_to_table(c.core, '/') with ordinality as s(word, at)
                       where s.word ~ '[[:alpha:]]')
           end as slash_words
      from pg_catalog.regexp_split_to_table(
             body || E'\n' || (select coalesce(pg_catalog.string_agg(t.words, E'\n' order by t.at), '') from token_lines t),
             '[[:space:]]+') with ordinality as w(run, at)
      cross join lateral (select pg_catalog.regexp_replace(w.run, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g') as core) c
     where w.run ~ '[[:alnum:]][.:][[:alnum:]]'
       and w.run ~ '[[:alpha:]]'
  ), marked as (
    -- Whether a run is a URL token's line, or its slash words a file token's line, read by a window
    -- over the runs and the lines together, one sort each: a join here would be planned by the
    -- estimates of a function's rows and, as a nested loop, compare every run with every line.
    select m.src, m.at, m.core,
           pg_catalog.bool_or(m.src = 'url') over (partition by m.run) as a_url_line,
           pg_catalog.bool_or(m.src = 'file') over (partition by m.slash_words) as a_file_line
      from (select 'run' as src, r.at, r.core, r.run, r.slash_words from runs r
            union all
            select t.kind, null, null,
                   case when t.kind = 'url' then t.words end,
                   case when t.kind = 'file' then t.words end
              from token_lines t) m
  ), run_lines as (
    select pg_catalog.min(m.at) as at,
           pg_catalog.btrim(pg_catalog.regexp_replace(m.core, '[^[:alnum:]_-]+', ' ', 'g')) as words
      from marked m
     where m.src = 'run' and not m.a_url_line and not m.a_file_line
     group by 2
  )
  select coalesce(pg_catalog.string_agg(l.words, E'\n' order by l.arm, l.at), '')
    from (select 1 as arm, t.at, t.words from token_lines t
          union all
          select 2, r.at, r.words from run_lines r) l
$$;

-- The row an insert into search_items writes, as 20261217015906 writes it but for which texts it
-- parses: every token or run that adds words holds a `/` (a file token by search_token_words' own
-- test, a URL token in its path) or a dot or a colon between two letters or digits (a run by its
-- test), so a text with neither is not parsed. It leaves a row that already holds its words as it
-- is, as search_token_words says why.
create or replace function public.search_items_add_words() returns trigger
language plpgsql as $$
declare
  words text := case when pg_catalog.strpos(new.text, '/') > 0 or new.text ~ '[[:alnum:]][.:][[:alnum:]]'
                     then public.search_token_words(new.text) else '' end;
begin
  new.name := public.search_items_name_of_the_release_before(new.kind, new.name, new.text);
  if words <> '' and pg_catalog.right(new.text, pg_catalog.length(words) + 1) <> E'\n' || words then
    new.text := new.text || E'\n' || words;
    new.search := public.search_vector_with_words(new.search, words);
  end if;
  return new;
end $$;

update search_items_refresh set kind = '', id = '', done = false, completed_at = null
 where exists (select from search_items);
