package refs

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referencedByFootnoteDocuments is how many documents of the main seed cite its issue from a
// block whose excerpt calls a footnote; one more document cites it in its own text, its stored
// excerpt calling one too.
const referencedByFootnoteDocuments = 20

// referencedByFixture is the main seed: the issue ACME-1 and every link into it, and, where the
// seed writes them, the child issue of PRIV and the node id of the block of a comment on an issue
// of PRIV that link it.
type referencedByFixture struct {
	database                   *store.Store
	issue                      string
	privateIssue, privateBlock string
}

// newReferencedByFixture writes the main seed, each link at a minute of its own past
// referencedByEpoch but where two share one on purpose. Newest first, the issue is cited by:
//
//   - a child issue (minute 130), a blocking issue (128) and a document attached to the issue
//     (126), which also cites it from a block (60): one source whose rows stand apart;
//   - a document of 25 blocks (120 down to 24, every four minutes), whose rows stand on both
//     sides of the first page's end and interleave with every other source;
//   - a block of a document no current version holds (115), and a source of a node kind this
//     build does not know (114), neither of which is a row;
//   - a comment reserved for alice, in its own text (111);
//   - an ask's two parts, at one minute (110);
//   - the issue's own message (109), comment (108) and ask's part (107), which the new page leaves
//     out;
//   - two documents whose blocks interleave, at 101, 103, 105 and at 102, 104, 106, and beside the
//     block at 105 a comment's block of the same minute;
//   - another issue's message (100);
//   - ten comments, each from a block (minutes 20 to 92, every eight) and in its own text, which
//     the block's link hides;
//   - referencedByFootnoteDocuments documents, each from a block whose excerpt calls a footnote
//     (14 to 90, every four) through the store's tuples, and in its own text, which the block's
//     link hides;
//   - and one document in its own text alone (50), whose stored excerpt calls a footnote.
//
// With private, the private project PRIV adds a child issue of ACME-1 (125) and a block of a
// comment on its own issue (61), each the only link of its source.
func newReferencedByFixture(t *testing.T, private bool) referencedByFixture {
	t.Helper()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(1))
	seed.issue("ACME-5", nil, seed.at(2))

	seed.issue("ACME-3", new("ACME-1"), seed.at(130))
	seed.issue("ACME-4", nil, seed.at(3))
	execFixture(t, seed.tx, "block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-4', 'blocked_by', 'ACME-1', $1)`, seed.at(128))
	plan, _ := seed.document("ACME-1", "plan-md", seed.at(126))
	seed.indexedBlockLinks(plan, 1, seed.at(60), "The plan of dispatch://ACME-1.\n")

	wide, wideRefKey := seed.document("", "wide-md", seed.at(4))
	for block := range 25 {
		seed.oldBlockLink(wide, wideRefKey, "w"+strconv.Itoa(block), "A wide block.", "ACME-1", seed.at(120-4*block))
	}
	gone, goneRefKey := seed.document("", "gone-md", seed.at(5))
	execFixture(t, seed.tx, "cite from a block no version holds", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
		values ($1::uuid, 'b1', $2, 'issue', 'ACME-1', 'mentions', 1, $3)`, gone, goneRefKey+"#b1", seed.at(115))
	seed.mention("future", "x#y", "ACME-1", seed.at(114))

	reserved := seed.comment("ACME-2", nil, seed.at(111))
	seed.mention("comment", reserved, "ACME-1", seed.at(111))
	reserveForAuthor(t, seed.tx, "comment", reserved)

	parted := seed.ask("ACME-2", seed.at(6))
	seed.itemBlockLink(ItemAsk, parted, "b1", 0, "ACME-1", seed.at(110))
	seed.itemBlockLink(ItemAsk, parted, "b2", 1, "ACME-1", seed.at(110))

	ownMessage := seed.message("ACME-1", seed.at(7))
	seed.itemBlockLink(ItemMessage, ownMessage, "b1", 0, "ACME-1", seed.at(109))
	ownComment := seed.comment("ACME-1", nil, seed.at(8))
	seed.itemBlockLink(ItemComment, ownComment, "b1", 0, "ACME-1", seed.at(108))
	ownAsk := seed.ask("ACME-1", seed.at(9))
	seed.itemBlockLink(ItemAsk, ownAsk, "b1", 0, "ACME-1", seed.at(107))

	first, firstRefKey := seed.document("", "first-md", seed.at(10))
	second, secondRefKey := seed.document("", "second-md", seed.at(11))
	for block := range 3 {
		seed.oldBlockLink(first, firstRefKey, "b"+strconv.Itoa(block+1), "First's block.", "ACME-1", seed.at(101+2*block))
		seed.oldBlockLink(second, secondRefKey, "b"+strconv.Itoa(block+1), "Second's block.", "ACME-1", seed.at(102+2*block))
	}
	tie := seed.comment("ACME-5", nil, seed.at(12))
	seed.itemBlockLink(ItemComment, tie, "b1", 0, "ACME-1", seed.at(105))

	otherMessage := seed.message("ACME-2", seed.at(13))
	seed.itemBlockLink(ItemMessage, otherMessage, "b1", 0, "ACME-1", seed.at(100))

	for number := range 10 {
		at := seed.at(20 + 8*number)
		comment := seed.comment("ACME-2", nil, at)
		seed.itemBlockLink(ItemComment, comment, "b1", 0, "ACME-1", at)
		seed.mention("comment", comment, "ACME-1", at)
	}
	for number := range referencedByFootnoteDocuments {
		at := seed.at(14 + 4*number)
		document, _ := seed.document("", "note-"+strconv.Itoa(number+1)+"-md", at)
		seed.indexedBlockLinks(document, 1, at, "Cites dispatch://ACME-1 with a note[^1].\n", "[^1]: The note.\n")
		seed.mention("artifact", document, "ACME-1", at)
	}
	mentioning, _ := seed.document("", "mentioning-md", seed.at(50))
	execFixture(t, seed.tx, "cite ACME-1 in the mentioning document's text", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', 'ACME-1', 'mentions', $2, 'b1', 'Its own note[^2] cites dispatch://ACME-1.', 1)`, mentioning, seed.at(50))

	fixture := referencedByFixture{database: database, issue: "ACME-1"}
	if private {
		createPrivateReferenceProject(t, seed.tx, "PRIV")
		seed.issue("PRIV-1", new("ACME-1"), seed.at(125))
		seed.issue("PRIV-2", nil, seed.at(15))
		privateComment := seed.comment("PRIV-2", nil, seed.at(16))
		fixture.privateIssue = "PRIV-1"
		fixture.privateBlock = seed.itemBlockLink(ItemComment, privateComment, "b1", 0, "ACME-1", seed.at(61))
	}

	var footnoted int
	if err := seed.tx.QueryRow(seed.ctx, `
		select count(*) from document_blocks d join block_refs r on r.from_node = d.node_id
		where r.to_kind = 'issue' and r.to_id = 'ACME-1' and strpos(d.excerpt, '[^') > 0`).Scan(&footnoted); err != nil {
		t.Fatalf("count the footnoted blocks: %v", err)
	}
	if footnoted != referencedByFootnoteDocuments {
		t.Fatalf("%d blocks citing ACME-1 hold an excerpt that calls a footnote; the seed wrote %d", footnoted, referencedByFootnoteDocuments)
	}
	seed.commit()
	return fixture
}

