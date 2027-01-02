package doctext_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/poolguard"
)

var displayTestLimits = doctext.DisplayLimits{Calls: 2, Wait: time.Hour, Text: 1 << 20, Bytes: 1 << 20}

func linkAtTheCut(of string) (cut mentions.Cut, whole, byLength string) {
	words := strings.Repeat("x", 150-len(of)) + of
	return mentions.Cut{Text: words + " [the spec](dispatch://CORE-1/spec) agrees", Limit: 160, Ellipsis: "…"}, words + "…", words + " [the spe…"
}

func TestTheGoCodeShowsTextsWithoutATurn(t *testing.T) {
	cut, whole, _ := linkAtTheCut(t.Name())
	codec := doctexttest.Codec{PlacesFunc: func(context.Context, []doctext.Piece) ([]doctext.Places, error) {
		t.Error("the Go code was asked as a codec")
		return nil, doctext.ErrUnavailable
	}}
	for name, display := range map[string]*doctext.Display{"no Display": nil, "a Display with no turn": doctext.NewDisplay(codec, doctext.DisplayLimits{})} {
		if heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{whole}) {
			t.Errorf("%s: Heads = %q, want %q", name, heads, whole)
		}
	}
}

func TestAnAnswersTextsAreReadInOneCall(t *testing.T) {
	calls, places := 0, map[doctext.Place]int{}
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		calls++
		for _, piece := range pieces {
			places[piece.Place]++
		}
		return doctext.Go().Places(ctx, pieces)
	}}, displayTestLimits)
	first, firstWhole, _ := linkAtTheCut(t.Name() + "1")
	second, secondWhole, _ := linkAtTheCut(t.Name() + "2")
	second.Piece = true
	for range 2 {
		heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{first, second}, text.Origins{})
		if want := []string{firstWhole, secondWhole}; !reflect.DeepEqual(heads, want) {
			t.Fatalf("Heads = %q, want %q", heads, want)
		}
	}
	if calls != 1 {
		t.Errorf("two answers with the same two texts made %d calls, want 1", calls)
	}
	if places[doctext.Whole] == 0 || places[doctext.Inside] == 0 || len(places) != 2 {
		t.Errorf("the pieces stand in the places %v, want a whole text and a piece of one", places)
	}
}

func TestAnAnswerWithoutATurnIsCutByLengthAndAsksNoMore(t *testing.T) {
	hold, held := make(chan struct{}), make(chan struct{})
	calls := make(chan int, 8)
	limits := displayTestLimits
	limits.Calls, limits.Wait = 1, time.Millisecond
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		calls <- len(pieces)
		if len(calls) == 1 {
			close(held)
			<-hold
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return doctext.Go().Places(ctx, pieces)
	}}, limits)
	first, firstWhole, _ := linkAtTheCut(t.Name() + "1")
	second, secondWhole, secondByLength := linkAtTheCut(t.Name() + "2")
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan []string)
	go func() { done <- display.ForAnswer().Heads(ctx, []mentions.Cut{first}, text.Origins{}) }()
	<-held
	late := display.ForAnswer()
	if heads := late.Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondByLength}) {
		t.Errorf("while the only turn is taken Heads = %q, want %q", heads, secondByLength)
	}
	leave()
	close(hold)
	if heads := <-done; !reflect.DeepEqual(heads, []string{firstWhole}) {
		t.Errorf("the call whose reader left gives %q, want its answer %q", heads, firstWhole)
	}
	if heads := late.Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondByLength}) {
		t.Errorf("the same answer asks again once the turn is free: %q, want %q", heads, secondByLength)
	}
	if heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondWhole}) {
		t.Errorf("the next answer gives %q, want %q", heads, secondWhole)
	}
}

func TestOnlyAnAnswerInItsSnapshotAsksWithAConnectionInItsHands(t *testing.T) {
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: doctext.Go().Places}, displayTestLimits)
	cut, whole, byLength := linkAtTheCut(t.Name())
	ctx, release := poolguard.HoldsConnection(t.Context())
	defer release()
	if heads := display.ForAnswer().Heads(ctx, []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{byLength}) {
		t.Errorf("an answer that holds a connection shows %q, want %q", heads, byLength)
	}
	if heads := display.InSnapshot().Heads(ctx, []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{whole}) {
		t.Errorf("an answer in its snapshot shows %q, want %q", heads, whole)
	}
}

func TestACallThatFailsEndsTheCallsOfItsAnswer(t *testing.T) {
	calls := 0
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(context.Context, []doctext.Piece) ([]doctext.Places, error) {
		calls++
		return nil, doctext.ErrLimit
	}}, displayTestLimits)
	cut, _, byLength := linkAtTheCut(t.Name())
	reads := display.ForAnswer()
	for range 2 {
		if heads := reads.Heads(t.Context(), []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{byLength}) {
			t.Fatalf("Heads = %q, want %q", heads, byLength)
		}
	}
	if calls != 1 {
		t.Errorf("the answer made %d calls after a failure, want none", calls-1)
	}
}

func TestALargeAnswerMakesSeveralCallsAndStopsAtItsLimit(t *testing.T) {
	var calls []int
	limits := displayTestLimits
	limits.Bytes = 150 << 10
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		size := 0
		for _, piece := range pieces {
			size += len(piece.Markdown)
		}
		calls = append(calls, size)
		return doctext.Go().Places(ctx, pieces)
	}}, limits)
	cuts := make([]mentions.Cut, 400)
	for index := range cuts {
		cuts[index], _, _ = linkAtTheCut(t.Name() + strings.Repeat("y", index%50) + strings.Repeat("z", index/50))
		cuts[index].Text += " " + strings.Repeat("word ", 180)
	}
	display.ForAnswer().Heads(t.Context(), cuts, text.Origins{})
	total := 0
	for _, size := range calls {
		if size > 64<<10 {
			t.Errorf("one call holds %d bytes of Markdown, want at most 64 KB", size)
		}
		total += size
	}
	if len(calls) < 3 || total > limits.Bytes {
		t.Errorf("the calls hold %v bytes, want at least three calls and at most %d bytes", calls, limits.Bytes)
	}
}
