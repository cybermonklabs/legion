-- word_pairs gives one number for each two words that stand next to each other in a comment, an ask or a message. The
-- index search_text_versions_word_pairs (20270102111501) holds these numbers, so that a search at a past time for words
-- in quotes opens only the texts that can hold the phrase, and not each text that holds its words anywhere.
--
-- The index decides nothing: the search tests each text that the index brings by the whole query. So a number that two
-- pairs share brings a text too many, which the test leaves out. A pair without its number loses an answer without an
-- error. Three rules keep each pair in:
--
-- - Two words are a pair where the place of the second is the place of the first plus one, as in the test of a phrase. A
--   search list gives the place 16383 to every word from there on, so each word at 16383 is a pair with the one at 16382.
--   Do not take "the next word by place" instead.
-- - An issue gets the number -1 alone, and the search takes every issue that has it and holds the words. Once a later
--   version replaces an issue's version, the row can lose the places of the words of its spec, so its pairs are not in it.
-- - The index holds what this function gave when a row was written. Do not replace the function in place. Give a function
--   with other numbers another name and its own index, and let the search ask it once that index is built.
--
-- Only 22 bits of a number are kept. Most pairs are rare, and a key of its own for each would make the index large.
-- The cost is the work of a long text. Without it PostgreSQL can choose to run the function on each row that holds the
-- words, in place of the index.
--
-- Everybody may run it: who writes or searches a text runs it, and it reads nothing but its arguments.
create function public.word_pairs(search tsvector, kind text) returns integer[]
language sql immutable parallel safe cost 10000 as $$
  select case when kind = 'issue' then '{-1}'::integer[] else array(
    with words as (
      select hashtext(word.lexeme)::bigint as number, unnest(word.positions) as place from unnest(search) as word
    )
    select ((first.number * 5 + second.number) & 4194303)::integer
      from words first join words second on second.place = first.place + 1
  ) end
$$;
