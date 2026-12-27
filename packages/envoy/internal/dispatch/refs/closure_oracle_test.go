package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var closureReaders = []model.Actor{
	{},
	{Kind: "user", ID: "alice"},
	{Kind: "user", ID: "bob"},
	{Kind: "user", ID: "carol"},
	{Kind: "user", ID: "frank"},
	{Kind: "session", ID: "session-oracle", Proven: true},
}

var closureOrigins = text.NewOrigins("https://dispatch.example")

func TestTheReferencesReadOfAHeavilyLinkedIssueAnswersAsMainC38ec898(t *testing.T) {
	t.Parallel()
	requireMainsAnswersOfShape(t, linkedTenthShape)
}

func TestTheReferencesReadOfASparseIssueAnswersAsMainC38ec898(t *testing.T) {
	t.Parallel()
	requireMainsAnswersOfShape(t, sparseShape)
}

func TestTheReferencesReadOfAnIssueOfManyBlocksAnswersAsMainC38ec898(t *testing.T) {
	t.Parallel()
	requireMainsAnswersOfShape(t, blockyShape)
}

func requireMainsAnswersOfShape(t *testing.T, shape referencesShape) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
	seedReferencesPlants(t, database.Pool, "SHAPE-1")
	answers := map[string]string{}
	for _, who := range closureReaders {
		answers[closureReaderName(who)] = requireMainsAnswer(t, ctx, database.Pool, who, "SHAPE-1")
	}
	if answers[closureReaderName(model.Actor{Kind: "user", ID: "alice"})] == answers[closureReaderName(model.Actor{Kind: "user", ID: "bob"})] {
		t.Errorf("alice and bob read the same references of %s, so the comparison holds no node reserved for an author", shape.name)
	}
	var references References
	if err := json.Unmarshal([]byte(answers[closureReaderName(model.Actor{Kind: "user", ID: "alice"})]), &references); err != nil {
		t.Fatal(err)
	}
	requireEveryListHolds(t, shape.name, references)

	control := refstest.MainC38ec898Closure(t)
	cut := `
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)`
	if strings.Count(control.In, cut) != 5 {
		t.Fatalf("main's in statement holds its range reads' test of targets %d times, not once for each of the five link tables", strings.Count(control.In, cut))
	}
	control.In = strings.ReplaceAll(control.In, cut, "")
	differs := false
	for _, who := range closureReaders {
		cutAnswer, err := frozenClosure(ctx, database.Pool, who, "SHAPE-1", closureOrigins, control)
		if err != nil {
			t.Fatalf("the control's read for %s: %v", closureReaderName(who), err)
		}
		if marshalReferences(t, cutAnswer) != answers[closureReaderName(who)] {
			differs = true
		}
	}
	if !differs {
		t.Errorf("main's in statement without its range reads' test of targets answers main's references of %s for every reader, so the comparison cannot see a link into a block no row holds", shape.name)
	}
}

func TestTheReferencesReadAnswersAsMainC38ec898OnceASourceBlocksDocumentMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	seedInOneTransaction(t, ctx, database.Pool, "direct block references", []struct{ what, statement string }{
		{"create an outside document", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values (md5('mov-outside')::uuid, 'MOV-2', 'MOV', 'outside', 'Outside', 'doc', '{"kind":"user","id":"alice"}')`},
		{"version the outside document", `
			insert into artifact_versions (artifact_id, number, authors)
			values (md5('mov-outside')::uuid, 1, '[{"kind":"user","id":"alice"}]')`},
		{"write its block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values (md5('mov-outside')::uuid, 'b1', 'MOV-2/outside#b1', 'paragraph', 'sha', 'Outside block', 1, now())`},
		{"link the issue directly from both blocks", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('block', 'MOV-1/moved#b1', 'issue', 'MOV-1', 'mentions'),
			('block', 'MOV-2/outside#b1', 'issue', 'MOV-1', 'mentions')`},
	})
	sources := []plantedSource{
		{BlockNodeKind, "MOV-1/moved#b1", "a block whose document moved"},
		{BlockNodeKind, "MOV-2/outside#b1", "a block whose document stayed"},
	}
	for _, who := range closureReaders {
		want, err := mainC38ec898Closure(t, ctx, database.Pool, who, "MOV-1", closureOrigins)
		if err != nil {
			t.Fatalf("main's read for %s: %v", closureReaderName(who), err)
		}
		named := linkedFrom(want, sources)
		if len(named) != 1 || named[0].id != "MOV-2/outside#b1" {
			t.Fatalf("main's read for %s names %v; want only the outside block, so the comparison exercises the moved block", closureReaderName(who), named)
		}
		got, err := Closure(ctx, database.Pool, who, "MOV-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", closureReaderName(who), err)
		}
		if marshalReferences(t, got) != marshalReferences(t, want) {
			t.Errorf("the references of MOV-1 for %s differ from main's:\n%s", closureReaderName(who), referencesDiff(t, got, want))
		}
	}
}

func TestTheReferencesReadOfTheOneHopFixtureAnswersAsMainC38ec898(t *testing.T) {
	t.Parallel()
	fixture := newOneHopFixture(t)
	for _, who := range closureReaders {
		requireMainsAnswer(t, context.Background(), fixture.database.Pool, who, fixture.issue)
	}
}

func TestTheReferencesReadOfRandomGraphsAnswersAsMainC38ec898(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, graph := range loadRandomGraphs(t, database, 0, 50) {
		requireMainsAnswer(t, context.Background(), database.Pool, model.Actor{}, graph.issue)
	}
}

func requireMainsAnswer(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, issueKey string) string {
	t.Helper()
	want, err := mainC38ec898Closure(t, ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("main's read of %s for %s: %v", issueKey, closureReaderName(who), err)
	}
	got, err := Closure(ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("the read of %s for %s: %v", issueKey, closureReaderName(who), err)
	}
	wantJSON, gotJSON := marshalReferences(t, want), marshalReferences(t, got)
	if gotJSON != wantJSON {
		t.Errorf("the references of %s for %s differ from main's:\n%s", issueKey, closureReaderName(who), referencesDiff(t, got, want))
	}
	return wantJSON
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

func closureReaderName(who model.Actor) string {
	if who.Kind == "" {
		return "no reader"
	}
	return who.Kind + " " + who.ID
}

func marshalReferences(t *testing.T, references References) string {
	t.Helper()
	encoded, err := json.Marshal(references)
	if err != nil {
		t.Fatalf("encode the references: %v", err)
	}
	return string(encoded)
}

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
		var missing, extra []string
		for _, row := range list.want {
			if !slices.Contains(list.got, row) {
				missing = append(missing, row)
			}
		}
		for _, row := range list.got {
			if !slices.Contains(list.want, row) {
				extra = append(extra, row)
			}
		}
		if len(missing) > 0 || len(extra) > 0 || len(list.got) != len(list.want) {
			problems = append(problems, fmt.Sprintf("%s: %d rows, main %d; %d of main's missing, first %v; %d not main's, first %v",
				list.name, len(list.got), len(list.want), len(missing), firstRows(missing, 3), len(extra), firstRows(extra, 3)))
		}
	}
	if len(problems) == 0 {
		return "the same rows in another order"
	}
	return strings.Join(problems, "\n")
}

func firstRows(rows []string, n int) []string {
	return rows[:min(n, len(rows))]
}