// referencedByArmRow is what an arm's edge is in the list: its kind and its citing node, kind and
// id.
type referencedByArmRow struct{ kind, nodeKind, nodeID string }

// referencedByArmsFixture is one edge into the issue of each arm of graph_edges that can point at
// an issue: its database, its issue, and the row each arm's edge is, by the arm's name
// (referencedByArmNames).
type referencedByArmsFixture struct {
	database *store.Store
	issue    string
	arms     map[string]referencedByArmRow
}

// The lens, the constraint and the finding of a lens of the arms' seed, each placed on ACME-1 by
// its part_of tuple.
const (
	referencedByLens       = "66666666-6666-4666-8666-666666666661"
	referencedByConstraint = "66666666-6666-4666-8666-666666666662"
	referencedByFinding    = "lens/66666666-6666-4666-8666-666666666663#f1"
)

// newReferencedByArmsFixture writes one edge into ACME-1 of each arm of graph_edges that can point
// at an issue, as TestBacklinkCountsReadArmByArmAgreeWithTheView's fixture writes them, and the
// store's own part_of out of a lens, a constraint and a finding of a lens, as
// writeBacklinkReasoning writes them.
func newReferencedByArmsFixture(t *testing.T) referencedByArmsFixture {
	t.Helper()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", new("ACME-1"), seed.at(1))
	seed.issue("ACME-3", nil, seed.at(2))
	execFixture(t, seed.tx, "block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-3', 'blocked_by', 'ACME-1', $1)`, seed.at(3))
	attached, _ := seed.document("ACME-1", "attached-md", seed.at(4))
	mentioning := seed.comment("ACME-3", nil, seed.at(5))
	seed.mention("comment", mentioning, "ACME-1", seed.at(5))
	oldDocument, oldRefKey := seed.document("", "old-md", seed.at(6))
	seed.oldBlockLink(oldDocument, oldRefKey, "b1", "An old block.", "ACME-1", seed.at(6))
	storeDocument, storeRefKey := seed.document("", "store-md", seed.at(7))
	seed.indexedBlockLinks(storeDocument, 1, seed.at(7), "Cites dispatch://ACME-1.\n")
	citingComment := seed.comment("ACME-3", nil, seed.at(8))
	seed.itemBlockLink(ItemComment, citingComment, "b1", 0, "ACME-1", seed.at(8))
	citingMessage := seed.message("ACME-3", seed.at(9))
	seed.itemBlockLink(ItemMessage, citingMessage, "b1", 0, "ACME-1", seed.at(9))
	citingAsk := seed.ask("ACME-3", seed.at(10))
	seed.itemBlockLink(ItemAsk, citingAsk, "b1", 0, "ACME-1", seed.at(10))
	seed.storeNode(graphstore.KindLens, referencedByLens, "ACME", seed.at(11))
	seed.storeTuple(graphstore.KindLens, referencedByLens, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(11))
	seed.storeNode(graphstore.KindConstraint, referencedByConstraint, "ACME", seed.at(12))
	seed.storeTuple(graphstore.KindConstraint, referencedByConstraint, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(12))
	seed.storeNode(BlockNodeKind, referencedByFinding, "ACME", seed.at(13))
	seed.storeTuple(BlockNodeKind, referencedByFinding, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(13))
	seed.commit()
	view := func(table, fromKind, kind, toKind string) string {
		return graphViewArm{table: table, fromKind: fromKind, kind: kind, toKind: toKind}.String()
	}
	return referencedByArmsFixture{database: database, issue: "ACME-1", arms: map[string]referencedByArmRow{
		view("issues", "issue", "child_of", "issue"):                                 {"child_of", "issue", "ACME-2"},
		view("issue_links", "issue", "blocked_by", "issue"):                          {"blocked_by", "issue", "ACME-3"},
		view("artifacts", "artifact", "attached_to", "issue"):                        {"attached_to", "artifact", attached},
		view("refs", "", "", ""):                                                     {"mentions", "comment", mentioning},
		view("block_refs", "block", "", ""):                                          {"mentions", "block", oldRefKey + "#b1"},
		view("graph_tuples", "", "", ""):                                             {"mentions", "block", storeRefKey + "#b1"},
		view("graph_tuples", graphstore.KindLensBlock, "", ""):                       {graphstore.TuplePartOf, graphstore.KindLensBlock, referencedByFinding},
		view("comment_block_refs", "comment_block", "", ""):                          {"mentions", "block", "comment/" + citingComment + "#b1"},
		view("message_block_refs", "message_block", "", ""):                          {"mentions", "block", "message/" + citingMessage + "#b1"},
		view("ask_block_refs", "ask_block", "", ""):                                  {"mentions", "block", "ask/" + citingAsk + "#b1"},
		referencedByStoredArmName(graphstore.TuplePartOf, graphstore.KindLens):       {graphstore.TuplePartOf, graphstore.KindLens, referencedByLens},
		referencedByStoredArmName(graphstore.TuplePartOf, graphstore.KindConstraint): {graphstore.TuplePartOf, graphstore.KindConstraint, referencedByConstraint},
	}}
}

// referencedByCountFixture is the count's seed: its database, its issue, and the key of each row
// of the whole read's statement it holds that resolveNodes leaves out.
type referencedByCountFixture struct {
	database *store.Store
	issue    string
	dropped  []inEdgeKey
}

// referencedByMissingSource is, for each source kind nodeRegistry resolves, the id of a source of
// that kind that names no node, in the form that kind's ids take.
var referencedByMissingSource = map[string]string{
	"artifact":                 referencedByMissingUUID,
	"ask":                      referencedByMissingUUID,
	"comment":                  referencedByMissingUUID,
	"message":                  referencedByMissingUUID,
	"ask_block":                "ask/" + referencedByMissingUUID + "#b1",
	"comment_block":            "comment/" + referencedByMissingUUID + "#b1",
	"message_block":            "message/" + referencedByMissingUUID + "#b1",
	"block":                    "missing-md#b1",
	"component":                "ACME/missing",
	"issue":                    "ACME-404",
	graphstore.KindPerson:      "missing",
	graphstore.KindSession:     "missing",
	graphstore.KindRole:        "missing",
	graphstore.KindPage:        "missing",
	ResultNodeKind:             referencedByMissingUUID,
	graphstore.KindLensKind:    "missing",
	graphstore.KindConstraint:  referencedByMissingUUID,
	graphstore.KindLens:        referencedByMissingUUID,
	graphstore.KindLensBlock:   "lens/" + referencedByMissingUUID + "#f1",
	graphstore.KindRisk:        referencedByMissingUUID,
	graphstore.KindInteraction: referencedByMissingUUID,
}

// referencedByMissingUUID is a uuid no row of the count's seed holds.
const referencedByMissingUUID = "00000000-0000-4000-8000-000000000404"

// newReferencedByCountFixture writes ACME-1 and the links into it whose rows a count decided from
// each row's ids, rather than from its resolved node, could count otherwise than the pages, each
// at a minute of its own, newest first:
//
//   - for each source kind nodeRegistry resolves, a mention in refs from a source of that kind
//     that names no node (referencedByMissingSource), which that kind's loader leaves out;
//   - a mention from a person whose node is gone, which loadStoreNodes leaves out, and one from a
//     person whose node stands;
//   - for each item kind, mentions in refs, the one arm whose source kind is a column, from a
//     block of an item of ACME-2 that is current and from one taken out of it, which the kind's
//     loader leaves out (the item's own arm of block links drops such a block itself);
//   - a block of a direct message, which loadMessageBlockNodes leaves out;
//   - a comment of ACME-2 as its delete leaves it, its body emptied and its block, whose link
//     stays, taken out of it; a comment of ACME-2 deleted while its own mention stands; and a
//     message of ACME-2 deleted while its block's link stands, both of which the whole read lists;
//   - a block of a document its delete marked, in refs, which loadBlockNodes leaves out;
//   - the issue's own comment, ask and message, each in its own text, which the new page leaves
//     out, and a comment of the issue in its own text reserved for alice;
//   - a document's two blocks, one of them reserved for alice, which loadBlockNodes leaves out
//     while the statement lists it: the statement's gate spares the predicate of a document's
//     block, a kind the store reserves for nobody;
//   - ACME-2's ask and message in their own text, and a comment in its own text on a project
//     document, which belongs to no issue.
func newReferencedByCountFixture(t *testing.T) referencedByCountFixture {
	t.Helper()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(1))
	minute := 100
	next := func() time.Time {
		minute--
		return seed.at(minute)
	}
	var dropped []inEdgeKey

	for _, kind := range nodeKinds {
		id, ok := referencedByMissingSource[kind]
		if !ok {
			t.Fatalf("nodeRegistry resolves %q and referencedByMissingSource names no source of it: name one that names no node", kind)
		}
		seed.mention(kind, id, "ACME-1", next())
		dropped = append(dropped, inEdgeKey{"mentions", kind, id})
	}

	for _, person := range []struct{ id, state string }{{"carol", graphstore.StateLive}, {"dave", graphstore.StateGone}} {
		execFixture(t, seed.tx, "write the person "+person.id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $1, $3, $4, $5, '{"kind":"user","id":"alice"}', 0)`,
			graphstore.KindPerson, person.id, graphstore.VisibilityProject, person.state, seed.at(2))
		seed.mention(graphstore.KindPerson, person.id, "ACME-1", next())
	}
	dropped = append(dropped, inEdgeKey{"mentions", graphstore.KindPerson, "dave"})

	items := map[ItemKind]func(issue string, at time.Time) string{
		ItemAsk:     seed.ask,
		ItemComment: func(issue string, at time.Time) string { return seed.comment(issue, nil, at) },
		ItemMessage: seed.message,
	}
	for _, kind := range itemKinds {
		item := items[kind]("ACME-2", seed.at(3))
		current := seed.itemBlock(kind, item, "b1", new(0), seed.at(3))
		removed := seed.itemBlock(kind, item, "b2", nil, seed.at(3))
		seed.mention(kind.BlockKind(), current, "ACME-1", next())
		seed.mention(kind.BlockKind(), removed, "ACME-1", next())
		dropped = append(dropped, inEdgeKey{"mentions", kind.BlockKind(), removed})
	}

	direct := scanFixture(t, seed.tx, "send a direct message", `
		insert into messages (author, body, target, created_at)
		values ('{"kind":"user","id":"alice"}', 'A direct message.', 'session:s1', $1) returning id::text`, seed.at(4))
	directBlock := seed.itemBlock(ItemMessage, direct, "b1", new(0), seed.at(4))
	seed.mention(ItemMessage.BlockKind(), directBlock, "ACME-1", next())
	dropped = append(dropped, inEdgeKey{"mentions", ItemMessage.BlockKind(), directBlock})

	gone := seed.comment("ACME-2", nil, seed.at(5))
	goneAt := next()
	seed.itemBlockLink(ItemComment, gone, "b1", 0, "ACME-1", goneAt)
	execFixture(t, seed.tx, "delete a comment", `
		update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, gone, goneAt)
	execFixture(t, seed.tx, "take the deleted comment's block out of it", `
		update comment_blocks set position = null, removed_at = $2 where comment_id = $1::uuid`, gone, goneAt)
	withdrawn := seed.comment("ACME-2", nil, seed.at(6))
	withdrawnAt := next()
	seed.mention("comment", withdrawn, "ACME-1", withdrawnAt)
	execFixture(t, seed.tx, "delete a comment whose mention stands", `
		update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, withdrawn, withdrawnAt)
	unsent := seed.message("ACME-2", seed.at(7))
	unsentAt := next()
	seed.itemBlockLink(ItemMessage, unsent, "b1", 0, "ACME-1", unsentAt)
	execFixture(t, seed.tx, "delete a message whose block's link stands", `
		update messages set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, unsent, unsentAt)

	deleted, deletedRefKey := seed.document("", "deleted-md", seed.at(8))
	execFixture(t, seed.tx, "index the deleted document's block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
		values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'A deleted block.', 1, $3, $3)`, deleted, deletedRefKey+"#b1", seed.at(8))
	execFixture(t, seed.tx, "delete the document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, $2, '{"kind":"user","id":"alice"}')`, deleted, seed.at(8))
	seed.mention(BlockNodeKind, deletedRefKey+"#b1", "ACME-1", next())
	dropped = append(dropped, inEdgeKey{"mentions", BlockNodeKind, deletedRefKey + "#b1"})

	ownComment := seed.comment("ACME-1", nil, seed.at(9))
	seed.mention("comment", ownComment, "ACME-1", next())
	ownAsk := seed.ask("ACME-1", seed.at(10))
	seed.mention("ask", ownAsk, "ACME-1", next())
	ownMessage := seed.message("ACME-1", seed.at(11))
	seed.mention("message", ownMessage, "ACME-1", next())
	reserved := seed.comment("ACME-1", nil, seed.at(12))
	seed.mention("comment", reserved, "ACME-1", next())
	reserveForAuthor(t, seed.tx, "comment", reserved)
	notes, _ := seed.document("", "notes-md", seed.at(17))
	seed.indexedBlockLinks(notes, 1, next(), "A note on dispatch://ACME-1.\n", "A reserved note on dispatch://ACME-1.\n")
	reservedBlock := scanFixture(t, seed.tx, "read the reserved note's block", `
		select node_id from document_blocks where artifact_id = $1::uuid and block_id = 'b2'`, notes)
	reserveForAuthor(t, seed.tx, BlockNodeKind, reservedBlock)

	otherAsk := seed.ask("ACME-2", seed.at(13))
	seed.mention("ask", otherAsk, "ACME-1", next())
	otherMessage := seed.message("ACME-2", seed.at(14))
	seed.mention("message", otherMessage, "ACME-1", next())
	project, _ := seed.document("", "project-md", seed.at(15))
	unowned := scanFixture(t, seed.tx, "comment on a project document", `
		insert into comments (artifact_id, author, body, created_at)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'A comment.', $2) returning id::text`, project, seed.at(16))
	seed.mention("comment", unowned, "ACME-1", next())
	seed.commit()
	return referencedByCountFixture{database: database, issue: "ACME-1", dropped: dropped}
}

