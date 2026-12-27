package refs

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func recordedReader(t testing.TB, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.RecordedViewer(context.Background(), q, who)
	if err != nil {
		t.Fatalf("resolve what %s %q sees: %v", who.Kind, who.ID, err)
	}
	who.Viewer = &viewer
	return who
}

func TestAPlacedNodeReadRequiresItsViewer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	s.issue("ACME-1", nil, s.at(0))
	const lens = "77777777-7777-4777-8777-777777777801"
	const risk = "77777777-7777-4777-8777-777777777802"
	finding := graphstore.FindingID(lens, "f1")
	for _, node := range []struct{ kind, id string }{{graphstore.KindLens, lens}, {graphstore.KindRisk, risk}, {BlockNodeKind, finding}} {
		s.storeNode(node.kind, node.id, "ACME", s.at(1))
		s.storeTuple(node.kind, node.id, graphstore.TuplePartOf, graphstore.KindIssue, "ACME-1", s.at(1))
	}
	s.commit()
	for _, target := range []Target{{Kind: graphstore.KindLens, ID: lens}, {Kind: graphstore.KindRisk, ID: risk}, {Kind: graphstore.KindLensBlock, ID: finding}} {
		t.Run(target.Kind, func(t *testing.T) {
			_, found, err := Node(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, target.Kind, target.ID, true)
			if err == nil || found || !strings.Contains(err.Error(), "the read's actor carries no viewer") {
				t.Errorf("a placed node read without a viewer found %t, error %v, want refusal naming the missing viewer", found, err)
			}
			node, found, err := Node(ctx, database.Pool, model.ServerReader, target.Kind, target.ID, true)
			if err != nil || !found || node.ID != target.ID {
				t.Errorf("the server read found %t, node %s, error %v, want %s", found, node.ID, err, target.ID)
			}
		})
	}
}

func TestAHiddenPlacedNodeChoosesNoReadableNodesBlockLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	placements := []struct{ kind, visible, hidden string }{
		{graphstore.KindRisk, "77777777-7777-4777-8777-777777777811", "77777777-7777-4777-8777-777777777812"},
		{graphstore.KindLens, "77777777-7777-4777-8777-777777777813", "77777777-7777-4777-8777-777777777814"},
		{graphstore.KindLensBlock, graphstore.FindingID("77777777-7777-4777-8777-777777777815", "f1"), graphstore.FindingID("77777777-7777-4777-8777-777777777816", "f1")},
	}
	seed := func(withHidden bool) *store.Store {
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		createPrivateReferenceProject(t, s.tx, "PRIV")
		for _, key := range []string{"ACME-1", "ACME-11", "ACME-12", "ACME-13", "PRIV-1"} {
			s.issue(key, nil, s.at(0))
		}
		moved, _ := s.indexedDocument("ACME-11", "moved-md", s.at(1), "A moved note.\n")
		s.moveDocument(moved, "ACME-12")
		s.indexedDocument("ACME-13", "stays-md", s.at(2), "A note that stays.\n")
		for at, placed := range placements {
			place := func(id, project, block string) {
				stored := StoredKindOf(placed.kind)
				s.storeNode(stored, id, project, s.at(10+at))
				s.storeTuple(stored, id, graphstore.TuplePartOf, BlockNodeKind, block, s.at(10+at))
				s.mention(placed.kind, id, "ACME-1", s.at(10+at))
			}
			place(placed.visible, "ACME", "ACME-11/moved-md#b1")
			if withHidden {
				place(placed.hidden, "PRIV", "ACME-13/stays-md#b1")
			}
		}
		s.commit()
		return database
	}
	placement := func(node model.GraphNode) string {
		return parentLine(node) + ", version " + versionLine(node) + ", key " + keyLine(node)
	}
	reads := func(t *testing.T, database *store.Store, reader referencedByReader) map[string]map[string]string {
		t.Helper()
		whole, err := Edges(ctx, database.Pool, reader.actor(), Query{Direction: "in", Kind: graphstore.KindIssue, ID: "ACME-1"})
		if err != nil {
			t.Fatalf("read the whole list: %v", err)
		}
		lists := map[string][]Edge{"the whole read": whole}
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			page, err := ReferencedByRows(ctx, database.Pool, reader.actor(), referencedByQueryFor("ACME-1", surface, reader), 0, 20)
			if err != nil {
				t.Fatalf("read the %s page: %v", surface, err)
			}
			lists["the "+string(surface)+" page"] = page.Edges
		}
		answers := map[string]map[string]string{}
		for what, edges := range lists {
			answers[what] = map[string]string{}
			for _, edge := range edges {
				answers[what][edge.Node.ID] = placement(edge.Node)
			}
		}
		backlinks, err := Closure(ctx, database.Pool, reader.actor(), "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("read the backlinks: %v", err)
		}
		answers["the backlinks read"] = map[string]string{}
		for _, link := range backlinks.LinkedFrom {
			answers["the backlinks read"][link.Node.ID] = placement(link.Node)
		}
		return answers
	}
	database, without := seed(true), seed(false)
	const alone = "parent block ACME-11/moved-md#b1 at dispatch://ACME-12/artifact/moved-md#b-b1, version none, key none"
	for _, reader := range []struct {
		referencedByReader
		want string
	}{
		{referencedByBob, alone},
		{referencedByAlice, "parent none, version none, key none"},
	} {
		t.Run(reader.name, func(t *testing.T) {
			withoutHidden := reads(t, without, reader.referencedByReader)
			for what, nodes := range reads(t, database, reader.referencedByReader) {
				for _, placed := range placements {
					if got := withoutHidden[what][placed.visible]; got != alone {
						t.Errorf("%s gives the %s alone %q, want %q", what, placed.kind, got, alone)
					}
					if got := nodes[placed.visible]; got != reader.want {
						t.Errorf("%s gives the readable %s %q beside the hidden one, want %q", what, placed.kind, got, reader.want)
					}
				}
			}
		})
	}
	t.Run("the hidden node names nothing to bob", func(t *testing.T) {
		listed := reads(t, database, referencedByBob)
		for _, placed := range placements {
			const nothing = "parent none, version none, key none"
			for what, nodes := range listed {
				if got, held := nodes[placed.hidden]; held && got != nothing {
					t.Errorf("%s gives the hidden %s %q, want %q", what, placed.kind, got, nothing)
				}
			}
			node, found, err := Node(ctx, database.Pool, referencedByBob.actor(), placed.kind, placed.hidden, true)
			if err != nil || !found {
				t.Fatalf("read the hidden %s with the existing node rule: found %t, error %v", placed.kind, found, err)
			}
			if got := placement(node); got != nothing {
				t.Errorf("the node read gives the hidden %s %q, want %q", placed.kind, got, nothing)
			}
		}
	})
}

