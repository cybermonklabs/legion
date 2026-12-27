package docs

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A warm joined edit keeps the layout of its render on the live write beside the rendering, the
// same layout the room's commit note may take (publishedRendering), so the ledger can answer the
// queued version's question blocks from it (PendingQuestionBlocks); the write's release lets it
// go with the rest of the rendering.
func TestAWarmLiveWriteKeepsItsRendersLayout(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "after",
	}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || len(write.renderings) != 1 || !write.renderings[0].warm() {
		t.Fatal("the edit's fork was not read warm, so nothing here is tested")
	}
	if write.layout == nil || write.layout != write.renderings[0].rendered.currentLayout() {
		t.Fatalf("the warm edit kept layout %p on its live write, want its render's %p", write.layout, write.renderings[0].rendered.currentLayout())
	}
	write.releaseFork()
	if write.layout != nil {
		t.Error("the released write still holds its render's layout")
	}
}

// The question blocks a transaction's queued version declares come from the layout of the render
// its live write recorded, once that layout's blocks are measured, and equal what the markdown's
// own parse declares. Every other case answers false, so the reader parses the markdown: no
// queued version, a sealed ledger, no live write, a live write with no layout, a layout of
// another markdown than the queued version's, and a layout whose blocks are not measured, which
// the ledger never measures itself.
func TestAQueuedVersionsQuestionBlocksComeFromItsWritesMeasuredLayout(t *testing.T) {
	t.Parallel()
	const id = "00000000-0000-4000-8000-0000000007a1"
	tree, err := pmdoc.Parse(":::ask{#q1}\nWhich region goes first?\n:::\n\n" +
		"```\n:::ask{#q9}\nWritten in code.\n:::\n```\n\n" +
		"Some prose.\n\n:::ask{#q2}\nWho owns it?\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	want := pmdoc.QuestionBlocks(markdown)
	if len(want) != 2 || want[0].ID != "q1" || want[1].ID != "q2" {
		t.Fatalf("control: the markdown declares %#v, want q1 then q2", want)
	}
	ledger := func(queued string, write *liveWrite) *Ledger {
		l := &Ledger{latest: map[string]latestVersionRow{id: {markdown: queued}}}
		if write != nil {
			l.live = map[string]*liveWrite{id: write}
		}
		return l
	}
	refused := []struct {
		name   string
		ledger *Ledger
	}{
		{"no queued version", &Ledger{live: map[string]*liveWrite{id: {artifactID: id, markdown: markdown, layout: layout}}}},
		{"no live write", ledger(markdown, nil)},
		{"a live write with no layout", ledger(markdown, &liveWrite{artifactID: id, markdown: markdown})},
		{"an unmeasured layout", ledger(markdown, &liveWrite{artifactID: id, markdown: markdown, layout: layout})},
	}
	for _, row := range refused {
		if blocks, ok := row.ledger.PendingQuestionBlocks(id); ok || blocks != nil {
			t.Errorf("%s: answered %#v, %t; want nothing and false", row.name, blocks, ok)
		}
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
		t.Fatalf("measure the layout: %v", err)
	}
	measured := ledger(markdown, &liveWrite{artifactID: id, markdown: markdown, layout: layout})
	blocks, ok := measured.PendingQuestionBlocks(id)
	if !ok || !reflect.DeepEqual(blocks, want) {
		t.Errorf("from the measured layout: %#v, %t; want the markdown's %#v, true", blocks, ok, want)
	}
	other := ledger(markdown+"\nMore.\n", &liveWrite{artifactID: id, markdown: markdown, layout: layout})
	if blocks, ok := other.PendingQuestionBlocks(id); ok || blocks != nil {
		t.Errorf("a layout of another markdown answered %#v, %t; want nothing and false", blocks, ok)
	}
	measured.sealed = true
	if blocks, ok := measured.PendingQuestionBlocks(id); ok || blocks != nil {
		t.Errorf("a sealed ledger answered %#v, %t; want nothing and false", blocks, ok)
	}
}