// createPrivateReferenceProject creates project key, private to alice.
func createPrivateReferenceProject(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	execFixture(t, tx, "create the private project "+key, `
		insert into projects (key, name, default_assignee, visibility) values ($1, $1 || ' project', 'alice', 'private')`, key)
}

// referencedBySeed writes a seed's rows in one transaction.
type referencedBySeed struct {
	t   *testing.T
	ctx context.Context
	tx  pgx.Tx
}

func beginReferencedBySeed(t *testing.T, database *store.Store) *referencedBySeed {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return &referencedBySeed{t: t, ctx: ctx, tx: tx}
}

func (s *referencedBySeed) at(minute int) time.Time {
	return referencedByEpoch.Add(time.Duration(minute) * time.Minute)
}

func (s *referencedBySeed) commit() {
	s.t.Helper()
	if err := s.tx.Commit(s.ctx); err != nil {
		s.t.Fatalf("commit the seed: %v", err)
	}
}

// issue writes issue key, of the project its key names, under parent when it names one, made at
// at, which is when its child_of edge stands.
func (s *referencedBySeed) issue(key string, parent *string, at time.Time) {
	s.t.Helper()
	project, number, _ := strings.Cut(key, "-")
	execFixture(s.t, s.tx, "create "+key, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank, created_at, updated_at)
		values ($1, $2, $3::int, 'Issue '||$1, $4, '{"kind":"user","id":"alice"}', 'U', $5, $5)`, key, project, number, parent, at)
}

// document writes a document of issue, or of project ACME where issue is "", made at at, which is
// when its attached_to edge stands, and answers its uuid and ref_key.
func (s *referencedBySeed) document(issue, slug string, at time.Time) (string, string) {
	s.t.Helper()
	return s.documentIn("ACME", issue, slug, at)
}

// documentIn writes a document of issue, of project, or of project alone where issue is "".
func (s *referencedBySeed) documentIn(project, issue, slug string, at time.Time) (string, string) {
	s.t.Helper()
	var id, refKey string
	if err := s.tx.QueryRow(s.ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values (nullif($1, ''), $2, $3, $3, 'doc', '{"kind":"user","id":"alice"}', $4)
		returning id::text, ref_key`, issue, project, slug, at).Scan(&id, &refKey); err != nil {
		s.t.Fatalf("create document %s: %v", slug, err)
	}
	return id, refKey
}

