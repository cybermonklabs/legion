package refs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The heads of stored text that Dispatch sends a reader to draw with its references: a first
// line, an item's excerpt and a block's excerpt. Each is cut where no reference crosses the cut
// (text.HeadRefs), so a mention, an address, a key or a `#id` is never half of itself where it is
// drawn: `CORE-12` of `CORE-1234` would be a working link to another issue. heads_test.go holds
// every other cut of Dispatch text to the reason it is none of these.

// firstLineRunes bounds a first line, its ellipsis included: the bound contracts.OneLineSummary
// cuts a line to.
const firstLineRunes = 160

// excerptRunes bounds the head of an item's text shown beside an edge.
const excerptRunes = 240

// BlockExcerptRunes bounds the containing block a document mention's excerpt shows.
const BlockExcerptRunes = 480

// FirstLine is the line a person reads to tell one text from another: its first line that holds
// more than whitespace (contracts.FirstNonEmptyLine), cut to firstLineRunes runes with `…` as
// contracts.OneLineSummary cuts it, but where no reference crosses the cut; serverURL is the
// deployment whose dashboard URLs are references (text.HeadRefs). It is an Inbox row's subject
// and its reply's first line, and an id prefix candidate's first line.
func FirstLine(body, serverURL string) string {
	return FirstLineWithin(body, serverURL, firstLineRunes)
}

// FirstLineWithin is FirstLine cut to runes runes in place of firstLineRunes, for a surface whose
// own design gives its first line more room: a person's page shows 240 (api/person_nodes.go).
func FirstLineWithin(body, serverURL string, runes int) string {
	return text.HeadRefs(contracts.FirstNonEmptyLine(body), runes, "…", serverURL)
}

// itemExcerpt is the head of an item's text shown beside an edge (Edges): its first excerptRunes
// runes, cut where no reference crosses the cut.
func itemExcerpt(body, serverURL string) string {
	return text.HeadRefs(body, excerptRunes, "", serverURL)
}

// BlockExcerpt is a block's markdown as a mention it holds shows it and as the block's row stores
// it: its first BlockExcerptRunes runes, cut where no reference crosses the cut.
func BlockExcerpt(markdown, serverURL string) string {
	return text.HeadRefs(markdown, BlockExcerptRunes, "", serverURL)
}

// The head read of an issue's tree reads the issue's rows of the head projection
// (issue_head_nodes, graphstore.HeadRowsSQL) in one range of its primary key, where the issue is
// marked whole (issue_head_marks), and answers from them what the walk's reads answer of each node
// at the head: its place among its parent's children (TreeChild), its values and relations
// (TreeFacts), its row (TreeNodeRow), and for a document block what the block loader answers of
// it for the reader and its document_blocks row (BlockNodesAndRows). A read at a version walks the
// tuples.

// HeadRow is one row of the head projection: a node of the issue's tree as the store held it when
// a writer, or the backfill, last wrote the row.
type HeadRow struct {
	Node   Target
	Parent Target
	// Rank and Text are the node's rank and text values, nil where it holds none.
	Rank, Text *string
	// Stored says the store holds the node's graph_nodes row, whose supertag, state, visibility and
	// made_at follow.
	Stored                      bool
	Supertag, State, Visibility string
	MadeAt                      time.Time
	// Authors is the who of each authored_by the node states now, in seq order, nil where none.
	Authors []byte
	// FirstAuthors and FirstAt are, for a document block, the authors and the time of the version
	// that first held it where Dispatch knows the block was made there.
	FirstAuthors []byte
	FirstAt      *time.Time
	// Block is the document block's document_blocks row, its slug and band read off its document as
	// the head read runs; nil for any other node and for a block no row stands for.
	Block *BlockRow
	// IssueKey and Project are the block's document's issue and project.
	IssueKey *string
	// Seen says the reader may see the node, by its graph_nodes row's visibility and author, as the
	// block loader's predicate reads it.
	Seen  bool
	Facts TreeFacts
	// Item is what the row of a comment, or of a current block of one, holds of its conversation
	// row; nil for every other node.
	Item *HeadItem
	// stored is, for a row that holds an Item, the graph_nodes row's state and visibility as a
	// loader selects them (StoredRowOf), each nil where the store holds no row of the node.
	stored StoredNode
	// zeroMaker says the node's graph_nodes.made_by is the zero actor; treeBlock says the block's
	// document_blocks row belongs to an artifact of kind tree (readHeadDocuments).
	zeroMaker bool
	treeBlock bool
}

// HeadItem is what a head row holds of a comment's row (issue_head_nodes' item_ columns), as the
// comment loader reads it (loadCommentNodes), or of a current block of a comment, as the comment
// block loader and BlockTexts read it (itemBlockNodes): the comment's issue and author; the
// comment's body, or the block's text at its newest revision, nil where that revision holds none;
// when the comment was written and last edited, or the block made and changed; the comment it
// replies to (its thread's head), the comment it answers and its ask, which name its parent
// (commentReplyParent); the document its row names (artifact_id), and the document and version it
// is written on; of a block its changed revision (Version), its id, its excerpt and its position;
// and of both the comment's marks, when its author last edited it (EditedAt) and when and by whom
// it was deleted (DeletedAt, DeletedBy), as model.DeletedPostMark reads them.
type HeadItem struct {
	IssueKey                *string
	Author                  []byte
	Text                    *string
	MadeAt, ChangedAt       *time.Time
	ReplyTo, Answers, AskID *string
	ArtifactID, DocumentID  *string
	Version                 *int
	BlockID, Excerpt        *string
	Position                *int
	EditedAt, DeletedAt     *time.Time
	DeletedBy               []byte
}

// headRowsStatement is the rows of the issue $1 the head projection holds while a mark names the
// issue whole, each with whether the reader whose credential $2 binds may see it (the block
// loader's predicate, VisibleKindRow over the row's own graph_nodes columns), its stored state and
// visibility selected as a loader selects a node's (StoredRowOf, null where the store holds no row
// of it): the rows rows selects, read once and sent as they are read. The documents a document
// block's row names are read after them, by theirs (headDocumentsStatement), so no row is held
// aside to find them: holding aside the 3,000 rows of an issue of the largest plan cost the read a
// third of its time. It is built at each read, as the block loader's is (blockNodesStatement): the
// registry the predicate reads is filled by the package's init, after its variables.
//
// It sends each row only what a read answers of it. Of the prose of a role document
// (headProseSQL) it sends the row's place, its type, its state, its graph_nodes row's state and
// visibility and its document, and none of its text, its authors, its document_blocks row or its
// other values and relations. Of every other row it sends all of them, but the text sum and the
// changed version of a block only where a check may type it (headCheckSQL), and the authors of the
// version that first held a block only where the block states no authored_by of its own
// (HeadRow.BlockNode's fallback). It also sends a boolean for a block node's zero maker.
// Of a comment and of a current block of one it sends the conversation columns (headItemSQL).
//
// The test is a column of the rows, computed once a row in a subquery Postgres keeps (`offset
// 0`): as a lateral it was inlined into each column that reads it, and run fourteen times a row.
func headRowsStatement(rows string) string {
	whole := func(column string) string { return `case when not heads.prose then ` + column + ` end` }
	checked := func(column string) string {
		return `case when not heads.prose and ` + headCheckSQL + ` then ` + column + ` end`
	}
	state := `'` + graphstore.AttributeState + `'`
	return `
	with head_roles as (` + headRolesSQL + `)
	select heads.node_kind, heads.node_address, heads.parent_kind, heads.parent_address, heads.rank, ` + whole(`heads.text`) + `,
	       heads.made_at is not null, coalesce(heads.supertag, ''), ` + StoredRowOf("heads") + `,
	       heads.made_at, ` + whole(`heads.authors`) + `,
	       case when not heads.prose and heads.authors is null then heads.first_authors end, ` + whole(`heads.first_at`) + `,
	       heads.document_id::text, ` + whole(`heads.block_type`) + `, ` + checked(`heads.text_sha256`) + `, ` + checked(`heads.changed_version`) + `,
	       heads.made_at is null or ` + VisibleKindRow(BlockNodeKind, "heads", "$2") + `,
	       case when not heads.prose and heads.document_id is not null then ` + zeroActorSQL("heads.made_by") + ` else false end,
	       case when not heads.prose then heads.value_kinds when ` + state + ` = any(heads.value_kinds) then array[` + state + `] else '{}' end,
	       case when not heads.prose then heads.value_texts
	            when ` + state + ` = any(heads.value_kinds) then array[heads.value_texts[array_position(heads.value_kinds, ` + state + `)]]
	            else '{}' end,
	       case when not heads.prose then heads.relation_kinds else '{}' end,
	       case when not heads.prose then heads.relation_to_kinds else '{}' end,
	       case when not heads.prose then heads.relation_to_ids else '{}' end,
	       ` + headItemSQL + `
	from (select heads.*, coalesce(` + headProseSQL() + `, false) as prose from (` + rows + `) heads offset 0) heads
	where exists (select 1 from issue_head_marks mark where mark.issue_key = $1)`
}

