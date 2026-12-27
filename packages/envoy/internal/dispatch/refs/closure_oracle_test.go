package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var closureOrigins = text.NewOrigins("https://dispatch.example")

// The references read (Closure) answers, for every reader of edgeReaders, what main 2847aebb's
// read answers (main2847aebbClosure): its out and in statements and its loaders, frozen as that
// build rendered them and assembled as it assembled them, with the question_document members the
// incorporated main adds named from each source's own scope beside them
// (incorporatedClosureDocuments). The answers are compared as the JSON the routes write of them,
// byte for byte: the members, the links and the linked-from rows, each with its node, its name,
// its kinds, its via and its named documents.
//
// The shapes reserve nodes for alice, and main names a reserved issue as a parent or a key where the
// read withholds it. The answers there are compared with main's less those names, which
// mainsAnswerWithSeededNames works out from the reservations and the project access the seed wrote.
//
// The comparison runs on the three shapes of issue (seedReferencesShape: the issue with the 2nd
// most 503s on production, about 12,000 links in and 8,000 comments linking it; a sparse issue; an
// issue whose blocks far outnumber the links into its content), each with links planted into it
// from nodes reserved for another author and from a private project (seedReferencesPlants), each
// shape tested on its own (TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s and
// the tests beside it); and here on the one-hop fixture, whose content holds every kind of link the
// read reads (newOneHopFixture), and on 50 random graphs (loadRandomGraphs), whose links reach
// documents, blocks and blocks no version holds. A separate fixture puts direct block-source rows
// in refs, including a block whose document moved, so the inbound statement sends both block ids
// to the frozen and current block loaders.
//
// It is not vacuous: on each shape the answers hold rows of each list, of documents, comments,
// asks and messages linking in, and alice's answer differs from bob's, since the shapes reserve
// nodes for alice, among them citing asks and messages and near issues the issue's comments
// mention, which the read leaves to their loaders' visibility alone: with the visibility test of
// the issue, the ask or the message loader taken out, the comparison fails. Its control: main's in
// statement with its test that a link read by a range ends at a current block of the issue's
// content taken out, which then answers the links into the blocks no row holds, fails the
// comparison with main on the shapes. The block-source fixture compares the two loaders through
// Closure itself and fails when the sparse-list document filter is removed; the edge-read oracle
// TestTheEdgeReadResolvesBlocksAsMain2847aebb exercises the same moved document through refs.Edges.
func TestTheReferencesReadAnswersAsMain2847aebb(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("the one-hop fixture", func(t *testing.T) {
		fixture := newOneHopFixture(t)
		for _, who := range edgeReaders {
			requireMainsAnswer(t, ctx, fixture.database.Pool, who, fixture.issue)
		}
	})
	t.Run("50 random graphs", func(t *testing.T) {
		database := storetest.Open(t)
		for _, graph := range loadRandomGraphs(t, database, 0, 50) {
			requireMainsAnswer(t, ctx, database.Pool, model.ServerReader, graph.issue)
		}
	})
}

func requireShapeAnswersAsMain2847aebb(t *testing.T, shape referencesShape, readers []model.Actor) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
	seedReferencesPlants(t, database.Pool, "SHAPE-1")
	answers := map[string]string{}
	for _, who := range readers {
		main, _ := requireSeededMainsAnswer(t, ctx, database.Pool, who, "SHAPE-1")
		answers[edgeReaderName(who)] = marshalReferences(t, main)
	}
	if alice, held := answers[edgeReaderName(model.Actor{Kind: "user", ID: "alice"})]; held {
		if alice == answers[edgeReaderName(model.Actor{Kind: "user", ID: "bob"})] {
			t.Errorf("alice and bob read the same references of %s, so the comparison holds no node reserved for an author", shape.name)
		}
		var references References
		if err := json.Unmarshal([]byte(alice), &references); err != nil {
			t.Fatal(err)
		}
		requireEveryListHolds(t, shape.name, references)
	}

	control := refstest.Main2847aebbClosure(t)
	cut := `
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)`
	if strings.Count(control.In, cut) != 5 {
		t.Fatalf("main's in statement holds its range reads' test of targets %d times, not once for each of the five link tables", strings.Count(control.In, cut))
	}
	control.In = strings.ReplaceAll(control.In, cut, "")
	differs := false
	for _, who := range readers {
		cutAnswer, err := frozenClosure(ctx, database.Pool, who, "SHAPE-1", closureOrigins, control)
		if err != nil {
			t.Fatalf("the control's read for %s: %v", edgeReaderName(who), err)
		}
		if marshalReferences(t, cutAnswer) != answers[edgeReaderName(who)] {
			differs = true
		}
	}
	if !differs {
		t.Errorf("main's in statement without its range reads' test of targets answers main's references of %s for every reader, so the comparison cannot see a link into a block no row holds", shape.name)
	}
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on the shape of the issue with the 2nd
// most 503s on production, for alice, bob and carol, with its control.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, linkedShape, edgeReaders[:3])
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503sForTheOtherReaders is that
// comparison for the other readers of edgeReaders: frank and a proven session.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503sForTheOtherReaders(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, linkedShape, edgeReaders[3:])
}

