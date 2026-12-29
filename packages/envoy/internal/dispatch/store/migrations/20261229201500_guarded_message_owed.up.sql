-- 20261229201500_guarded_message_owed.up.sql
--
-- A room can apply the first part of a page's message while the queue of waiting parts has no space
-- for the rest. The sender then keeps the rest and sends it again. These columns let the room know
-- it as a part of the same message, so that it is judged with the sizes of the first part and gets
-- no text limit of its own.
--
--   original  the message: the version of the row that stored its first part. Null where that is the
--             row's own version. A later part of one message is stored by a later row, and version
--             names the row that holds the bytes.
--   owed      true where the sender keeps the range and no row holds its bytes. Null where the row
--             that version names holds them.
--
-- waiting_deletes takes a third state for a deletion: held is 2 where the sender keeps the deletion.
-- Every row of one message holds the same sizes and waiting_deletes, whatever its version. A row
-- with owed has sizes. A reader refuses any other content as a history that cannot load.
--
-- Neither column holds text or a digest of text.
--
-- The nullable columns have no defaults, so adding them rewrites no rows and holds ACCESS EXCLUSIVE
-- only for the catalog write. The read role needs an explicit grant for these safe columns.
-- An image rollback leaves the columns in place; the down script is for a manual schema rollback.
alter table doc_guarded_ranges
    add column original bigint,
    add column owed boolean;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (original, owed) on public.doc_guarded_ranges to dispatch_reader;
    end if;
end
$$;