// headItemSQL is a head row's conversation columns (issue_head_nodes' item_ columns) as one record,
// in the order headItemOf reads them, the author as its text, for the row of a comment and of a
// comment's block, and null for every other: seventeen columns null on each of the 3,000 other rows
// of an issue of the largest plan would be sent as 204 kB of null lengths. A record is sent in
// binary with its fields as Postgres keeps them: a jsonb array of the same columns cost the 409
// rows of an issue of the most comments 2 ms to build, a record a third of that.
const headItemSQL = `case when heads.node_kind in ('` + graphstore.KindComment + `', '` + graphstore.KindCommentBlock + `') then row(
	       heads.item_issue_key, heads.item_author::text, heads.item_text, heads.item_made_at, heads.item_changed_at,
	       heads.item_reply_to, heads.item_answers, heads.item_ask_id, heads.item_artifact_id::text, heads.item_document_id::text,
	       heads.item_version, heads.item_block_id, heads.item_excerpt, heads.item_position,
	       heads.item_edited_at, heads.item_deleted_at, heads.item_deleted_by::text) end`

// headItemOf is the item a head row's headItemSQL column holds, raw as Postgres sent it in binary,
// scanned by plan (a record's, typeMap.PlanScan of pgtype.CompositeFields); nil for a null one.
func headItemOf(plan pgtype.ScanPlan, raw []byte) (*HeadItem, error) {
	if raw == nil {
		return nil, nil
	}
	var item HeadItem
	var author, deletedBy *string
	fields := pgtype.CompositeFields{&item.IssueKey, &author, &item.Text, &item.MadeAt, &item.ChangedAt, &item.ReplyTo,
		&item.Answers, &item.AskID, &item.ArtifactID, &item.DocumentID, &item.Version, &item.BlockID, &item.Excerpt, &item.Position,
		&item.EditedAt, &item.DeletedAt, &deletedBy}
	if err := plan.Scan(raw, fields); err != nil {
		return nil, fmt.Errorf("decode the conversation columns of a head row: %w", err)
	}
	if author != nil {
		item.Author = []byte(*author)
	}
	if deletedBy != nil {
		item.DeletedBy = []byte(*deletedBy)
	}
	return &item, nil
}

// headProseSQL is the test of a head row that a read answers nothing of but its place (R2, R16):
// a block whose document_blocks row names a role document of the issue $1 - its spec, its
// Verification document, its plan (head_roles) - whose supertag names no typed block the installed
// schema declares, and whose text holds no `:::`, so its opening line opens no typed block
// (TreeNodeType): its prose, which no query of the tree answers (the tree read's excluded, which
// reads the band of the block's document). A read takes its place among its parent's children,
// its type, which is its supertag, and its state, which a gone block is left out by. Of the 3,013
// rows of an issue of the largest plan, half are such prose, and their texts, authors, values and
// relations were half of the 2.0 MB its read was sent. It is built at each read: the schema can be
// installed again.
func headProseSQL() string {
	names := pmdoc.TypedBlockNames()
	notTyped := `true`
	if len(names) > 0 {
		notTyped = `coalesce(heads.supertag, '') not in (` + store.QuoteLiterals(names) + `)`
	}
	return `heads.node_kind = '` + BlockNodeKind + `'
		and heads.document_id = any((select head_roles.ids from head_roles)::uuid[])
		and ` + notTyped + `
		and position(':::' in coalesce(heads.text, '')) = 0`
}

// headRolesSQL is the role documents of the issue $1 headProseSQL reads, by their id: the documents
// whose band (DocumentBandSQL) is the spec's, the Verification document's or the plan's.
var headRolesSQL = `select coalesce(array_agg(a.id), '{}') as ids
		from artifacts a
		where a.issue_key = $1 and ` + DocumentBandSQL("a") + ` in ('` +
	string(RankBandSpec) + `', '` + string(RankBandVerification) + `', '` + string(RankBandPlan) + `')`

// headCheckSQL is the test of a head row a check may type, whose text sum and changed version a
// read answers (a check's): its supertag is check, or its text opens a check somewhere. Every other
// block's 64-byte sum goes unread.
const headCheckSQL = `(heads.supertag = '` + graphstore.BlockTypeCheck + `' or position(':::` + graphstore.BlockTypeCheck + `' in coalesce(heads.text, '')) > 0)`

// headDocumentsStatement is, of each document $1 names, its slug, its issue and its band, and what a
// conversation item's node reads of its document (documentColumns: its project, its session, its
// kind and whether it is primary), plus whether its blocks are in a tree artifact. It also reads
// the project of each issue $2 names. The documents and issues come from the head rows
// (HeadItem), and the issues those items belong to, each read by its key once: one statement, so
// the read of the comment page (ConversationPageNodesOfHeads) adds no round trip.
var headDocumentsStatement = `
	select 'artifact', a.id::text, a.slug, a.issue_key, ` + DocumentBandSQL("a") + `, a.project_key, a.session_id, a.kind, a.is_primary,
	       a.kind = 'tree' or exists (select 1 from document_rooms r where r.artifact_id = a.id)
	from artifacts a
	where a.id = any($1::uuid[])
	union all
	select 'issue', i.key, null, null, null, i.project_key, null, null, null, false
	from issues i
	where i.key = any($2::text[])`

// headRowsWhole is every row of the issue $1, one range of issue_head_nodes' primary key.
const headRowsWhole = `select * from issue_head_nodes whole where whole.issue_key = $1`

// headRowsSkeleton is the rows of the issue $1's skeleton (HeadSkeleton): every row of a kind other
// than a block, a comment and a comment's block, each kind a range of issue_head_nodes' primary
// key, which sorts byte by byte; the blocks whose address $3 and $4 bound, a pair for each document
// of the skeleton, each a range of the key; every block of the issue that is no block of its own
// documents (headForeignSQL), through issue_head_nodes_foreign; and the comments $5 names, with
// their blocks. Each pair of bounds, and each comment of the page, is a range of its own read
// through the key (a lateral subquery Postgres keeps, `offset 0`): as a join, Postgres reckons each
// pair to keep a ninth of the issue's blocks, and over an issue of 46,000 blocks it read every row
// of the table rather than the 1,460 the pairs bound. The blocks that are no blocks of the issue's
// own documents were two ranges of the key, the addresses below `<key>/` and those from `<key>0` on,
// that one bounded by a subquery Postgres reads as a value it does not know when it plans: given
// the value itself it reckoned, off the addresses of the 9,252 comment blocks of an issue of the
// most comments, which all sort above it, that the range kept 11,875 of its 6 blocks, and read the
// whole table (45 ms of a 51 ms statement); as the subquery, it reckoned a third of the issue's
// blocks, and read the whole table where the issue held most of its rows.
var headRowsSkeleton = `
		select * from issue_head_nodes kinds where kinds.issue_key = $1 and kinds.node_kind < '` + BlockNodeKind + `'
		union all
		select * from issue_head_nodes kinds where kinds.issue_key = $1 and kinds.node_kind > '` + BlockNodeKind + `' and kinds.node_kind < '` + string(ItemComment) + `'
		union all
		select * from issue_head_nodes kinds where kinds.issue_key = $1 and kinds.node_kind > '` + ItemComment.BlockKind() + `'
		union all
		select blocks.* from unnest($3::text[], $4::text[]) bounds(low, high)
		cross join lateral (
			select * from issue_head_nodes blocks where blocks.issue_key = $1 and blocks.node_kind = '` + BlockNodeKind + `'
			  and blocks.node_address >= bounds.low and blocks.node_address < bounds.high
			offset 0) blocks
		union all
		select * from issue_head_nodes blocks where blocks.issue_key = $1 and blocks.node_kind = '` + BlockNodeKind + `' and ` + headForeignSQL + `
		union all
		select comments.* from issue_head_nodes comments
		where comments.issue_key = $1 and comments.node_kind = '` + string(ItemComment) + `' and comments.node_address = any($5::text[])
		union all
		select blocks.* from unnest($5::text[]) page(id)
		cross join lateral (
			select * from issue_head_nodes blocks where blocks.issue_key = $1 and blocks.node_kind = '` + ItemComment.BlockKind() + `'
			  and blocks.node_address >= '` + string(ItemComment) + `/' || page.id || '#' and blocks.node_address < '` + string(ItemComment) + `/' || page.id || '$'
			offset 0) blocks`

