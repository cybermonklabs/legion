-- 20261221081850_search_items_document_names.up.sql — a document's name field is its name's words
-- alone, and the refresh writes the rows stored before this migration again.
--
-- A document's row named it by the words of its name and then the words of its slug
-- (store.SearchNameOfDocument before this release). A slug is made from the name when the document
-- is made, and a rename leaves it as it was, so a renamed document's row kept matching the words of
-- a name it no longer has: a search for a word only the old name held still answered it by name.
-- This release names a document by its name's words alone, with the name's extension left out.
--
-- The name field alone changes. A document's name and its slug stay in the row's text, which BM25
-- ranks by, and in its vector, which 20261221020310's trigger adds them to, so a search for the old
-- name's words still finds the document by its text.
--
-- This migration adds no trigger and queues no row. A document's name goes into two fields of its
-- row, once each: its vector, with its slug, through search_items_words, the one trigger on
-- search_items (search_items_add_words, 20261221020310); and its name field, which the writer makes
-- (store.SearchNameOfDocument) and the same trigger stores in this build's form through the function
-- this migration replaces. The rows stored before either change are written again by one walk, the
-- refresh, whose record both migrations reopen (below).
--
-- search_items_name_of_the_release_before, which 20261221014431 created and the before-insert
-- trigger search_items_words calls for every row, stored a name an older build wrote as this build
-- writes it, for the one way the release before that migration wrote a name differently: it kept
-- `/` inside a word, which store.SearchNameWords reads as a space. This migration replaces its body
-- so that it also stores an older build's document name, the name's words and then the slug's, as
-- the name's words alone. So a process of an older build that writes a document's row during a roll,
-- or for as long as a rollback lasts, writes the name this build writes, and no write restores a
-- renamed document's old words to its name. The release before this one reads a name field whose
-- words it would have written with the slug's words after them, and its title list matches a name
-- that holds every word of the query, so a query of the words the two builds agree on, the name's,
-- still matches; a query of a word only the slug holds no longer matches by name there, and its
-- body list still finds the row by the text.
--
-- The rule is written as one equality, so that it is idempotent and takes no correct name apart.
-- The function reads the document's name and slug from the first line of the row's text, which the
-- document's source writes as `search_text(name) || ' ' || search_text(slug)` (store's
-- searchItemSources) and which therefore ends with the slug, writes each as store.SearchNameWords
-- writes it, with the name's extension left out as store.SearchNameOfDocument leaves it, and keeps
-- the name's words alone where the stored name is exactly the name's words, a space and the slug's
-- words. A stored name of any other shape is left as it is: a document renamed from `Plan` to
-- `Draft plan` is named `draft plan` by this build and `draft plan plan` by the release before, and
-- the first keeps its `plan`, since it is not `draft plan` followed by the slug's words. This
-- build's own name never matches the rule either, so a second pass of the refresh and a data-only
-- re-insert change nothing: it is the name's words alone, with no slug's words after them, and the
-- extension is read as store's documentNameExtension reads it, so a name whose dot no word comes
-- before (`.env`, `.gitignore`, `_.md`) keeps its extension as its one word (`env`, `md`) and is
-- not read as an empty name and then the slug's words. An issue's name is left as it is, beside the
-- `/` reading, which is what the release before wrote.
--
-- The rows stored before this migration keep their names until they are written again: the
-- migration reopens search_items_refresh, as 20261221014431 says a later change to what a row holds
-- does, on a database whose search table holds a row. The refresh rewrites every row under the
-- advisory lock every search-table writer takes, after the fill and under its lease, pausing while
-- the answers reads are slow and resting after each batch as long as the batch took. This build runs
-- it, and so does the release of 20261221020310 where that release ships first and still serves
-- during the roll: its writes pass the same trigger, which stores their names in this build's form.
-- The migration queues no row of search_items_queue, so a person's write still reaches its own
-- row within the worker's bound rather than behind a backlog of every document. Where this
-- migration and 20261221020310, which reopens the same record for the names it adds to a document's
-- vector, run in one boot, the refresh has made no pass yet and the one record they share is open
-- once, so one pass writes both changes; a database with no search item keeps the record done and
-- runs no pass. Where 20261221020310's pass finished in an earlier release, this one reopens it, and
-- the second pass rewrites only the rows whose name field changes, since the upsert leaves a row
-- already in this build's form as it is.
--
-- Replacing the two functions writes the catalog alone: no lock on search_items, and the trigger
-- calls the new body from the next insert on. The update writes the refresh's one row. Each
-- function and table is named with its schema, as 20261221014431 says why.

-- The words of text as a name field holds them (store.SearchNameWords): in lower case, with each
-- `-`, `_`, `.`, `/` and run of white space read as one space and the ends trimmed.
create or replace function public.search_items_name_words(text) returns text
language sql immutable strict parallel safe as $$
  select pg_catalog.btrim(pg_catalog.regexp_replace(pg_catalog.lower($1), '[-_./[:space:]]+', ' ', 'g'), ' ')
$$;

-- A name an older build wrote, as this build writes it, and any other name as it is.
--
-- `/`: the release before 20261221014431 keeps it inside a word, where store.SearchNameWords reads
-- it as a space, so every name of that release and no name of this build holds one.
--
-- A document's name and slug: read from the first line of item_text, whose last word, which holds
-- no space, is the slug, and whose other words are the name. The extension is what follows the
-- name's last `.`, 1 to 10 ASCII letters or digits with a letter among them, after a stem that holds
-- a word (store's documentNameExtension), left out of the name's words and off the end of the
-- slug's, as store.SearchNameOfDocument left it.
-- Where the name, once `/` is a space, is exactly the name's
-- words, a space and the slug's words, the name's words alone are this build's name for it; every
-- other name, and every name of an issue, is left as the `/` reading leaves it.
create or replace function public.search_items_name_of_the_release_before(item_kind text, written_name text, item_text text)
returns text language plpgsql immutable strict parallel safe as $$
declare
  normalized text;
  first_line text;
  stem text;
  extension text;
  name_words text;
  slug_words text;
begin
  normalized := pg_catalog.btrim(pg_catalog.regexp_replace(
    pg_catalog.replace(written_name, '/', ' '), ' {2,}', ' ', 'g'), ' ');
  if item_kind <> 'document' then
    return normalized;
  end if;
  first_line := pg_catalog.split_part(item_text, E'\n', 1);
  stem := pg_catalog.regexp_replace(first_line, '\s*\S+$', '');
  extension := pg_catalog.lower(coalesce(substring(stem from '\.([A-Za-z0-9]{1,10})$'), ''));
  if extension !~ '[a-z]'
     or public.search_items_name_words(pg_catalog.left(stem, -pg_catalog.length(extension) - 1)) = '' then
    extension := '';
  end if;
  if extension <> '' then
    stem := pg_catalog.left(stem, -pg_catalog.length(extension) - 1);
  end if;
  name_words := public.search_items_name_words(stem);
  slug_words := public.search_items_name_words(substring(first_line from '\S+$'));
  if extension <> '' and pg_catalog.right(slug_words, pg_catalog.length(extension) + 1) = ' ' || extension then
    slug_words := pg_catalog.left(slug_words, -pg_catalog.length(extension) - 1);
  end if;
  if slug_words <> '' and normalized = pg_catalog.btrim(name_words || ' ' || slug_words, ' ') then
    return name_words;
  end if;
  return normalized;
end $$;

update search_items_refresh set kind = '', id = '', done = false, completed_at = null
 where exists (select from search_items);
