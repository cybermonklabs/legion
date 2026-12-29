package docs

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type indexIssueReads struct {
	store.Queryer
	queries int
}

func (q *indexIssueReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "select key from issues where key = any") {
		q.queries++
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestAnIndexResolvesAllScannedIssueKeysInOneRead(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	const body = "CORE-1 opens.\n\nCORE-2 follows.\n\n~~~\nCORE-1 and dispatch://CORE-2 in code.\n~~~\n\nCORE-999 is absent.\n"
	tree, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	markdown, offsets, _, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	scan := make([]int, len(offsets))
	for at := range scan {
		scan[at] = at
	}
	read := scannedBlocks(offsets, scan)
	actor := model.Actor{Kind: "user", ID: "alice"}
	want := refs.NewReader(t.Context(), database.Pool, actor, "artifact", "", service.origins).Mentions(markdown)
	q := &indexIssueReads{Queryer: database.Pool}
	got := markdownMentions(refs.NewReader(t.Context(), q, actor, "artifact", "", service.origins), markdown, read, mentions.ScanCandidates(markdown))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("block mentions = %#v; whole = %#v", got, want)
	}
	if q.queries != 1 {
		t.Fatalf("scanned blocks made %d issue reads, want one", q.queries)
	}
	inCode, inProse := false, false
	for _, mention := range got {
		inCode = inCode || mention.InCode
		inProse = inProse || !mention.InCode
	}
	if !inCode || !inProse {
		t.Fatal("fixture did not retain both code contexts")
	}
}

func TestABlockMentionScanKeepsAnOpenFenceAndALeadingMark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body string
		from, to int
		inCode bool
	}{
		{"~~~\n\nSee dispatch://CORE-2.\n\n~~~\n", len("~~~\n\n"), len("~~~\n\nSee dispatch://CORE-2."), true},
		{"First.\n\n\ufeffSee dispatch://CORE-2.\n", len("First.\n\n"), len("First.\n\n\ufeffSee dispatch://CORE-2."), false},
	} {
		reader := refs.NewReader(t.Context(), nil, model.Actor{}, "artifact", "", testOrigins)
		got := markdownMentions(reader, row.body, scannedRead{{row.from, row.to}}, mentions.ScanCandidates(row.body))
		whole := reader.Mentions(row.body)
		if !reflect.DeepEqual(got, whole) || len(got) != 1 || got[0].InCode != row.inCode {
			t.Errorf("%q: local %#v; whole %#v", row.body, got, whole)
		}
	}
}

func TestAnUntouchedTypedBlocksPointersComeFromItsOffsetAttributes(t *testing.T) {
	t.Parallel()
	const body = ":::requirement{#goal}\nGoal.\n:::\n\n:::plan_task{#task serves=\"dispatch://CORE-1/spec#b-goal\" needs=\"dispatch://CORE-1/spec#b-base\"}\nWork.\n:::\n"
	tree, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	got := blockPointersOfBlocks(offsets)
	want := pmdoc.BlockPointers(tree)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("offset pointers = %#v, tree pointers = %#v", got, want)
	}
	var kinds []string
	for _, pointer := range got {
		kinds = append(kinds, pointer.Attribute+" "+pointer.Target.Block)
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"needs base", "serves goal"}) {
		t.Fatalf("untouched task pointers = %v", kinds)
	}
}
