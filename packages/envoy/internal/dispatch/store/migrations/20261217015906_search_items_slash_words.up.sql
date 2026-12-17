-- 20261217015906_search_items_slash_words.up.sql — the words of a slash-joined token, and a URL
-- without the punctuation the parser took into it, in the text and the vector of each search_items
-- row, and the record of the pass that rewrites the rows written before them.
--
-- Postgres's default parser reads a run such as `Dispatch/Legion/Envoy`, `cybermonklabs/legion`
-- or `packages/envoy/internal/search.go` as one `file` token, which the english configuration
-- keeps whole, so a search for `legion` never matched a row that wrote it so. And it takes the
-- punctuation that follows a URL into the `url` token, so a URL that closes a markdown link or a
-- sentence (`[the PR](https://github.com/x/y/pull/42)`, `…/pull/42.`) is stored as
-- `github.com/x/y/pull/42)` and a query of the URL never matched it. A search table keeps each
-- token as written and adds its words beside it, as a word-delimiter filter that preserves the
-- original does: store's upsert appends search_token_words of a row's text to that text, which the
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
-- Nothing here reads a row of an existing table but the probe of search_items, which stops at its
-- first row, and nothing locks one: creating a function writes the catalog alone, and the table is
-- new.

-- The added words of body, in the order body writes their tokens, joined by spaces: of each token
-- Postgres's default parser reads as a file path and that holds a slash, its words split at each
-- slash, leaving out a word with no letter (the `1` and `2` of `1/2`) and the empty words a leading
-- or doubled slash makes; and of each URL token that ends in punctuation the parser took into it,
-- the URL without it, which the parser reads again as the URL, its host and its path. The parser's
-- tokens, not a split of the text, so a hyphenated word and a dotted name add nothing. It reads
-- body through search_text's bound on underscore runs, as every caller hands it a text search_text
-- has already made.
create function search_token_words(body text) returns text
language sql stable parallel safe strict as $$
  with tokens as (
    select p.tokid, p.token, p.at from ts_parse('default', body) with ordinality as p(tokid, token, at)
  ), kinds as (
    select t.alias, t.tokid from ts_token_type('default') t where t.alias in ('file', 'url')
  )
  select coalesce(string_agg(w.word, ' ' order by w.at, w.part), '')
    from (select k.at, s.at as part, s.word
            from tokens k
            cross join lateral string_to_table(k.token, '/') with ordinality as s(word, at)
           where k.tokid = (select tokid from kinds where alias = 'file')
             and strpos(k.token, '/') > 0
             and s.word ~ '[[:alpha:]]'
          union all
          select k.at, 1, rtrim(k.token, '.,;:!?)]}>''"')
            from tokens k
           where k.tokid = (select tokid from kinds where alias = 'url')
             and k.token ~ '[.,;:!?)}>''"\]]$') w
$$;

-- vector with the english lexemes of words joined after it, or vector alone where the two would
-- pass Postgres's 1 MB limit of a tsvector: search_vector already bounds the longest texts' vectors
-- near that limit, and a row whose words do not fit is still found by its whole tokens. Its
-- exception block is a subtransaction, which a parallel worker cannot start, so it is parallel
-- unsafe, Postgres's default.
create function search_vector_with_words(vector tsvector, words text) returns tsvector
language plpgsql stable strict as $$
begin
  return vector || to_tsvector('english', words);
exception when program_limit_exceeded then
  return vector;
end $$;

create table search_items_refresh (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  completed_at timestamptz
);
insert into search_items_refresh (done, completed_at)
select not held.items, case when not held.items then now() end
  from (select exists (select from search_items) as items) held;
