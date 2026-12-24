package refs

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// accessOwner is who owns a source of the access rule's case: project ACME, which every reader
// but the zero viewer reads; the private project PRIV; a conversation of no project, an agent's
// conversation file or a direct message whose one party is that agent's session; every reader
// (a page and a kind of the lens catalogue, which belong to no project); or no reader (a result).
// A person, a session and a role belong to no project either, and access's own rule of each reads
// them: a restricted member on no project, whom an open reader reads (access.PersonClause); the
// party's own session, which has acted in no project and which, while PRIV is private, no reader
// but itself reads (access.SessionClause); and a role of PRIV that no session holds, which an open
// reader of PRIV reads and a reader that is not open reads only through a session that holds it
// (access.RoleClause).
type accessOwner string

const (
	ownedByACME         accessOwner = "ACME"
	ownedByPRIV         accessOwner = "PRIV"
	ownedByConversation accessOwner = "a conversation of no project"
	readByEveryone      accessOwner = "every reader"
	readByNobody        accessOwner = "no reader"
	personOnNoProject   accessOwner = "a restricted member on no project"
	sessionOfTheParty   accessOwner = "the party's own session"
	roleOfPRIV          accessOwner = "a role of PRIV that no session holds"
)

// accessSession is the agent's session whose conversation file and direct message the case's
// conversation sources sit on.
const accessSession = "session-access-file"

// The readers of the access rule's case, each a model.Viewer as access.Resolve answers one, in a
// deployment where PRIV is private.
var (
	accessReadsPRIV    = model.Viewer{Person: "alice", Open: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}
	accessNotPRIV      = model.Viewer{Person: "bob", Open: true, Sees: []string{"ACME"}, AnyPrivate: true}
	accessRestricted   = model.Viewer{Person: "carol", Restricted: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}
	accessParty        = model.Viewer{Session: accessSession, Sees: []string{}, AnyPrivate: true}
	accessReaders      = map[string]model.Viewer{"alice": accessReadsPRIV, "bob": accessNotPRIV, "carol": accessRestricted, "the party": accessParty, "zero": {}}
	accessExpectations = map[accessOwner]map[string]bool{
		ownedByACME:         {"alice": true, "bob": true, "carol": true, "zero": false},
		ownedByPRIV:         {"alice": true, "bob": false, "carol": true, "zero": false},
		ownedByConversation: {"the party": true, "carol": false, "zero": false},
		readByEveryone:      {"alice": true, "bob": true, "carol": true, "the party": true, "zero": true},
		readByNobody:        {"alice": false, "bob": false, "carol": false, "the party": false, "zero": false},
		personOnNoProject:   {"alice": true, "bob": true, "carol": false, "the party": false, "zero": false},
		sessionOfTheParty:   {"alice": false, "bob": false, "carol": false, "the party": true, "zero": false},
		roleOfPRIV:          {"alice": true, "bob": false, "carol": false, "the party": false, "zero": false},
	}
)

// accessSource is one source of the case: its kind, as the from side of an edge names it, its id
// and its owner.
type accessSource struct {
	kind, id string
	owner    accessOwner
}

