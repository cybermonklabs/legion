-- 20261217152137_search_items_document_name_lexemes.up.sql — a document's name and slug in the
-- vector of its search_items row, and the refresh that writes the rows stored before them again.
--
-- A document's row held its name and its slug in its text and its name field, and not in its
-- vector, which was its markdown's alone (document_search's). Every list of a search of the present
-- tests its candidates against the vector (api's body and title scans with `s.search @@` the query's
-- words, and a query of operators with its conditions), so a search whose words only the name held
-- found nothing: `world-class-search.md` found no document named world-class-search.md whose
-- markdown never writes its own name, as two searches of real callers did on 2026-12-16 and
-- 2026-12-17. 20261201082431 kept the name and the slug out of the vector for two reasons. One was
-- parity with the vector the document arm of the old search matched, which no search of the
-- present reads. The other was that a vector of the name and the slug beside the markdown could
-- pass Postgres's 1 MB limit where the markdown's alone does not, and search_vector would then keep
-- only the markdown's first half. Neither holds here: the name's and the slug's lexemes are added
-- after the markdown's by search_vector_with_words, which leaves the markdown's vector whole, each
-- lexeme at its own positions, and answers that vector alone where the two would pass the limit.
--
-- search_items_add_words now adds, for a document's row, the lexemes of its name and its slug after
-- the words of the text's tokens and runs, as one line with search_vector_with_words' gap before
-- it, so the markdown's last word and the name's first are no phrase. It reads them from the first
-- line of the row's text, which a document's source writes as artifacts' name and slug through
-- search_text, as 20261217015906 reads the slug there: so the parser reads them normalised, as it
-- reads every text a search trigger hands it, and the vector holds them whatever the row's name
-- field holds. The text gains nothing: it already begins with them. A weight would change nothing:
-- no search of the present reads a weight of this vector, and BM25 ranks by the text. They are
-- added to the vector the document's source reads, its document_search vector, alone, so a stored
-- row inserted again, whose vector holds them already, keeps its vector, as its text keeps its
-- words.
--
-- The rows stored before this migration lack the lexemes until the refresh writes them again, so
-- it reopens search_items_refresh on a database whose search table holds a row, as 20261217145206
-- does; where they run in one boot, the record is open once, and one pass writes every change.
--
-- Replacing the function writes the catalog alone; the trigger calls the new body from the next
-- insert on. The probe of search_items stops at its first row, and the update writes the refresh's
-- one row. Each table and function the trigger reads is named with its schema, as 20261217015906
-- says why.

-- The row an insert into search_items writes, as 20261217145206 writes it, with a document's name
-- and slug added to its vector. It leaves a row that already holds what it adds as it is, so a
-- stored row inserted again, as a data-only restore into this schema inserts it, is stored as it
-- was: the words of a text that ends with its words are those words again (search_token_words),
-- and a document's name and slug go only into the vector its source reads, document_search's,
-- read by the document's id, which is its artifacts row's.
create or replace function public.search_items_add_words() returns trigger
language plpgsql as $$
declare
  words text := case when pg_catalog.strpos(new.text, '/') > 0 or new.text ~ '[[:alnum:]][.:][[:alnum:]]'
                     then public.search_token_words(new.text) else '' end;
  adds boolean := words <> '' and pg_catalog.right(new.text, pg_catalog.length(words) + 1) <> E'\n' || words;
  named text;
begin
  new.name := public.search_items_name_of_the_release_before(new.kind, new.name, new.text);
  -- A document row whose id is no uuid, as a test or an import may write, has no document_search
  -- row to read, and the cast would refuse the insert.
  if new.kind = 'document' and pg_catalog.pg_input_is_valid(new.id, 'uuid') then
    if exists (select from public.document_search d where d.artifact_id = new.id::uuid and d.search = new.search) then
      named := pg_catalog.split_part(new.text, E'\n', 1);
    end if;
  end if;
  if adds then
    new.text := new.text || E'\n' || words;
  end if;
  if adds or named is not null then
    new.search := public.search_vector_with_words(new.search, pg_catalog.concat_ws(E'\n', case when adds then words end, named));
  end if;
  return new;
end $$;

update search_items_refresh set kind = '', id = '', done = false, completed_at = null
 where exists (select from search_items);
