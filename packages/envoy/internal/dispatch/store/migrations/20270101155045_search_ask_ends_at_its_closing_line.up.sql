-- 20270101155045_search_ask_ends_at_its_closing_line.up.sql
-- search_document_text takes an ask out of a text up to the line that closes it, as the parser reads
-- the block, and no longer up to the next three colons anywhere, which a question can quote. An ask
-- opens where a line, after any quote, list or footnote markers or a byte order mark, starts with
-- three or more colons and ask{; a line feed, a carriage return or both end a line. It ends at the
-- next line that holds only as many colons as its opening or more, and that carries a quote marker
-- where the opening does and none where the opening has none, so a quoted line of colons in a
-- question does not end it. The pattern lists openings of 3, 4 and 5 or more colons, since
-- PostgreSQL patterns cannot refer back to the opening inside a lookahead, so an ask that opens with
-- five or more ends at any line of five or more. An opening quoted inside a sentence is no ask, and
-- an opening with no closing line takes nothing out. A fenced code block, of backticks or tildes, is
-- passed over whole, up to a fence of its character at least as long as its opening, or the end of
-- the text, since an opening in it is code; a fence of five or more ends at any fence of five or
-- more. What stands before the opening on its line stays, so every ask that the earlier rule took out
-- whole, outside code, gives the same text. A text without :::ask{ is returned before the pattern
-- runs.
--
-- search_document_cut cuts a text to its first chars characters where it is longer, and ends the cut
-- text with a line of five colons and the same line after a quote marker. search_document_text then
-- takes out an ask that the cut leaves open, inside a quote or not, to the end. In a fenced code block
-- both lines are code, and neither holds a word.
--
-- The release before calls search_document_text with the same argument and never calls
-- search_document_cut, so the way back is an image rollback alone. The next migration queues the
-- search items that the new rule can change.
create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select search_text(case when strpos(markdown, ':::ask{') = 0 then markdown else regexp_replace(markdown,
    '((?:^\uFEFF?|[\r\n])[ \t>]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t>]*)*(?:`{3}[^`\r\n]*(?:[\r\n](?![ \t>]*`{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{3,}(?=[ \t]*(?:[\r\n]|$))|$)|`{4}[^`\r\n]*(?:[\r\n](?![ \t>]*`{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{4,}(?=[ \t]*(?:[\r\n]|$))|$)|`{5,}[^`\r\n]*(?:[\r\n](?![ \t>]*`{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*`{5,}(?=[ \t]*(?:[\r\n]|$))|$)|~{3}(?:[^~\r\n][^\r\n]*)?(?:[\r\n](?![ \t>]*~{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{3,}(?=[ \t]*(?:[\r\n]|$))|$)|~{4}(?:[^~\r\n][^\r\n]*)?(?:[\r\n](?![ \t>]*~{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{4,}(?=[ \t]*(?:[\r\n]|$))|$)|~{5,}[^\r\n]*(?:[\r\n](?![ \t>]*~{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*(?:[\r\n][ \t>]*~{5,}(?=[ \t]*(?:[\r\n]|$))|$)))|((?:^\uFEFF?|[\r\n])[ \t]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t]*)*)(?::{3}ask\{[^\r\n]*(?:[\r\n](?![ \t]*:{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*:{3,}(?=[ \t]*(?:[\r\n]|$))|:{4}ask\{[^\r\n]*(?:[\r\n](?![ \t]*:{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*:{4,}(?=[ \t]*(?:[\r\n]|$))|:{5,}ask\{[^\r\n]*(?:[\r\n](?![ \t]*:{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*:{5,}(?=[ \t]*(?:[\r\n]|$)))|((?:^\uFEFF?|[\r\n])[ \t]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t]*)*>[ \t>]*(?:(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+|\[\^(?:[^]\\\r\n]|\\.)*\]:[ \t]*)[ \t>]*)*)(?::{3}ask\{[^\r\n]*(?:[\r\n](?![ \t]*>[ \t>]*:{3,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*>[ \t>]*:{3,}(?=[ \t]*(?:[\r\n]|$))|:{4}ask\{[^\r\n]*(?:[\r\n](?![ \t]*>[ \t>]*:{4,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*>[ \t>]*:{4,}(?=[ \t]*(?:[\r\n]|$))|:{5,}ask\{[^\r\n]*(?:[\r\n](?![ \t]*>[ \t>]*:{5,}[ \t]*(?:[\r\n]|$))[^\r\n]*)*[\r\n][ \t]*>[ \t>]*:{5,}(?=[ \t]*(?:[\r\n]|$)))',
    '\1\2\3', 'g') end)
$$;

create function public.search_document_cut(markdown text, chars integer) returns text
language sql immutable parallel safe strict as $$
  select case when length(left(markdown, chars + 1)) > chars then left(markdown, chars) || E'\n:::::\n> :::::' else markdown end
$$;