// HeadSkeleton is the part of an issue's rows the read with no view reads. Of the blocks whose
// address begins with the issue's key and `/`, the blocks of the issue's own documents, it reads
// the blocks of Documents alone, each a document's ref_key; it reads every other block, a finding
// of a lens (graphstore.FindingID) and a block of another issue's document placed under a node of
// the issue among them. Of the comments it reads those of the comment page, Comments, alone, each
// with its blocks. It reads every row of every other kind.
type HeadSkeleton struct {
	Documents []string
	Comments  []string
}

// bounds is the low and the high end of the range of addresses of the blocks of each of
// Documents: `<ref_key>#` up to `<ref_key>$`, the range's prefix with its last byte one higher,
// past which no address that begins with the prefix sorts.
func (skeleton HeadSkeleton) bounds() (low, high []string) {
	low, high = make([]string, 0, len(skeleton.Documents)), make([]string, 0, len(skeleton.Documents))
	for _, document := range skeleton.Documents {
		low, high = append(low, document+"#"), append(high, document+"$")
	}
	return low, high
}

// HeadView is the part of an issue's rows a view of its tree reads (R8), so that what a view reads
// is bounded by what it answers and not by the rest of the issue: every row of a kind other than a
// block, a comment and a comment's block, and every block that is no block of one of the issue's
// own documents, as the skeleton reads them (HeadSkeleton); of the blocks of the issue's own
// documents, each a typed block of one of Types may be - its supertag or its document_blocks type
// is one of them, or its text opens a typed block of one somewhere, which every block TreeNodeType
// types so does - and on an issue under another each block of the fragment of its tree that is its
// own (issue_trees), none of them a gone block that no document_blocks row stands for; its design
// blocks, and the first of the blocks that stand under the issue's own node in the order of its
// children (CompareSiblings), which is the memo where the issue holds one (docs' memoFirst); the
// comments Comments names, each with its blocks, and the nodes Nodes names,
// with, for each block of them, each block its moved_to tuples carry it to and the same block id in
// the room of each (block_room_address), where a walk finds the node of a comment on text whose
// anchor names a block it does not take (refs.TreeMovedTo); and the node each of those stands
// under, up its standing part_of (its row's parent) through the issue's blocks, comments and
// comments' blocks, with the blocks of each comment among them. So every node it reads stands in
// it with every node above it the issue's rows hold, and a walk of the rows reaches a node as the
// walk of the whole tree does and tells the issue's memo as it does: the first of the issue's
// children that is no conversation node is the first of those blocks or a row of another kind,
// which a view reads whole. It reads no other block under the issue's node: those are the
// top-level blocks of the spec, the Verification document and the plan, which a view that takes
// none of them would read whole otherwise (the 2,786 blocks of the plan of an issue of the largest
// plan, for its spec view). A gone block is no child of any node (newHeadTree), so no walk takes
// it, and one that no document_blocks row stands for is no start of the plan's climb
// (planSeedsOfRows) either; every other read of such a block falls back on the store, as it does
// for any node the rows do not hold. The conversion of an issue into its room leaves each block of
// its documents so at its old address (docs' retireDocuments): beside the nodes in the room of the
// typed blocks of a spec of 1,393 requirements, a spec view read those 1,398 old ones too.
//
// It finds the blocks of the issue's own documents it reads through indexes that each hold one kind
// of them (headRowsView), and of the others it reads and tests only the few those indexes hold too:
// a block whose supertag is longer than one of Types and begins with it, one whose document_blocks
// type is not its supertag, and one whose text holds a typed block other than its own. Read and
// tested one by one, the blocks of the issue's other documents were what a view's read of its rows
// cost: 40 ms of the spec view's 41 ms on an issue whose 65 other documents hold 45,008 paragraphs.
//
// Types are names of typed blocks, as a directive writes one (ASCII letters, digits, `_` and `-`):
// HeadViewRows refuses any other, since a type bounds a range of supertags and is a part of a
// pattern. A view of no types reads no typed block.
type HeadView struct {
	Types    []string
	Comments []string
	Nodes    []Target
}

