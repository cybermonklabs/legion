package refs

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const referencedByFootnoteDocuments = 20

type referencedByFixture struct {
	database                        *store.Store
	issue                           string
	privateIssue                    string
	privateRows                     []referencedByArmRow
	privateEnd                      referencedByArmRow
	privateDocument, privateReply   string
	reservedDocument, movedDocument string
	everyReadersPerson              string
	items                           []referencedByItem
	reservedRows                    []referencedByReply
	replies                         []referencedByReply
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
	fixture.items = append(fixture.items, referencedByItem{name: "the comment " + reserved + " reserved for alice", hidden: reservedForAlice,
		removal: referencedByHiddenPost(ItemComment, reserved)})
	seed.reservedForAlice(&fixture)
	if private {
		createPrivateReferenceProject(t, seed.tx, "PRIV")
		seed.issue("PRIV-1", new("ACME-1"), seed.at(199))
		seed.issue("PRIV-2", nil, seed.at(15))
		privateComment := seed.comment("PRIV-2", nil, seed.at(16))
		fixture.privateIssue = "PRIV-1"
		fixture.privateDocument, _ = seed.documentIn("PRIV", "", "secret-md", seed.at(17))
		fixture.privateReply = seed.anchoredComment("ACME-2", fixture.privateDocument, seed.at(170))
		seed.mention("comment", fixture.privateReply, "ACME-1", seed.at(170))
		fixture.privateRows = []referencedByArmRow{
			{"child_of", "issue", fixture.privateIssue},
			{"mentions", BlockNodeKind, seed.itemBlockLink(ItemComment, privateComment, "b1", 0, "ACME-1", seed.at(198))},
			{"mentions", "artifact", fixture.privateDocument},
			{"mentions", "ask", seed.ask("PRIV-2", seed.at(172))},
			{"mentions", "comment", seed.comment("PRIV-2", nil, seed.at(173))},
			{"mentions", "message", seed.message("PRIV-2", seed.at(174))},
			{"mentions", "component", "PRIV/core"},
		}
		sourceID := scanFixture(t, seed.tx, "create PRIV's architecture source", `
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('PRIV', 'acme/priv', 'main', 1, '{"kind":"user","id":"alice"}') returning id::text`)
		snapshotID := scanFixture(t, seed.tx, "create PRIV's architecture snapshot", `
			insert into architecture_snapshots (project_key, commit, files) values ('PRIV', 'abc123', '{}'::jsonb) returning id::text`)
		execFixture(t, seed.tx, "create PRIV's component", `
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			values ('PRIV', 'core', 'Core', '', $1::bigint, $2::bigint)`, snapshotID, sourceID)
		for at, row := range fixture.privateRows[2:] {
			seed.mention(row.nodeKind, row.nodeID, "ACME-1", seed.at(171+at))
		}
		privateAsk, privateMessage := seed.ask("PRIV-2", seed.at(177)), seed.message("PRIV-2", seed.at(178))
		fixture.privateRows = append(fixture.privateRows,
			referencedByArmRow{"mentions", BlockNodeKind, seed.itemBlockLink(ItemAsk, privateAsk, "b1", 0, "ACME-1", seed.at(177))},
			referencedByArmRow{"mentions", BlockNodeKind, seed.itemBlockLink(ItemMessage, privateMessage, "b1", 0, "ACME-1", seed.at(178))})
		private := referencedByItem{name: "the project PRIV", hidden: readsPRIVNot, names: []string{fixture.privateDocument}}
		private.removal = append(private.removal, referencedByHiddenPost(ItemComment, privateComment)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemAsk, fixture.privateRows[3].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemComment, fixture.privateRows[4].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemMessage, fixture.privateRows[5].nodeID)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemAsk, privateAsk)...)
		private.removal = append(private.removal, referencedByHiddenPost(ItemMessage, privateMessage)...)
		private.removal = append(private.removal, referencedByHiddenDocumentLinks("", nil, fixture.privateDocument).removal...)
		private.removal = append(private.removal,
			referencedByRemoval{`delete from refs where from_kind = 'component' and from_id = 'PRIV/core'`, nil},
			referencedByRemoval{`delete from components where project_key = 'PRIV' and id = 'core'`, nil})
		for at, kind := range []string{graphstore.KindLens, graphstore.KindConstraint, graphstore.KindRisk} {
			id := "88888888-8888-4888-8888-88888888888" + strconv.Itoa(at+1)
			seed.storeNode(kind, id, "PRIV", seed.at(179+at))
			seed.storeTuple(kind, id, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(179+at))
			fixture.privateRows = append(fixture.privateRows, referencedByArmRow{graphstore.TuplePartOf, kind, id})
			private.removal = append(private.removal, referencedByHiddenNode("", nil, kind, id).removal...)
		}
		privateFinding := graphstore.FindingID("88888888-8888-4888-8888-888888888881", "f1")
		seed.storeNode(StoredKindOf(graphstore.KindLensBlock), privateFinding, "PRIV", seed.at(184))
		seed.storeTuple(StoredKindOf(graphstore.KindLensBlock), privateFinding, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(184))
		fixture.privateRows = append(fixture.privateRows, referencedByArmRow{graphstore.TuplePartOf, graphstore.KindLensBlock, privateFinding})
		private.removal = append(private.removal, referencedByHiddenNode("", nil, StoredKindOf(graphstore.KindLensBlock), privateFinding).removal...)
		const conversation = "session-of-alice"
		execFixture(t, seed.tx, "place "+conversation+" in PRIV", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, conversation)
		execFixture(t, seed.tx, "tie "+conversation+" to alice", `insert into session_owners (session_id, login) values ($1, 'alice')`, conversation)
		file := scanFixture(t, seed.tx, "write a file of "+conversation, `
			insert into artifacts (session_id, slug, name, kind, created_by, created_at)
			values ($1, 'talk-md', 'talk-md', 'doc', '{"kind":"user","id":"alice"}', $2) returning id::text`, conversation, seed.at(18))
		seed.indexedBlockLinks(file, 1, seed.at(182), "The conversation cites dispatch://ACME-1.\n")
		fileComment := seed.comment("", &file, seed.at(183))
		fixture.privateRows = append(fixture.privateRows,
			referencedByArmRow{"mentions", BlockNodeKind, seed.blockNode(file, "b1")},
			referencedByArmRow{"mentions", BlockNodeKind, seed.itemBlockLink(ItemComment, fileComment, "b1", 0, "ACME-1", seed.at(183))})
		private.removal = append(private.removal, referencedByHiddenPost(ItemComment, fileComment)...)
		private.removal = append(private.removal, referencedByHiddenDocument("", nil, file, seed.written[file]...).removal...)
		const privateRole, privateSession = "legion-priv-planner", "session-of-priv"
		execFixture(t, seed.tx, "place "+privateSession+" in PRIV", `insert into session_projects (session_id, project_key) values ($1, 'PRIV')`, privateSession)
		for at, source := range []struct{ kind, id string }{
			{graphstore.KindRole, privateRole},
			{graphstore.KindSession, privateSession},
			{graphstore.KindPage, graphstore.RolePageID(privateRole)},
			{graphstore.KindPage, graphstore.SessionPageID(privateSession)},
		} {
			seed.storeNode(source.kind, source.id, "", seed.at(185+at))
			seed.mention(source.kind, source.id, "ACME-1", seed.at(185+at))
			fixture.privateRows = append(fixture.privateRows, referencedByArmRow{"mentions", source.kind, source.id})
			private.removal = append(private.removal, referencedByHiddenNode("", nil, source.kind, source.id).removal...)
		}
		fixture.everyReadersPerson = "erin@example.com"
		seed.storeNode(graphstore.KindPerson, fixture.everyReadersPerson, "", seed.at(189))
		seed.mention(graphstore.KindPerson, fixture.everyReadersPerson, "ACME-1", seed.at(189))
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
	if footnoted != referencedByFootnoteDocuments+1 {
		t.Fatalf("%d blocks citing ACME-1 hold an excerpt that calls a footnote; the seed wrote %d and one reserved for alice",
			footnoted, referencedByFootnoteDocuments)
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
	referencedByFinding    = "lens/66666666-6666-4666-8666-666666666663#f1"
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

	for _, person := range []struct{ id, state string }{{"carol", graphstore.StateLive}, {"dave", graphstore.StateGone}} {
		execFixture(t, seed.tx, "write the person "+person.id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $1, $3, $4, $5, '{"kind":"user","id":"alice"}', 0)`,
			graphstore.KindPerson, person.id, graphstore.VisibilityProject, person.state, seed.at(2))
		seed.mention(graphstore.KindPerson, person.id, "ACME-1", next())
	}
	dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: graphstore.KindPerson, fromID: "dave"})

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
	dropped = append(dropped, inEdgeKey{kind: "mentions", fromKind: BlockNodeKind, fromID: deletedRefKey + "#b1"})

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

func (s *referencedBySeed) documentWithID(id, issue, slug string, at time.Time) string {
	s.t.Helper()
	execFixture(s.t, s.tx, "create document "+slug+" as "+id, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1::uuid, $2, 'ACME', $3, $3, 'doc', '{"kind":"user","id":"alice"}', $4)`, id, issue, slug, at)
	return id
}

