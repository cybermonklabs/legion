package cistore

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakeWaits struct {
	mu      sync.Mutex
	idles   []fakeWait
	rereads []fakeWait
}

type fakeWait struct {
	d    time.Duration
	fire func()
}

func (f *fakeWaits) options() []kvwatch.Option {
	return []kvwatch.Option{kvwatch.WithAfterFunc(f.after), kvwatch.WithScanIdleAfterFunc(f.idleAfter)}
}

func (f *fakeWaits) after(d time.Duration, fire func()) kvwatch.Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rereads = append(f.rereads, fakeWait{d: d, fire: fire})
	return fakeTimer{}
}

func (f *fakeWaits) idleAfter(d time.Duration, fire func()) kvwatch.Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idles = append(f.idles, fakeWait{d: d, fire: fire})
	return fakeTimer{}
}

func (f *fakeWaits) idle(t *testing.T, n int) fakeWait {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("read %d's scan idle wait", n), func() (int, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.idles), len(f.idles) >= n
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idles[n-1]
}

func (f *fakeWaits) reread(t *testing.T, n int) fakeWait {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("re-read %d's wait", n), func() (int, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.rereads), len(f.rereads) >= n
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rereads[n-1]
}

type fakeTimer struct{}

func (fakeTimer) Stop() bool { return true }

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type listAnswer struct {
	listed []contracts.CIVerifyRequest
	err    error
}

func listWhileStalled(t *testing.T, requests *VerifyWatch, kv bus.KeyValue, waits *fakeWaits) fakeWait {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan listAnswer, 1)
	go func() {
		listed, err := requests.list(ctx, kv)
		done <- listAnswer{listed: listed, err: err}
	}()
	idle := waits.idle(t, 1)
	cancel()
	got := testwait.Receive(t, "the listing over the stalled scan to return", done)
	if got.err == nil {
		t.Fatalf("a listing over a scan that delivers nothing answered %+v, want an error", got.listed)
	}
	return idle
}

// If this test fails because it is brittle, delete it.
func TestAListingMakesAnEndedWatchAgainAtOnceThenByTheBackoff(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("b", 40))
	requests := newVerifyWatch(t)
	start := verifyRequestStored(t, s.kv(), st)
	now := start
	requests.now = func() time.Time { return now }
	on := func() (*natsgo.Conn, bus.KeyValue) {
		c := testnats.Connect(t, url)
		t.Cleanup(c.Close)
		return c, dispatchWriter(t, c).store.kv()
	}
	listOn := func(kv bus.KeyValue) error {
		_, err := requests.list(testwait.Context(t), kv)
		return err
	}
	ended := func(c *natsgo.Conn) {
		t.Helper()
		c.Close()
		testwait.Until(t, "the watcher on the closed connection to end", func() (error, bool) {
			err := requests.watcher.Err()
			return err, err != nil
		})
	}
	const (
		attempted = "making it again failed"
		heldBack  = "it is made again from"
	)
	expect := func(kv bus.KeyValue, offset time.Duration, want string) {
		t.Helper()
		now = start.Add(offset)
		if err := listOn(kv); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the listing %s after the first attempt answered %v, want an error saying %q", offset, err, want)
		}
	}

	first, firstKV := on()
	if err := listOn(firstKV); err != nil {
		t.Fatalf("the first listing: %v", err)
	}
	ended(first)
	expect(firstKV, 0, attempted)
	expect(firstKV, 4*time.Second, heldBack)
	expect(firstKV, 5*time.Second, attempted)
	expect(firstKV, 14*time.Second, heldBack)
	expect(firstKV, 15*time.Second, attempted)
	expect(firstKV, 34*time.Second, heldBack)

	second, secondKV := on()
	now = start.Add(35 * time.Second)
	listed, err := requests.list(testwait.Context(t), secondKV)
	if err != nil {
		t.Fatalf("the listing that made the watcher again on a live connection answered %v; want it to wait for the read it began and list the request", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the listing that made the watcher again on a live connection answered %+v, want the one request the bucket holds", listed)
	}
	ended(second)
	expect(secondKV, 36*time.Second, attempted)
	expect(secondKV, 40*time.Second, heldBack)
	expect(secondKV, 41*time.Second, attempted)
}
