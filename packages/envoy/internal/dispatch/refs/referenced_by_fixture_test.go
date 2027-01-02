package refs

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const referencedByFootnoteDocuments = 20

type referencedByFixture struct {
	database        *store.Store
	issue           string
	privateIssue    string
	privateRows     []referencedByArmRow
	privateEnd      referencedByArmRow
	privateDocument string
	items           []referencedByItem
	reservedRows    []referencedByReply
}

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
	seed.reservedForAlice(&fixture)
	if private {
		createPrivateReferenceProject(t, seed.tx, "PRIV")
		seed.issue("PRIV-1", new("ACME-1"), seed.at(199))
		seed.issue("PRIV-2", nil, seed.at(15))
		privateComment := seed.comment("PRIV-2", nil, seed.at(16))
		fixture.privateIssue = "PRIV-1"
		fixture.privateDocument, _ = seed.documentIn("PRIV", "", "secret-md", seed.at(17))
		fixture.privateRows = []referencedByArmRow{
			{"child_of", "issue", fixture.privateIssue},
			{"mentions", BlockNodeKind, seed.itemBlockLink(ItemComment, privateComment, "b1", 0, "ACME-1", seed.at(198))},
			{"mentions", "artifact", fixture.privateDocument},
			{"mentions", "ask", seed.ask("PRIV-2", seed.at(172))},
			{"mentions", "comment", seed.comment("PRIV-2", nil, seed.at(173))},
			{"mentions", "message", seed.message("PRIV-2", seed.at(174))},
		}
		for at, row := range fixture.privateRows[2:] {
			seed.mention(row.nodeKind, row.nodeID, "ACME-1", seed.at(171+at))
		}
		privateAsk, privateMessage := seed.ask("PRIV-2", seed.at(177)), seed.message("PRIV-2", seed.at(178))
		fixture.privateRows = append(fixture.privateRows,
			referencedByArmRow{"mentions", BlockNodeKind, seed.itemBlockLink(ItemAsk, privateAsk, "b1", 0, "ACME-1", seed.at(177))},
			referencedByArmRow{"mentions", BlockNodeKind, seed.itemBlockLink(ItemMessage, privateMessage, "b1", 0, "ACME-1", seed.at(178))})
		private := referencedByItem{name: "the project PRIV", hidden: readsPRIVNot}
		private.removal = append(private.removal, referencedByHiddenPost(ItemComment, privateComment)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemAsk, fixture.privateRows[3].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemComment, fixture.privateRows[4].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemMessage, fixture.privateRows[5].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemAsk, privateAsk)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemMessage, privateMessage)...)
		private.removal = append(private.removal, referencedByHiddenDocument("", nil, fixture.privateDocument).removal...)
		blockDocument, _ := seed.documentIn("PRIV", "", "secret-blocks-md", seed.at(190))
		seed.indexedBlockLinks(blockDocument, 1, seed.at(190), "The private document cites dispatch://ACME-1.\n")
		fixture.privateRows = append(fixture.privateRows, referencedByArmRow{"mentions", BlockNodeKind, seed.blockNode(blockDocument, "b1")})
		private.removal = append(private.removal, referencedByHiddenDocument("", nil, blockDocument, seed.written[blockDocument]...).removal...)
		seed.issue("PRIV-3", nil, seed.at(2))
		execFixture(t, seed.tx, "block ACME-1 from PRIV-3", `insert into issue_links (issue_key, kind, target_key, created_at) values ('PRIV-3', 'blocked_by', 'ACME-1', $1)`, seed.at(5))
		fixture.privateEnd = referencedByArmRow{"blocked_by", "issue", "PRIV-3"}
		fixture.privateRows = append(fixture.privateRows, fixture.privateEnd)
		private.removal = append(private.removal,
			referencedByRemoval{`delete from issue_links where issue_key in ('PRIV-1', 'PRIV-3')`, nil},
			referencedByRemoval{`delete from issues where key in ('PRIV-1', 'PRIV-3')`, nil})
		fixture.items = append(fixture.items, private)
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

type referencedByArmRow struct{ kind, nodeKind, nodeID string }

type referencedByArmsFixture struct {
	database *store.Store
	issue    string
	arms     map[string]referencedByArmRow
}