// indexedBlockLinks indexes version of the document whose uuid is document, at at, with a block
// for each of paragraphs, b1 on, as the block index writes it: the blocks' nodes and rows, each
// link its block holds as a block_refs row naming that node and a tuple of the store, at at.
func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, model.ArtifactBlock{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, document, version, at, markdown, blocks, located, nil, referencedByOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, graphstore.NoEvent); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", version, document, err)
	}
}

// oldBlockLink writes block blockID of a document, current, and its link to issue at at as a
// release before the store wrote it: a block_refs row that names no node, which graph_edges'
// block_refs arm answers.
func (s *referencedBySeed) oldBlockLink(document, refKey, blockID, excerpt, issue string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "index block "+blockID+" of "+refKey, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
		values ($1::uuid, $2, $3, 'paragraph', 'sha', $4, 1, $5, $5)
		on conflict do nothing`, document, blockID, refKey+"#"+blockID, excerpt, at)
	execFixture(s.t, s.tx, "cite "+issue+" from block "+blockID+" of "+refKey, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', 1, $5)`, document, blockID, refKey+"#"+blockID, issue, at)
}

// mention writes a mention of issue in the text of the node fromKind fromID, at at.
func (s *referencedBySeed) mention(fromKind, fromID, issue string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "cite "+issue+" from "+fromKind+" "+fromID, `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ($1, $2, 'issue', $3, 'mentions', $4)`,
		fromKind, fromID, issue, at)
}