func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	s.indexBlockLinks(document, version, at, nil, paragraphs)
}

func (s *referencedBySeed) causedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	issue := scanFixture(s.t, s.tx, "read the issue of "+document, `select issue_key from artifacts where id = $1::uuid`, document)
	written := model.Event{IssueKey: &issue, Type: "artifact.version", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"artifact_id": document, "version": map[string]any{"number": version}}}
	if version == 1 {
		written.Type, written.Payload = "artifact.created", map[string]any{"artifact": map[string]any{"id": document}}
	}
	s.indexBlockLinks(document, version, at, &written, paragraphs)
}

func (s *referencedBySeed) issueCreatedBlockLinks(document string, at time.Time, paragraphs ...string) {
	s.t.Helper()
	issue := scanFixture(s.t, s.tx, "read the issue of "+document, `select issue_key from artifacts where id = $1::uuid`, document)
	s.indexBlockLinks(document, 1, at, &model.Event{IssueKey: &issue, Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"key": issue}}, paragraphs)
}

func (s *referencedBySeed) indexBlockLinks(document string, version int, at time.Time, written *model.Event, paragraphs []string) {
	s.t.Helper()
	after := s.lastTupleSeq()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, model.ArtifactBlock{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, versions.HeadForm, document, version, at, markdown, blocks, located, nil, referencedByOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	event := graphstore.NoEvent
	if written != nil {
		if err := store.RunWrite(s.ctx, s.tx, func(b *store.WriteBatch) error {
			if err := events.NewBroker().QueueAppend(b, *written, func(model.Event) {}); err != nil {
				return err
			}
			QueueStamp(b, "artifact", document)
			return nil
		}); err != nil {
			s.t.Fatalf("append the event of version %d of %s: %v", version, document, err)
		}
		event = graphstore.LatestEvent
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, event); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", version, document, err)
	}
	s.written[document] = append(s.written[document], referencedByTuples{after: after, through: s.lastTupleSeq()})
}