// headRowsView is the rows of the issue $1 a view reads (HeadView), each read once by its key in a
// lateral subquery Postgres keeps (`offset 0`). $3 and $4 bound the addresses of the issue's own
// blocks, the blocks of its documents (`<key>/` up to `<key>0`), $5 and $6 are the view's types and
// the pattern of their opening (typedOpening), $7 the comments and $8 and $9 the kinds and the
// addresses of the nodes it names.
//
// own_blocks is the issue's blocks a view reads of their own (selected): a block whose supertag or
// document_blocks type is one of $5, or whose text opens a typed block of one somewhere, and on an
// issue under another each block of the fragment of its tree that is its own (fragment), none of
// them a gone block that no document_blocks row stands for. It reads them through the indexes of
// issue_head_nodes that hold the issue's blocks of each kind (migration
// 20261128054905_issue_tree_head_view_indexes), each arm a range or an equality of one of them,
// tests each block an arm reads with selected, and keeps a block two arms read once:
//
//   - for each type, the blocks whose supertag begins with it, one range of
//     issue_head_nodes_supertag, which sorts byte by byte, up to the type with its last byte one
//     higher (a type is a name of ASCII bytes, HeadView): the blocks of the type, and of a longer
//     name that begins with it, whose text the pattern finds the type in where it opens the longer
//     name, as `:::check` begins `:::checklist`;
//   - for each type, the blocks whose document_blocks type is it and is not their supertag
//     (issue_head_nodes_block_type): a block whose type is its supertag is in the first arm where
//     its type is one of $5;
//   - the blocks whose text holds `:::` but as no more than the opening of a typed block of their
//     own supertag at its start and fences before white space or the end (headOpenedSQL,
//     issue_head_nodes_opened): the pattern finds a type in the text of a block it leaves out only
//     at its start, where the type begins the block's supertag, so the first arm reads that block;
//   - the blocks of the fragment (issue_head_nodes_fragment).
//
// So the arms read every block selected passes, and besides those only a block whose supertag
// begins with a type and is longer, whose type is not its supertag, or whose text holds a typed
// block other than its own, each read through an index that holds it with the blocks it serves
// and none of the issue's other blocks. In one range of the key, tested one by one, those other
// blocks were the statement's time: the spec view of an issue whose 65 other documents hold 45,008
// paragraphs spent 40.23 ms of its 41.24 ms of database time a reading in this statement, and the
// spec, Verification and decisions views of an issue of the largest plan each tested the plan's
// 2,786 blocks (19.27 ms of the spec view's 21.68).
//
// No arm bounds a block's address to the issue's own documents (`<key>/` up to `<key>0`): the
// blocks past them are read whole (wanted), so one of them an arm reads too is answered once, off
// own_blocks. Bounded by that range too, an arm was read through the range rather than its own
// index, block by block, where the store held no statistics of the table: Postgres reckons a range
// whose end it does not know when it plans to keep a two-hundredth of the rows. And each type is an
// equality of its own in the first two arms, which Postgres reckons by the share of one type: of
// `block_type = any($5)`, a list it does not know when it plans, it reckoned nearly every block to
// pass, and read the 9,282 blocks of an issue in one range of the key or in one scan of the table.
//
// first_child is the first of the issue's own blocks that stand under the issue's node and are not
// gone, in the order of the issue's children (treeChildOrder): of a block, its rank byte by byte
// and then its address, and after every ranked block those with no rank, by when each was made, a
// block made at no time first, and then by address. issue_head_nodes_children holds the blocks
// under each issue's node in that order of the ranked ones, so the first is one entry of it; the
// ones with no rank are read and sorted. The first child tells the issue's memo (HeadView), and no
// other block under the issue's node is read: the spec view of an issue of the largest plan read
// the plan's top-level blocks to find it.
//
// moves is each block of Nodes and each block the moved_to tuples of one carry it to, at most
// graphstore.MovedToHops steps, as TreeMovedTo follows them at the head cut, which every tuple the
// read's snapshot holds is within; wanted is the keys of the rows it reads of its own - every row of
// a kind other than a block, a comment and a comment's block, and every block of the issue that is
// no block of its own documents (headForeignSQL, issue_head_nodes_foreign) - the parent of each
// block of own_blocks, first_child, and the blocks of moves with the same block id in the room of
// each; climbed is those and the parent of each, up through the blocks, comments and comments'
// blocks, a comment's block climbing to its comment too, which its address names
// (`comment/<uuid>#<id>`) and which the walk takes it under (docs' readConversation) where its row
// names no parent; and read is those and the blocks of each comment among them, each a range of
// the key. It answers the blocks of own_blocks off the rows own_blocks read, and every other row of
// read by its key: a selected block's row read again by its key to climb to its parent, and again
// to be answered, was two probes of the key for each of the 1,398 typed blocks of a spec view of
// 1,393 requirements. The blocks that are no blocks of the issue's own documents were two ranges of
// the key, below `<key>/` and from `<key>0` on, of which Postgres reckoned a third of the issue's
// blocks to lie in each where it did not know the bound when it planned; over a table that held one
// issue's 9,282 blocks it read each range in a scan of the whole table, 9,315 rows for none.
//
// The same block id in the room of a block of moves is block_room_address's answer, read in one
// join of each document moves names to its room rather than through the function, once a block:
// called on each of the 400 nodes the threads on text of a spec view stood on, the function took
// 12.8 ms of the statement's 44. The join answers what the function answers, one row where the
// block's document has a room (artifacts' ref_key is unique, and document_rooms' key is the
// document) and none where it has not, which the function answers null and the read left out.
var headRowsView = func() string {
	selected := `(blocks.supertag = any($5::text[]) or blocks.block_type = any($5::text[]) or ` + typedTextSQL("blocks.text", "$6") + `
			       or blocks.document_id = (select fragment.id from fragment))
			  and (blocks.document_id is not null or ` + headNotGone("blocks") + `)`
	arm := `select blocks.node_kind, blocks.node_address, blocks.parent_kind, blocks.parent_address, blocks
			from issue_head_nodes blocks
			where blocks.issue_key = $1 and blocks.node_kind = '` + BlockNodeKind + `'`
	return `
	with recursive fragment (id) as (
		select tree.artifact_id from issue_trees tree
		join issues own on own.key = tree.issue_key
		join issues above on above.key = own.parent_key
		where tree.issue_key = $1
	), own_blocks (kind, address, parent_kind, parent_address, whole) as (
		select distinct on (arms.address) arms.kind, arms.address, arms.parent_kind, arms.parent_address, arms.whole
		from (
			select typed.* from unnest($5::text[]) named (view_type)
			cross join lateral (
			` + arm + `
			  and blocks.supertag is not null
			  and blocks.supertag collate "C" >= named.view_type
			  and blocks.supertag collate "C" < left(named.view_type, -1) || chr(ascii(right(named.view_type, 1)) + 1)
			  and ` + selected + `
			offset 0) typed
			union all
			select typed.* from unnest($5::text[]) named (view_type)
			cross join lateral (
			` + arm + `
			  and blocks.block_type = named.view_type and blocks.block_type is not null and blocks.block_type is distinct from blocks.supertag
			  and ` + selected + `
			offset 0) typed
			union all
			` + arm + `
			  and ` + headOpenedSQL + `
			  and ` + selected + `
			union all
			` + arm + `
			  and blocks.document_id = (select fragment.id from fragment) and blocks.document_id is not null
			  and ` + selected + `
		) arms (kind, address, parent_kind, parent_address, whole)
		order by arms.address
	), first_child (kind, address) as (
		` + headFirstChildSQL("$1", "$3", "(select $4::text)") + `
	), moves (address, hop) as (
		select distinct named.address, 0 from unnest($8::text[], $9::text[]) named (kind, address) where named.kind = '` + BlockNodeKind + `'
		union all
		select moved.to_id, moves.hop + 1
		from moves
		cross join lateral (` + movedToStepSQL("moves.address", "true") + `) moved
		where moved.to_kind = '` + BlockNodeKind + `' and moves.hop < ` + fmt.Sprint(graphstore.MovedToHops) + `
	), wanted (kind, address) as (
		select kinds.node_kind, kinds.node_address from issue_head_nodes kinds where kinds.issue_key = $1 and kinds.node_kind < '` + BlockNodeKind + `'
		union all
		select kinds.node_kind, kinds.node_address from issue_head_nodes kinds
		where kinds.issue_key = $1 and kinds.node_kind > '` + BlockNodeKind + `' and kinds.node_kind < '` + string(ItemComment) + `'
		union all
		select kinds.node_kind, kinds.node_address from issue_head_nodes kinds where kinds.issue_key = $1 and kinds.node_kind > '` + ItemComment.BlockKind() + `'
		union all
		select blocks.node_kind, blocks.node_address from issue_head_nodes blocks
		where blocks.issue_key = $1 and blocks.node_kind = '` + BlockNodeKind + `' and ` + headForeignSQL + `
		union all
		select own_blocks.parent_kind, own_blocks.parent_address from own_blocks
		where own_blocks.parent_kind in ('` + BlockNodeKind + `', '` + string(ItemComment) + `', '` + ItemComment.BlockKind() + `')
		union all
		select first_child.kind, first_child.address from first_child
		union all
		select '` + BlockNodeKind + `', moves.address from moves where moves.hop > 0
		union all
		select '` + BlockNodeKind + `', roomed.ref_key || substr(moves.address, strpos(moves.address, '#'))
		from moves
		join (
			select document.ref_key as document, tree.ref_key
			from artifacts document
			join document_rooms room on room.artifact_id = document.id
			join artifacts tree on tree.id = room.room
			where document.ref_key in (select split_part(moves.address, '#', 1) from moves) and tree.ref_key is not null
		) roomed on roomed.document = split_part(moves.address, '#', 1)
		union all
		select '` + string(ItemComment) + `', named.id from unnest($7::text[]) named (id)
		union all
		select named.kind, named.address from unnest($8::text[], $9::text[]) named (kind, address)
	), climbed (kind, address) as (
		select wanted.kind, wanted.address from wanted
		union
		select up.kind, up.address from climbed
		cross join lateral (
			select held.parent_kind, held.parent_address from issue_head_nodes held
			where held.issue_key = $1 and held.node_kind = climbed.kind and held.node_address = climbed.address
			union all
			select '` + string(ItemComment) + `', ` + graphstore.ItemOfBlockNodeSQL("climbed.address") + `
			where climbed.kind = '` + ItemComment.BlockKind() + `'
			offset 0) up (kind, address)
		where up.kind in ('` + BlockNodeKind + `', '` + string(ItemComment) + `', '` + ItemComment.BlockKind() + `')
	), read (kind, address) as (
		select climbed.kind, climbed.address from climbed
		union
		select blocks.node_kind, blocks.node_address from climbed
		cross join lateral (
			select blocks.node_kind, blocks.node_address from issue_head_nodes blocks
			where blocks.issue_key = $1 and blocks.node_kind = '` + ItemComment.BlockKind() + `'
			  and blocks.node_address >= '` + string(ItemComment) + `/' || climbed.address || '#'
			  and blocks.node_address < '` + string(ItemComment) + `/' || climbed.address || '$'
			offset 0) blocks
		where climbed.kind = '` + string(ItemComment) + `'
	)
	select (own_blocks.whole).* from own_blocks
	union all
	select viewed.* from read
	cross join lateral (
		select * from issue_head_nodes viewed
		where viewed.issue_key = $1 and viewed.node_kind = read.kind and viewed.node_address = read.address
		offset 0) viewed
	where not exists (
		select from own_blocks held where held.kind = read.kind and held.address = read.address)`
}()