func (s *referencedBySeed) comment(issue string, artifact *string, at time.Time) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "create a comment of "+issue, `
		insert into comments (issue_key, artifact_id, author, body, created_at)
		values (nullif($1, ''), $2::uuid, '{"kind":"user","id":"alice"}', 'A comment.', $3) returning id::text`, issue, artifact, at)
}

func (s *referencedBySeed) message(issue string, at time.Time) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "create a message of "+issue, `
		insert into messages (issue_key, author, body, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'A message.', $2) returning id::text`, issue, at)
}

func (s *referencedBySeed) ask(issue string, at time.Time) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "create an ask of "+issue, `
		insert into asks (issue_key, author, question, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'Which?', $2) returning id::text`, issue, at)
}

// itemBlockLink writes block blockID of the item, current at position, and its link to issue at
// at, as graph_edges' arm over the item's block links answers it, and answers the block's node id.
func (s *referencedBySeed) itemBlockLink(kind ItemKind, item, blockID string, position int, issue string, at time.Time) string {
	s.t.Helper()
	tables, _ := kind.tables()
	node := s.itemBlock(kind, item, blockID, &position, at)
	execFixture(s.t, s.tx, "cite "+issue+" from "+node, `
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', $5)`, item, blockID, node, issue, at)
	return node
}