const (
	referencedByLens       = "66666666-6666-4666-8666-666666666661"
	referencedByConstraint = "66666666-6666-4666-8666-666666666662"
)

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
		view("comment_block_refs", "comment_block", "", ""):                          {"mentions", "block", "comment/" + citingComment + "#b1"},
		view("message_block_refs", "message_block", "", ""):                          {"mentions", "block", "message/" + citingMessage + "#b1"},
		view("ask_block_refs", "ask_block", "", ""):                                  {"mentions", "block", "ask/" + citingAsk + "#b1"},
		referencedByStoredArmName(graphstore.TuplePartOf, graphstore.KindLens):       {graphstore.TuplePartOf, graphstore.KindLens, referencedByLens},
		referencedByStoredArmName(graphstore.TuplePartOf, graphstore.KindConstraint): {graphstore.TuplePartOf, graphstore.KindConstraint, referencedByConstraint},
	}}
}

type referencedByCountFixture struct {
	database *store.Store
	issue    string
	dropped  []inEdgeKey
}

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

const referencedByMissingUUID = "00000000-0000-4000-8000-000000000404"

func newReferencedByCountFixture(t *testing.T) referencedByCountFixture {
	t.Helper()
	database := storetest.Open(t)
	// A later release stores a post to one session as a comment with no issue and no document, on a
	// schema without comments_one_owner_or_session, and this build's loaders resolve neither it nor its blocks.
	// The seed's transaction cannot drop the constraint once it holds a comment's pending triggers.
	if _, err := database.Pool.Exec(context.Background(), `alter table comments drop constraint comments_one_owner_or_session`); err != nil {
		t.Fatalf("drop comments_one_owner_or_session, as that release's schema does: %v", err)
	}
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
		dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: kind, fromID: id})
	}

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
		dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: kind.BlockKind(), fromID: removed})
	}

	direct := scanFixture(t, seed.tx, "send a direct message", `
		insert into messages (author, body, target, created_at)
		values ('{"kind":"user","id":"alice"}', 'A direct message.', 'session:s1', $1) returning id::text`, seed.at(4))
	directBlock := seed.itemBlock(ItemMessage, direct, "b1", new(0), seed.at(4))
	seed.mention(ItemMessage.BlockKind(), directBlock, "ACME-1", next())
	dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: ItemMessage.BlockKind(), fromID: directBlock})

	post := seed.comment("ACME-2", nil, seed.at(4))
	postBlock := seed.itemBlock(ItemComment, post, "b1", new(0), seed.at(4))
	execFixture(t, seed.tx, "take the post's issue away", `update comments set issue_key = null where id = $1::uuid`, post)
	seed.mention("comment", post, "ACME-1", next())
	seed.mention(ItemComment.BlockKind(), postBlock, "ACME-1", next())
	dropped = append(dropped,
		inEdgeKey{kind: "mentions", fromKind: "comment", fromID: post},
		inEdgeKey{kind: "mentions", fromKind: ItemComment.BlockKind(), fromID: postBlock})

	gone := seed.comment("ACME-2", nil, seed.at(5))
	goneAt := next()
	seed.itemBlockLink(ItemComment, gone, "b1", 0, "ACME-1", goneAt)
	execFixture(t, seed.tx, "delete a comment", `
		update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, gone, goneAt)
	execFixture(t, seed.tx, "take the deleted comment's block and its link out of it", `
		with unlinked as (delete from comment_block_refs where comment_id = $1::uuid)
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
	dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: BlockNodeKind, fromID: deletedRefKey + "#b1"})

	ownComment := seed.comment("ACME-1", nil, seed.at(9))
	seed.mention("comment", ownComment, "ACME-1", next())
	ownAsk := seed.ask("ACME-1", seed.at(10))
	seed.mention("ask", ownAsk, "ACME-1", next())
	ownMessage := seed.message("ACME-1", seed.at(11))
	seed.mention("message", ownMessage, "ACME-1", next())
	notes, _ := seed.document("", "notes-md", seed.at(17))
	seed.indexedBlockLinks(notes, 1, next(), "A note on dispatch://ACME-1.\n")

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

func createPrivateReferenceProject(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	execFixture(t, tx, "create the private project "+key, `
		insert into projects (key, name, default_assignee, visibility) values ($1, $1 || ' project', 'alice', 'private')`, key)
}

type referencedBySeed struct {
	t       *testing.T
	ctx     context.Context
	tx      pgx.Tx
	written map[string][]referencedByTuples
}

