package refs

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type accessOwner string

const (
	ownedByACME accessOwner = "ACME"
	ownedByPRIV accessOwner = "PRIV"
)

var (
	accessReadsPRIV    = model.Viewer{Person: "alice", Open: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}
	accessNotPRIV      = model.Viewer{Person: "bob", Open: true, Sees: []string{"ACME"}, AnyPrivate: true}
	accessRestricted   = model.Viewer{Person: "carol", Restricted: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}
	accessReaders      = map[string]model.Viewer{"alice": accessReadsPRIV, "bob": accessNotPRIV, "carol": accessRestricted, "zero": {}}
	accessExpectations = map[accessOwner]map[string]bool{
		ownedByACME: {"alice": true, "bob": true, "carol": true, "zero": false},
		ownedByPRIV: {"alice": true, "bob": false, "carol": true, "zero": false},
	}
)

type accessSource struct {
	kind, id string
	owner    accessOwner
}

// The reader's access rule (sourceReadable) answers every source kind that cites an issue. Each
// links ACME-1 through the arm that makes it - a child issue, a document's mention, a document's
// block, an ask's and a comment's mention, their blocks, and the store's part_of out
// of a lens and a constraint of ACME - and is read through readEdgeRows with checkRead: a source
// of ACME is kept for every reader of ACME and withheld from the zero viewer, which reads no
// project; a source of PRIV is withheld from bob, who does not read PRIV, and kept for alice, who
// does, and for carol, a restricted member who sees every project; an ask on a block of a document
// of PRIV, which the ask's row names as its owner as the code writes one, follows PRIV. A kind
// nodeRegistry resolves with no arm of sourceReadable fails by name, and so does a kind that cites
// an issue that the case writes no source of. What ACME-1 counts for each reader is what the list
// holds for them, also after a source lost its node and others are gone.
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

	var sources []accessSource
	link := func(kind, id string, owner accessOwner) {
		sources = append(sources, accessSource{kind: kind, id: id, owner: owner})
	}
	minute := 10
	next := func() int { minute++; return minute }

	seed.issue("ACME-3", new("ACME-1"), seed.at(next()))
	link(graphstore.KindIssue, "ACME-3", ownedByACME)
	seed.issue("PRIV-2", new("ACME-1"), seed.at(next()))
	link(graphstore.KindIssue, "PRIV-2", ownedByPRIV)

	for _, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
		document, _ := seed.documentIn(string(owner), "", "mention-"+string(owner)+"-md", seed.at(next()))
		seed.mention(graphstore.KindArtifact, document, "ACME-1", seed.at(next()))
		link(graphstore.KindArtifact, document, owner)
		blocked, blockedRefKey := seed.documentIn(string(owner), "", "block-"+string(owner)+"-md", seed.at(next()))
		seed.oldBlockLink(blocked, blockedRefKey, "b1", "A block.", "ACME-1", seed.at(next()))
		link(BlockNodeKind, blockedRefKey+"#b1", owner)
	}

	for _, item := range itemKinds {
		write := func(owner accessOwner) string {
			issue := map[accessOwner]string{ownedByACME: "ACME-2", ownedByPRIV: "PRIV-1"}[owner]
			if item == ItemAsk {
				return seed.ask(issue, seed.at(next()))
			}
			return seed.comment(issue, nil, seed.at(next()))
		}
		for _, owner := range []accessOwner{ownedByACME, ownedByPRIV} {
			mentioning := write(owner)
			seed.mention(string(item), mentioning, "ACME-1", seed.at(next()))
			link(string(item), mentioning, owner)
			holding := write(owner)
			node := seed.itemBlockLink(item, holding, "b1", 0, "ACME-1", seed.at(next()))
			link(item.BlockKind(), node, owner)
		}
	}
	blockDocument, _ := seed.documentIn("PRIV", "", "asked-md", seed.at(next()))
	blockAsk := scanFixture(t, seed.tx, "ask on a block of a document of PRIV", `
		insert into asks (artifact_id, author, question, block_id, block_artifact_id, created_at)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Which?', 'q1', $1::uuid, $2) returning id::text`, blockDocument, seed.at(next()))
	seed.mention(string(ItemAsk), blockAsk, "ACME-1", seed.at(next()))
	link(string(ItemAsk), blockAsk, ownedByPRIV)

	for kind, id := range map[string]string{graphstore.KindLens: "77777777-7777-4777-8777-777777777770", graphstore.KindConstraint: "88888888-8888-4888-8888-888888888880"} {
		seed.storeNode(kind, id, string(ownedByACME), seed.at(next()))
		seed.storeTuple(kind, id, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(next()))
		link(kind, id, ownedByACME)
	}
	seed.commit()

	covered := map[string]bool{}
	for name, viewer := range accessReaders {
		reader := privateAuthor
		reader.Viewer = &viewer
		rows, err := readEdgeRows(ctx, database.Pool, reader, Query{Direction: "in", Kind: "issue", ID: "ACME-1", list: checkRead(nil)})
		if err != nil {
			t.Fatalf("read the edges into ACME-1 for %s: %v", name, err)
		}
		for _, source := range sources {
			covered[source.kind] = true
			got := slices.ContainsFunc(rows, func(row edgeRow) bool { return row.otherKind == source.kind && row.otherID == source.id })
			if want := accessExpectations[source.owner][name]; got != want {
				t.Errorf("the %s %s of %s, linking ACME-1: a row for %s %v, want %v", source.kind, source.id, source.owner, name, got, want)
			}
		}
	}
	for _, kind := range nodeKinds {
		if nodeRegistry[kind].access == nil {
			t.Errorf("sourceReadable has no arm for the source kind %s, which nodeRegistry resolves: give its entry an access rule (withAccess)", kind)
		}
	}
	citing := []string{graphstore.KindIssue, graphstore.KindArtifact, BlockNodeKind, graphstore.KindLens, graphstore.KindConstraint}
	for _, item := range itemKinds {
		citing = append(citing, string(item), item.BlockKind())
	}
	for _, kind := range citing {
		if !covered[kind] {
			t.Errorf("the case writes no source of the kind %s, which cites an issue: write one and name its owner", kind)
		}
	}

	requireCountOfTheList := func(state string) {
		t.Helper()
		readers := maps.Clone(accessReaders)
		readers["the server"] = *model.ServerViewer
		counted := map[string]int{}
		for name, viewer := range readers {
			reader := privateAuthor
			reader.Viewer = &viewer
			rows, err := readEdgeRows(ctx, database.Pool, reader, Query{Direction: "in", Kind: "issue", ID: "ACME-1", list: checkRead(nil)})
			if err != nil {
				t.Fatalf("%s, read the edges into ACME-1 for %s: %v", state, name, err)
			}
			counted[name] = len(rows)
			for _, ids := range [][]string{{"ACME-1"}, {"ACME-1", "ACME-2"}} {
				counts, err := BacklinkCounts(ctx, database.Pool, reader, "issue", ids, nil)
				if err != nil {
					t.Fatalf("%s, count the edges into %v for %s: %v", state, ids, name, err)
				}
				if counts["ACME-1"] != len(rows) {
					t.Errorf("%s, ACME-1 counts %d for %s, read with %v; want %d, as the list", state, counts["ACME-1"], name, ids, len(rows))
				}
			}
		}
		if counted["zero"] != 0 || counted["bob"] == 0 || counted["bob"] >= counted["alice"] {
			t.Errorf("%s, the lists hold %v; want none for zero, and fewer for bob than for alice", state, counted)
		}
	}
	requireCountOfTheList("with every source's node")
	for _, change := range []struct {
		state, kind string
		owner       accessOwner
		statement   string
	}{
		{"after the constraint of ACME lost its node", graphstore.KindConstraint, ownedByACME, `delete from graph_nodes where kind = $1 and id = any($2)`},
		{"after the asks of PRIV are gone", string(ItemAsk), ownedByPRIV, `update graph_nodes set state = 'gone' where kind = $1 and id = any($2)`},
	} {
		var changed []string
		for _, source := range sources {
			if source.kind == change.kind && source.owner == change.owner {
				changed = append(changed, source.id)
			}
		}
		if tag, err := database.Pool.Exec(ctx, change.statement, change.kind, changed); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d nodes, %v", change.state, tag.RowsAffected(), err)
		}
		requireCountOfTheList(change.state)
	}
}