func (s *referencedBySeed) lastTupleSeq() int64 {
	s.t.Helper()
	var seq int64
	if err := s.tx.QueryRow(s.ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&seq); err != nil {
		s.t.Fatalf("read the last tuple's seq: %v", err)
	}
	return seq
}

func (s *referencedBySeed) indexedDocument(issue, slug string, at time.Time, paragraphs ...string) (string, string) {
	s.t.Helper()
	id, refKey := s.document(issue, slug, at)
	s.indexedBlockLinks(id, 1, at, paragraphs...)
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

func (s *referencedBySeed) moveDocument(document, issue string) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "move "+document+" to "+issue, `
		update artifacts set issue_key = $2 where id = $1::uuid returning ref_key`, document, issue)
}

func (s *referencedBySeed) reserveDocument(document string) referencedByItem {
	s.t.Helper()
	refKey := scanFixture(s.t, s.tx, "read the ref_key of "+document, `select ref_key from artifacts where id = $1::uuid`, document)
	reserveForAuthor(s.t, s.tx, graphstore.KindArtifact, refKey)
	return referencedByHiddenDocument("the document "+refKey+" reserved for alice", reservedForAlice, document, s.written[document]...)
}

func (s *referencedBySeed) reserveBlock(document, blockID string) referencedByItem {
	s.t.Helper()
	address := scanFixture(s.t, s.tx, "read the address of block "+blockID+" of "+document, `
		select coalesce(node_address, node_id) from document_blocks where artifact_id = $1::uuid and block_id = $2`, document, blockID)
	reserveForAuthor(s.t, s.tx, BlockNodeKind, address)
	execFixture(s.t, s.tx, "make alice the author of "+address, `
		update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = $1`, address)
	return referencedByHiddenBlock("the block "+address+" reserved for alice", reservedForAlice, document, blockID, s.written[document]...)
}

