package refs

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/fencecases"
)

// TestTheQuestionMapReadsTheFenceCases reads the shared fence cases
// (packages/envoy/internal/dispatch/text/testdata/cases/fences.json) with QuestionMap: for each
// row whose line is the ask line `:::ask{#q1}`, a document whose latest version is the row's text,
// with the ask settlement made for its block q1, maps q1 to that ask exactly where the line is
// prose, and holds no question where the line is code, as pmdoc.QuestionBlocks reads it. The test
// is adapted from cybermonklabs/legion#6887 (INFRA-7366).
func TestTheQuestionMapReadsTheFenceCases(t *testing.T) {
	t.Parallel()
	cases := fencecases.Read(t, "../text/testdata/cases/fences.json")
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	asks := 0
	for index, c := range cases {
		lines := c.Lines
		if !strings.Contains(lines[c.Line], ":::ask{#q1}") {
			continue
		}
		asks++
		doc := insertScopeDocument(t, tx, "ACME-1", "fence-case-"+strconv.Itoa(index), false)
		ask := insertScopeBlockAsk(t, tx, "ACME-1", doc, "q1")
		insertScopeVersion(t, tx, doc, 1, c.Text)
		got := readQuestionMap(t, ctx, tx, model.Actor{}, doc)
		var want map[string]text.Ref
		if c.Reads == "prose" {
			want = map[string]text.Ref{"q1": text.Extract("dispatch://ACME-1/ask/"+ask, text.Origins{})[0]}
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s: the question map of %q = %#v; want %#v, the ask line %s", c.Name, c.Text, got, want, c.Reads)
		}
	}
	if asks == 0 {
		t.Fatal("the fence cases hold no ask line")
	}
}