// itemBlock writes block blockID of the item at position, made at at, or taken out of the item at
// at where position is nil, and answers its node id.
func (s *referencedBySeed) itemBlock(kind ItemKind, item, blockID string, position *int, at time.Time) string {
	s.t.Helper()
	tables, _ := kind.tables()
	node := string(kind) + "/" + item + "#" + blockID
	var removed *time.Time
	if position == nil {
		removed = &at
	}
	switch kind {
	case ItemMessage:
		execFixture(s.t, s.tx, "index block "+node, `
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at, removed_at)
			values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'A block.', $5, $5, $6)`, item, blockID, node, position, at, removed)
	default:
		execFixture(s.t, s.tx, "index block "+node, `
			insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at, removed_at)
			values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'A block.', $5, 1, $5, $6)`, item, blockID, node, position, at, removed)
	}
	return node
}

// storeNode writes a live, project-visible node of the store of kind and id, of project where it
// names one, made at at.
func (s *referencedBySeed) storeNode(kind, id, project string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "write the "+kind+" "+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, 'project', 'live', $3, '{"kind":"user","id":"alice"}', 0, nullif($4, ''))`, kind, id, at, project)
}

// storeTuple writes the store's tuple of kind out of the node fromKind fromID to the node toKind
// toID, asserting it at at.
func (s *referencedBySeed) storeTuple(fromKind, fromID, kind, toKind, toID string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "write "+fromKind+" "+fromID+" -"+kind+"-> "+toKind+" "+toID, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0)`, fromKind, fromID, kind, toKind, toID, at)
}