// TestTheReferencesReadAnswersAsMain2847aebbOnASparseIssue is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on a sparse issue.
func TestTheReferencesReadAnswersAsMain2847aebbOnASparseIssue(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, sparseShape, edgeReaders)
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfManyBlocks is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on an issue whose blocks far outnumber
// the links into its content.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfManyBlocks(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, blockyShape, edgeReaders)
}

func requireMainsAnswer(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, issueKey string) string {
	t.Helper()
	want, err := main2847aebbClosure(t, ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("main's read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	got, err := Closure(ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("the read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	wantJSON, gotJSON := marshalReferences(t, want), marshalReferences(t, got)
	if gotJSON != wantJSON {
		t.Errorf("the references of %s for %s differ from main's:\n%s", issueKey, edgeReaderName(who), referencesDiff(t, got, want))
	}
	return wantJSON
}

func requireSeededMainsAnswer(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, issueKey string) (References, References) {
	t.Helper()
	main, err := main2847aebbClosure(t, ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("main's read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	got, err := Closure(ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("the read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	if marshalReferences(t, got) != marshalReferences(t, main) {
		t.Errorf("the references of %s for %s differ from main's:\n%s", issueKey, edgeReaderName(who), referencesDiff(t, got, main))
	}
	return main, got
}

func requireEveryListHolds(t *testing.T, name string, references References) {
	t.Helper()
	if len(references.Members) == 0 || len(references.Links) == 0 || len(references.LinkedFrom) == 0 {
		t.Errorf("the references of %s hold %d members, %d links and %d linked-from rows; the comparison needs rows of each",
			name, len(references.Members), len(references.Links), len(references.LinkedFrom))
	}
	kinds := map[string]bool{}
	for _, link := range references.LinkedFrom {
		kinds[link.Node.Kind] = true
	}
	for _, kind := range []string{"artifact", "comment"} {
		if !kinds[kind] {
			t.Errorf("no node of kind %s links into %s, so the comparison reads none of its loader's rows", kind, name)
		}
	}
}

func marshalReferences(t *testing.T, references References) string {
	t.Helper()
	encoded, err := json.Marshal(references)
	if err != nil {
		t.Fatalf("encode the references: %v", err)
	}
	return string(encoded)
}

const referencesDiffRows = 10

func referencesDiff(t *testing.T, got, want References) string {
	t.Helper()
	lines := func(rows any) []string {
		encoded, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(encoded, &items); err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(items))
		for index, item := range items {
			out[index] = string(item)
		}
		return out
	}
	var problems []string
	for _, list := range []struct {
		name      string
		got, want []string
	}{
		{"members", lines(got.Members), lines(want.Members)},
		{"links", lines(got.Links), lines(want.Links)},
		{"linked_from", lines(got.LinkedFrom), lines(want.LinkedFrom)},
	} {
		if len(list.got) != len(list.want) {
			problems = append(problems, fmt.Sprintf("%s: got %d rows, want %d", list.name, len(list.got), len(list.want)))
		}
		differ := 0
		for index := range max(len(list.got), len(list.want)) {
			gotRow, wantRow := "<no row>", "<no row>"
			if index < len(list.got) {
				gotRow = list.got[index]
			}
			if index < len(list.want) {
				wantRow = list.want[index]
			}
			if gotRow == wantRow {
				continue
			}
			if differ++; differ <= referencesDiffRows {
				problems = append(problems, fmt.Sprintf("%s[%d]:\ngot  %s\nwant %s", list.name, index, gotRow, wantRow))
			}
		}
		if differ > referencesDiffRows {
			problems = append(problems, fmt.Sprintf("%s: %d rows differ, the first %d printed", list.name, differ, referencesDiffRows))
		}
	}
	if len(problems) == 0 {
		return "the same rows in another order"
	}
	return strings.Join(problems, "\n")
}