func beginReferencedBySeed(t *testing.T, database *store.Store) *referencedBySeed {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return &referencedBySeed{t: t, ctx: ctx, tx: tx, written: map[string][]referencedByTuples{}}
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

func (s *referencedBySeed) issue(key string, parent *string, at time.Time) {
	s.t.Helper()
	project, number, _ := strings.Cut(key, "-")
	execFixture(s.t, s.tx, "create "+key, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank, created_at, updated_at)
		values ($1, $2, $3::int, 'Issue '||$1, $4, '{"kind":"user","id":"alice"}', 'U', $5, $5)`, key, project, number, parent, at)
}

func (s *referencedBySeed) document(issue, slug string, at time.Time) (string, string) {
	s.t.Helper()
	return s.documentIn("ACME", issue, slug, at)
}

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

func (s *referencedBySeed) itemBlockLink(kind ItemKind, item, blockID string, position int, issue string, at time.Time) string {
	s.t.Helper()
	tables, _ := kind.tables()
	node := s.itemBlock(kind, item, blockID, &position, at)
	execFixture(s.t, s.tx, "cite "+issue+" from "+node, `
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', $5)`, item, blockID, node, issue, at)
	return node
}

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

func (s *referencedBySeed) storeNode(kind, id, project string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "write the "+kind+" "+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, 'project', 'live', $3, '{"kind":"user","id":"alice"}', 0, nullif($4, ''))`, kind, id, at, project)
}

func (s *referencedBySeed) storeTuple(fromKind, fromID, kind, toKind, toID string, at time.Time) {
	s.t.Helper()
	execFixture(s.t, s.tx, "write "+fromKind+" "+fromID+" -"+kind+"-> "+toKind+" "+toID, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0)`, fromKind, fromID, kind, toKind, toID, at)
}

type referencedByReply struct {
	what, kind, id string
}

func (s *referencedBySeed) reservedForAlice(fixture *referencedByFixture) {
	s.t.Helper()
	fixture.reservedRows = []referencedByReply{
		{what: "a lens reserved for alice", kind: graphstore.KindLens, id: "77777777-7777-4777-8777-777777777775"},
		{what: "a constraint reserved for alice", kind: graphstore.KindConstraint, id: "77777777-7777-4777-8777-777777777776"},
	}
	for at, row := range fixture.reservedRows {
		stored := StoredKindOf(row.kind)
		s.storeNode(stored, row.id, "ACME", s.at(148+at))
		reserveForAuthor(s.t, s.tx, stored, row.id)
		s.storeTuple(stored, row.id, graphstore.TuplePartOf, "issue", "ACME-1", s.at(148+at))
		fixture.items = append(fixture.items, referencedByHiddenNode(row.what, reservedForAlice, stored, row.id))
	}
}

func (s *referencedBySeed) blockNode(document, blockID string) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "read block "+blockID+" of "+document, `
		select node_id from document_blocks where artifact_id = $1::uuid and block_id = $2`, document, blockID)
}

func (s *referencedBySeed) anchoredComment(issue, document string, at time.Time) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "anchor a comment of "+issue+" to "+document, `
		insert into comments (issue_key, author, body, anchor, created_at)
		values ($1, '{"kind":"user","id":"bob"}', 'A comment.', jsonb_build_object('artifact_id', $2::text, 'version', 1), $3)
		returning id::text`, issue, document, at)
}

func (f referencedByFixture) oracle(t *testing.T, reader referencedByReader, query ReferencedByQuery) referencedByList {
	t.Helper()
	return referencedByR3(t, f.database.Pool, reader, query, 0, f.items...).list
}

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
			values ('ACME-1', 'ACME', 1, 'The issue', '{"kind":"user","id":"alice"}', 'U'),
			       ('ACME-2', 'ACME', 2, 'The one that holds the comments', '{"kind":"user","id":"alice"}', 'V')`, nil},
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
		{"write each document's own links, one of ten into the issue", `
			insert into refs (from_kind, from_id, to_kind, to_id, created_at)
			select 'artifact', a.id::text, 'issue', 'ACME-' || n, $1::timestamptz
			from artifacts a cross join generate_series(1, 10) n where a.project_key = 'ACME'`, []any{referencedByEpoch}},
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
		{"write the comments", `
			insert into comments (issue_key, author, body, created_at)
			select 'ACME-2', '{"kind":"user","id":"alice"}', 'A comment.', $2::timestamptz + make_interval(mins => 200000 + c)
			from generate_series(1, $1::int) c`, []any{firstPageComments, referencedByEpoch}},
		{"index the comments' blocks", `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', 'sha', 'A block.', created_at, 1, created_at from comments`, nil},
		{"write the links of the comments' blocks", `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at)
			select id, 'b1', 'comment/' || id || '#b1', 'issue', 'ACME-1', 'mentions', created_at from comments`, nil},
		{"write each comment's own link", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at)
			select 'comment', id::text, 'issue', 'ACME-1', 'mentions', created_at from comments`, nil},
	} {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := pool.Exec(ctx, "analyze projects, issues, artifacts, graph_nodes, document_blocks, refs, block_refs, comments, comment_blocks, comment_block_refs, graph_tuples"); err != nil {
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
