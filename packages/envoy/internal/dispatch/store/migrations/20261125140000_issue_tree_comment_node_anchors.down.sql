-- Run by hand: no runner applies a rollback script. Nothing references the table, and the release
-- before reads it nowhere, so it is dropped on its own, with its indexes and its foreign key; a
-- comment it held a node anchor of then reads as a comment on its issue tied to no text.
drop table if exists comment_node_anchors;
