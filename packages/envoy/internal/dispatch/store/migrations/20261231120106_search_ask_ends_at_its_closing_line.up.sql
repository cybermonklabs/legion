-- 20261231120106_search_ask_ends_at_its_closing_line.up.sql
-- search_document_text takes an ask out of a text up to the line that closes it, as the parser reads
-- the block, and no longer up to the next three colons anywhere, which a question can quote. An ask
-- opens where a line, after any quote, list or footnote markers or a byte order mark, starts with
-- :::ask{, and it ends at the next line that holds only three or more colons; a line feed, a
-- carriage return or both end a line. An opening quoted inside a sentence is no ask, and an opening
-- with no closing line takes nothing out. A fenced code block, of backticks or tildes, is passed
-- over whole, up to a fence of its character at least as long as its opening, or the end of the
-- text, since an opening in it is code; a fence of five or more ends at any fence of five or more.
-- What stands before the opening on its line stays, so every ask that the earlier rule took out
-- whole, outside code, gives the same text. A text without :::ask{ is returned before the pattern
-- runs.
--
-- No stored vector or search item is written again: each takes the new rule at the next write of
-- its text. The release before calls the function with the same arguments.
create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select search_text(case when strpos(markdown, ':::ask{') = 0 then markdown else regexp_replace(markdown,
    '((?:^\uFEFF?|[\r\n])[ \t>]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t>]*)*(?:`{3}[^`\r\n]*(?:[\r\n](?![ \t>]*`{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{3,}(?=[ \t]*(?:[\r\n]|$))|$)|`{4}[^`\r\n]*(?:[\r\n](?![ \t>]*`{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{4,}(?=[ \t]*(?:[\r\n]|$))|$)|`{5,}[^`\r\n]*(?:[\r\n](?![ \t>]*`{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{5,}(?=[ \t]*(?:[\r\n]|$))|$)|~{3}(?:[^~\r\n][^\r\n]*)?(?:[\r\n](?![ \t>]*~{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{3,}(?=[ \t]*(?:[\r\n]|$))|$)|~{4}(?:[^~\r\n][^\r\n]*)?(?:[\r\n](?![ \t>]*~{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{4,}(?=[ \t]*(?:[\r\n]|$))|$)|~{5,}[^\r\n]*(?:[\r\n](?![ \t>]*~{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{5,}(?=[ \t]*(?:[\r\n]|$))|$)))|((?:^\uFEFF?|[\r\n])[ \t>]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t>]*)*):{3,}ask\{[^\r\n]*(?:[\r\n](?![ \t>]*:{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t>]*:{3,}(?=[ \t]*(?:[\r\n]|$))',
    '\1\2', 'g') end)
$$;
