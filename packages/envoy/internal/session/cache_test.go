package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExpiryFor_PrefersCreated(t *testing.T) {
	t.Parallel()
	r := &SessionRegistry{ttl: 5 * time.Minute}
	created := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	got := r.expiryFor(created, time.Now().UnixMilli())
	want := created.Add(5 * time.Minute)
	if !got.Equal(want) {
		t.Fatalf("expected expiry from Created() %v, got %v", want, got)
	}
}

func TestExpiryFor_FallsBackToUpdatedAt(t *testing.T) {
	t.Parallel()
	r := &SessionRegistry{ttl: 5 * time.Minute}
	updated := time.Date(2021, 6, 1, 12, 0, 0, 0, time.UTC)
	got := r.expiryFor(time.Time{}, updated.UnixMilli())
	want := updated.Add(5 * time.Minute)
	if !got.Equal(want) {
		t.Fatalf("expected fallback expiry from UpdatedAt %v, got %v", want, got)
	}
}

func followingRegistry(t *testing.T, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	client := setupNATS(t)
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{WithSessionReplicas(1), WithSessionTTL(5 * time.Minute)}, options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFollowing(t, r)
	return r
}

func waitFollowing(t *testing.T, r *SessionRegistry) {
	t.Helper()
	testwait.Until(t, "the session cache's read to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
}

func cacheReady(t *testing.T, r *SessionRegistry) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan error, 1)
	go func() { ready <- r.WaitForCacheReady(ctx) }()
	if err := testwait.Receive(t, "the session cache's first read to end", ready); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
}

func hold(t *testing.T, r *SessionRegistry, rows map[string]cachedSession) {
	t.Helper()
	r.mu.RLock()
	ttl := r.ttl
	r.mu.RUnlock()
	for sessionID, row := range rows {
		value, err := json.Marshal(row.entry)
		if err != nil {
			t.Fatalf("encode %s: %v", sessionID, err)
		}
		sessionCache{r}.Apply(kvwatch.Entry{Key: sessionID, Value: value, Revision: 1, Created: row.expiresAt.Add(-ttl)}, kvwatch.Read{})
	}
}

// If this test fails because it is brittle, delete it.
func TestList_ExpiredEntryReadsAbsentAndLeavesAtItsDeadline(t *testing.T) {
	t.Parallel()
	now := time.Now()
	updated := now.Add(-6 * time.Minute).UnixMilli()
	r := newTestRegistry(5 * time.Minute)
	hold(t, r, map[string]cachedSession{
		"ses_live":    {entry: SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}, expiresAt: now.Add(time.Minute)},
		"ses_expired": {entry: SessionEntry{Port: 2, UpdatedAt: updated}, expiresAt: now.Add(-time.Minute)},
	})
	entries, err := r.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 1 || entries[0].SessionID != "ses_live" {
		t.Fatalf("expected only ses_live, got %v", entries)
	}
	before := r.LastSeen("ses_expired")
	if before != updated {
		t.Fatalf("LastSeen before removal = %d, want the expired entry's UpdatedAt %d", before, updated)
	}

	waitForCacheSize(t, r, 1)
	if after := r.LastSeen("ses_expired"); after != before {
		t.Fatalf("LastSeen after removal = %d, want %d as before it", after, before)
	}
	if _, err := r.Get("ses_live"); err != nil {
		t.Fatalf("Get(ses_live) after the expiry: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestGet_ExpiredEntryReadsAbsentAndLeavesAtItsDeadline(t *testing.T) {
	t.Parallel()
	const ttl = 300 * time.Millisecond
	clock := &heldClock{now: time.Now()}
	r := newTestRegistry(ttl)
	r.now = clock.Now
	hold(t, r, map[string]cachedSession{
		"ses_expired": {entry: SessionEntry{Port: 2}, expiresAt: clock.Now().Add(-time.Second)},
	})
	if _, err := r.Get("ses_expired"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound for expired entry, got %v", err)
	}
	waitForCacheSize(t, r, 0)

	created := clock.Now()
	r.applyWatched(watchedPut(t, "ses_short", 1, created, SessionEntry{Port: 3, UpdatedAt: created.UnixMilli()}))
	if _, err := r.Get("ses_short"); err != nil {
		t.Fatalf("Get(ses_short) before its deadline: %v", err)
	}
	clock.advance(ttl + ttl/2)
	waitForCacheSize(t, r, 0)
	if _, err := r.Get("ses_short"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_short) after its deadline = %v, want ErrKeyNotFound", err)
	}
	if got := r.LastSeen("ses_short"); got != created.UnixMilli() {
		t.Fatalf("LastSeen(ses_short) after removal = %d, want %d", got, created.UnixMilli())
	}
}

