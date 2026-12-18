package session

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows force a session's registration as the registry's read starts: the read's consumer is
// made on a bucket with nothing pending, the session's record is stored after it, and then the read
// begins. The consumer hands over its scan's end at once, since nothing was pending when it was
// made, and the session's record only after it. GET /v1/sessions answers List from the copy once
// the copy can be served (cmd/listener's TestSessionsHandler_IncludesTitle registers its session
// as the listener's first read starts).
//
// Here the watch is held once its consumer is made (kvwatchtest.WindowWatch), the session is
// registered, and the watch is released; every delivery after the scan's end, the session's record
// among them, stays held until LetThrough. A read that completed at its scan's end would follow its
// bucket without the record. The read instead waits, once its scan has ended, for its consumer to
// deliver the newest record its bucket held then (kvwatch's completeRead), so it does not follow
// its bucket while the record is held: the row lets the deliveries through once the read waits
// (the scan idle wait it arms for that wait) and the copy still does not follow it, and reads the
// list once the copy follows.

// awaitFollowing waits through the shared wait for r's copy to follow its bucket: what names the
// read whose completion that is.
func awaitFollowing(t *testing.T, r *SessionRegistry, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
}

// windowedRead ends r's watcher once its first read has completed and starts one in its place
// whose read is held in its window (kvwatchtest.WindowWatch), counting in idles the scan idle waits
// it arms: one as its read installs, and a second when the read waits past its scan's end for its
// consumer (kvwatch's completeRead). It returns once that read's consumer is made, so a session the
// row registers now is stored after it and before the read begins.
func windowedRead(t *testing.T, r *SessionRegistry) (*kvwatchtest.WindowWatch, *atomic.Int32) {
	t.Helper()
	awaitFollowing(t, r, "this listener's first read to complete")
	r.watcher.End(testwait.Context(t))
	kv := r.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	var idles atomic.Int32
	countIdles := kvwatch.WithScanIdleAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
		idles.Add(1)
		return time.AfterFunc(d, f)
	})
	r.watcher = kvwatch.New("session registry", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), sessionCache{r}, countIdles)
	t.Cleanup(r.StopWatch)
	t.Cleanup(window.LetThrough)
	r.watcher.Start()
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	return window, &idles
}

// listedOnceComplete lets the window's read begin, lets its held deliveries through once its scan
// has ended with the copy still not following its bucket (endedUnfollowing), waits for the read to
// complete, and fails t unless the copy can be served and lists want alone, as GET /v1/sessions
// answers it.
func listedOnceComplete(t *testing.T, r *SessionRegistry, window *kvwatchtest.WindowWatch, idles *atomic.Int32, want string) {
	t.Helper()
	window.Release()
	if endedUnfollowing(t, r, idles) {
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

// endedUnfollowing waits for r's read to end its scan, by completing or by waiting past it for its
// consumer (its second idle wait, counted in idles), and reports whether its copy still does not
// follow its bucket then: the read waits for the record held in the window.
func endedUnfollowing(t *testing.T, r *SessionRegistry, idles *atomic.Int32) bool {
	t.Helper()
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := r.watcher.Following() || idles.Load() >= 2
		return ended, ended
	})
	return !r.watcher.Following()
}

// A session this listener registers in the window is listed once the read completes.
func TestASessionRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	window, idles := windowedRead(t, r)
	if err := r.Put("ses_titled", SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/ses_titled", Title: "My Session Title"}); err != nil {
		t.Fatalf("register the session: %v", err)
	}
	listedOnceComplete(t, r, window, idles, "ses_titled")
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
	window, idles := windowedRead(t, r)
	if err := other.Put("ses_elsewhere", SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Dir: "/test/ses_elsewhere", Title: "Registered Elsewhere"}); err != nil {
		t.Fatalf("register the session through the other listener: %v", err)
	}
	r.mu.RLock()
	_, held := r.cache.Get("ses_elsewhere")
	r.mu.RUnlock()
	if held {
		t.Fatal("this copy holds the other listener's session before its read began: the order this row forces did not hold")
	}
	listedOnceComplete(t, r, window, idles, "ses_elsewhere")
}