// headNotGone is the test of the head row alias names that its state value is not gone.
func headNotGone(alias string) string {
	return alias + `.value_texts[array_position(` + alias + `.value_kinds, '` + graphstore.AttributeState + `')] is distinct from '` + graphstore.StateGone + `'`
}

// headFirstChildSQL is first_child of headRowsView: the kind and the address of the first of the
// issue's own blocks that stand under the issue's node and are not gone, in the order of the
// issue's children (treeChildOrder), one row at most. issue is the SQL of the issue's key, and low
// and high that of the bounds of the addresses of its own blocks, `<key>/` up to `<key>0`.
func headFirstChildSQL(issue, low, high string) string {
	child := `blocks.issue_key = ` + issue + ` and blocks.node_kind = '` + BlockNodeKind + `' and blocks.node_address >= ` + low + ` and blocks.node_address < ` + high + `
			   and blocks.parent_kind = '` + graphstore.KindIssue + `' and blocks.parent_address = ` + issue + ` and ` + headNotGone("blocks")
	return `select firsts.kind, firsts.address from (
			(select 1, blocks.node_kind, blocks.node_address from issue_head_nodes blocks
			 where ` + child + ` and blocks.rank is not null
			 order by blocks.rank collate "C", blocks.node_address
			 limit 1)
			union all
			(select 2, blocks.node_kind, blocks.node_address from issue_head_nodes blocks
			 where ` + child + ` and blocks.rank is null
			 order by blocks.made_at nulls first, blocks.node_address
			 limit 1)
		) firsts (class, kind, address)
		order by firsts.class
		limit 1`
}

// headIssueChildrenStatement is the children of the issue $1's node that a walk of its tree may
// take first, as its head rows hold them while a mark names the issue whole (issue_head_marks), as
// a view reads them (HeadView): the first of the issue's own blocks under its node
// (headFirstChildSQL), which stands before every other of them, $2 and $3 bounding their addresses;
// every block under its node that is no block of its own documents (headForeignSQL); and every row
// under its node of a kind other than a block, a comment and a comment's block, each kind a range
// of issue_head_nodes' primary key. None of them is gone. Each answers its kind, its address, its
// rank, its text, its supertag and when it was made, whether the reader whose credential $4 binds
// may see it, as headRowsStatement reads that, and whether a document_blocks row stands for it. It
// is built at each read, as headRowsStatement is: the registry the predicate reads is filled by the
// package's init.
func headIssueChildrenStatement() string {
	under := func(alias string) string {
		return alias + `.parent_kind = '` + graphstore.KindIssue + `' and ` + alias + `.parent_address = $1 and ` + headNotGone(alias)
	}
	kinds := `select * from issue_head_nodes kinds where kinds.issue_key = $1 and ` + under("kinds") + ` and kinds.node_kind `
	return `
	select heads.node_kind, heads.node_address, heads.rank, heads.text, coalesce(heads.supertag, ''), heads.made_at,
	       heads.made_at is null or ` + VisibleKindRow(BlockNodeKind, "heads", "$4") + `, heads.document_id is not null
	from (
		select held.* from (` + headFirstChildSQL("$1", "$2", "(select $3::text)") + `) child (kind, address)
		join issue_head_nodes held on held.issue_key = $1 and held.node_kind = child.kind and held.node_address = child.address
		union all
		select * from issue_head_nodes blocks
		where blocks.issue_key = $1 and blocks.node_kind = '` + BlockNodeKind + `' and ` + headForeignSQL + ` and ` + under("blocks") + `
		union all
		` + kinds + `< '` + BlockNodeKind + `'
		union all
		` + kinds + `> '` + BlockNodeKind + `' and kinds.node_kind < '` + string(ItemComment) + `'
		union all
		` + kinds + `> '` + ItemComment.BlockKind() + `'
	) heads
	where exists (select 1 from issue_head_marks mark where mark.issue_key = $1)`
}

// HeadChild is a child of an issue's node as QueueHeadIssueChildren reads it from the issue's head
// rows: its place among the issue's children as a children read answers it (HeadRow's Child), its
// text, whether the reader may see it (HeadRow's Seen), and whether a document_blocks row stands
// for it (HeadRow's Block), which a block loader answers a block by.
type HeadChild struct {
	TreeChild
	Text       string
	Seen       bool
	Documented bool
}

// QueueHeadIssueChildren queues on batch the read of the children of the issue issueKey's node that
// a walk of its tree may take first (headIssueChildrenStatement), for who, and hands found, once
// the batch has read them, each of them the walk takes - none of workflowKinds, as newHeadTree
// keeps them out, and none that is an issue's node or a node of another issue (TreeOwns), as the
// walk passes them over - in no order. An issue no mark names whole answers none, as one with no
// child does.
func QueueHeadIssueChildren(batch *pgx.Batch, who model.Actor, issueKey string, found func([]HeadChild)) {
	batch.Queue(headIssueChildrenStatement(), issueKey, issueKey+"/", issueKey+"0", VisibilityArg(who)).Query(func(rows pgx.Rows) error {
		var children []HeadChild
		for rows.Next() {
			head := HeadRow{Parent: Target{Kind: graphstore.KindIssue, ID: issueKey}}
			var madeAt *time.Time
			var child HeadChild
			if err := rows.Scan(&head.Node.Kind, &head.Node.ID, &head.Rank, &head.Text, &head.Supertag, &madeAt, &child.Seen, &child.Documented); err != nil {
				return fmt.Errorf("read a child of the head rows of %s: %w", issueKey, err)
			}
			if slices.Contains(workflowKinds, head.Node.Kind) || !TreeOwns(issueKey, head.Node) {
				continue
			}
			if madeAt != nil {
				head.MadeAt = *madeAt
			}
			if head.Text != nil {
				child.Text = *head.Text
			}
			child.TreeChild = head.Child()
			children = append(children, child)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the children of the head rows of %s: %w", issueKey, err)
		}
		found(children)
		return nil
	})
}

// headOpenedSQL is the test of a head row of a block whose text holds `:::` other than as the
// opening of a typed block of its own supertag at its start, `:::<supertag>{`, and as fences before
// white space or the end: issue_head_nodes_opened's predicate as the migration writes it, so that
// Postgres finds the index serves the arm of headRowsView that states it. A typed block whose text
// holds no other fence opens no typed block but its own.
const headOpenedSQL = `position(':::' in coalesce(blocks.text, '')) > 0
			  and (blocks.supertag is null or not starts_with(blocks.text, ':::' || blocks.supertag || '{') or substr(blocks.text, 2) ~ ':::\S')`

// headForeignSQL is the test of a head row of a block whose address does not begin with its
// issue's key and `/`, so it is no block of one of the issue's own documents: a finding of a lens
// and a block of another issue's document placed under a node of the issue. Those are the
// addresses below `<key>/` and from `<key>0` on, byte by byte. It is issue_head_nodes_foreign's
// predicate as the migration writes it, so that Postgres finds the index serves the arm of
// headRowsView and of headRowsSkeleton that states it.
const headForeignSQL = `not starts_with(blocks.node_address, (blocks.issue_key || '/') collate "C")`