// The reader's access rule (sourceReadable) answers every source kind nodeRegistry resolves. Each
// kind the candidate arms can make a source of a link into an issue links ACME-1, through the arm
// that makes it - a child issue, a document's mention, a document's block, an ask's, a comment's
// and a message's mention, their blocks, and the store's part_of out of a lens, a constraint and a
// finding of a lens - and is read through readEdgeRows with Query.viewer set; each other kind,
// which no arm makes a source of an issue's link, is read through sourceReadable's SQL directly,
// over a row of its own. In each: a source of ACME is kept for every reader of ACME and withheld
// from the zero viewer, which reads no project; a source of PRIV is withheld from bob, who does
// not read PRIV, and kept for alice, who does, and for carol, a restricted member who sees every
// project; an ask on a block of a document of PRIV, which the ask's row names as its owner as the
// code writes one, follows PRIV; a source a conversation of no project owns - an agent's
// conversation file, an ask, a comment and their blocks on it, a direct message and its block - is
// kept for the conversation's party and withheld from carol, whom the party rule refuses though
// she sees every project; a person, a session and a role are read by access's own rule of each:
// dave, a restricted member on no project, is kept for alice and bob, who are open, and withheld
// from carol, the party and the zero viewer; the party's own session is kept for the party alone;
// and a role of PRIV that no session holds is kept for alice and withheld from bob, who does not
// read PRIV, and from carol and the party, who are not open; a page and a kind of the lens
// catalogue are kept for every reader; a result is withheld from every reader. A kind with no arm
// of sourceReadable, or none the case writes a source of, fails by name.
func TestEverySourceKindOfTheListAnswersTheAccessRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(1))
	seed.issue("PRIV-1", nil, seed.at(2))
	file := scanFixture(t, seed.tx, "write the agent's conversation file", `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id::text`, accessSession)
	fileBlocks := scanFixture(t, seed.tx, "write the agent's second conversation file", `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'blocks-md', 'blocks.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id::text`, accessSession)
	var fileBlocksRefKey string
	if err := seed.tx.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, fileBlocks).Scan(&fileBlocksRefKey); err != nil {
		t.Fatalf("read the second conversation file's ref_key: %v", err)
	}
	directMessage := func(slug string) string {
		message := scanFixture(t, seed.tx, "send the direct message "+slug, `
			insert into messages (author, body, target, created_at)
			values ('{"kind":"user","id":"alice"}', 'A direct message.', $1, $2) returning id::text`, "session:"+accessSession, seed.at(3))
		execFixture(t, seed.tx, "state the parties of the direct message "+slug, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			values ('message', $1, 'message', 'project', 'live', $2, '{"kind":"user","id":"alice"}', 0, $3)`,
			message, seed.at(3), []string{"session:" + accessSession})
		return message
	}

	var sources []accessSource
	link := func(kind, id string, owner accessOwner) {
		sources = append(sources, accessSource{kind: kind, id: id, owner: owner})
	}
	minute := 10
	next := func() int { minute++; return minute }

	// Issues: a child issue of each project.
	seed.issue("ACME-3", new("ACME-1"), seed.at(next()))
	link(graphstore.KindIssue, "ACME-3", ownedByACME)
	seed.issue("PRIV-2", new("ACME-1"), seed.at(next()))
	link(graphstore.KindIssue, "PRIV-2", ownedByPRIV)

	// Documents, each in its own text, and blocks, each of a document of its own, so no block's
	// link hides a document's mention.
	for _, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
		document, _ := seed.documentIn(string(owner), "", "mention-"+string(owner)+"-md", seed.at(next()))
		seed.mention(graphstore.KindArtifact, document, "ACME-1", seed.at(next()))
		link(graphstore.KindArtifact, document, owner)
		blocked, blockedRefKey := seed.documentIn(string(owner), "", "block-"+string(owner)+"-md", seed.at(next()))
		seed.oldBlockLink(blocked, blockedRefKey, "b1", "A block.", "ACME-1", seed.at(next()))
		link(BlockNodeKind, blockedRefKey+"#b1", owner)
	}
	seed.mention(graphstore.KindArtifact, file, "ACME-1", seed.at(next()))
	link(graphstore.KindArtifact, file, ownedByConversation)
	seed.oldBlockLink(fileBlocks, fileBlocksRefKey, "b1", "A block.", "ACME-1", seed.at(next()))
	link(BlockNodeKind, fileBlocksRefKey+"#b1", ownedByConversation)

	// Asks, comments and messages, each in its own text, and their blocks, each of an item of
	// its own: on an issue of each project, and on the conversation file or, for a message, a
	// direct message to the agent's session.
	for _, item := range itemKinds {
		write := func(owner accessOwner) string {
			switch {
			case owner == ownedByConversation && item == ItemMessage:
				return directMessage(string(item) + "-" + string(owner) + "-" + strconv.Itoa(next()))
			case owner == ownedByConversation && item == ItemComment:
				return seed.comment("", &file, seed.at(next()))
			case owner == ownedByConversation:
				return scanFixture(t, seed.tx, "ask on the conversation file", `
					insert into asks (artifact_id, author, question, created_at)
					values ($1::uuid, '{"kind":"session","id":"session-access-file"}', 'Which?', $2) returning id::text`, file, seed.at(next()))
			}
			issue := map[accessOwner]string{ownedByACME: "ACME-2", ownedByPRIV: "PRIV-1"}[owner]
			switch item {
			case ItemAsk:
				return seed.ask(issue, seed.at(next()))
			case ItemComment:
				return seed.comment(issue, nil, seed.at(next()))
			}
			return seed.message(issue, seed.at(next()))
		}
		for _, owner := range []accessOwner{ownedByACME, ownedByPRIV, ownedByConversation} {
			mentioning := write(owner)
			seed.mention(string(item), mentioning, "ACME-1", seed.at(next()))
			link(string(item), mentioning, owner)
			holding := write(owner)
			node := seed.itemBlockLink(item, holding, "b1", 0, "ACME-1", seed.at(next()))
			link(item.BlockKind(), node, owner)
		}
	}
	// An ask on a block of a document of PRIV, as the code writes one: its owner the document
	// (asks_one_owner), which is also the document its block names.
	blockDocument, _ := seed.documentIn("PRIV", "", "asked-md", seed.at(next()))
	blockAsk := scanFixture(t, seed.tx, "ask on a block of a document of PRIV", `
		insert into asks (artifact_id, author, question, block_id, block_artifact_id, created_at)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Which?', 'q1', $1::uuid, $2) returning id::text`, blockDocument, seed.at(next()))
	seed.mention(string(ItemAsk), blockAsk, "ACME-1", seed.at(next()))
	link(string(ItemAsk), blockAsk, ownedByPRIV)

	// The store's own part_of out of a lens, a constraint and a finding of a lens, of each
	// project.
	for index, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
		for _, kind := range []string{graphstore.KindLens, graphstore.KindConstraint, graphstore.KindLensBlock} {
			id := "77777777-7777-4777-8777-77777777777" + strconv.Itoa(index)
			if kind == graphstore.KindConstraint {
				id = "88888888-8888-4888-8888-88888888888" + strconv.Itoa(index)
			}
			stored := kind
			if kind == graphstore.KindLensBlock {
				id, stored = graphstore.FindingID(id, "f1"), BlockNodeKind
			}
			seed.storeNode(stored, id, string(owner), seed.at(next()))
			seed.storeTuple(stored, id, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(next()))
			link(kind, id, owner)
		}
	}

	// The kinds no arm makes a source of an issue's link: a component, a risk and a run of each
	// project, a kind of the lens catalogue, and the kinds of no project.
	for _, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
		sourceID := scanFixture(t, seed.tx, "create the architecture source of "+string(owner), `
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ($1, 'acme/' || lower($1), 'main', 1, '{"kind":"user","id":"alice"}') returning id::text`, string(owner))
		snapshotID := scanFixture(t, seed.tx, "create the architecture snapshot of "+string(owner), `
			insert into architecture_snapshots (project_key, commit, files) values ($1, 'abc123', '{}'::jsonb) returning id::text`, string(owner))
		execFixture(t, seed.tx, "create a component of "+string(owner), `
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			values ($1, 'core', 'Core', '', $2::bigint, $3::bigint)`, string(owner), snapshotID, sourceID)
	}
	var unlinked []accessSource
	for index, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
		unlinked = append(unlinked, accessSource{kind: "component", id: string(owner) + "/core", owner: owner})
		for _, kind := range []string{graphstore.KindRisk, graphstore.KindInteraction} {
			id := "99999999-9999-4999-8999-9999999999" + strconv.Itoa(index) + strconv.Itoa(len(unlinked))
			seed.storeNode(kind, id, string(owner), seed.at(next()))
			unlinked = append(unlinked, accessSource{kind: kind, id: id, owner: owner})
		}
	}
	seed.storeNode(graphstore.KindLensKind, "access-case-kind", "", seed.at(next()))
	execFixture(t, seed.tx, "dave, a restricted member on no project", `insert into people (email, member_kind) values ('dave@example.com', 'restricted')`)
	unlinked = append(unlinked,
		accessSource{kind: graphstore.KindLensKind, id: "access-case-kind", owner: readByEveryone},
		accessSource{kind: graphstore.KindPerson, id: "dave@example.com", owner: personOnNoProject},
		accessSource{kind: graphstore.KindSession, id: accessSession, owner: sessionOfTheParty},
		accessSource{kind: graphstore.KindRole, id: "legion-priv-planner", owner: roleOfPRIV},
		accessSource{kind: graphstore.KindPage, id: "role/legion-acme-planner", owner: readByEveryone},
		accessSource{kind: ResultNodeKind, id: referencedByMissingUUID, owner: readByNobody})
	seed.commit()

	covered := map[string]bool{}
	for name, viewer := range accessReaders {
		viewer := viewer
		rows, err := readEdgeRows(ctx, database.Pool, privateAuthor, Query{Direction: "in", Kind: "issue", ID: "ACME-1", viewer: &viewer})
		if err != nil {
			t.Fatalf("read the edges into ACME-1 for %s: %v", name, err)
		}
		for _, source := range sources {
			covered[source.kind] = true
			want, asserted := accessExpectations[source.owner][name]
			if !asserted {
				continue
			}
			got := slices.ContainsFunc(rows, func(row edgeRow) bool { return row.otherKind == source.kind && row.otherID == source.id })
			if got != want {
				t.Errorf("the %s %s of %s, linking ACME-1: a row for %s %v, want %v", source.kind, source.id, source.owner, name, got, want)
			}
		}
		for _, source := range unlinked {
			covered[source.kind] = true
			want, asserted := accessExpectations[source.owner][name]
			if !asserted {
				continue
			}
			var got bool
			if err := database.Pool.QueryRow(ctx, `select `+sourceReadable(`$1::text`, `$2::text`, `$4`, func() string { return `$3` }), source.kind, source.id,
				access.VisibilityArgument(viewer), VisibilityArg(privateAuthor)).Scan(&got); err != nil {
				t.Fatalf("read the access rule of the %s %s for %s: %v", source.kind, source.id, name, err)
			}
			if got != want {
				t.Errorf("the %s %s of %s: readable by %s %v, want %v", source.kind, source.id, source.owner, name, got, want)
			}
		}
	}
	for _, kind := range nodeKinds {
		if nodeRegistry[kind].access == nil {
			t.Errorf("sourceReadable has no arm for the source kind %s, which nodeRegistry resolves: give its entry an access rule (asSource)", kind)
		}
		if !covered[kind] {
			t.Errorf("the case writes no source of the kind %s, which nodeRegistry resolves: write one and name its owner", kind)
		}
	}
}
