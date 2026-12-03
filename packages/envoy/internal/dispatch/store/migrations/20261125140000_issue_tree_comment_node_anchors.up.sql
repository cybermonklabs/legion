-- 20261125140000_issue_tree_comment_node_anchors.up.sql - the node a comment's anchor is on.
--
-- A comment can anchor on the text of a node that is no block of a document: a lens, a finding, a
-- risk, a constraint or a result of its issue (R31 of the issue-tree spec). Such an anchor is no
-- mark of a document, so comments.anchor, which holds a document's mark (model.Anchor), stays null
-- on that comment, and the anchor goes in a row of its own here, one per comment anchored on a
-- node, keyed by the comment's id:
--
--   issue_key     the comment's issue, as its comments row holds it: a comment anchored on a node
--                 belongs to the issue of that node, never to a document, and a comment's issue
--                 never changes.
--   node_anchor   node_kind and node_id, the node as graph_nodes keys it (a finding is kind block,
--                 id lens/<uuid>#<block id>); quote, the words it quotes; occurrence, the
--                 zero-based match of the quote in the node's text it names; and orphaned, true
--                 once a write of the node's text drops that match or a DELETE takes the node gone.
--
-- The comment's insert writes its row here in the same statement (api's queueCommentRow), and the
-- node-anchor refresh and the node DELETE write its orphaned mark (docs' NodeAnchorOrphans). The
-- comment's anchored_in and its part_of to that node are what the store holds of it; the row is
-- their projection, which graphstore.CommentAnchoredInSQL reads and the census
-- comment_anchor_block compares with the tuples. No head row reads it, so no trigger of
-- 20261127120803_issue_tree_head names the table.
--
-- Two indexes serve the reads of the table that are not by its key. comment_node_anchors_node
-- finds the comments anchored on a node, by the node's kind and id, as the refresh and the DELETE
-- read them under the owner lock every comment and node write of the issue waits on (docs'
-- nodeAnchorsOnStatement); its expressions are that read's own. comment_node_anchors_issue finds
-- the comments of an issue anchored on a node, as the tree read finds the issue's comments on text
-- (api's textCommentsStatement) and the node-anchored comment list's validator finds the anchored
-- nodes (api's issueAnchoredNodesSQL), so each is one probe of it rather than a read of every
-- comment of the issue. The table is new and empty, so both are built in this transaction.
--
-- A comment row is never deleted outside the tests; the foreign key's on delete cascade takes the
-- anchor with its comment, as a column of the comment's row went with it.
--
-- Locks. The create table and its foreign key take SHARE ROW EXCLUSIVE on comments, which waits
-- for comments' writers and for no read; no row of comments is read or rewritten, and the indexes
-- lock only the new table.
--
-- Rolling deploy. A new table nothing before this release names: the release before names neither
-- the table nor its columns, reads a comment with a null comments.anchor as one on its issue tied
-- to no text, and writes no row here, so a comment it writes holds no node anchor. Rolling back past
-- this migration is an image rollback alone; the table left behind is read by nothing that release
-- runs, and the rollback script drops it, after which each comment on a node reads as one on its
-- issue.
create table comment_node_anchors (
    comment_id uuid primary key references comments (id) on delete cascade,
    issue_key text not null,
    node_anchor jsonb not null
);

create index comment_node_anchors_node
    on comment_node_anchors ((node_anchor->>'node_kind'), (node_anchor->>'node_id'));

create index comment_node_anchors_issue on comment_node_anchors (issue_key);