func TestExpiredLastSeenReadsZeroAndLeavesAtItsDeadline(t *testing.T) {
	t.Parallel()
	const ttl = 200 * time.Millisecond
	clock := &heldClock{now: time.Now()}
	r := newTestRegistry(ttl)
	r.now = clock.Now
	r.lastSeen["ses_lapsed"] = lastSeenSession{
		entry:     SessionEntry{UpdatedAt: clock.Now().Add(-2 * time.Minute).UnixMilli()},
		expiresAt: clock.Now().Add(-time.Minute),
	}
	if got := r.LastSeen("ses_lapsed"); got != 0 {
		t.Fatalf("LastSeen(ses_lapsed) = %d, want 0 for an expired record", got)
	}
	if ids := r.GoneIDs(); len(ids) != 0 {
		t.Fatalf("GoneIDs() = %v, want none for an expired record", ids)
	}
	if !lastSeenHeld(r, "ses_lapsed") {
		t.Fatal("LastSeen or GoneIDs removed a record: a read must change nothing")
	}

	created := clock.Now()
	r.applyWatched(watchedPut(t, "ses_gone", 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
	r.applyWatched(watchedDelete("ses_gone", 2))
	if got := r.LastSeen("ses_gone"); got != created.UnixMilli() {
		t.Fatalf("LastSeen(ses_gone) = %d, want %d", got, created.UnixMilli())
	}
	if ids := r.GoneIDs(); !slices.Equal(ids, []string{"ses_gone"}) {
		t.Fatalf("GoneIDs() = %v, want [ses_gone]", ids)
	}
	clock.advance(2 * ttl)
	waitUntil(t, func() bool { return !lastSeenHeld(r, "ses_gone") })
	if got := r.LastSeen("ses_gone"); got != 0 {
		t.Fatalf("LastSeen(ses_gone) after its deadline = %d, want 0", got)
	}
	if ids := r.GoneIDs(); len(ids) != 0 {
		t.Fatalf("GoneIDs() after the deadline = %v, want none", ids)
	}
}

// If this test fails because it is brittle, delete it.
func TestLastSeenRetentionDoesNotRestoreLiveSession(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r := followingRegistry(t)
	r.mu.Lock()
	r.lastSeen["ses_lapsed"] = lastSeenSession{
		entry:     SessionEntry{UpdatedAt: now.Add(-time.Minute).UnixMilli()},
		expiresAt: now.Add(time.Minute),
	}
	r.mu.Unlock()

	if _, err := r.Get("ses_lapsed"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(lapsed) error = %v, want key not found", err)
	}
	entries, err := r.List()
	if err != nil {
		t.Fatalf("List sessions: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("live sessions = %+v, want none", entries)
	}
	if got := r.LastSeen("ses_lapsed"); got == 0 {
		t.Fatal("last seen timestamp was lost before its retention TTL")
	}
	if ids := r.GoneIDs(); !slices.Equal(ids, []string{"ses_lapsed"}) {
		t.Fatalf("GoneIDs() = %v, want [ses_lapsed]", ids)
	}

	hold(t, r, map[string]cachedSession{
		"ses_lapsed": {entry: SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}, expiresAt: now.Add(time.Minute)},
	})
	if _, err := r.Get("ses_lapsed"); err != nil {
		t.Fatalf("Get(reregistered): %v", err)
	}
	if got := r.LastSeen("ses_lapsed"); got != 0 {
		t.Fatalf("last seen = %d after re-registration, want removed diagnostic", got)
	}
	if ids := r.GoneIDs(); len(ids) != 0 {
		t.Fatalf("GoneIDs() after re-registration = %v, want none", ids)
	}
}

// A row the copy still holds past the gone horizon, before its deadline removes it, is gone to
// every reader of its state (Lookup), so GoneIDs lists it beside the sessions whose rows left the
// copy: no heartbeat of it has been remembered yet. A row within the horizon, live or
// unresponsive, is not listed. The registry reads a clock the test holds (heldClock).
func TestGoneIDsListsARowPastTheGoneHorizonBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	clock := &heldClock{now: time.Now()}
	r := followingRegistry(t, WithSessionClock(clock.Now))
	now := clock.Now()
	hold(t, r, map[string]cachedSession{
		"ses_past_horizon": {entry: SessionEntry{Port: 1, UpdatedAt: now.Add(-GoneHorizon - time.Minute).UnixMilli()}, expiresAt: now.Add(time.Minute)},
		"ses_unresponsive": {entry: SessionEntry{Port: 1, UpdatedAt: now.Add(-LiveWindow - time.Minute).UnixMilli()}, expiresAt: now.Add(time.Minute)},
		"ses_live":         {entry: SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}, expiresAt: now.Add(time.Minute)},
	})
	if _, state := r.Lookup("ses_past_horizon"); state != Gone {
		t.Fatalf("Lookup(ses_past_horizon) reads %s, want gone", state)
	}
	if got := r.LastSeen("ses_past_horizon"); got != 0 {
		t.Fatalf("LastSeen(ses_past_horizon) = %d, want 0: the row has not left the copy", got)
	}
	if ids := r.GoneIDs(); !slices.Equal(ids, []string{"ses_past_horizon"}) {
		t.Fatalf("GoneIDs() = %v, want [ses_past_horizon]", ids)
	}
}

