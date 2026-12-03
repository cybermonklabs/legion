-- 20261126045005_graph_edges_20261126045005.up.sql
--
-- graph_edges_20261126045005 is the edge view this release reads (store.GraphEdgesView): the arms
-- of graph_edges as 20261125163554 left them, with the kinds this release moves into the store - a
-- message's replies, a comment's pointers, every item's blocks and their links, and an item's
-- citations - answered from the tuples, and an arm of the mentions of a person, a session or a
-- role. It states the 27 arms over the tables graph_edges reads and six over graph_tuples: the
-- tuple arm, the identity arm, the three reply arms and the item block arm.
--
-- It is a view of its own, named after the version of this migration, and `create view` creates
-- it. No relation holds that name, so the statement takes ACCESS SHARE on each relation the view
-- reads while it resolves the definition, and it takes no ACCESS EXCLUSIVE on graph_edges or on any
-- table that exists. Restating graph_edges with `create or replace view` would hold graph_edges
-- ACCESS EXCLUSIVE until the migration's transaction ends, and every reference read of every
-- serving process, of this release and of the one before, would wait behind it. graph_edges stays
-- as the release before left it, the view that release reads during a roll and after a rollback;
-- no reader of this release reads it. A later change of these arms creates a view of its own name
-- in the same way.
--
-- A message's replies. The two arms over messages - a reply's `replies_to` the message it answers
-- (in_reply_to) and its `replies_to` the block of that message it names (replies_to_block) - each
-- answer only the rows of messages whose `node_kind` is null, and the store answers a message's
-- `replies_to` only while the messages row of that message names its node. That is the split
-- 20261109215947 gave a comment's `anchored_to` and `owned_by` over the comments row, made over the
-- messages row. The messages row's node pair is the marker (migration 20261116114515). Every writer
-- of this release names the message's node in the insert that writes the row, and states the
-- message's pointers in the same transaction, under the event that stored it (api's
-- planMessageNode, graphstore.MessageFacts, and the seed). So a row this release writes goes to the
-- store's arms, a row the release before it wrote - during a roll, or after a rollback - goes to
-- its old arm, and a row either release deleted goes to neither: a build of the release before
-- deletes a row and retracts nothing, and the probes below answer no tuple whose row is gone. The
-- split is per row and not per kind for the reasons 20261109215947 gives, and one more of this
-- kind's own: a message whose replies_to end is past the store's address bound states none of its
-- pointers and names no node (graphstore.MessageFacts), so its old arms answer it for good.
--
-- What a message points at is the node the store holds of it, so the tuple of a reply to a block
-- names the block's own node: kind `block` (graphstore.KindBlock), at the address the reply's
-- replies_to_block holds, `message/<message uuid>#<block id>`, which is the node id
-- message_blocks.node_id holds for that block. That is the address the writer of an item's block
-- nodes gives a message's block, and that writer keeps it: a message block's node is
-- (block, message/<message uuid>#<block id>), never a node of a kind of its own, since the closed
-- supertag list holds no message_block. The view renders that one relation - a message's
-- `replies_to` whose far end is a `block` - under the address form the old arm answered,
-- `message_block`, so every reader keyed on that form (refs.Edges' arm over an item's blocks,
-- refs.BacklinkCounts) reads one relation whichever arm answers it, and the view never answers an
-- item's block under `block`. That relation has an arm of its own, the first of the three reply
-- arms, and the tuple arm leaves it out (its `projects` case for a message is a reply to a message
-- alone). The two arms render `replies_to` and nothing else of a message. A message's `part_of`,
-- its `addressed_to`, its `broadcast_id` (a value, which no arm reads) and its `authored_by` are no
-- arm of this view, as a page's `part_of` and a comment's `authored_by` are not: none was an edge
-- of graph_edges.
--
-- A comment's pointers. The five arms over what a comment answers - its `replies_to` the comment
-- reply_to names, its `answers` the comment answers names, its `replies_to` the ask ask_id names,
-- and its `replies_to` the comment block or the ask part replies_to_block names - each answer only
-- the rows of comments with no row of comment_tuples_stored holding `tuples_stored` true, and the
-- store answers those relations only while the comments row of the comment that states them names
-- its node and its row of comment_tuples_stored holds `tuples_stored` true: the split of a
-- message's replies, made with a marker of the comment's own (migration 20261116124447). The
-- marker is no node column. The node store names the node on every comment its writers and its
-- backfill write, pointers or none, so a test on node_kind would answer an older reply from
-- neither arm. Every writer of this release names the node in the insert that writes the comments
-- row, writes its comment_tuples_stored row right before that insert, and states the comment's
-- pointers in the same transaction, under the event that stored it (api's commentStoreWrite,
-- graphstore.CommentPointerFacts, and the seed), so the rows go to the arms as a message's do. A
-- comment whose pointer is past the store's address bound states none of them and keeps
-- tuples_stored false (graphstore.CommentPointerFacts), so its old arms answer it for good.
--
-- What a reply to a block points at is the node the store holds of that block, as for a message:
-- kind `block`, at the address the reply's replies_to_block holds, `comment/<comment uuid>#<block
-- id>` for a comment's block and `ask/<ask uuid>#<part id>` for an ask's part, which is the node id
-- comment_blocks.node_id and ask_blocks.node_id hold for it. The view renders that relation under
-- the address form the old arm answered, `comment_block` or `ask_block`, told apart by the
-- address's `ask/` prefix as the old arms tell them apart, so every reader keyed on those forms
-- reads one relation whichever arm answers it. Each of the two forms has a reply arm of its own
-- over the tuples, after the message block form's. The tuple arm renders a comment's `replies_to`
-- to a comment or an ask and its `answers` to a comment under their own kinds, which are the
-- tuple's columns, and leaves out the `replies_to` whose far end is a block (its `projects` case
-- names `comment` and `ask` far ends alone). The arms render `replies_to` and `answers` and nothing
-- else of a comment's pointers: a comment's `part_of`, its placement under what it answers, is no
-- arm of this view, as a message's `part_of` is not, since no old arm answered it.
--
-- Each reply arm renders its far end's kind and its own kind as literals of its own select list,
-- outside its `distinct on`, never as an expression over the tuple's kind, so a read keyed on the
-- far end binds the leading columns of graph_tuples_as_of_in, the store's one read index led by
-- the far end (20261109013400): (block, the address, replies_to), the reply's kind a filter of that
-- range, which a read into a block that also holds replies of the other item kind walks past as
-- well. Its `distinct on` keys the two columns its predicate leaves free, the far end's id and the
-- reply's, which that index holds by time and not by the reply, so the arm sorts the replies it
-- read of the one far end: four replies to a block are a quicksort of 25 kB. A read of any other
-- kind or of any other far end kind then compares two constants against the arm, and PostgreSQL
-- drops the arm from its plan, where a literal inside the `distinct on` would be a column of the
-- subquery that the read's kind is never pushed into, and the arm would probe graph_tuples for
-- every such read, keyed by that read's address alone. A read keyed on the near end binds
-- graph_tuples_current's, whose partial predicate the arm's literal kind proves.
--
-- Every item's blocks, their links and an item's citations. The three arms over an item's blocks
-- - a block's part_of its comment, message or ask (comment_blocks, message_blocks, ask_blocks) -
-- and the three over the links those blocks hold (comment_block_refs, message_block_refs,
-- ask_block_refs) each answer only the rows with no row in their side table (migration 20261116140000).
-- The store answers a block's part_of while the block's row names the block's node and stands at a
-- position, and a link while the link's row names that node and its block stands at a position,
-- which is the old arms' own position filter carried over. The refs arm answers only the rows with
-- no row of ref_tuples_stored (migration 20261116135959): every row of a document, which another
-- child moves, and every row of an item the store states no citation for. The store answers an
-- item's citation, its `mentions` tuple out of the item's node, while the refs row of that pair
-- stands and has its row of ref_tuples_stored. So a row this release writes goes to the store's
-- arms, a row the release before it wrote - during a roll, or after a rollback, an item of this
-- release's re-indexed by that build among them - goes to its old arm, and a row either release
-- deleted goes to neither.
--
-- Every writer of this release states those facts in the transaction that writes the rows, and
-- names the node in the insert or update that writes each row (refs.IndexItem, refs.PlanAskParts
-- and the item writer of refs rows, refs.PlanItemReplace): a block's node, kind `block`, at the
-- address its row's node_id already holds, `<item kind>/<item uuid>#<block id>`, the address a
-- reply to a block names; its part_of to the item; each link it holds, under that link's own kind
-- and to that link's own far end, as a document block's links are (refs.PlanBlocks); and the
-- item's citations, under `mentions`, to each far end its refs rows name, each row holding its row
-- of ref_tuples_stored from its own statement. An item the store holds no node of has no block node
-- and no citation either, and its rows name none and hold no such row; a block whose address, or a
-- link or a citation whose far end, is past the store's address bound is no tuple, and its row names
-- no node or holds no such row. Each of those rows is answered by its old arm for as long as that
-- is so.
--
-- An item's block is rendered under the address form the old arms answered it by, `comment_block`,
-- `message_block` or `ask_block`, so every reader keyed on those forms reads one relation whichever
-- arm answers it, and the view never answers an item's block under `block`. The item block arm,
-- the last, reads every item's blocks: its own predicate fixes the store's kind,
-- `from_kind = 'block'`, and keeps the addresses an item kind's prefix names (`comment/`,
-- `message/`, `ask/`), which is the one thing that tells an item's block from a document's, whose
-- address starts with its document's ref_key, a project key in capitals. It renders from_kind by a
-- case over that prefix. The case hides no index column: the arm's `distinct on` is the tuple
-- arm's over the four columns its predicate leaves free, so a read keyed on the far end binds
-- (to_kind, to_id) and walks the block tuples into that node once, and a read keyed on the near end
-- binds from_id beside the arm's own from_kind of `block` in graph_tuples_current; the rule against
-- a case over the tuple's kind is the tuple arm's, whose kind columns no predicate fixes. The arm
-- states `kind <> 'delivered_to'`, which leaves out no tuple, since no block states a delivery, so a
-- plan of a read keyed on the near end proves graph_tuples_current's partial predicate where that
-- index leaves that kind out, as no kind column can. The tuple arm leaves out every tuple out of an
-- address the item block arm keeps, by the same filter negated, so the two split the store's block
-- tuples: none is answered by both, and none by neither.
--
-- Two rules of 20261109215947 hold through this. A `part_of` whose from_kind is `block` is still
-- left out of the tuple arm (its `projects` case names none), because a document's block states a
-- `part_of` to its parent - its document, or the block that holds it - beside the `in_document`
-- the view renders as its part_of, and rendering both would answer a top-level block twice. An
-- item's block states no `in_document` and one `part_of`, to its item, which the item block arm
-- answers once and only where the far end is the item kind its prefix names; the tuple arm reads
-- no tuple out of an item's block at all, so neither its block nor its block_ref case meets one.
--
-- The tuple arm renders an item's citation under its own kinds, which are the tuple's columns: its
-- `projects` case names a comment's, a message's and an ask's `mentions`, and each probe binds the
-- refs row of the pair by the four columns of its primary key (from_kind, from_id, to_kind, to_id)
-- and joins its row of ref_tuples_stored by the same four columns, which is that table's primary
-- key. The marker is the row's and not its source's for the reason 20261116135959 gives: a source
-- marker would leave a row an older build writes for an item of this release's answered by neither
-- arm. The refs arm's own test is a probe of that table by the row's primary key, which adds no
-- scan of refs to that arm.
--
-- The mentions of a person, an agent's session or a role (R5). Such a `mentions` tuple runs from
-- the comment, the issue message or the document block that holds it to the identity's node: the
-- comment and message index (refs.PlanItemIndex) and the document's block index (refs.PlanBlocks)
-- append one to each identity a body names, and a comment's writer one to each target it names as
-- a delivery route and a second to the session a role resolved to (api's commentMentionFacts).
-- None of them has a row of its own: the refs and block_refs rows hold no party (refs.TargetOf), so
-- no old arm answers one, and a build of the release before this one, which reconciles those rows
-- by deleting every row of the source, deletes none of these.
--
-- Such a tuple is answered by the identity arm, which renders its kind as the literal `mentions`
-- and reads graph_tuples under `kind = 'mentions' and to_kind in ('person', 'session', 'role')`, so
-- a read of an identity's list binds (to_kind, to_id, kind) of graph_tuples_as_of_in and walks that
-- node's mentions alone, never the far more numerous tuples a person is the far end of and no arm
-- answers (every delivered_to of their mail, every authored_by of their writes). A read of any
-- other kind drops the arm from its plan, as it drops the reply arms, its kind being a constant.
-- The arm answers a tuple while its source carries the marker this release's writer of that source
-- sets:
--   a comment         its row naming the node and its comment_tuples_stored row holding
--                     tuples_stored (20261116124447);
--   a message         its row naming the node (20261116114515);
--   a document block  its document_blocks row naming the node (20261109022248).
-- An ask states no mention of an identity (its parts name none), and the arm answers none out of
-- one. An item's block holds none either: the item states its identities out of its own node, so
-- the item block arm, which reads every tuple out of an item's block, meets none.
--
-- The tuple arm leaves out what the identity arm answers, and every other tuple into a person, a
-- session or a role but the two relations into one it renders: a decision block's decided_by, whose
-- far end is the person or the session who decided, and an ask's followed_by, whose far end is the
-- session that follows it. It stays one scan of graph_tuples, so a read out of a node keyed on a
-- tie's kind - the census's (graphcensus' graphEdgesOut) among them - reads it once beside the item
-- block arm: an arm whose kind is a column cannot be dropped from a read's plan by the read's kind,
-- and a union member that tests a column against a constant with `<>` is not either, since
-- PostgreSQL folds only an equality of two constants and pulls no member carrying a WHERE into the
-- appendrel whose restrictions constraint_exclusion's `partition` tests. So the filter is written
-- as what an index search can bind: the far end before `person`, between `person` and `role`,
-- between `role` and `session` or after `session` - every kind but those three, which the column's
-- collation sorts as the alphabet does - or a tie of one of the two kinds. Under a read of a
-- person's list PostgreSQL then reads graph_tuples_as_of_in once for each of those five, each
-- search bound by (to_kind, to_id) and the range or the kinds, and combines them (BitmapOr): the
-- four ranges cannot hold the person's address, so their searches end at once, and the fifth reads
-- that person's decided_by tuples alone, never a delivered_to of their mail or an authored_by of
-- their writes. A read out of a node is keyed as before and tests the filter on what it reads, as
-- it tests the arm's other predicates. No item's block states a tuple into a person, a session or a
-- role (refs.TargetOf names no party), so the item block arm takes the tuple arm's four ranges, and
-- a read of one's list searches graph_tuples_as_of_in through ranges that end at once rather than
-- reading every block's tuples by `from_kind = 'block'`.
--
-- The tuple arm's sub-select carries 20261120122700's filter as well, spelled over all ten `when`
-- arms of its `projects` case, in the case's order: the three of 20261109215947, the two of a
-- comment's pointers, the three of an ask (20261125163553), the message's reply and the citation of
-- an item. It keeps only the kinds the arm renders before its `distinct on` sorts the tuples, and
-- the outer test that `projects` is not null is gone. The kind filter and the ranges are both tests
-- of the sub-select, and each does what the other cannot. The kind filter leaves out, as a read
-- keyed out of a node reads them, the kinds the arm never renders - a comment's authored_by, a
-- block's part_of its parent - but it binds nothing an index search into a person can take, so
-- alone it would leave a read of a person's list reading every delivered_to of their mail and
-- refusing it. The ranges bound that search and leave a read out of a node as it was. Every column
-- either reads - from_kind, from_id, kind and to_kind - is a column of the `distinct on` key, so
-- each keeps or drops whole groups of one edge's tuples and never changes which tuple of a group is
-- the newest: neither changes a row the view answers.
--
-- Measured on this pod's PostgreSQL 18.6, each arm as it was added, on an earlier set of read
-- indexes that also held graph_tuples_inbound (to_kind, to_id, kind, from_kind, from_id, seq desc),
-- and again under the four read indexes (20261109013400):
--
--   The message block reply arm, over 640,000 tuples across 11 far-end kinds, 20,000 of them
--   replies to a block, under which the arm bound the reply's kind as well and sorted nothing: a
--   read of the edges into one issue reads graph_tuples in 5 buffers and one index search in the
--   tuple arm, as graph_edges does, and in 3 buffers and one search in the reply arm, which answers
--   nothing; a read of the edges into one message block reads 3 buffers and one search in the
--   tuple arm, which answers nothing, and 7 buffers and one search in the reply arm for its four
--   replies. Under the four read indexes, over 700,000 synthetic tuples across 15 far-end kinds
--   with the same 20,000 replies, the reply arm reads those four replies in the same 7 buffers and
--   one search, and sorts them. Computing the kind inside the tuple arm instead cost every keyed
--   read that leading column: 88 buffers in 23 index searches against 5 in one, a skip scan over
--   every far-end kind, measured on the earlier set; graph_tuples_as_of_in is led by the same two
--   columns.
--
--   The comment block and ask part reply arms, over 708,845 tuples across 16 far-end kinds, 20,555
--   of them a comment's replies to a block, beside the seed at scale 0.01: every keyed read walks
--   graph_tuples in one index search per arm. A read of the edges into one comment (5 rows) reads 4
--   buffers in the tuple arm, its Index Cond (to_kind, to_id), and 3 in each comment block arm,
--   which answers nothing; into one ask (11 rows), 18 buffers in the tuple arm and 3 in each block
--   arm; into one comment block (1 row), 4 buffers in the comment block arm, its Index Cond then
--   (block, the address, replies_to, comment), 4 in the ask part arm, whose `like` keeps none of
--   them, and 3 in the tuple arm, which answers nothing; into one ask part (5 rows), 8 buffers in the
--   ask part arm and 8 in the comment block arm, whose `not like` keeps none; into one issue (86
--   rows), 4 buffers in the tuple arm and 3 in each block arm, as the message block arm reads. A read
--   of the edges out of one comment reads graph_tuples_current in one search per arm, binding
--   (from_kind, from_id) in the tuple arm and (comment, the id, replies_to, block) in each block arm.
--   Under the four read indexes, over 700,000 synthetic tuples with 20,000 of a comment's replies to
--   blocks and 20,000 of a message's, each read still walks graph_tuples in one index search per
--   arm: the comment block arm and the ask part arm read the four replies to one comment block or
--   ask part in the 7 buffers each read before and sort them, and each comment arm of a read into a
--   message block now reads its four message replies in 7 buffers, against 3, to keep none. A read
--   out of one comment binds (from_kind, from_id) of graph_tuples_as_of_out in the tuple arm, whose
--   predicate proves nothing of graph_tuples_current's `kind <> 'delivered_to'`, in 5 buffers, as
--   the earlier set's graph_tuples_current read the same comment, and (comment, the id, replies_to,
--   block) of graph_tuples_current in each block arm, in 3. Computing the block form inside the
--   tuple arm instead costs every keyed read that leading column, which the message block reply
--   arm's measurement read at 88 buffers in 23 index searches against 5 in one.
--
--   The item block arm and the citation case, over the seed at scale 0.01 (130,240 tuples across
--   14 far-end kinds, 60,644 of them out of an item's block), in shared buffers read by the whole
--   view, with them against without them (under the four read indexes, over 700,000 synthetic
--   tuples out of nodes the store does not hold, so that no arm answers a row, the whole view reads
--   30 against 24 out of one comment block, 43 against 40 into one comment, 43 against 38 out of one
--   comment and 63 against 55 into one issue):
--
--     out of one comment block (2 rows)       47 against 29
--     into one comment (2 rows)               56 against 30
--     out of one comment, its citations (2)   60 against 50
--     into one ask (4 rows)                   65 against 29
--     into one issue (15 tuples, 8 of them out of blocks; 20 rows)   219 against 102
--
--   Every arm reads graph_tuples in one index search. Out of the comment block, the item block arm
--   binds (block, the address) of graph_tuples_current and reads 22 buffers, and the tuple arm binds
--   (comment_block, the address) and finds none in 9. Into the comment, the ask and the issue, the
--   item block arm binds (to_kind, to_id) of graph_tuples_as_of_in and reads 26, 38 and 83 buffers,
--   and into the issue the tuple arm reads 101, its six citation probes among them; at this scale
--   the planner reads a citation probe through refs_to (to_kind, to_id) rather than the primary key.
--
--   With 650,000 tuples added beside the seed that no node holds (780,240 in all, 510,644 out of an
--   item's block; 1,765 into the issue read, 1,258 of those out of blocks, 756 of them an item's),
--   the read into that issue reads 10,771 buffers against 4,380. On the earlier set the item block
--   arm bound (to_kind, to_id, from_kind) of graph_tuples_inbound in a bitmap scan of 3 index
--   searches, over `kind`, and walked the 1,258 block tuples into the issue once to keep the 756 an
--   item prefix names (1,298 buffers; a `like` prefix binds no btree column under the database's
--   ICU collation), 2,857 with its link probes. The same read through one constant arm per item
--   kind read those block tuples three times, 14,875 buffers in all. The tuple arm reads 7,879: the
--   1,765 tuples into the issue, leaving the 756 out, the block_refs probes of the 502 document
--   blocks' links (1,006), and 5,045 in 506 citation probes of tuples no refs row holds, which
--   graph_edges leaves to no probe. Under the four read indexes the item block arm binds (to_kind,
--   to_id) of graph_tuples_as_of_in in one index search and filters `from_kind = 'block'` as well,
--   so it walks every tuple into the node: over 700,000 synthetic tuples, into an issue 5,000 tuples
--   reach, 1,250 of them out of blocks and none an item's, it reads 170 buffers to keep none, where
--   graph_tuples_inbound's 9 index searches over the same rows read 145.
--
-- refs.TupleKinds, the list the store's arms render and the announcer writes, holds `replies_to`, a
-- message's and a comment's reply, `answers`, a comment's, and `part_of`, an item block's
-- placement, beside the kinds graph_edges' tuple arm renders (20261109215947, 20261125163554), an
-- item's citation among them under `mentions`.
--
-- The three arms over asks and ask_followers, and the tuple arm's three joins to those rows, stay
-- for one release, as 20261125163553 keeps them: the root's own pull request deletes them.
-- kept for one release: asks-arms
--
-- Every `exists` ends in `offset 0`, for the reason 20261109215947 gives: PostgreSQL would otherwise
-- be free to plan the correlated probe as a read of the whole of its table. Each probes its table's
-- (node_kind, node_address) index once for each edge its arm would answer: message_nodes'
-- (migration 20261116114515), comments' (20261111043200), which then reads tuples_stored off the
-- comment's row of comment_tuples_stored by its primary key, and the six item block side tables'
-- (20261116140000), the two of the item kind an address's prefix names.
--
-- It is numbered after the migrations of the asks' nodes (20261125163550 to 20261125163554), and
-- not beside the migrations of the messages', the comments' and the item blocks' nodes it follows:
-- the ask arms it states test `asks.node_kind` and `ask_followers.node_kind`, which 20261125163550
-- adds, and a database runs each version once, in version order, so no version below that one can
-- state them. docs' TestGraphEdgesAnswersEveryRowEachRestatementOfItAnswered holds it to answering
-- every row graph_edges and each of graph_edges' statements from 20261109215947 on answers.
--
-- Nothing here reads, refuses or rewrites a row.

create view graph_edges_20261126045005 (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as
  select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from refs r
  where not exists (select 1 from ref_tuples_stored rts
                    where rts.from_kind = r.from_kind and rts.from_id = r.from_id
                      and rts.to_kind = r.to_kind and rts.to_id = r.to_id)
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null
  from issues where parent_key is not null
  union all
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null
  from issue_links where kind = 'blocked_by'
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null
  from artifacts where issue_key is not null
  union all
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
  where c.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = c.artifact_id
  where c.node_kind is null
  union all
  select 'comment', c.id::text, 'replies_to', 'comment', c.reply_to::text, c.created_at, null
  from comments c where c.reply_to is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'answers', 'comment', c.answers::text, c.created_at, null
  from comments c where c.answers is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'replies_to', 'ask', c.ask_id::text, c.created_at, null
  from comments c where c.ask_id is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'message', m.id::text, 'replies_to', 'message', m.in_reply_to::text, m.created_at, null
  from messages m where m.in_reply_to is not null
    and not exists (select 1 from message_nodes mn where mn.message_id = m.id and mn.node_kind is not null)
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null
  from ask_followers
  where node_kind is null
  union all
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id
  union all
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null
  from issue_component_members m join issue_components c using (issue_key)
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null
  from comment_blocks b
  where b.position is not null
    and not exists (select 1 from comment_block_nodes bn where bn.comment_id = b.comment_id and bn.block_id = b.block_id)
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null
  from message_blocks b
  where b.position is not null
    and not exists (select 1 from message_block_nodes bn where bn.message_id = b.message_id and bn.block_id = b.block_id)
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null
  from ask_blocks b
  where b.position is not null
    and not exists (select 1 from ask_block_nodes bn where bn.ask_id = b.ask_id and bn.block_id = b.block_id)
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from comment_block_ref_nodes rn
                    where rn.comment_id = r.comment_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from message_block_ref_nodes rn
                    where rn.message_id = r.message_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from ask_block_ref_nodes rn
                    where rn.ask_id = r.ask_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and c.replies_to_block not like 'ask/%'
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and c.replies_to_block like 'ask/%'
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null
    and not exists (select 1 from message_nodes mn where mn.message_id = m.id and mn.node_kind is not null)
  union all
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           case when tuple.kind = 'in_document' then 'part_of' else tuple.kind end as kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.kind as stated,
           tuple.asserted,
           case
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'comment' and tuple.kind = 'replies_to' and tuple.to_kind in ('comment', 'ask') then 'comment_pointer'
             when tuple.from_kind = 'comment' and tuple.kind = 'answers' and tuple.to_kind = 'comment' then 'comment_pointer'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
             when tuple.from_kind = 'message' and tuple.kind = 'replies_to' and tuple.to_kind = 'message' then 'message'
             when tuple.from_kind in ('comment', 'message', 'ask') and tuple.kind = 'mentions' then 'citation'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      -- The kinds the arm renders: each `when` of the `projects` case above, in its order.
      and ((tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'comment' and tuple.kind = 'replies_to' and tuple.to_kind in ('comment', 'ask'))
           or (tuple.from_kind = 'comment' and tuple.kind = 'answers' and tuple.to_kind = 'comment')
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped')
           or (tuple.from_kind = 'message' and tuple.kind = 'replies_to' and tuple.to_kind = 'message')
           or (tuple.from_kind in ('comment', 'message', 'ask') and tuple.kind = 'mentions'))
      -- No far end the identity arm answers, nor any other person, session or role but a
      -- decided_by's or a followed_by's: ranges a search into one binds.
      and (tuple.to_kind < 'person' or (tuple.to_kind > 'person' and tuple.to_kind < 'role')
           or (tuple.to_kind > 'role' and tuple.to_kind < 'session') or tuple.to_kind > 'session'
           or tuple.kind in ('decided_by', 'followed_by'))
      and not (tuple.from_kind = 'block'
               and (tuple.from_id like 'comment/%' or tuple.from_id like 'message/%' or tuple.from_id like 'ask/%'))
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and (edge.projects <> 'block_ref' or edge.stated = 'mentions'
         or block_ref_listed(block_pointer_targets(edge.from_id, edge.stated), edge.to_id))
    and case edge.projects
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block_ref' then exists (
            select 1 from block_refs projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.kind = edge.stated and projected.to_kind = edge.to_kind
              and projected.to_id = edge.to_id
            offset 0)
          when 'comment' then exists (
            select 1 from comments projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'comment_pointer' then exists (
            select 1 from comments projected
            join comment_tuples_stored cts on cts.comment_id = projected.id
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and cts.tuples_stored
            offset 0)
          when 'ask' then exists (
            select 1 from asks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask_follower' then exists (
            select 1 from ask_followers projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.session_id = edge.to_id
            offset 0)
          when 'message' then exists (
            select 1 from message_nodes projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'citation' then exists (
            select 1 from refs projected
            join ref_tuples_stored rts on rts.from_kind = projected.from_kind
              and rts.from_id = projected.from_id and rts.to_kind = projected.to_kind
              and rts.to_id = projected.to_id
            where projected.from_kind = edge.from_kind and projected.from_id = edge.from_id
              and projected.to_kind = edge.to_kind and projected.to_id = edge.to_id
              and projected.kind = edge.stated
            offset 0)
        end
  union all
  select edge.from_kind, edge.from_id, 'mentions'::text, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.kind = 'mentions' and tuple.to_kind in ('person', 'session', 'role')
    order by tuple.to_kind, tuple.to_id, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and case edge.from_kind
          when 'comment' then exists (
            select 1 from comments projected
            join comment_tuples_stored cts on cts.comment_id = projected.id
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and cts.tuples_stored
            offset 0)
          when 'message' then exists (
            select 1 from message_nodes projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
        end
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'message_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'message'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from message_nodes projected
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
      offset 0)
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'comment_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'comment'
      and tuple.to_id not like 'ask/%'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from comments projected
      join comment_tuples_stored cts on cts.comment_id = projected.id
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
        and cts.tuples_stored
      offset 0)
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'ask_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'comment'
      and tuple.to_id like 'ask/%'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from comments projected
      join comment_tuples_stored cts on cts.comment_id = projected.id
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
        and cts.tuples_stored
      offset 0)
  union all
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_id)
           case
             when tuple.from_id like 'comment/%' then 'comment_block'
             when tuple.from_id like 'message/%' then 'message_block'
             when tuple.from_id like 'ask/%' then 'ask_block'
           end as from_kind,
           tuple.from_id,
           tuple.kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.from_kind = 'block' and tuple.to_kind <> 'value'
      and (tuple.from_id like 'comment/%' or tuple.from_id like 'message/%' or tuple.from_id like 'ask/%')
      -- No block states a delivery: the literal proves graph_tuples_current's partial predicate.
      and tuple.kind <> 'delivered_to'
      -- No item's block states a tuple into a person, a session or a role (refs.TargetOf names no
      -- party): the tuple arm's ranges, so a read of one's list drops this arm's search.
      and (tuple.to_kind < 'person' or (tuple.to_kind > 'person' and tuple.to_kind < 'role')
           or (tuple.to_kind > 'role' and tuple.to_kind < 'session') or tuple.to_kind > 'session')
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = 'block' and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and case edge.from_kind
         when 'comment_block' then case
           when edge.kind = 'part_of' then edge.to_kind = 'comment' and exists (
             select 1 from comment_block_nodes projected
             join comment_blocks held on held.comment_id = projected.comment_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and held.position is not null
             offset 0)
           else exists (
             select 1 from comment_block_ref_nodes projected
             join comment_blocks held on held.comment_id = projected.comment_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and projected.kind = edge.kind and projected.to_kind = edge.to_kind
               and projected.to_id = edge.to_id and held.position is not null
             offset 0)
         end
         when 'message_block' then case
           when edge.kind = 'part_of' then edge.to_kind = 'message' and exists (
             select 1 from message_block_nodes projected
             join message_blocks held on held.message_id = projected.message_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and held.position is not null
             offset 0)
           else exists (
             select 1 from message_block_ref_nodes projected
             join message_blocks held on held.message_id = projected.message_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and projected.kind = edge.kind and projected.to_kind = edge.to_kind
               and projected.to_id = edge.to_id and held.position is not null
             offset 0)
         end
         when 'ask_block' then case
           when edge.kind = 'part_of' then edge.to_kind = 'ask' and exists (
             select 1 from ask_block_nodes projected
             join ask_blocks held on held.ask_id = projected.ask_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and held.position is not null
             offset 0)
           else exists (
             select 1 from ask_block_ref_nodes projected
             join ask_blocks held on held.ask_id = projected.ask_id and held.block_id = projected.block_id
             where projected.node_kind = 'block' and projected.node_address = edge.from_id
               and projected.kind = edge.kind and projected.to_kind = edge.to_kind
               and projected.to_id = edge.to_id and held.position is not null
             offset 0)
         end
        end;
