-- 20261116150000 creates the marker-unmarking trigger functions and attaches them to eight tables
-- (before update on comment_deliveries and message_deliveries, after update on comment_blocks,
-- message_blocks, ask_blocks, comment_block_refs, message_block_refs and ask_block_refs), and
-- nothing else: no row is read or rewritten, no row that exists before it can violate anything it
-- adds, and the triggers run only on updates written after it. The SHARE ROW EXCLUSIVE locks the
-- triggers' catalogue writes take are released with the migration's own transaction.
select 0;
