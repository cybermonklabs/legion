//go:build cgo

package mdengine

import (
	"context"
	"testing"
)

func TestInlineSourceFactsDecodeAsUTF8BytePlaces(t *testing.T) {
	engine := startEngine(t, Config{}, readFixture(t).Schema)
	policy := ReadPolicy{SoftBreaks: SoftBreaksSpace, RawHTML: RawHTMLRefuse, TypedBlocks: TypedBlocksNone, SyntaxOnly: true, Inline: true}
	result, err := engine.Read(context.Background(), "😀 [a](b) ~~c", policy, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Syntax == nil || result.Syntax.Data == nil {
		t.Fatal("no root source facts")
	}
	resource, attention := false, false
	for _, fact := range result.Syntax.Data.InlineSource {
		if fact.Type == "resourceAttempt" && fact.Start == 8 && fact.End == 11 && fact.Closed {
			resource = true
		}
		if fact.Type == "attention" && fact.Start == 12 && fact.End == 14 && fact.Marker == "~" && fact.Open && !fact.Close {
			attention = true
		}
	}
	if !resource || !attention {
		t.Fatalf("facts=%+v", result.Syntax.Data.InlineSource)
	}
	if _, err := engine.Read(context.Background(), string([]byte{0xff}), policy, true); err == nil {
		t.Fatal("invalid UTF-8 was accepted")
	}
}

func TestParagraphContinuationDecodesAsOriginalUTF8BytePlaces(t *testing.T) {
	engine := startEngine(t, Config{}, readFixture(t).Schema)
	policy := ReadPolicy{SoftBreaks: SoftBreaksSpace, RawHTML: RawHTMLRefuse, TypedBlocks: TypedBlocksNone, SyntaxOnly: true}
	result, err := engine.Read(context.Background(), "\ufeff😀 `tick\n ", policy, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Syntax == nil || result.Syntax.Data == nil || result.Syntax.Data.ParagraphContinuation == nil {
		t.Fatal("no paragraph continuation fact")
	}
	got := *result.Syntax.Data.ParagraphContinuation
	want := ParagraphContinuationFacts{Start: 3, End: 15, LineEnded: false}
	if got != want {
		t.Fatalf("continuation = %+v, want %+v", got, want)
	}
}
