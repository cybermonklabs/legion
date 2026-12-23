package session

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitFollowing(t *testing.T, r *SessionRegistry, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
}

func windowedRead(t *testing.T, r *SessionRegistry) (*kvwatchtest.WindowWatch, *kvwatchtest.ReadWait) {
	t.Helper()
	awaitFollowing(t, r, "this listener's first read to complete")
	r.watcher.End(testwait.Context(t))
	kv := r.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	r.watcher = kvwatch.New("session registry", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), sessionCache{r}, waits.Option())
	t.Cleanup(r.StopWatch)
	t.Cleanup(window.LetThrough)
	r.watcher.Start()
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	return window, waits
}

func listedOnceComplete(t *testing.T, r *SessionRegistry, window *kvwatchtest.WindowWatch, waits *kvwatchtest.ReadWait, want string) {
	t.Helper()
	window.Release()
	if endedUnfollowing(t, r, waits) {
		window.LetThrough()
	}
	awaitFollowing(t, r, "the read to complete")
	if err := r.Servable(); err != nil {
		t.Fatalf("the copy cannot be served once its read completed: %v", err)
	}
	if got := listed(t, r); !slices.Equal(got, []string{want}) {
		t.Fatalf("listed once the read completed = %v, want %s: GET /v1/sessions answers this list", got, want)
	}
}

func endedUnfollowing(t *testing.T, r *SessionRegistry, waits *kvwatchtest.ReadWait) bool {
	t.Helper()
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := r.watcher.Following() || waits.Waiting()
		return ended, ended
	})
	return !r.watcher.Following()
}

// A session another listener registers in the window is listed once the read completes. Nothing
// writes it into this copy: the bucket holds it and the read's scan does not deliver it, so no
// evidence a write-through leaves in the copy (kvwatch.Copy.BeginRead) covers it, and a read that
// completed at its scan's end would follow its bucket without it.
func TestASessionAnotherListenerRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	other, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	awaitFollowing(t, other, "the other listener's first read to complete")
	window, waits := windowedRead(t, r)
	if err := other.Put("ses_elsewhere", SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Dir: "/test/ses_elsewhere", Title: "Registered Elsewhere"}); err != nil {
		t.Fatalf("register the session through the other listener: %v", err)
	}
	r.mu.RLock()
	_, held := r.cache.Get("ses_elsewhere")
	r.mu.RUnlock()
	if held {
		t.Fatal("this copy holds the other listener's session before its read began: the order this row forces did not hold")
	}
	listedOnceComplete(t, r, window, waits, "ses_elsewhere")
}
