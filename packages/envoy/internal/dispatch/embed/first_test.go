package embed

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// scriptedEmbedder answers each call by answer, given the call's context and its number, counted
// from 1 in the order the calls reach it. Its identity is identity, "scripted" where that is empty.
type scriptedEmbedder struct {
	identity string
	calls    atomic.Int32
	answer   func(ctx context.Context, call int32) ([][]float32, error)
}

func (s *scriptedEmbedder) Embed(ctx context.Context, _ []string, _ InputType) ([][]float32, error) {
	return s.answer(ctx, s.calls.Add(1))
}

func (s *scriptedEmbedder) Identity() string {
	if s.identity == "" {
		return "scripted"
	}
	return s.identity
}
func (*scriptedEmbedder) Limits() Limits { return Limits{MaxBatchTexts: 96} }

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
	vectors, err := FirstOf(inner, inner).Embed(t.Context(), []string{"sextant"}, InputQuery)
	if err != nil || len(vectors) != 1 {
		t.Fatalf("FirstOf answered %v, %v, want the vector of the call that answered", vectors, err)
	}
	testwait.Receive(t, "the call that had not answered to be ended", ended)
	if got := inner.calls.Load(); got != 2 {
		t.Errorf("FirstOf made %d calls, want 2", got)
	}
}

// FirstOf returns only once every call it sent has returned, so a call it ended does not outlive
// the embedding: not the search's meaning slot, which bounds the calls in flight, nor its record's
// list of calls. Here the call that does not answer keeps running after its context ends until the
// test lets it go, and FirstOf, which has the other call's answer, must not have answered by then.
// A FirstOf that answered at once would answer within the test's 100 ms look.
func TestFirstOfReturnsOnceEveryCallHasReturned(t *testing.T) {
	t.Parallel()
	ended, letGo := make(chan struct{}), make(chan struct{})
	inner := &scriptedEmbedder{answer: func(ctx context.Context, call int32) ([][]float32, error) {
		if call == 1 {
			<-ctx.Done()
			close(ended)
			<-letGo
			return nil, ctx.Err()
		}
		return firstVector, nil
	}}
	answered := make(chan error, 1)
	go func() {
		_, err := FirstOf(inner, inner).Embed(t.Context(), []string{"sextant"}, InputQuery)
		answered <- err
	}()
	testwait.Receive(t, "FirstOf to end the call that had not answered", ended)
	select {
	case err := <-answered:
		t.Fatalf("FirstOf answered %v while the call it ended was still running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(letGo)
	if err := testwait.Receive(t, "FirstOf to answer once the ended call returned", answered); err != nil {
		t.Fatalf("FirstOf answered %v, want the vector of the call that answered", err)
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
	vectors, err := FirstOf(inner, inner).Embed(t.Context(), []string{"sextant"}, InputQuery)
	if err != nil || len(vectors) != 1 {
		t.Fatalf("FirstOf answered %v, %v, want the vector of the call that answered after the other failed", vectors, err)
	}
}

// Where every call fails, FirstOf fails with one of their errors.
func TestFirstOfFailsWhereEveryCallFails(t *testing.T) {
	t.Parallel()
	refused := errors.New("the model service refused the call")
	inner := &scriptedEmbedder{answer: func(context.Context, int32) ([][]float32, error) { return nil, refused }}
	if _, err := FirstOf(inner, inner).Embed(t.Context(), []string{"sextant"}, InputQuery); !errors.Is(err, refused) {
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
	_, _ = FirstOf(inner, inner).Embed(t.Context(), []string{"sextant"}, InputQuery)
	t.Errorf("FirstOf returned, want it to raise the call's panic")
}

// FirstOf keeps the first embedder's identity and limits, so a vector it answers is compared as the
// primary's whichever of its embedders answered it.
func TestFirstOfKeepsTheFirstEmbeddersIdentityAndLimits(t *testing.T) {
	t.Parallel()
	primary, hedge := &scriptedEmbedder{identity: "primary"}, &scriptedEmbedder{identity: "hedge"}
	first := FirstOf(primary, hedge)
	if first.Identity() != primary.Identity() || first.Limits() != primary.Limits() {
		t.Errorf("FirstOf names %q and %+v, want its first embedder's %q and %+v", first.Identity(), first.Limits(), primary.Identity(), primary.Limits())
	}
}

// FirstOf sends each call to every one of its embedders, once each: here the primary refuses its
// call and the hedge answers once the primary's call has come, so the hedge's answer is the one
// taken. A FirstOf that sent both calls to the primary would answer the primary's refusal.
func TestFirstOfSendsTheCallToEachOfItsEmbedders(t *testing.T) {
	t.Parallel()
	called := make(chan struct{}, 2)
	primary := &scriptedEmbedder{identity: "primary", answer: func(context.Context, int32) ([][]float32, error) {
		called <- struct{}{}
		return nil, errors.New("the primary refused the call")
	}}
	hedge := &scriptedEmbedder{identity: "hedge", answer: func(context.Context, int32) ([][]float32, error) {
		<-called
		return firstVector, nil
	}}
	vectors, err := FirstOf(primary, hedge).Embed(t.Context(), []string{"sextant"}, InputQuery)
	if err != nil || len(vectors) != 1 {
		t.Fatalf("FirstOf answered %v, %v, want the hedge's vector", vectors, err)
	}
	if primary.calls.Load() != 1 || hedge.calls.Load() != 1 {
		t.Errorf("FirstOf sent %d calls to the primary and %d to the hedge, want one to each", primary.calls.Load(), hedge.calls.Load())
	}
}