func requireSamePlacement(t *testing.T, what string, got, want model.GraphNode) {
	t.Helper()
	if parentLine(got) != parentLine(want) || versionLine(got) != versionLine(want) || keyLine(got) != keyLine(want) {
		t.Errorf("%s disagree for %s: %s, version %s, key %s; want %s, version %s, key %s", what, got.ID,
			parentLine(got), versionLine(got), keyLine(got), parentLine(want), versionLine(want), keyLine(want))
	}
}

func TestAPlacedNodeReadUsesItsViewerForAPrivatePinnedParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	s.issue("ACME-1", nil, s.at(0))
	s.issue("PRIV-1", nil, s.at(0))
	document, _ := s.documentIn("PRIV", "PRIV-1", "pinned-md", s.at(1))
	s.indexedBlockLinks(document, 1, s.at(1), "A private note.\n")
	execFixture(t, s.tx, "version the private document", `insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, document)
	execFixture(t, s.tx, "retire the private document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, document)
	const risk = "77777777-7777-4777-8777-777777777821"
	s.placedRisk(risk, "PRIV-1/pinned-md#b1", "ACME-1", 2)
	s.commit()
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name, func(t *testing.T) {
			want := "parent none, version none, key none"
			if reader.who.ID == referencedByAlice.who.ID {
				want = "parent block PRIV-1/pinned-md#b1 at dispatch://PRIV-1/artifact/pinned-md#b-b1@v2, version 2, key PRIV-1"
			}
			for _, read := range readRisk(t, ctx, database.Pool, reader, "ACME-1", risk) {
				if got := parentLine(read.node) + ", version " + versionLine(read.node) + ", key " + keyLine(read.node); got != want {
					t.Errorf("%s gives the risk %s, want %s", read.what, got, want)
				}
			}
		})
	}
}

func requirePlacedReadsMatchPages(t *testing.T, q BatchQueryer, issue string, target Target) {
	t.Helper()
	ctx := context.Background()
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(issue+"/"+target.Kind+"/"+reader.name, func(t *testing.T) {
			whole, err := Edges(ctx, q, reader.actor(), Query{Direction: "in", Kind: graphstore.KindIssue, ID: issue})
			if err != nil {
				t.Fatalf("read the whole list: %v", err)
			}
			find := func(what string, edges []Edge) model.GraphNode {
				t.Helper()
				for _, edge := range edges {
					if edge.Node.Kind == target.Kind && edge.Node.ID == target.ID {
						return edge.Node
					}
				}
				t.Fatalf("%s omits the %s %s", what, target.Kind, target.ID)
				return model.GraphNode{}
			}
			want := find("the whole read", whole)
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				page, err := ReferencedByRows(ctx, q, reader.actor(), referencedByQueryFor(issue, surface, reader), 0, 20)
				if err != nil {
					t.Fatalf("read the %s page: %v", surface, err)
				}
				requireSamePlacement(t, "the whole read and the "+string(surface)+" page", want, find(string(surface), page.Edges))
			}
			node, found, err := Node(ctx, q, reader.actor(), target.Kind, target.ID, true)
			if err != nil || !found {
				t.Fatalf("read the node: found %t, error %v", found, err)
			}
			requireSamePlacement(t, "the node read and the whole read", node, want)
			batch, err := Nodes(ctx, q, reader.actor(), []Target{target})
			if err != nil {
				t.Fatalf("read the batched node: %v", err)
			}
			batched, found := batch[target]
			if !found {
				t.Fatal("the batch omits the placed node")
			}
			requireSamePlacement(t, "the batched node read and the whole read", batched, want)
		})
	}
}

func TestAPlacedNodeNamesAnIssueOrAskOnlyForItsReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, issue := range []string{"ACME-1", "ACME-2", "ACME-3"} {
		s.issue(issue, nil, s.at(0))
	}
	ask := s.ask("ACME-1", s.at(1))
	reserveForAuthor(t, s.tx, graphstore.KindAsk, ask)
	reserveForAuthor(t, s.tx, graphstore.KindIssue, "ACME-1")
	const onIssue, onAsk = "77777777-7777-4777-8777-777777777831", "77777777-7777-4777-8777-777777777832"
	for at, parent := range []struct{ risk, kind, id, issue string }{
		{onIssue, graphstore.KindIssue, "ACME-1", "ACME-2"},
		{onAsk, graphstore.KindAsk, ask, "ACME-3"},
	} {
		s.storeNode(graphstore.KindRisk, parent.risk, "ACME", s.at(2+at))
		s.storeTuple(graphstore.KindRisk, parent.risk, graphstore.TuplePartOf, parent.kind, parent.id, s.at(2+at))
		s.mention(graphstore.KindRisk, parent.risk, parent.issue, s.at(2+at))
	}
	s.commit()
	for _, target := range []struct{ issue, risk string }{{"ACME-2", onIssue}, {"ACME-3", onAsk}} {
		requirePlacedReadsMatchPages(t, database.Pool, target.issue, Target{Kind: graphstore.KindRisk, ID: target.risk})
		for _, read := range readRisk(t, ctx, database.Pool, referencedByBob, target.issue, target.risk) {
			if read.node.Parent != nil || read.node.ParentVersion != nil || read.node.IssueKey != nil {
				t.Errorf("%s names %s, version %s, key %s; want no parent, version or key", read.what,
					parentLine(read.node), versionLine(read.node), keyLine(read.node))
			}
		}
	}
}

func TestALensOnACheckResultNamesItForAReaderOfBothItsIssues(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	for _, issue := range []string{"ACME-1", "ACME-2", "PRIV-1"} {
		s.issue(issue, nil, s.at(0))
	}
	checks, _ := s.document("ACME-2", "checks-md", s.at(1))
	lenses := []struct {
		name, recordedOn, checkOf, lens string
		bobReads                        bool
	}{
		{"a result on two issues every reader sees", "ACME-1", "ACME-2", "77777777-7777-4777-8777-777777777841", true},
		{"a result recorded on an issue bob may not read", "PRIV-1", "ACME-2", "77777777-7777-4777-8777-777777777842", false},
		{"a result of a check on an issue bob may not read", "ACME-1", "PRIV-1", "77777777-7777-4777-8777-777777777843", false},
	}
	for at, one := range lenses {
		result := scanFixture(t, s.tx, "record "+one.name, `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
			values ($1, $2, $3::uuid, 'c1', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}', $4) returning id::text`,
			one.recordedOn, one.checkOf, checks, s.at(2+at))
		s.storeNode(graphstore.KindLens, one.lens, "ACME", s.at(2+at))
		s.storeTuple(graphstore.KindLens, one.lens, graphstore.TuplePartOf, ResultNodeKind, result, s.at(2+at))
	}
	s.commit()
	registry := main2847aebbRegistry(refstest.Main2847aebbClosure(t))
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		for _, one := range lenses {
			t.Run(reader.name+"/"+one.name, func(t *testing.T) {
				target := Target{Kind: graphstore.KindLens, ID: one.lens}
				main, err := main2847aebbResolve(ctx, database.Pool, reader.actor(), true, []edgeRow{{otherKind: target.Kind, otherID: target.ID}}, registry)
				if err != nil {
					t.Fatalf("read the lens as main 2847aebb: %v", err)
				}
				want := main[[2]string{target.Kind, target.ID}].GraphNode
				if want.Parent == nil || want.Parent.Kind != ResultNodeKind || want.IssueKey == nil || *want.IssueKey != one.checkOf {
					t.Fatalf("main 2847aebb gives the lens %s, key %s; the seed means its result and %s", parentLine(want), keyLine(want), one.checkOf)
				}
				if reader.who.ID == referencedByBob.who.ID && !one.bobReads {
					want.Parent, want.IssueKey = nil, nil
				}
				node, found, err := Node(ctx, database.Pool, reader.actor(), target.Kind, target.ID, true)
				if err != nil || !found {
					t.Fatalf("read the lens: found %t, error %v", found, err)
				}
				batch, err := Nodes(ctx, database.Pool, reader.actor(), []Target{target})
				if err != nil {
					t.Fatalf("read the batched lens: %v", err)
				}
				for what, got := range map[string]model.GraphNode{"the node read": node, "the batched node read": batch[target]} {
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s gives the lens %s, key %s; want %s, key %s\n%#v\n%#v", what, parentLine(got), keyLine(got), parentLine(want), keyLine(want), got, want)
					}
				}
			})
		}
	}
}
