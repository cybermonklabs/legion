-- The slug stays fixed on a rename. Matching it as a title would give the old name title rank.
-- Keep it in the text and vector for ordinary keyword matches. Normalize the old writer's
-- name-and-slug form in its insert trigger so a rolling release cannot reintroduce the old name.
-- Use exact equality against the old form so a repeated word in a current name is not removed
-- on a data-only restore. The rewrite shares the search_items_refresh cursor with the words pass.

-- The words of text as a name field holds them (store.SearchNameWords): in lower case, with each
-- `-`, `_`, `.`, `/` and run of white space read as one space and the ends trimmed.
create or replace function public.search_items_name_words(text) returns text
language sql immutable strict parallel safe as $$
  select pg_catalog.btrim(pg_catalog.regexp_replace(pg_catalog.lower($1), '[-_./[:space:]]+', ' ', 'g'), ' ')
$$;

-- A name an older build wrote, as this build writes it, and any other name as it is.
--
-- The older writer keeps `/` inside a word; the current writer treats it as a separator.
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
