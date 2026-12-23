package embedqueue

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both the paced and unpaced calls reach the same request deadline, marked as an outage.
func TestBothModelCallPathsEndAtTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		deps func(embed.Embedder) Deps
	}{
		{"paced", func(e embed.Embedder) Deps { return Deps{Embedder: e}.Paced() }},
		{"unpaced", func(e embed.Embedder) Deps { return Deps{Embedder: e} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				deps := tc.deps(silentEmbedder{})
				started := time.Now()
				_, err := deps.embedDocuments(context.Background(), []string{"slow"})
				ended := time.Now()
				if !errors.Is(err, context.DeadlineExceeded) || !embed.IsOutage(err) || embed.IsThrottled(err) {
					t.Errorf("the call ended with %v (outage %v, throttled %v), want the context's deadline as an outage", err, embed.IsOutage(err), embed.IsThrottled(err))
				}
				if ran := ended.Sub(started); ran != callBound {
					t.Errorf("the call ran %v, want the queue's bound, %v", ran, callBound)
				}
			})
		})
	}
}

// A Bedrock call that gets no answer ends at the queue's bound (callBound) with the context's
// deadline, marked an outage, while its caller still waits: Bedrock's SDK sets no bound of its
// own, and an unbounded call would run as long as the service held it.
// The stand-in for Bedrock answers nothing until the row ends. The bound runs on the
// queue's clock (Deps.Clock), a fake the test moves to callBound once the stand-in has the call
// and the bound is armed. The caller gives the call twice callBound on the same fake, the input
// the bound is checked against,
// which the fake never reaches: unbounded, the call never returns, and the wait for it fails
// naming it.
func TestABedrockCallPastTheBoundEndsWithTheDeadline(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	arrived := make(chan struct{})
	arrive := sync.OnceFunc(func() { close(arrived) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrive()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	fake := clocktest.New(time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC))
	start := fake.Now()
	deps := Deps{Embedder: bedrockClientFor(server), Clock: fake}.Paced()
	ctx, cancel := fake.WithTimeout(context.Background(), 2*callBound)
	defer cancel()

	ended := make(chan error, 1)
	go func() {
		_, err := deps.embedDocuments(ctx, []string{"bedrock"})
		ended <- err
	}()
	testwait.Receive(t, "the stand-in Bedrock to have the call", arrived)
	fake.AwaitArmedAt(t, "the call's bound", start.Add(callBound))
	fake.Set(start.Add(callBound))
	err := testwait.Receive(t, "the Bedrock call to return once the queue's clock reached its bound", ended)
	if !errors.Is(err, context.DeadlineExceeded) || !embed.IsOutage(err) || embed.IsThrottled(err) || ctx.Err() != nil {
		t.Fatalf("the Bedrock call ended with %v (outage %v, throttled %v, the caller's context %v), want the bound's deadline as an outage while the caller still waits", err, embed.IsOutage(err), embed.IsThrottled(err), ctx.Err())
	}
}

// silentEmbedder never answers: its call ends only when its context does, or after 10 minutes.
type silentEmbedder struct{ bedrockShaped }

func (silentEmbedder) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(10 * time.Minute):
		return fakeVectors(len(texts)), nil
	}
}
