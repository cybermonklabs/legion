//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnUploadKeepsWhichLargeBlocksTheEditorsCodeWrote(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	askedToCut := 0
	editor := doctexttest.Codec{WriterNumber: doctext.EditorWriter, EditFunc: func(context.Context, []byte) ([]byte, error) {
		askedToCut++
		return []byte(`{"paragraphs": [null]}`), nil
	}}
	long := func(first string) string {
		return first + strings.Repeat(" and a few more words", blockcut.Large/20) + "."
	}
	text := func(first, second string) string { return "# Title\n\n" + long(first) + "\n\n" + long(second) + "\n" }
	artifactID := rig.stored(t, text("One", "Two"), true)
	for _, step := range []struct {
		name          string
		codec         doctext.Codec
		first, second string
		cuts          int
		known         string
	}{
		{"the editor's code changes a block that something else wrote", editor, "One new", "Two", 0, "One new"},
		{"it changes the same block again", editor, "One newer", "Two", 1, "One newer"},
		{"the Go copy changes that block", doctext.Go(), "One by Go", "Two", 0, "One newer"},
		{"the editor's code changes the other block", editor, "One by Go", "Two new", 0, "Two new"},
		{"and then the first one", editor, "One last", "Two new", 0, "One last, Two new"},
		{"and the title alone", editor, "One last", "Two new", 0, "One last, Two new"},
	} {
		askedToCut, rig.service.codec = 0, step.codec
		markdown := text(step.first, step.second)
		if strings.Contains(step.name, "title") {
			markdown = strings.Replace(markdown, "Title", "Another title", 1)
		}
		precondition, err := replacementPrecondition(t.Context(), rig.service, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		if err := joinedWrite(rig.service, func(ctx context.Context) error {
			alice := model.Actor{Kind: "user", ID: "alice"}
			stored, err := rig.service.ReplaceText(ctx, artifactID, markdown, alice, precondition)
			if err == nil {
				_, err = ledgerFrom(ctx).QueueVersion(ctx, artifactID, stored, []model.Actor{alice}, nil)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if askedToCut != step.cuts {
			t.Errorf("%s: the editor's code cuts %d times, want %d", step.name, askedToCut, step.cuts)
		}
		var sums [][]byte
		if err := rig.database.Pool.QueryRow(t.Context(), `select written from document_editor_texts where artifact_id = $1`, artifactID).Scan(&sums); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var want []string
		for _, known := range strings.Split(step.known, ", ") {
			want = append(want, fmt.Sprintf("%x", blockcut.Sum(long(known))))
		}
		if got := fmt.Sprintf("%x", sums); got != fmt.Sprint(want) {
			t.Errorf("%s: the sums are %s, want those of %q", step.name, got, step.known)
		}
	}
	tree := liveTree(t, rig.service, artifactID)
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	document, err := rig.service.withWrittenTexts(t.Context(), artifactID, &pmdoc.RenderedDocument{Tree: tree, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: pmdoc.ServedSchema()})
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range []int{0, 1, 1} {
		if got := document.Layout.Blocks()[index].ByEditor; len(got) != want {
			t.Errorf("the editor's code wrote %v of block %d after a restart, want %d parts", got, index, want)
		}
	}
}