func pollSessionList(t *testing.T, r *SessionRegistry, want int) []ListEntry {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("List to answer %d entries", want), func() ([]ListEntry, bool) {
		got, err := r.List()
		if err != nil {
			t.Fatalf("List failed: %v", err)
		}
		return got, len(got) == want
	})
}

func TestSessionWatch_BootstrapPopulatesExistingKeys(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg1, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := reg1.Put("ses_boot", SessionEntry{Port: 7, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}

	reg2, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	cacheReady(t, reg2)
	entries, err := reg2.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 || entries[0].SessionID != "ses_boot" {
		t.Fatalf("expected ses_boot after bootstrap, got %v", entries)
	}
}

func TestSessionWatch_PropagatesExternalPut(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	buf, err := json.Marshal(SessionEntry{Port: 5, MachineID: "m1", UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := reg.watcher.KV().Put("ses_ext", buf); err != nil {
		t.Fatalf("kv put: %v", err)
	}
	entries := pollSessionList(t, reg, 1)
	if entries[0].SessionID != "ses_ext" || entries[0].Port != 5 {
		t.Fatalf("unexpected entry: %+v", entries[0])
	}
}

func TestSessionWatch_PropagatesDelete(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Put("ses_d", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	pollSessionList(t, reg, 1)

	if err := reg.watcher.KV().Delete("ses_d"); err != nil {
		t.Fatalf("kv delete: %v", err)
	}
	pollSessionList(t, reg, 0)
}

func TestSessionWatch_PropagatesPurge(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Put("ses_p", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	pollSessionList(t, reg, 1)

	if err := reg.watcher.KV().Purge("ses_p"); err != nil {
		t.Fatalf("kv purge: %v", err)
	}
	pollSessionList(t, reg, 0)
}

// If this test fails because it is brittle, delete it.
func TestSessionPut_WriteThroughVisibleImmediately(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Put("ses_wt", SessionEntry{Port: 8, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, err := reg.Get("ses_wt")
	if err != nil {
		t.Fatalf("Get immediately after Put: %v", err)
	}
	if got.Port != 8 {
		t.Fatalf("expected port 8, got %d", got.Port)
	}
	entries, err := reg.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry from write-through, got %d", len(entries))
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionDelete_WriteThroughRemovesImmediately(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Put("ses_wd", SessionEntry{Port: 8, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := reg.Delete(context.Background(), "ses_wd"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := reg.Get("ses_wd"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound after delete, got %v", err)
	}
}

func TestSessionList_CacheOnlyAfterNATSShutdown(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Put("ses_cache", SessionEntry{Port: 3, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	cacheReady(t, reg)

	client.Close()

	done := make(chan struct{})
	go func() {
		entries, err := reg.List()
		if err != nil {
			t.Errorf("List after shutdown: %v", err)
		}
		if len(entries) != 1 || entries[0].SessionID != "ses_cache" {
			t.Errorf("expected ses_cache from cache after shutdown, got %v", entries)
		}
		close(done)
	}()
	testwait.Receive(t, "List to answer from its cache after NATS shutdown", done)
}

// If this test fails because it is brittle, delete it.
func TestOpenSessionRegistry_PrunesUsingBucketTTL(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	if _, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(2*time.Minute)); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if ttl := reg.TTL(); ttl != 2*time.Minute {
		t.Fatalf("expected registry to adopt bucket TTL 2m, got %v", ttl)
	}
	waitFollowing(t, reg)
	created := time.Now().Add(-3 * time.Minute)
	reg.mu.RLock()
	expiresAt := reg.expiryFor(created, 0)
	reg.mu.RUnlock()
	hold(t, reg, map[string]cachedSession{
		"ses_old": {entry: SessionEntry{Port: 1}, expiresAt: expiresAt},
	})
	entries, err := reg.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected entry older than real TTL pruned, got %v", entries)
	}
}

func TestSessionWatch_DeadWatcherFailsPing(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	cacheReady(t, reg)
	if err := reg.WatchErr(); err != nil {
		t.Fatalf("expected no watch error while healthy, got %v", err)
	}

	client.Close()

	testwait.Until(t, "the watcher to record its end after Updates() closed post-scan", func() (error, bool) {
		err := reg.WatchErr()
		return err, err != nil
	})
	if err := reg.Ping(); err == nil {
		t.Fatal("expected Ping to fail once the watcher is dead")
	}
}