type referencedByItem struct {
	name    string
	hidden  func(reader referencedByReader) bool
	removal []referencedByRemoval
	names   []string
}

type referencedByRemoval struct {
	sql  string
	args []any
}

type referencedByTuples struct{ after, through int64 }

func reservedForAlice(reader referencedByReader) bool { return reader.who != privateAuthor }

func referencedByHiddenDocument(name string, hidden func(referencedByReader) bool, document string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByWrittenTuples(tuples))
	}
	item.removal = append(item.removal,
		referencedByRemoval{`delete from refs where from_kind = 'artifact' and from_id = $1`, []any{document}},
		referencedByRemoval{`delete from graph_nodes where kind = 'artifact' and id = (select ref_key from artifacts where id = $1::uuid)`, []any{document}},
		referencedByRemoval{`delete from artifact_versions where artifact_id = $1::uuid`, []any{document}},
		referencedByRemoval{`delete from artifacts where id = $1::uuid`, []any{document}},
	)
	return item
}

func referencedByHiddenDocumentLinks(name string, hidden func(referencedByReader) bool, document string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByWrittenTuples(tuples))
	}
	item.removal = append(item.removal,
		referencedByRemoval{`delete from refs where from_kind = 'artifact' and from_id = $1`, []any{document}},
		referencedByRemoval{`delete from block_refs where artifact_id = $1::uuid`, []any{document}},
	)
	return item
}

func referencedByWrittenTuples(tuples referencedByTuples) referencedByRemoval {
	return referencedByRemoval{`
		delete from graph_tuples t where t.seq > $1 and t.seq <= $2 and ` + referencedByAttributed("t"), []any{tuples.after, tuples.through}}
}

func referencedByAttributed(tuple string) string {
	return `(` + tuple + `.from_kind <> 'block' or ` + tuple + `.source_event <> 0 or ` + tuple + `.asserted and exists (select 1 from block_refs writer
		where writer.node_kind = 'block' and writer.node_address = ` + tuple + `.from_id and writer.kind = ` + tuple + `.kind
			and writer.to_kind = ` + tuple + `.to_kind and writer.to_id = ` + tuple + `.to_id and writer.created_at = ` + tuple + `.at))`
}

func referencedByHiddenBlock(name string, hidden func(referencedByReader) bool, document, blockID string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByRemoval{`
			delete from graph_tuples t using document_blocks d
			where d.artifact_id = $1::uuid and d.block_id = $2 and t.from_kind = 'block' and t.from_id = coalesce(d.node_address, d.node_id)
			  and t.seq > $3 and t.seq <= $4 and ` + referencedByAttributed("t"), []any{document, blockID, tuples.after, tuples.through}})
	}
	item.removal = append(item.removal,
		referencedByRemoval{`
			update graph_nodes n set visibility = 'project' from document_blocks d
			where d.artifact_id = $1::uuid and d.block_id = $2 and n.kind = 'block' and n.id = coalesce(d.node_address, d.node_id)`, []any{document, blockID}},
		referencedByRemoval{`
			update refs set excerpt_block_id = null, excerpt_text = null, excerpt_version = null
			where from_kind = 'artifact' and from_id = $1 and excerpt_block_id = $2`, []any{document, blockID}},
		referencedByRemoval{`delete from block_refs where artifact_id = $1::uuid and block_id = $2`, []any{document, blockID}},
		referencedByRemoval{`delete from document_blocks where artifact_id = $1::uuid and block_id = $2`, []any{document, blockID}},
	)
	return item
}

func referencedByHiddenNode(name string, hidden func(referencedByReader) bool, kind, id string) referencedByItem {
	return referencedByItem{name: name, hidden: hidden, removal: []referencedByRemoval{
		{`delete from refs where from_kind = $1 and from_id = $2`, []any{kind, id}},
		{`delete from graph_tuples where from_kind = $1 and from_id = $2`, []any{kind, id}},
		{`delete from graph_nodes where kind = $1 and id = $2`, []any{kind, id}},
	}}
}

