package embed

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// scriptedEmbedder answers each call by answer, given the call's context and its number, counted
// from 1 in the order the calls reach it.
type scriptedEmbedder struct {
	calls  atomic.Int32
	answer func(ctx context.Context, call int32) ([][]float32, error)
}

func (s *scriptedEmbedder) Embed(ctx context.Context, _ []string, _ InputType) ([][]float32, error) {
	return s.answer(ctx, s.calls.Add(1))
}

func (*scriptedEmbedder) Identity() string { return "scripted" }
func (*scriptedEmbedder) Limits() Limits   { return Limits{MaxBatchTexts: 96} }

var firstVector = [][]float32{{1, 0}}

// FirstOf answers the first of its calls that answers, and ends the others: here the first call to
// arrive waits until its context ends, and the second answers at once.
func TestFirstOfAnswersTheFirstCallToAnswerAndEndsTheOthers(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	inner := &scriptedEmbedder{answer: func(ctx context.Context, call int32) ([][]float32, error) {
		if call == 1 {
			<-ctx.Done()
			close(ended)
			return nil, ctx.Err()
		}
		return firstVector, nil
	}}
	vectors, err := FirstOf(inner, 2).Embed(t.Context(), []string{"sextant"}, InputQuery)
	if err != nil || len(vectors) != 1 {
		t.Fatalf("FirstOf answered %v, %v, want the vector of the call that answered", vectors, err)
	}
	testwait.Receive(t, "the call that had not answered to be ended", ended)
	if got := inner.calls.Load(); got != 2 {
		t.Errorf("FirstOf made %d calls, want 2", got)
	}
}

// A call that fails does not win: FirstOf waits for another call to answer.
func TestFirstOfTakesAnAnswerOverAFailure(t *testing.T) {
	t.Parallel()
	failed := make(chan struct{})
	inner := &scriptedEmbedder{answer: func(ctx context.Context, call int32) ([][]float32, error) {
		if call == 1 {
			defer close(failed)
			return nil, errors.New("the model service refused the call")
		}
		<-failed
		return firstVector, nil
	}}
	vectors, err := FirstOf(inner, 2).Embed(t.Context(), []string{"sextant"}, InputQuery)
	if err != nil || len(vectors) != 1 {
		t.Fatalf("FirstOf answered %v, %v, want the vector of the call that answered after the other failed", vectors, err)
	}
}

// Where every call fails, FirstOf fails with one of their errors.
func TestFirstOfFailsWhereEveryCallFails(t *testing.T) {
	t.Parallel()
	refused := errors.New("the model service refused the call")
	inner := &scriptedEmbedder{answer: func(context.Context, int32) ([][]float32, error) { return nil, refused }}
	if _, err := FirstOf(inner, 2).Embed(t.Context(), []string{"sextant"}, InputQuery); !errors.Is(err, refused) {
		t.Fatalf("FirstOf answered %v, want the calls' error", err)
	}
	if got := inner.calls.Load(); got != 2 {
		t.Errorf("FirstOf made %d calls, want 2", got)
	}
}

// A panic in one of FirstOf's calls is raised on the goroutine that called FirstOf, where its
// caller's recovery reaches it, rather than ending the process from a goroutine of its own.
func TestFirstOfRaisesACallsPanicOnItsCaller(t *testing.T) {
	t.Parallel()
	inner := &scriptedEmbedder{answer: func(ctx context.Context, call int32) ([][]float32, error) {
		if call == 1 {
			panic("the embedder panicked")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	defer func() {
		if recovered := recover(); recovered != "the embedder panicked" {
			t.Errorf("recovered %v, want the call's panic", recovered)
		}
	}()
	_, _ = FirstOf(inner, 2).Embed(t.Context(), []string{"sextant"}, InputQuery)
	t.Errorf("FirstOf returned, want it to raise the call's panic")
}

// FirstOf keeps inner's identity and limits, so a vector it answers is compared as inner's.
func TestFirstOfKeepsItsEmbeddersIdentityAndLimits(t *testing.T) {
	t.Parallel()
	inner := &scriptedEmbedder{}
	first := FirstOf(inner, 2)
	if first.Identity() != inner.Identity() || first.Limits() != inner.Limits() {
		t.Errorf("FirstOf names %q and %+v, want its embedder's %q and %+v", first.Identity(), first.Limits(), inner.Identity(), inner.Limits())
	}
}
