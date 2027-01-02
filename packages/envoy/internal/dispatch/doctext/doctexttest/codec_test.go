package doctexttest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const spelled = "# Heading [x]\n\n[a b] first, then [c].\n\nA link [a [b] c](/x) stays.\n\nCode `[x]` stays.\n\nhi <span title=\"a [b] c\">ok</span> there\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nInside [x].\n:::\n\nLast [e].\n"

const respelled = "# Heading [x]\n\n\\[a b] first, then \\[c].\n\nA link [a [b] c](/x) stays.\n\nCode `[x]` stays.\n\nhi <span title=\"a [b] c\">ok</span> there\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nInside [x].\n:::\n\nLast \\[e].\n"

func TestRespelledWritesOtherBytesThatReadTheSame(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Respelled()
	read := func(markdown string) doctext.Reading {
		t.Helper()
		readings, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}})
		if err != nil || readings[0].Refused != nil {
			t.Fatalf("Read(%q): %v, refused %v", markdown, err, readings[0].Refused)
		}
		return readings[0]
	}
	first, second := read(spelled), read(respelled)
	if !(&pmdoc.Node{Type: "doc", Children: first.Blocks}).Equal(&pmdoc.Node{Type: "doc", Children: second.Blocks}) {
		t.Error("the two spellings read as different documents")
	}
	pmdoc.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: first.Blocks})
	writings, err := codec.Write(t.Context(), []doctext.Run{{Blocks: first.Blocks, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	byGo, err := doctext.Go().Write(t.Context(), []doctext.Run{{Blocks: first.Blocks, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	if byGo[0].Markdown != spelled {
		t.Fatalf("the Go code writes %q, want %q, so this compares no two spellings", byGo[0].Markdown, spelled)
	}
	for name, writing := range map[string]doctext.Writing{"Write": writings[0], "WriteBack": *first.Written} {
		if writing.Markdown != respelled {
			t.Errorf("%s: %q, want %q", name, writing.Markdown, respelled)
		}
	}
	back := read(writings[0].Markdown)
	if writings[0].Counts != back.Counts || back.Counts == byGo[0].Counts {
		t.Errorf("the text counts %+v, want the %+v of its reading, and other than the Go code's %+v", writings[0].Counts, back.Counts, byGo[0].Counts)
	}
	for index, start := range writings[0].Starts {
		if start != back.Starts[index] {
			t.Errorf("block %d starts at %d, want %d", index, start, back.Starts[index])
		}
	}
	for index, offset := range writings[0].Offsets {
		was := byGo[0].Offsets[index]
		if got, want := writings[0].Markdown[offset.From:offset.To], byGo[0].Markdown[was.From:was.To]; offset.ID != was.ID || got[len(got)-1] != want[len(want)-1] || got[0] != want[0] && got[0] != '\\' {
			t.Errorf("the offset of %s holds %q, want the block that the Go code writes as %q", offset.ID, got, want)
		}
	}
	if codec.Writer() == doctext.Go().Writer() {
		t.Error("the stand-in has the Go code's writer number")
	}
}

func TestTheStandInsAnswerAsSet(t *testing.T) {
	t.Parallel()
	pieces := []doctext.Piece{{Markdown: "x\n", Source: doctext.Sent, Place: doctext.Whole}}
	failing := doctexttest.Failing(doctext.ErrLimit)
	editor, edits := failing.Editor()
	if !edits {
		t.Fatal("the failing stand-in has no editor")
	}
	_, readErr := failing.Read(t.Context(), pieces)
	_, writeErr := failing.Write(t.Context(), nil)
	_, placesErr := failing.Places(t.Context(), pieces)
	_, editErr := editor.Edit(t.Context(), nil)
	for name, err := range map[string]error{"Read": readErr, "Write": writeErr, "Places": placesErr, "Edit": editErr} {
		if !errors.Is(err, doctext.ErrLimit) {
			t.Errorf("%s of the failing stand-in: %v, want %v", name, err, doctext.ErrLimit)
		}
	}
	renumbered := doctexttest.Renumbered(77)
	if readings, err := renumbered.Read(t.Context(), pieces); renumbered.Writer() != 77 || err != nil || len(readings[0].Blocks) != 1 {
		t.Errorf("the renumbered stand-in is writer %d and reads %v, %v", renumbered.Writer(), readings, err)
	}
	set := doctexttest.Codec{ReadFunc: func(context.Context, []doctext.Piece) ([]doctext.Reading, error) {
		return []doctext.Reading{{Open: true}}, nil
	}}
	if readings, err := set.Read(t.Context(), pieces); err != nil || !readings[0].Open || set.Writer() != doctext.Go().Writer() {
		t.Errorf("the stand-in answers %v, %v, want what the test set", readings, err)
	}
	if _, edits := set.Editor(); edits {
		t.Error("a stand-in without an EditFunc has an editor")
	}
}