// typedOpening is the pattern of a text that opens a typed block of one of types somewhere
// (HeadView): `:::` and the type's name, which a longer name that begins with it holds too.
func typedOpening(types []string) string {
	return `:::(?:` + strings.Join(types, `|`) + `)`
}

// typedName says whether name is the name of a typed block as a directive writes one (pmdoc's
// ParseTypedDirectiveOpen): ASCII letters, digits, `_` and `-`, at least one.
func typedName(name string) bool {
	if name == "" {
		return false
	}
	for index := range len(name) {
		switch char := name[index]; {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9', char == '_', char == '-':
		default:
			return false
		}
	}
	return true
}

// typedTextSQL is the test that the SQL text column opens a typed block somewhere whose name the
// pattern param (typedOpening) names: a search for the fence `:::` first, which costs a scan of
// the bytes and which no paragraph of prose passes, and the pattern only past it, which costs far
// more a row: over the 45,000 blocks of an issue of the most blocks, the pattern alone took most
// of a view's 97 ms read of its rows.
func typedTextSQL(column, param string) string {
	return `(position(':::' in coalesce(` + column + `, '')) > 0 and ` + column + ` ~ ` + param + `)`
}

// HeadTree is the rows of one issue's tree the head projection holds, keyed by the node, and the
// children each parent holds among them, as a children read answers them (Subtrees).
type HeadTree struct {
	Rows     map[Target]*HeadRow
	children map[Target][]TreeChild
	// owners is, by its kind and its key, each document and each issue the conversation items of
	// the rows name (HeadItem), as a comment's or a comment block's node reads them
	// (headDocumentsStatement).
	owners map[[2]string]headItemOwner
}

// HeadRows is the rows of the issue issueKey's tree the head projection holds, read for who, and
// whether the issue is marked whole: an issue no mark names answers nil and false, and its read
// walks the tuples. Every marked issue holds at least its own node's row. skeleton, where it is
// set, reads the skeleton's rows alone (HeadSkeleton); nil reads every row.
func HeadRows(ctx context.Context, q Queryer, who model.Actor, issueKey string, skeleton *HeadSkeleton) (*HeadTree, bool, error) {
	statement, args := headRowsStatement(headRowsWhole), []any{issueKey, VisibilityArg(who)}
	if skeleton != nil {
		low, high := skeleton.bounds()
		comments := skeleton.Comments
		if comments == nil {
			comments = []string{}
		}
		statement, args = headRowsStatement(headRowsSkeleton), append(args, low, high, comments)
	}
	return readHeadRows(ctx, q, issueKey, statement, args)
}

// HeadViewRows is the rows of the issue issueKey's tree the head projection holds that view
// selects (HeadView), read for who, and whether the issue is marked whole, as HeadRows answers
// them. A type of view that is no typed block's name (typedName) is refused, and a view of no
// types sends no pattern, which no text matches.
func HeadViewRows(ctx context.Context, q Queryer, who model.Actor, issueKey string, view HeadView) (*HeadTree, bool, error) {
	var opening any
	if len(view.Types) > 0 {
		for _, name := range view.Types {
			if !typedName(name) {
				return nil, false, fmt.Errorf("read the head rows of %s for a view: its type %q is no typed block's name", issueKey, name)
			}
		}
		opening = typedOpening(view.Types)
	}
	comments := view.Comments
	if comments == nil {
		comments = []string{}
	}
	kinds, addresses := targetColumns(view.Nodes)
	return readHeadRows(ctx, q, issueKey, headRowsStatement(headRowsView), []any{issueKey, VisibilityArg(who), issueKey + "/", issueKey + "0",
		view.Types, opening, comments, kinds, addresses})
}

// readHeadRows reads the head rows statement, a headRowsStatement, answers with args, and builds
// the tree of the rows it answers (HeadRows).
func readHeadRows(ctx context.Context, q Queryer, issueKey, statement string, args []any) (*HeadTree, bool, error) {
	rows, err := q.Query(ctx, statement, append([]any{headArraysAsText}, args...)...)
	if err != nil {
		return nil, false, fmt.Errorf("read the head rows of %s: %w", issueKey, err)
	}
	fields, held, err := drainHeadRows(rows)
	if err != nil {
		return nil, false, fmt.Errorf("read the head rows of %s: %w", issueKey, err)
	}
	if len(held) == 0 {
		return nil, false, nil
	}
	var typeMap *pgtype.Map
	if conn := rows.Conn(); conn != nil {
		typeMap = conn.TypeMap()
	} else {
		typeMap = pgtype.NewMap()
	}
	decode := headTextsText
	if fields[headFirstArray].Format == pgx.BinaryFormatCode {
		decode = headTexts
	}
	read := make([]HeadRow, 0, len(held))
	var blocks []headBlock
	var documents, issues []string
	named := map[[2]string]bool{}
	var plans []pgtype.ScanPlan
	var itemPlan pgtype.ScanPlan
	itemColumn := headFirstArray + 5
	// One set of scan targets serves every row, each row overwriting it: a null leaves a pgtype
	// value invalid and a pointer nil, and head starts each row empty.
	var head HeadRow
	var parentKind, parentID, document, blockType, textSHA256, state, visibility pgtype.Text
	var madeAt *time.Time
	var changedVersion pgtype.Int4
	var valueKinds, valueTexts, relationKinds, relationToKinds, relationToIDs []string
	destinations := []any{&head.Node.Kind, &head.Node.ID, &parentKind, &parentID, &head.Rank, &head.Text,
		&head.Stored, &head.Supertag, &state, &visibility, &madeAt, &head.Authors, &head.FirstAuthors, &head.FirstAt,
		&document, &blockType, &textSHA256, &changedVersion, &head.Seen, &head.zeroMaker}
	arrays := []*[]string{&valueKinds, &valueTexts, &relationKinds, &relationToKinds, &relationToIDs}
	for _, raw := range held {
		head = HeadRow{}
		if plans == nil {
			plans = make([]pgtype.ScanPlan, len(destinations))
			for index, destination := range destinations {
				plans[index] = typeMap.PlanScan(fields[index].DataTypeOID, fields[index].Format, destination)
			}
		}
		for index, destination := range destinations {
			if err := plans[index].Scan(raw[index], destination); err != nil {
				return nil, false, fmt.Errorf("read the column %s of a head row of %s: %w", fields[index].Name, issueKey, err)
			}
		}
		for index, array := range arrays {
			if *array, err = decode(raw[headFirstArray+index]); err != nil {
				return nil, false, fmt.Errorf("read a head row of %s: %w", issueKey, err)
			}
		}
		if itemPlan == nil {
			itemPlan = typeMap.PlanScan(fields[itemColumn].DataTypeOID, fields[itemColumn].Format, pgtype.CompositeFields{})
		}
		if head.Item, err = headItemOf(itemPlan, raw[itemColumn]); err != nil {
			return nil, false, fmt.Errorf("read the column %s of a head row of %s: %w", fields[itemColumn].Name, issueKey, err)
		}
		head.State, head.Visibility = state.String, visibility.String
		if head.Item != nil {
			if state.Valid {
				held := state.String
				head.stored.State = &held
			}
			if visibility.Valid {
				held := visibility.String
				head.stored.Visibility = &held
			}
		}
		if parentKind.Valid && parentID.Valid {
			head.Parent = Target{Kind: parentKind.String, ID: parentID.String}
		}
		if madeAt != nil {
			head.MadeAt = *madeAt
		}
		if document.Valid {
			_, blockID, _ := strings.Cut(head.Node.ID, "#")
			blocks = append(blocks, headBlock{read: len(read), row: BlockRow{BlockID: blockID, Document: document.String,
				Type: blockType.String, TextSHA256: textSHA256.String, ChangedVersion: int(changedVersion.Int32)}})
			if key := [2]string{graphstore.KindArtifact, document.String}; !named[key] {
				named[key] = true
				documents = append(documents, document.String)
			}
		}
		if item := head.Item; item != nil {
			if item.IssueKey != nil && !named[[2]string{graphstore.KindIssue, *item.IssueKey}] {
				named[[2]string{graphstore.KindIssue, *item.IssueKey}] = true
				issues = append(issues, *item.IssueKey)
			}
			for _, document := range []*string{item.ArtifactID, item.DocumentID} {
				if document != nil && !named[[2]string{graphstore.KindArtifact, *document}] {
					named[[2]string{graphstore.KindArtifact, *document}] = true
					documents = append(documents, *document)
				}
			}
		}
		head.Facts = headFacts(head.Rank, head.Text, valueKinds, valueTexts, relationKinds, relationToKinds, relationToIDs)
		read = append(read, head)
	}
	owners, err := readHeadDocuments(ctx, q, issueKey, read, blocks, documents, issues)
	if err != nil {
		return nil, false, err
	}
	heads := make(map[Target]*HeadRow, len(read))
	for index := range read {
		heads[read[index].Node] = &read[index]
	}
	tree := newHeadTree(heads, read)
	tree.owners = owners
	return tree, true, nil
}