func referencedByHiddenItemLinks(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return []referencedByRemoval{{`delete from ` + tables.refs + ` where ` + tables.item + ` = $1::uuid`, []any{item}}}
}

func referencedByHiddenPost(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return append(referencedByHiddenItemLinks(kind, item),
		referencedByRemoval{`delete from ` + tables.blocks + ` where ` + tables.item + ` = $1::uuid`, []any{item}},
		referencedByRemoval{`delete from refs where from_kind = $1 and from_id = $2`, []any{string(kind), item}},
		referencedByRemoval{`delete from graph_nodes where kind = $1 and id = $2`, []any{string(kind), item}},
		referencedByRemoval{`delete from ` + tables.items + ` where id = $1::uuid`, []any{item}})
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
	parent         model.NodeParent
	issue          string
}

func (s *referencedBySeed) reservedForAlice(fixture *referencedByFixture) {
	s.t.Helper()
	document, documentKey := s.document("", "reserved-md", s.at(131))
	s.indexedBlockLinks(document, 1, s.at(131), "A reserved plan cites dispatch://ACME-1 with a note[^1].\n", "[^1]: The reserved note.\n")
	reserveForAuthor(s.t, s.tx, "artifact", documentKey)
	public, _ := s.document("", "public-md", s.at(132))
	s.indexedBlockLinks(public, 1, s.at(132), "A reserved note on dispatch://ACME-1.\n")
	publicBlock := s.blockNode(public, "b1")
	reserveForAuthor(s.t, s.tx, BlockNodeKind, publicBlock)
	execFixture(s.t, s.tx, "make alice the author of "+publicBlock, `
		update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = $1`, publicBlock)
	head := s.comment("ACME-2", nil, s.at(133))
	headBlock := s.itemBlockLink(ItemComment, head, "b1", 0, "ACME-1", s.at(133))
	reserveForAuthor(s.t, s.tx, "comment", head)
	ask := s.ask("ACME-2", s.at(135))
	askBlock := s.itemBlockLink(ItemAsk, ask, "b1", 0, "ACME-1", s.at(135))
	reserveForAuthor(s.t, s.tx, "ask", ask)
	message := s.message("ACME-2", s.at(136))
	messageBlock := s.itemBlockLink(ItemMessage, message, "b1", 0, "ACME-1", s.at(136))
	reserveForAuthor(s.t, s.tx, "message", message)
	s.issue("ACME-6", nil, s.at(19))
	reserveForAuthor(s.t, s.tx, "issue", "ACME-6")
	const session = "session-reserved-for-alice"
	execFixture(s.t, s.tx, "mark the session projects filled", `insert into session_projects_filled default values`)
	execFixture(s.t, s.tx, "place "+session+" in ACME", `insert into session_projects (session_id, project_key) values ($1, 'ACME')`, session)
	execFixture(s.t, s.tx, "tie "+session+" to carol", `insert into session_owners (session_id, login) values ($1, 'carol')`, session)
	reserveForAuthor(s.t, s.tx, graphstore.KindSession, session)
	sourceID := scanFixture(s.t, s.tx, "create ACME's architecture source", `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ACME', 'acme/acme', 'main', 1, '{"kind":"user","id":"alice"}') returning id::text`)
	snapshotID := scanFixture(s.t, s.tx, "create ACME's architecture snapshot", `
		insert into architecture_snapshots (project_key, commit, files) values ('ACME', 'abc123', '{}'::jsonb) returning id::text`)
	for _, component := range []struct{ id, parent string }{{id: "core"}, {id: "api", parent: "core"}} {
		execFixture(s.t, s.tx, "create component "+component.id, `
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ('ACME', $1, $1, '', nullif($2, ''), $3::bigint, $4::bigint)`, component.id, component.parent, snapshotID, sourceID)
	}
	reserveForAuthor(s.t, s.tx, "component", "ACME/core")
	const (
		lens         = "77777777-7777-4777-8777-777777777771"
		lensRisk     = "77777777-7777-4777-8777-777777777772"
		blockRisk    = "77777777-7777-4777-8777-777777777773"
		documentRisk = "77777777-7777-4777-8777-777777777774"
		pinnedRisk   = "77777777-7777-4777-8777-77777777777b"
	)
	documentBlock := s.blockNode(document, "b1")
	pinned, pinnedKey := s.document("", "pinned-md", s.at(127))
	s.indexedBlockLinks(pinned, 1, s.at(127), "A pinned plan.\n", "A pinned block.\n")
	s.indexedBlockLinks(pinned, 2, s.at(128), "A pinned plan.\n")
	reserveForAuthor(s.t, s.tx, "artifact", pinnedKey)
	pinnedBlock := pinnedKey + "#b2"
	moving, movingKey := s.document("ACME-2", "moving-md", s.at(129))
	execFixture(s.t, s.tx, "index the block of "+movingKey, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
		values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'A moved note[^1].', 1, $3, $3)`, moving, movingKey+"#b1", s.at(129))
	reserveForAuthor(s.t, s.tx, BlockNodeKind, movingKey+"#b1")
	execFixture(s.t, s.tx, "move "+movingKey+" to ACME-5", `update artifacts set issue_key = 'ACME-5' where id = $1::uuid`, moving)
	execFixture(s.t, s.tx, "cite ACME-1 in the moved document's text, its excerpt cut from its block reserved for alice", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', 'ACME-1', 'mentions', $2, 'b1', 'A moved note[^1] on dispatch://ACME-1.', 1)`, moving, s.at(129))
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(144))
	reserveForAuthor(s.t, s.tx, graphstore.KindLens, lens)
	lensFinding := graphstore.FindingID(lens, "f2")
	for _, placed := range []struct{ kind, id, toKind, toID string }{
		{graphstore.KindRisk, lensRisk, graphstore.KindLens, lens},
		{graphstore.KindRisk, documentRisk, BlockNodeKind, documentBlock},
		{graphstore.KindRisk, blockRisk, BlockNodeKind, headBlock},
		{StoredKindOf(graphstore.KindLensBlock), lensFinding, graphstore.KindLens, lens},
		{graphstore.KindRisk, pinnedRisk, BlockNodeKind, pinnedBlock},
	} {
		s.storeNode(placed.kind, placed.id, "ACME", s.at(145))
		s.storeTuple(placed.kind, placed.id, graphstore.TuplePartOf, placed.toKind, placed.toID, s.at(145))
	}
	findingRow := graphstore.FindingID("77777777-7777-4777-8777-777777777777", "f1")
	fixture.reservedRows = []referencedByReply{
		{what: "the block of a document reserved for alice", kind: BlockNodeKind, id: documentBlock},
		{what: "a block reserved for alice of a public document", kind: BlockNodeKind, id: publicBlock},
		{what: "the block of a comment reserved for alice", kind: BlockNodeKind, id: headBlock},
		{what: "the block of an ask reserved for alice", kind: BlockNodeKind, id: askBlock},
		{what: "the block of a message reserved for alice", kind: BlockNodeKind, id: messageBlock},
		{what: "a lens reserved for alice", kind: graphstore.KindLens, id: "77777777-7777-4777-8777-777777777775"},
		{what: "a constraint reserved for alice", kind: graphstore.KindConstraint, id: "77777777-7777-4777-8777-777777777776"},
		{what: "a lens finding reserved for alice", kind: graphstore.KindLensBlock, id: findingRow},
		{what: "a risk reserved for alice", kind: graphstore.KindRisk, id: "77777777-7777-4777-8777-777777777778"},
	}
	for at, row := range fixture.reservedRows[5:] {
		stored := StoredKindOf(row.kind)
		s.storeNode(stored, row.id, "ACME", s.at(148+at))
		reserveForAuthor(s.t, s.tx, stored, row.id)
		s.storeTuple(stored, row.id, graphstore.TuplePartOf, "issue", "ACME-1", s.at(148+at))
	}
	const findingRisk, riskLens = "77777777-7777-4777-8777-777777777779", "77777777-7777-4777-8777-77777777777a"
	reservedRisk := fixture.reservedRows[8].id
	for _, placed := range []struct{ kind, id, toKind, toID string }{
		{graphstore.KindRisk, findingRisk, StoredKindOf(graphstore.KindLensBlock), findingRow},
		{graphstore.KindLens, riskLens, graphstore.KindRisk, reservedRisk},
	} {
		s.storeNode(placed.kind, placed.id, "ACME", s.at(152))
		s.storeTuple(placed.kind, placed.id, graphstore.TuplePartOf, placed.toKind, placed.toID, s.at(152))
	}
	const role = "legion-acme-reviewer"
	reserveForAuthor(s.t, s.tx, graphstore.KindRole, role)
	sessionPage, rolePage := graphstore.SessionPageID(session), graphstore.RolePageID(role)
	for _, page := range []string{sessionPage, rolePage} {
		s.storeNode(graphstore.KindPage, page, "", s.at(153))
		s.mention(graphstore.KindPage, page, "ACME-1", s.at(153))
	}
	fixture.reservedRows = append(fixture.reservedRows,
		referencedByReply{what: "the page of a session reserved for alice", kind: graphstore.KindPage, id: sessionPage},
		referencedByReply{what: "the page of a role reserved for alice", kind: graphstore.KindPage, id: rolePage})

	commentReply := scanFixture(s.t, s.tx, "reply to the reserved comment", `
		insert into comments (issue_key, author, body, reply_to, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2) returning id::text`, head, s.at(134))
	askReply := scanFixture(s.t, s.tx, "comment in the reserved ask's thread", `
		insert into comments (issue_key, author, body, ask_id, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2) returning id::text`, ask, s.at(135))
	messageReply := scanFixture(s.t, s.tx, "reply to the reserved message", `
		insert into messages (issue_key, author, body, in_reply_to, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2) returning id::text`, message, s.at(136))
	commentBlockReply := scanFixture(s.t, s.tx, "reply to the reserved comment's block", `
		insert into comments (issue_key, author, body, reply_to, replies_to_block, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2, $3) returning id::text`, head, headBlock, s.at(137))
	askBlockReply := scanFixture(s.t, s.tx, "reply to the reserved ask's block", `
		insert into comments (issue_key, author, body, ask_id, replies_to_block, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2, $3) returning id::text`, ask, askBlock, s.at(138))
	messageBlockReply := scanFixture(s.t, s.tx, "reply to the reserved message's block", `
		insert into messages (issue_key, author, body, in_reply_to, replies_to_block, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2, $3) returning id::text`, message, messageBlock, s.at(139))
	anchoredAsk := scanFixture(s.t, s.tx, "anchor an ask to the reserved document", `
		insert into asks (issue_key, author, question, anchor, created_at)
		values ('ACME-2', '{"kind":"user","id":"bob"}', 'Which?', jsonb_build_object('artifact_id', $1::text, 'version', 1), $2)
		returning id::text`, document, s.at(141))
	file := scanFixture(s.t, s.tx, "write a file of "+session, `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ($1, 'notes-md', 'notes-md', 'doc', '{"kind":"user","id":"carol"}', $2) returning id::text`, session, s.at(143))
	replies := []referencedByReply{
		{"a comment replying to a comment reserved for alice", "comment", commentReply, model.NodeParent{Kind: "comment", ID: head}, ""},
		{"a comment in the thread of an ask reserved for alice", "comment", askReply, model.NodeParent{Kind: "ask", ID: ask}, ""},
		{"a message replying to a message reserved for alice", "message", messageReply, model.NodeParent{Kind: "message", ID: message}, ""},
		{"a comment replying to a block of a comment reserved for alice", "comment", commentBlockReply, model.NodeParent{Kind: BlockNodeKind, ID: headBlock}, ""},
		{"a comment replying to a block of an ask reserved for alice", "comment", askBlockReply, model.NodeParent{Kind: BlockNodeKind, ID: askBlock}, ""},
		{"a message replying to a block of a message reserved for alice", "message", messageBlockReply,
			model.NodeParent{Kind: BlockNodeKind, ID: messageBlock}, ""},
		{"a comment anchored to a document reserved for alice", "comment", s.anchoredComment("ACME-2", document, s.at(140)),
			model.NodeParent{Kind: "artifact", ID: document}, ""},
		{"an ask anchored to a document reserved for alice", "ask", anchoredAsk, model.NodeParent{Kind: "artifact", ID: document}, ""},
		{"a comment on an issue reserved for alice", "comment", s.comment("ACME-6", nil, s.at(142)), model.NodeParent{Kind: "issue", ID: "ACME-6"}, "ACME-6"},
		{"a file of a session reserved for alice", "artifact", file, model.NodeParent{Kind: graphstore.KindSession, ID: session}, ""},
		{"a component whose parent component is reserved for alice", "component", "ACME/api", model.NodeParent{Kind: "component", ID: "ACME/core"}, ""},
		{"a risk of a lens reserved for alice", graphstore.KindRisk, lensRisk, model.NodeParent{Kind: graphstore.KindLens, ID: lens}, ""},
		{"a risk on a block of a document reserved for alice", graphstore.KindRisk, documentRisk, model.NodeParent{Kind: BlockNodeKind, ID: documentBlock}, ""},
		{"a risk on a block of a comment reserved for alice", graphstore.KindRisk, blockRisk, model.NodeParent{Kind: BlockNodeKind, ID: headBlock}, ""},
		{"a risk on a lens finding reserved for alice", graphstore.KindRisk, findingRisk, model.NodeParent{Kind: graphstore.KindLensBlock, ID: findingRow}, ""},
		{"a lens on a risk reserved for alice", graphstore.KindLens, riskLens, model.NodeParent{Kind: graphstore.KindRisk, ID: reservedRisk}, ""},
		{"a lens finding of a lens reserved for alice", graphstore.KindLensBlock, lensFinding, model.NodeParent{Kind: graphstore.KindLens, ID: lens}, ""},
		{"a risk on a block since removed from a document reserved for alice", graphstore.KindRisk, pinnedRisk,
			model.NodeParent{Kind: BlockNodeKind, ID: pinnedBlock}, ""},
	}
	for at, reply := range replies {
		s.mention(reply.kind, reply.id, "ACME-1", s.at(134+at))
	}
	fixture.reservedDocument, fixture.movedDocument, fixture.replies = document, moving, replies
	documentItem := referencedByHiddenDocumentLinks("the document reserved-md reserved for alice", reservedForAlice, document, s.written[document]...)
	documentItem.names = []string{document, documentBlock}
	pinnedItem := referencedByHiddenDocument("the document pinned-md reserved for alice", reservedForAlice, pinned, s.written[pinned]...)
	pinnedItem.names = []string{pinnedBlock}
	lensItem := referencedByHiddenNode("the lens "+lens+" reserved for alice", reservedForAlice, graphstore.KindLens, lens)
	lensItem.names = []string{lens}
	fixture.items = append(fixture.items, documentItem, pinnedItem, lensItem,
		referencedByHiddenBlock("the block "+publicBlock+" reserved for alice", reservedForAlice, public, "b1", s.written[public]...),
		referencedByHiddenBlock("the block "+movingKey+"#b1 reserved for alice", reservedForAlice, moving, "b1"),
		referencedByItem{name: "the comment " + head + " reserved for alice", hidden: reservedForAlice,
			removal: referencedByHiddenItemLinks(ItemComment, head), names: []string{head, headBlock}},
		referencedByItem{name: "the ask " + ask + " reserved for alice", hidden: reservedForAlice,
			removal: referencedByHiddenItemLinks(ItemAsk, ask), names: []string{ask, askBlock}},
		referencedByItem{name: "the message " + message + " reserved for alice", hidden: reservedForAlice,
			removal: referencedByHiddenItemLinks(ItemMessage, message), names: []string{message, messageBlock}},
		referencedByItem{name: "the issue ACME-6 reserved for alice", hidden: reservedForAlice, names: []string{"ACME-6"}},
		referencedByItem{name: "the session " + session + " reserved for alice", hidden: reservedForAlice, names: []string{session}},
		referencedByItem{name: "the component ACME/core reserved for alice", hidden: reservedForAlice, names: []string{"ACME/core"}},
		referencedByHiddenNode("the page of the session reserved for alice", reservedForAlice, graphstore.KindPage, sessionPage),
		referencedByHiddenNode("the page of the role reserved for alice", reservedForAlice, graphstore.KindPage, rolePage))
	for _, row := range fixture.reservedRows[5:9] {
		item := referencedByHiddenNode(row.what, reservedForAlice, StoredKindOf(row.kind), row.id)
		item.names = []string{row.id}
		fixture.items = append(fixture.items, item)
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
