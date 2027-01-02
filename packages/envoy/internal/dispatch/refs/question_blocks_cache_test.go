package refs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func makeLargeSpec(blocks ...string) string {
	const targetBytes = 45_793
	var b strings.Builder
	b.WriteString("# The rollout plan\n\n")
	for _, block := range blocks {
		b.WriteString(block)
		b.WriteString("\n\n")
	}
	for i := 0; b.Len() < targetBytes-200; i++ {
		fmt.Fprintf(&b, "Paragraph %d describes the rollout order, checks and ownership for this milestone.\n\n", i)
	}
	if fill := targetBytes - b.Len() - 1; fill > 0 {
		b.WriteString(strings.Repeat("x", fill))
	}
	b.WriteByte('\n')
	return b.String()
}

func TestACachedVersionsQuestionBlocksHoldNoByteOfItsMarkdown(t *testing.T) {
	t.Parallel()
	markdown := makeLargeSpec(
		":::ask{#q1}\nWhich region goes first?\n:::",
		`:::ask{#q2 copied_from="00000000-0000-4000-8000-0000000000c1"}`+"\nWhich owner holds the rollout?\n:::",
	)
	start := uintptr(unsafe.Pointer(unsafe.StringData(markdown)))
	end := start + uintptr(len(markdown))
	inside := func(value string) bool {
		if value == "" {
			return false
		}
		at := uintptr(unsafe.Pointer(unsafe.StringData(value)))
		return at >= start && at < end
	}

	parsed := pmdoc.QuestionBlocks(markdown)
	if len(parsed) != 2 || parsed[0].ID != "q1" || parsed[1].ID != "q2" || parsed[1].CopiedFrom == "" {
		t.Fatalf("control: the markdown parses to %#v, want q1 and q2 copying an ask", parsed)
	}
	shared := false
	for _, block := range parsed {
		shared = shared || inside(block.ID) || inside(block.CopiedFrom)
	}
	if !shared {
		t.Fatalf("control: no string the parse answered slices the markdown, so this test could see no sharing: %#v", parsed)
	}

	cache := NewQuestionBlocksCache()
	answered, err := cache.versionBlocks(t.Context(), "doc", 1, 1, &markdown, true, nil)
	if err != nil {
		t.Fatalf("read the version's blocks: %v", err)
	}
	if !reflect.DeepEqual(answered, parsed) {
		t.Fatalf("the read answered %#v, want the parse's %#v", answered, parsed)
	}
	_, _, held := cache.snapshot("doc", pmdoc.ServedSchema())
	kept, ok := held[1]
	if !ok || kept.stamp != 1 {
		t.Fatalf("the cache holds %#v for the version, want its blocks at stamp 1", held)
	}
	if !reflect.DeepEqual(kept.blocks, parsed) {
		t.Fatalf("the cache keeps %#v, want the parse's %#v", kept.blocks, parsed)
	}
	for _, block := range kept.blocks {
		for _, value := range []string{block.ID, block.CopiedFrom} {
			if inside(value) {
				t.Errorf("the cache keeps %q of block %s inside the markdown it was parsed from", value, block.ID)
			}
		}
	}
}

func TestTheQuestionsOfAVersionAreThoseThatTheCodecFinds(t *testing.T) {
	t.Parallel()
	failure := doctext.ErrUnavailable
	cache := NewQuestionBlocksCache().ReadingWith(doctext.NewTexts(doctexttest.Codec{
		PlacesFunc: func(_ context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			if failure != nil {
				return nil, failure
			}
			places := make([]doctext.Places, len(pieces))
			for index := range places {
				places[index].Questions = []pmdoc.QuestionBlock{{ID: "of-the-codec"}}
			}
			return places, nil
		},
	}))
	markdown := ":::ask{#q1}\nWhich region goes first?\n:::\n"
	if blocks, err := cache.versionBlocks(t.Context(), "doc", 1, 1, &markdown, true, nil); !errors.Is(err, doctext.ErrNoAnswer) {
		t.Fatalf("without an answer the version reads as %#v, %v; want ErrNoAnswer", blocks, err)
	}
	if _, _, held := cache.snapshot("doc", pmdoc.ServedSchema()); len(held) != 0 {
		t.Fatalf("without an answer the cache holds %#v, want nothing", held)
	}
	failure = nil
	blocks, err := cache.versionBlocks(t.Context(), "doc", 1, 1, &markdown, true, nil)
	if err != nil || len(blocks) != 1 || blocks[0].ID != "of-the-codec" {
		t.Fatalf("the version reads as %#v, %v; want the question that the codec finds", blocks, err)
	}
	if _, _, held := cache.snapshot("doc", pmdoc.ServedSchema()); !reflect.DeepEqual(held[1].blocks, blocks) {
		t.Fatalf("the cache holds %#v, want what the codec found, %#v", held, blocks)
	}
}