// drainHeadRows reads every row of the head rows statement off the connection as it arrives, each
// row's values copied into one allocation of its own, and closes the statement: its fields, and
// its rows' values, nil for a null. It decodes nothing, so Postgres sends the rows as fast as it
// writes them and the statement ends there; HeadRows decodes them after. Decoding each row as it
// arrived held the statement open while the client scanned it: of the 26 ms Postgres counted for
// the 3,013 rows of an issue of the largest plan, it spent 14 writing them and the rest waiting
// on the client to read the next.
func drainHeadRows(rows pgx.Rows) ([]pgconn.FieldDescription, [][][]byte, error) {
	defer rows.Close()
	var fields []pgconn.FieldDescription
	var held [][][]byte
	for rows.Next() {
		values := rows.RawValues()
		if fields == nil {
			fields = slices.Clone(rows.FieldDescriptions())
		}
		size := 0
		for _, value := range values {
			size += len(value)
		}
		bytes := make([]byte, size)
		row := make([][]byte, len(values))
		at := 0
		for index, value := range values {
			if value == nil {
				continue
			}
			row[index] = bytes[at : at+len(value) : at+len(value)]
			copy(row[index], value)
			at += len(value)
		}
		held = append(held, row)
	}
	rows.Close()
	return fields, held, rows.Err()
}

// headFirstArray is the column of headRowsStatement's first text[], value_kinds, which the four
// others follow: value_texts, relation_kinds, relation_to_kinds and relation_to_ids.
const headFirstArray = 20

// headArraysAsText asks Postgres for the head rows' text arrays in its text form, and every column
// of another type that a client reads apart from its text - timestamps, booleans, integers, jsonb
// and the conversation record (headItemSQL), which can be read in binary alone - in binary; pgx asks
// for every type the map does not name in text, and a text column is the same bytes either way. A
// text[] in binary carries a 20-byte header and a 4-byte length for each element, so the five
// arrays of the 3,013 rows of an issue of the largest plan are 1,114 kB in binary and 655 kB as
// text, of the 2,472 kB the rows are sent in, at about the same cost to Postgres to write: sent in
// binary with the rest, they cost that read 1.1 ms of database time. The other columns in binary
// spare Postgres formatting them, about 1 ms of that read's statement and 0.5 ms of the 409 rows of
// an issue of the most comments.
var headArraysAsText = pgx.QueryResultFormatsByOID{
	pgtype.TextArrayOID:   pgx.TextFormatCode,
	pgtype.TimestamptzOID: pgx.BinaryFormatCode,
	pgtype.BoolOID:        pgx.BinaryFormatCode,
	pgtype.Int4OID:        pgx.BinaryFormatCode,
	pgtype.JSONBOID:       pgx.BinaryFormatCode,
	pgtype.RecordOID:      pgx.BinaryFormatCode,
}

// headTextsText is a text[] of a head row in Postgres's text form (array_out): `{a,b,…}`, an
// element quoted, with `"` and `\` escaped by a backslash, where it is empty, is NULL in any case,
// or holds a brace, a comma, a quote, a backslash or white space, and a lower bound other than one
// written before it as `[lower:upper]=`. The unquoted elements are cut out of one string of the
// whole value. An empty array is the empty slice; a null one, or an unquoted NULL element, which
// no head row holds, is an error.
func headTextsText(raw []byte) ([]string, error) {
	if raw == nil {
		return nil, errors.New("a text array of a head row is null")
	}
	whole := string(raw)
	if strings.HasPrefix(whole, "[") {
		_, after, cut := strings.Cut(whole, "=")
		if !cut {
			return nil, fmt.Errorf("a text array of a head row reads %q, with no = after its bounds", whole)
		}
		whole = after
	}
	if len(whole) < 2 || whole[0] != '{' || whole[len(whole)-1] != '}' {
		return nil, fmt.Errorf("a text array of a head row reads %q, not one {…}", whole)
	}
	body := whole[1 : len(whole)-1]
	texts := make([]string, 0, strings.Count(body, ",")+1)
	if body == "" {
		return texts, nil
	}
	for at := 0; ; {
		var text string
		if body[at] == '"' {
			var element strings.Builder
			at++
			for ; at < len(body) && body[at] != '"'; at++ {
				if body[at] == '\\' && at+1 < len(body) {
					at++
				}
				element.WriteByte(body[at])
			}
			if at >= len(body) {
				return nil, fmt.Errorf("a text array of a head row reads %q, with a quote it does not close", whole)
			}
			at++
			text = element.String()
		} else {
			end := strings.IndexByte(body[at:], ',')
			if end < 0 {
				end = len(body) - at
			}
			text = body[at : at+end]
			if strings.EqualFold(text, "NULL") {
				return nil, errors.New("a text array of a head row holds a null element")
			}
			at += end
		}
		texts = append(texts, text)
		if at == len(body) {
			return texts, nil
		}
		if body[at] != ',' {
			return nil, fmt.Errorf("a text array of a head row reads %q, with %q after an element", whole, body[at])
		}
		at++
	}
}

// headTexts is a text[] of a head row as Postgres sends it in binary, where a caller's connection
// asks for it so: its dimensions, whether it holds a null and its element type, the length and
// lower bound of its one dimension, and each element's length and bytes. The elements are cut out
// of one string of the whole value, so the array costs two allocations, where a scan through its
// codec costs one an element and more: the five arrays of each of 3,000 rows are what a client
// spends most on while Postgres waits to send the next rows. An empty array is the empty slice; a
// null one, or a null element, which no head row holds, is an error.
func headTexts(raw []byte) ([]string, error) {
	if raw == nil {
		return nil, errors.New("a text array of a head row is null")
	}
	if len(raw) < 12 {
		return nil, fmt.Errorf("a text array of a head row is %d bytes, short of its header", len(raw))
	}
	dimensions := int32(binary.BigEndian.Uint32(raw))
	if dimensions == 0 {
		return []string{}, nil
	}
	if dimensions != 1 || len(raw) < 20 {
		return nil, fmt.Errorf("a text array of a head row has %d dimensions in %d bytes, not one", dimensions, len(raw))
	}
	count := int32(binary.BigEndian.Uint32(raw[12:]))
	if count < 0 {
		return nil, fmt.Errorf("a text array of a head row holds %d elements", count)
	}
	whole := string(raw)
	texts := make([]string, count)
	at := 20
	for index := range texts {
		if at+4 > len(whole) {
			return nil, errors.New("a text array of a head row ends inside an element's length")
		}
		length := int(int32(binary.BigEndian.Uint32(raw[at:])))
		at += 4
		if length < 0 {
			return nil, errors.New("a text array of a head row holds a null element")
		}
		if at+length > len(whole) {
			return nil, errors.New("a text array of a head row ends inside an element")
		}
		texts[index] = whole[at : at+length]
		at += length
	}
	return texts, nil
}

// headBlock is the document_blocks row a head row of a document block holds, read, the row's index
// among the rows read, until its document's slug and band are read (readHeadDocuments).
type headBlock struct {
	read int
	row  BlockRow
}

