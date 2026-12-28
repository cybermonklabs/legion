package modelrun_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// written is one write Drafts made: the draft, whether it was the run's first, and when.
type written struct {
	draft string
	first bool
	at    time.Duration
}

// draftWrites is a Drafts on fake that keeps every write it makes, and the writes so far.
func draftWrites(fake *clocktest.Fake) (*modelrun.Drafts, func() []written) {
	start := fake.Now()
	var (
		mu     sync.Mutex
		writes []written
	)
	drafts := modelrun.NewDrafts(150*time.Millisecond, fake, func(_ context.Context, draft json.RawMessage, first bool) error {
		mu.Lock()
		defer mu.Unlock()
		writes = append(writes, written{string(draft), first, fake.Now().Sub(start)})
		return nil
	})
	return drafts, func() []written {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

// Drafts writes the first draft at once and then at most one draft each 150 ms, the newest it
// holds; Flush writes the draft still held, and nothing is written after it.
func TestDraftsWriteAtMostOncePerPeriodAndFlushTheLast(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	drafts, writes := draftWrites(fake)
	ctx := t.Context()
	drafts.Put(ctx, json.RawMessage(`{"body":"a"}`))
	fake.Advance(50 * time.Millisecond)
	drafts.Put(ctx, json.RawMessage(`{"body":"b"}`))
	fake.Advance(50 * time.Millisecond)
	drafts.Put(ctx, json.RawMessage(`{"body":"c"}`))
	fake.Advance(50 * time.Millisecond)
	fake.Advance(10 * time.Millisecond)
	drafts.Put(ctx, json.RawMessage(`{"body":"e"}`))
	if err := drafts.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Second)
	want := []written{
		{`{"body":"a"}`, true, 0},
		{`{"body":"c"}`, false, 150 * time.Millisecond},
		{`{"body":"e"}`, false, 160 * time.Millisecond},
	}
	if got := writes(); !slices.Equal(got, want) {
		t.Errorf("the writes = %+v, want %+v", got, want)
	}
}

// Reset starts a new try: it writes null at once and drops the draft it held, so a draft of the try
// before is never written after it; the next draft is written as no first one.
func TestDraftsResetWritesNull(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	drafts, writes := draftWrites(fake)
	ctx := t.Context()
	drafts.Put(ctx, json.RawMessage(`{"body":"a"}`))
	fake.Advance(10 * time.Millisecond)
	drafts.Put(ctx, json.RawMessage(`{"body":"b"}`))
	drafts.Reset(ctx)
	fake.Advance(time.Second)
	drafts.Put(ctx, json.RawMessage(`{"body":"c"}`))
	if err := drafts.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := []written{
		{`{"body":"a"}`, true, 0},
		{`null`, false, 10 * time.Millisecond},
		{`{"body":"c"}`, false, 1010 * time.Millisecond},
	}
	if got := writes(); !slices.Equal(got, want) {
		t.Errorf("the writes = %+v, want %+v", got, want)
	}
}

// Beat writes a heartbeat each period until it is stopped, and none after.
func TestBeatWritesUntilStopped(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	var (
		mu    sync.Mutex
		beats int
	)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return beats
	}
	stop := modelrun.Beat(t.Context(), 5*time.Second, fake, func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		beats++
		return nil
	})
	for want := 1; want <= 2; want++ {
		fake.AwaitArmed(t, "the next heartbeat's wait", 1)
		fake.Advance(5 * time.Second)
		testwait.Until(t, "the heartbeat's write", func() (int, bool) { n := count(); return n, n == want })
	}
	stop()
	fake.Advance(time.Minute)
	if n := count(); n != 2 {
		t.Errorf("%d heartbeats, want the 2 written before stop", n)
	}
}
