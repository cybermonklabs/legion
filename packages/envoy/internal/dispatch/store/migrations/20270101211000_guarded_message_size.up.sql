-- 20270101211000_guarded_message_size.up.sql
--
-- The size of the part of a page's message that applied when it arrived, kept beside the ranges of
-- its part that waits. A page message is one edit to the text limit, and a room applies a waiting
-- message's deletions at once and its insertions later. The check of the insertions needs these
-- facts to credit the deletions.
--
--   text_growth      the bytes by which the applied part changed the document's text, below zero
--                    where it made the text shorter
--   visible_bytes    the bytes the applied part inserted into the text
--   hidden_bytes     the bytes the applied part inserted that the text does not show, without its
--                    marks of authors and comments and its blocks' ids, and the first of each
--                    different one of those marks, also where that mark still waits
--   repeated_bytes   the bytes of all those marks and ids that the applied part inserted, less the
--                    first ones that hidden_bytes has. It is below zero while such a first mark waits
--   waiting_deletes  the deletions of the message that have not applied, as an array of
--                    [client, clock, length, held] without any text, null where there are none.
--                    held is 1 where the text to delete is stored, and 0 where it has not arrived
--
-- A message has all four sizes or none, and waiting_deletes only beside the sizes. Every row of
-- one version holds the same five values. A reader refuses any other content as a history that
-- cannot load, since a message without sizes passes the size check.
--
-- A message whose rows all hold nulls is one that a server stored without sizes. It passes the size
-- check because its deletions are already stored, and refusing its insertions could lose the
-- replacement text. The previous release re-inserts split ranges without these columns, so it must
-- not run once a server stores sizes.
--
-- The nullable columns have no defaults, so adding them rewrites no rows and holds ACCESS EXCLUSIVE
-- only for the catalog write. The read role needs an explicit grant for these safe columns.
-- An image rollback leaves the columns in place; the down script is for a manual schema rollback.
alter table doc_guarded_ranges
    add column text_growth bigint,
    add column visible_bytes bigint,
    add column hidden_bytes bigint,
    add column repeated_bytes bigint,
    add column waiting_deletes jsonb;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (text_growth, visible_bytes, hidden_bytes, repeated_bytes, waiting_deletes)
            on public.doc_guarded_ranges to dispatch_reader;
    end if;
end
$$;