// readHeadDocuments reads each of documents and of issues, the documents and the issues the head
// rows read name (headDocumentsStatement), gives each row of blocks its document's issue, and its
// document_blocks row with the document's slug and band, where the document stands - a row whose
// document no artifact stands for holds neither - and answers each document and each issue that
// stands as a conversation item's node reads it (headItemOwner), by its kind and its key.
func readHeadDocuments(ctx context.Context, q Queryer, issueKey string, read []HeadRow, blocks []headBlock, documents, issues []string) (map[[2]string]headItemOwner, error) {
	owners := map[[2]string]headItemOwner{}
	if len(documents) == 0 && len(issues) == 0 {
		return owners, nil
	}
	rows, err := q.Query(ctx, headDocumentsStatement, documents, issues)
	if err != nil {
		return nil, fmt.Errorf("read the documents of the head rows of %s: %w", issueKey, err)
	}
	bands := make(map[string]string, len(documents))
	inTree := make(map[string]bool, len(documents))
	for rows.Next() {
		var kind, id string
		var band *string
		var owner headItemOwner
		var treeDoc bool
		if err := rows.Scan(&kind, &id, &owner.slug, &owner.issueKey, &band, &owner.project, &owner.session, &owner.kind, &owner.primary, &treeDoc); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a document of the head rows of %s: %w", issueKey, err)
		}
		owners[[2]string{kind, id}] = owner
		if band != nil {
			bands[id] = *band
		}
		if treeDoc {
			inTree[id] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the documents of the head rows of %s: %w", issueKey, err)
	}
	for _, block := range blocks {
		document, held := owners[[2]string{"artifact", block.row.Document}]
		if !held {
			continue
		}
		head := &read[block.read]
		head.IssueKey = document.issueKey
		row := block.row
		if document.slug != nil {
			row.Slug = *document.slug
		}
		if band := bands[block.row.Document]; band != "" {
			row.Band = band[0]
		}
		head.Block = &row
		head.treeBlock = inTree[block.row.Document]
	}
	return owners, nil
}

// newHeadTree is rows, read, with the children of each parent among them, as the children read
// answers them under it (treeChildJoins, treeChildStands, treeChildOrder): each node whose
// standing part_of names the parent, unless its kind is one of workflowKinds or its state is gone,
// in the tree's order of siblings (CompareSiblings).
func newHeadTree(rows map[Target]*HeadRow, read []HeadRow) *HeadTree {
	tree := &HeadTree{Rows: rows, children: map[Target][]TreeChild{}}
	for index := range read {
		head := &read[index]
		if head.Parent == (Target{}) || slices.Contains(workflowKinds, head.Node.Kind) || head.Gone() {
			continue
		}
		tree.children[head.Parent] = append(tree.children[head.Parent], head.Child())
	}
	for _, children := range tree.children {
		slices.SortFunc(children, CompareSiblings)
	}
	return tree
}

// Subtrees is what TreeSubtrees answers of the tree at the head, read from its rows: the children
// of each of parents, and of each node under them the walk of the tree of the issue owner enters
// (TreeOwns), down to the leaves, keyed by the parent, each parent's in the children read's order.
// A child the walk does not enter - an issue's node, a node of another issue - is answered under
// its parent, and nothing under it is read.
func (tree *HeadTree) Subtrees(parents []Target, owner string) map[Target][]TreeChild {
	under := map[Target][]TreeChild{}
	read := map[Target]bool{}
	for len(parents) > 0 {
		var next []Target
		for _, parent := range parents {
			if read[parent] {
				continue
			}
			read[parent] = true
			children := tree.children[parent]
			if len(children) == 0 {
				continue
			}
			under[parent] = children
			for _, child := range children {
				if TreeOwns(owner, child.Node) {
					next = append(next, child.Node)
				}
			}
		}
		parents = next
	}
	return under
}

// Under is the children of each parent the rows hold children of that match holds, each parent's
// in the children read's order: what a walk reads of a parent it takes no node to reach, as a walk
// of an issue's skeleton reads the blocks of a document it does not enter.
func (tree *HeadTree) Under(match func(Target) bool) map[Target][]TreeChild {
	under := map[Target][]TreeChild{}
	for parent, children := range tree.children {
		if match(parent) {
			under[parent] = children
		}
	}
	return under
}

// headFacts is the values and relations a head row holds, as TreeFactsOf answers them: every value
// by its attribute, the rank and the text among them, and every relation in the row's order, which
// is the facts read's. A node that states nothing answers the zero TreeFacts.
func headFacts(rank, text *string, valueKinds, valueTexts, relationKinds, relationToKinds, relationToIDs []string) TreeFacts {
	var facts TreeFacts
	if rank != nil || text != nil || len(valueKinds) > 0 {
		facts.Values = make(map[string]string, len(valueKinds)+2)
		for index, kind := range valueKinds {
			facts.Values[kind] = valueTexts[index]
		}
		if rank != nil {
			facts.Values[AttributeRank] = *rank
		}
		if text != nil {
			facts.Values[graphstore.AttributeText] = *text
		}
	}
	if len(relationKinds) > 0 {
		facts.Relations = make([]TreeRelation, len(relationKinds))
		for index, kind := range relationKinds {
			facts.Relations[index] = TreeRelation{Kind: kind, To: Target{Kind: relationToKinds[index], ID: relationToIDs[index]}}
		}
	}
	return facts
}

// Child is the node as a children read answers it under its parent (TreeChild): its rank, its
// supertag and when it was made off its row, and its type off its supertag and the opening line of
// its text (TreeNodeType).
func (head *HeadRow) Child() TreeChild {
	child := TreeChild{Parent: head.Parent, Node: head.Node, Supertag: head.Supertag, MadeAt: head.MadeAt}
	if head.Rank != nil {
		child.Rank, child.Ranked = *head.Rank, true
	}
	opening := ""
	if head.Text != nil {
		opening, _, _ = strings.Cut(*head.Text, "\n")
	}
	child.Type = TreeNodeType(head.Node.Kind, head.Node.ID, head.Supertag, opening)
	return child
}

// Row is the node's row as TreeNodeRows answers it: the zero row where the store holds none.
func (head *HeadRow) Row() TreeNodeRow {
	if !head.Stored {
		return TreeNodeRow{}
	}
	return TreeNodeRow{Supertag: head.Supertag, MadeAt: head.MadeAt}
}

// Gone says the node's state value is gone, which a children read keeps out (treeChildStands).
func (head *HeadRow) Gone() bool {
	return head.Facts.Values[graphstore.AttributeState] == graphstore.StateGone
}

// BlockNode is the document block as BlockNodesAndRows answers it for the reader the head read was
// read for: the node the block loader builds, with the members a tree read answers of it - its
// author, when it was made, its stored state and visibility, its document's issue - and whether
// the reader may see it; ok is false for a node that is no document block with a row.
func (head *HeadRow) BlockNode() (node ExcerptedNode, seen, ok bool, err error) {
	if head.Block == nil || head.Node.Kind != BlockNodeKind {
		return ExcerptedNode{}, false, false, nil
	}
	built := model.GraphNode{Kind: BlockNodeKind, ID: head.Node.ID, BlockID: head.Block.BlockID, IssueKey: head.IssueKey,
		ChangedVersion: head.Block.ChangedVersion}
	first := blockFirst{authors: head.FirstAuthors, createdAt: head.FirstAt}
	known := head.FirstAt != nil || head.FirstAuthors != nil
	first.known = &known
	var nodeMadeAt *time.Time
	if head.Stored {
		madeAt := head.MadeAt
		nodeMadeAt = &madeAt
	}
	if built.MadeBy, built.MadeAt, err = blockMaker(head.treeBlock, nodeMadeAt, head.zeroMaker, head.Authors, first); err != nil {
		return ExcerptedNode{}, false, false, fmt.Errorf("decode the maker of block %s: %w", head.Node.ID, err)
	}
	stored := StoredNode{}
	if head.Stored {
		stored = StoredNode{State: &head.State, Visibility: &head.Visibility}
	}
	setStored(&built, stored)
	return ExcerptedNode{Node: built}, head.Seen, true, nil
}