// writeFirstPageSeed writes ACME-1 and the first page's seed by SQL: each block's node, its row,
// its block_refs row naming that node and its asserting tuple, block b of document d at minute
// 100000 less ((b-1) * firstPageDocuments + d), so block 1 of every document is newer than block 2
// of any; and each removed link's asserting tuple and its retraction, older than every block's,
// from a block of the documents in turn that has no row. It commits and analyzes what the reads
// read.
func writeFirstPageSeed(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "ACME")
	for _, step := range []struct {
		what, statement string
		args            []any
	}{
		{"create the issue", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'The issue', '{"kind":"user","id":"alice"}', 'U')`, nil},
		{"create the documents", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'ACME', 'doc-' || d || '-md', 'doc-' || d, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, $1::int) d`, []any{firstPageDocuments}},
		{"write the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', a.ref_key || '#b' || b, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from artifacts a cross join generate_series(1, $1::int) b where a.project_key = 'ACME'`, []any{firstPageBlocks}},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'paragraph', 'sha', 'A block.', 1, now(), 'block', a.ref_key || '#b' || b
			from artifacts a cross join generate_series(1, $1::int) b where a.project_key = 'ACME'`, []any{firstPageBlocks}},
		{"write the block links", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at, node_kind, node_address)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'issue', 'ACME-1', 'mentions', 1,
			       $3::timestamptz + make_interval(mins => 100000 - ((b - 1) * $2::int + split_part(a.slug, '-', 2)::int)),
			       'block', a.ref_key || '#b' || b
			from artifacts a cross join generate_series(1, $1::int) b where a.project_key = 'ACME'`,
			[]any{firstPageBlocks, firstPageDocuments, referencedByEpoch}},
		{"state the block links as tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'block', r.node_address, r.kind, r.to_kind, r.to_id, r.created_at, '{"kind":"user","id":"alice"}', 0
			from block_refs r order by r.created_at`, nil},
		{"state the removed links", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', 'ACME/doc-' || ((k - 1) % $2::int + 1) || '-md#r' || k, 'mentions', 'issue', 'ACME-1',
			       $3::timestamptz + make_interval(secs => k), '{"kind":"user","id":"alice"}', 0, true
			from generate_series(1, $1::int) k`, []any{firstPageRemoved, firstPageDocuments, referencedByEpoch}},
		{"retract the removed links", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', 'ACME/doc-' || ((k - 1) % $2::int + 1) || '-md#r' || k, 'mentions', 'issue', 'ACME-1',
			       $3::timestamptz + make_interval(days => 1, secs => k), '{"kind":"user","id":"alice"}', 0, false
			from generate_series(1, $1::int) k`, []any{firstPageRemoved, firstPageDocuments, referencedByEpoch}},
	} {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := pool.Exec(ctx, "analyze projects, issues, artifacts, graph_nodes, document_blocks, block_refs, graph_tuples"); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	var links, tuples int
	if err := pool.QueryRow(ctx, `
		select (select count(*) from block_refs where to_kind = 'issue' and to_id = 'ACME-1'),
		       (select count(*) from graph_tuples where to_kind = 'issue' and to_id = 'ACME-1')`).Scan(&links, &tuples); err != nil {
		t.Fatalf("count the seed: %v", err)
	}
	if links != firstPageDocuments*firstPageBlocks || tuples != links+2*firstPageRemoved {
		t.Fatalf("the seed holds %d block links and %d tuples into ACME-1; it wrote %d and %d",
			links, tuples, firstPageDocuments*firstPageBlocks, firstPageDocuments*firstPageBlocks+2*firstPageRemoved)
	}
}

// movedDocumentSeed is MOV-1's list after one of its documents moved to MOV-2 (seedMovedDocument),
// in a shape where a read that answers a block by the other blocks of its own call to
// loadBlockNodes can answer otherwise than the whole read, which hands it every block of the list
// in one call. stated is the block ids of the whole read's statement, which are every reader's,
// and listed the block ids the whole read answers for the reader who, so that a seed which lost
// its shape fails (requireMovedShape) rather than passing over a list with no moved block;
// footnotes is how many documents the whole read gives footnotes to.
type movedDocumentSeed struct {
	name      string
	database  *store.Store
	stated    []string
	listed    func(who model.Actor) []string
	footnotes int
}

// movedDocumentEpoch is referencedByEpoch as SQL, the minute 0 of the moved-document seeds.
const movedDocumentEpoch = `timestamptz '2026-11-01 00:00:00+00'`

// newMovedDocumentSeeds writes the moved-document seeds, each over seedMovedDocument:
//
//   - its blocks as written, and 98 more documents attached to MOV-1: the moved document's three
//     blocks are rows of the statement that the whole read drops, since no block of the list names
//     the document's new ref_key;
//   - a fourth block of the moved document, under its new ref_key and the list's oldest link, of
//     the kind depends_on, which a read may leave out, and 50 more documents attached to MOV-1
//     between it and the three: the whole read answers all four, since its list names MOV-2/moved,
//     as one source; the three's excerpts call a footnote;
//   - one block of the moved document alone, which the whole read answers by its node id;
//   - that block beside a block of the other document reserved for alice: the statement holds both
//     for every reader, so the whole read drops the moved document's block for every reader, and
//     answers the reserved block to alice alone.
func newMovedDocumentSeeds(t *testing.T) []movedDocumentSeed {
	t.Helper()
	moved := []string{"MOV-1/moved#b1", "MOV-1/moved#b2", "MOV-1/moved#b3"}
	stays := []string{"MOV-1/stays#b1", "MOV-1/stays#b2", "MOV-1/stays#b3"}
	every := func(ids ...[]string) func(model.Actor) []string {
		listed := slices.Concat(ids...)
		return func(model.Actor) []string { return listed }
	}
	return []movedDocumentSeed{
		{
			name: "the moved document's blocks among 98 more documents",
			database: shapeMovedDocument(t, nil,
				`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
				select md5('mov-fill-' || n)::uuid, 'MOV-1', 'MOV', 'fill-' || n, 'fill ' || n, 'doc', '{"kind":"user","id":"alice"}',
				       `+movedDocumentEpoch+` + make_interval(mins => n)
				from generate_series(1, 98) n`),
			stated: slices.Concat(moved, stays), listed: every(stays),
		},
		{
			name: "the moved document's blocks in other batches than its block under its new ref_key",
			database: shapeMovedDocument(t, nil,
				`update block_refs set created_at = `+movedDocumentEpoch+` + make_interval(mins =>
					case when from_node like 'MOV-1/moved#%' then 300 else 200 end + substr(block_id, 2)::int)
				where to_id = 'MOV-1'`,
				`update document_blocks set excerpt = 'Block ' || block_id || ' [^1]' where node_id like 'MOV-1/moved#%'`,
				`update artifacts set created_at = `+movedDocumentEpoch+` + interval '150 minutes' where project_key = 'MOV'`,
				`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
				select md5('mov-fill-' || n)::uuid, 'MOV-1', 'MOV', 'fill-' || n, 'fill ' || n, 'doc', '{"kind":"user","id":"alice"}',
				       `+movedDocumentEpoch+` + make_interval(mins => 100 + n)
				from generate_series(1, 50) n`,
				`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				select id, 'b9', ref_key || '#b9', 'paragraph', 'sha', 'Block 9', 1, now() from artifacts where project_key = 'MOV' and slug = 'moved'`,
				`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
				select id, 'b9', ref_key || '#b9', 'issue', 'MOV-1', 'depends_on', 1, `+movedDocumentEpoch+`
				from artifacts where project_key = 'MOV' and slug = 'moved'`),
			stated: slices.Concat(moved, stays, []string{"MOV-2/moved#b9"}), listed: every(moved, stays, []string{"MOV-2/moved#b9"}),
			footnotes: 1,
		},
		{
			name:     "a block of the moved document alone",
			database: shapeMovedDocument(t, nil, `delete from block_refs where from_node <> 'MOV-1/moved#b1'`),
			stated:   moved[:1], listed: every(moved[:1]),
		},
		{
			name:     "a block of the moved document beside a block reserved for alice",
			database: shapeMovedDocument(t, stays[:1], `delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`),
			stated:   []string{moved[0], stays[0]},
			listed: func(who model.Actor) []string {
				if who == privateAuthor {
					return stays[:1]
				}
				return nil
			},
		},
	}
}

// shapeMovedDocument opens a database, writes seedMovedDocument into it, runs statements and reserves
// each block of reserved for alice.
func shapeMovedDocument(t *testing.T, reserved []string, statements ...string) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the moved document's shape: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("shape the moved document: %v\n%s", err, statement)
		}
	}
	for _, block := range reserved {
		reserveForAuthor(t, tx, BlockNodeKind, block)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the moved document's shape: %v", err)
	}
	return database
}

// movedDocumentReaders is referencedByReaders, each reading MOV too, the project of
// seedMovedDocument.
func movedDocumentReaders() []referencedByReader {
	readers := slices.Clone(referencedByReaders)
	for index := range readers {
		readers[index].viewer.Sees = append(slices.Clone(readers[index].viewer.Sees), "MOV")
	}
	return readers
}

// requireMovedShape fails t unless the whole read of MOV-1 holds seed's shape for who: its
// statement's block ids are seed.stated, and its answer's block ids seed.listed(who).
func requireMovedShape(t *testing.T, seed movedDocumentSeed, who model.Actor) {
	t.Helper()
	ctx := context.Background()
	query := Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "MOV-1"}
	rows, err := readEdgeRows(ctx, seed.database.Pool, who, query)
	if err != nil {
		t.Fatalf("read the statement's rows of MOV-1: %v", err)
	}
	stated := []string{}
	for _, row := range rows {
		if row.otherKind == BlockNodeKind {
			stated = append(stated, row.otherID)
		}
	}
	edges, err := Edges(ctx, seed.database.Pool, who, query)
	if err != nil {
		t.Fatalf("read the whole list of MOV-1: %v", err)
	}
	listed := []string{}
	for _, edge := range edges {
		if edge.Node.Kind == BlockNodeKind {
			listed = append(listed, edge.Node.ID)
		}
	}
	sorted := func(ids []string) []string { return slices.Sorted(slices.Values(append([]string{}, ids...))) }
	if want := sorted(seed.stated); !slices.Equal(sorted(stated), want) {
		t.Fatalf("the statement of MOV-1 holds the blocks %v; the seed means %v", sorted(stated), want)
	}
	if want := sorted(seed.listed(who)); !slices.Equal(sorted(listed), want) {
		t.Fatalf("the whole read of MOV-1 lists the blocks %v; the seed means %v", sorted(listed), want)
	}
}
