package store

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stoppedTestTopic = "notifications.github.acme.widgets.pr.3370.>"

// reapGone runs one pass in which every session is gone and requires the expected sweep.
func reapGone(t *testing.T, reg *Registry, want InterestSweep) {
	t.Helper()
	got, err := reg.Reap(func(string) (bool, error) { return false, nil }, interestLastWrite(reg), InterestReapGrace)
	if err != nil || got != want {
		t.Fatalf("Reap = %+v, %v; want %+v", got, err, want)
	}
}

// requireStoppedInterest reads the row from the bucket and checks that the stop cleared its
// machine, kept its last write and directory, and kept exactly the given topics.
func requireStoppedInterest(t *testing.T, reg *Registry, id string, updatedAt int64, dir string, topics ...string) {
	t.Helper()
	row, _, err := reg.RefreshAt(t.Context(), id)
	if err != nil || !row.Stopped || row.MachineID != "" || row.UpdatedAt != updatedAt || row.Dir != dir || !slices.Equal(row.Topics, topics) {
		t.Fatalf("%s after the stop = %+v, %v; want stopped, no machine, updated_at %d, dir %q and topics %v", id, row, err, updatedAt, dir, topics)
	}
}

// requireNoInterest checks that the bucket no longer holds the row, not just that the cache
// omits it.
func requireNoInterest(t *testing.T, kv natsgo.KeyValue, id string) {
	t.Helper()
	if _, err := kv.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("get %s: %v; want no row", id, err)
	}
}

// A stopped row keeps the session's own subscriptions, one no stream subject captures yet among
// them, and not its agent subjects, role lane or controller notice lane. A row with no
// subscription to keep is deleted, and a stopped row is not stopped again on the next pass.
func TestAStoppedRowKeepsTheSessionsSubscriptionsAndNothingElse(t *testing.T) {
	t.Parallel()
	clock := &manualClock{at: registryClockStart}
	reg, kv := clockedRegistry(t, clock)
	const (
		issue      = "notifications.dispatch.issue.ACME.ACME-7.>"
		uncaptured = "notifications.uncaptured"
	)
	if bus.StreamCaptures(uncaptured) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream subject captures", uncaptured)
	}
	live := upsertOrFail(t, reg, "ses_follower", "notifications.agent.ses_follower", "notifications.agent.ACME.ses_follower", stoppedTestTopic, issue, uncaptured)
	if _, err := reg.SetRole("ses_follower", "m1", "acme-worker", false); err != nil {
		t.Fatalf("claim a role: %v", err)
	}
	putInterest(t, kv, Interest{SessionID: "ses_inbox_only", MachineID: "m1", UpdatedAt: live.UpdatedAt, Topics: []string{
		"notifications.agent.ses_inbox_only", "notifications.role.acme-worker-2", "notifications.legion.ACME.controller",
	}}, reg.now)
	testwait.Until(t, "the copy to hold the inbox-only row", func() (bool, bool) { _, ok := reg.Cached("ses_inbox_only"); return ok, ok })
	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapGone(t, reg, InterestSweep{Stopped: 1, Reaped: 1})
	requireStoppedInterest(t, reg, "ses_follower", live.UpdatedAt, live.Dir, issue, stoppedTestTopic, uncaptured)
	requireNoInterest(t, kv, "ses_inbox_only")
	reapGone(t, reg, InterestSweep{})
}

// No listener's Match routes a stopped row, since it names no machine. Recipient counts still
// find it across machines, and MatchStopped finds it alone for the subjects it kept. An
// unowned row without the stopped mark is not accepted into the copy.
func TestAStoppedRowIsRoutedByNoListener(t *testing.T) {
	t.Parallel()
	clock := &manualClock{at: registryClockStart}
	reg, kv := clockedRegistry(t, clock)
	const review = "notifications.github.acme.widgets.pr.3370.review"
	live := upsertOrFail(t, reg, "ses_follower", stoppedTestTopic)
	if got := reg.Match("m1", review); len(got) != 1 {
		t.Fatalf("Match of the live row = %+v; want ses_follower", got)
	}
	if got := reg.MatchStopped(review); len(got) != 0 {
		t.Fatalf("MatchStopped of the live row = %+v; want nothing", got)
	}
	// A row naming no machine without the stopped mark cannot enter the cache or index.
	raw, err := json.Marshal(Interest{SessionID: "ses_unowned", Topics: []string{stoppedTestTopic}, UpdatedAt: live.UpdatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("ses_unowned", raw); err != nil {
		t.Fatal(err)
	}
	putInterest(t, kv, Interest{SessionID: "ses_marker", MachineID: "m2", UpdatedAt: live.UpdatedAt}, reg.now)
	testwait.Until(t, "the watcher to apply the row after the invalid one", func() (bool, bool) { _, ok := reg.Cached("ses_marker"); return ok, ok })
	if row, ok := reg.Cached("ses_unowned"); ok {
		t.Fatalf("the copy holds an unowned row not marked stopped: %+v", row)
	}
	if got := reg.MatchStopped(review); len(got) != 0 {
		t.Fatalf("MatchStopped with an invalid unowned row = %+v; want nothing", got)
	}
	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapGone(t, reg, InterestSweep{Stopped: 1, Reaped: 1})
	for _, machine := range []string{"m1", "m2"} {
		if got := reg.Match(machine, review); len(got) != 0 {
			t.Fatalf("Match(%q) of the stopped row = %+v; want nothing", machine, got)
		}
	}
	if got := reg.MatchAllMachines(review); len(got) != 1 || got[0].SessionID != "ses_follower" {
		t.Fatalf("MatchAllMachines of the stopped row = %+v; want ses_follower", got)
	}
	if got := reg.MatchStopped(review); len(got) != 1 || got[0].SessionID != "ses_follower" {
		t.Fatalf("MatchStopped of the stopped row = %+v; want ses_follower", got)
	}
	if got := reg.MatchStopped("notifications.github.acme.other.pr.9.review"); len(got) != 0 {
		t.Fatalf("MatchStopped of an unrelated topic = %+v; want nothing", got)
	}
}

// An unsubscribe leaves the remaining topics stopped without extending their lifetime.
// Removing the last topic or deregistering deletes the row. For a row the session does not
// remove, the pass keeps it at the exact lifetime boundary and deletes it a millisecond later.
func TestAStoppedRowLastsUntilTheSessionUnsubscribesDeregistersOrEnds(t *testing.T) {
	t.Parallel()
	start := registryClockStart
	clock := &manualClock{at: start}
	reg, kv := clockedRegistry(t, clock)
	const extra = "notifications.team.extra"
	ids := []string{"ses_unsubscribes", "ses_deregistered", "ses_ends"}
	for _, id := range ids {
		upsertOrFail(t, reg, id, stoppedTestTopic, extra)
	}
	clock.Set(start.Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapGone(t, reg, InterestSweep{Stopped: 3})

	remove := func(id string, topics ...string) {
		t.Helper()
		removed, err := reg.Remove(t.Context(), id, topics, RoleReleaseAuthority{})
		if err != nil || (len(topics) != 0 && !slices.Equal(removed, topics)) {
			t.Fatalf("remove %v from %s = %v, %v", topics, id, removed, err)
		}
	}
	remove("ses_unsubscribes", extra)
	requireStoppedInterest(t, reg, "ses_unsubscribes", start.UnixMilli(), "/work/ses_unsubscribes", stoppedTestTopic)
	remove("ses_unsubscribes", stoppedTestTopic)
	requireNoInterest(t, kv, "ses_unsubscribes")
	remove("ses_deregistered")
	requireNoInterest(t, kv, "ses_deregistered")
	// This partial unsubscribe must not start the lifetime clock over.
	remove("ses_ends", extra)
	clock.Set(start.Add(StoppedInterestRetention + InterestRefreshAge))
	reapGone(t, reg, InterestSweep{})
	requireStoppedInterest(t, reg, "ses_ends", start.UnixMilli(), "/work/ses_ends", stoppedTestTopic)
	clock.Set(clock.Now().Add(time.Millisecond))
	reapGone(t, reg, InterestSweep{Reaped: 1})
	requireNoInterest(t, kv, "ses_ends")
}

// A session that registers while a pass decides it is gone keeps its live row: the pass
// stops only the row it judged.
func TestAPassStopsNoRowItsSessionWroteDuringThePass(t *testing.T) {
	t.Parallel()
	clock := &manualClock{at: registryClockStart}
	reg, _ := clockedRegistry(t, clock)
	const id = "ses_back"
	upsertOrFail(t, reg, id, stoppedTestTopic)
	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	sweep, err := reg.Reap(func(id string) (bool, error) {
		upsertWhileReaping(t, reg, Interest{SessionID: id, MachineID: "m2"}, []string{"notifications.agent." + id})
		return false, nil
	}, interestLastWrite(reg), InterestReapGrace)
	if err != nil || sweep != (InterestSweep{}) {
		t.Fatalf("Reap = %+v, %v; want no changes", sweep, err)
	}
	if row, _, err := reg.RefreshAt(t.Context(), id); err != nil || row.Stopped || row.MachineID != "m2" || !slices.Contains(row.Topics, stoppedTestTopic) {
		t.Fatalf("%s after registering during the pass = %+v, %v; want its live row on m2 with %s", id, row, err, stoppedTestTopic)
	}
}

// A session that cannot register under a legacy key cannot use the subscriptions kept there.
// The reaper deletes both the legacy row the bucket can read and the one it refuses to read.
func TestAGoneSessionsRowUnderAKeyNoBuildCanWriteIsDeletedRatherThanStopped(t *testing.T) {
	t.Parallel()
	readable, unreadable := testnats.LegacyKeys(bus.InterestBucket, "s")
	stale := registryClockStart.Add(-time.Hour).UnixMilli()
	reg, kv, _ := openRegistryOver(t, func(_ natsgo.JetStreamContext, interests, _ natsgo.KeyValue) {
		for _, id := range []string{readable, unreadable} {
			putInterest(t, interests, Interest{SessionID: id, MachineID: "earlier", Topics: []string{stoppedTestTopic}, UpdatedAt: stale}, nil)
		}
	})
	reapGone(t, reg, InterestSweep{Reaped: 2})
	if keys, err := kv.Keys(); !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("bucket holds %d keys (%v); want none", len(keys), err)
	}
}

// A stop refused for its value, not its key, must not block the whole pass. The reaper deletes
// the row, logs the session and refusal once, and can still stop the other gone session.
func TestAReaperPassDeletesAndLogsARowItCannotStop(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	log := &lockedBuffer{}
	reg.log = slog.New(slog.NewTextHandler(log, nil))
	const refused, kept = "ses_stop_refused", "ses_stop_kept"
	stale := reg.now().Add(-time.Hour).UnixMilli()
	for _, id := range []string{refused, kept} {
		putInterest(t, kv, Interest{SessionID: id, MachineID: "m1", UpdatedAt: stale, Topics: []string{stoppedTestTopic}}, reg.now)
		if _, err := reg.Get(t.Context(), id); err != nil {
			t.Fatalf("warm %s: %v", id, err)
		}
	}
	current := reg.watcher.KV()
	wrapped := stopRefusingKeyValue{KeyValue: kv, key: refused}
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(wrapped, current.WatchHandle(), current.Streams()), interestCache{reg})

	reapGone(t, reg, InterestSweep{Reaped: 1, Stopped: 1})
	requireNoInterest(t, kv, refused)
	requireStoppedInterest(t, reg, kept, stale, "", stoppedTestTopic)
	want := `level=WARN msg="reaper deleted an interest it could not stop" session_id=` + refused + ` error="` + bus.ErrTooLarge.Error() + `"`
	if output := log.String(); strings.Count(output, want) != 1 {
		t.Fatalf("reaper log = %q; want one line with %q", output, want)
	}
}

// stopRefusingKeyValue refuses the stop of key while leaving reads, deletes and other writes
// available.
type stopRefusingKeyValue struct {
	natsgo.KeyValue
	key string
}

// Update answers a permanent size refusal for the chosen row and forwards other writes.
func (kv stopRefusingKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if key == kv.key {
		return 0, bus.ErrTooLarge
	}
	return kv.KeyValue.Update(key, value, revision)
}

// A registration that lands between the stop's read and its write wins. The pass attempts a
// stop at the older revision, so it cannot overwrite or count the new row.
func TestAStopKeepsARowWrittenAfterItsRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	const id = "ses_raced"
	fresh := Interest{SessionID: id, MachineID: "m2", Topics: []string{stoppedTestTopic}, UpdatedAt: reg.now().UnixMilli()}
	stale := fresh
	stale.MachineID, stale.UpdatedAt = "m1", reg.now().Add(-time.Hour).UnixMilli()
	putInterest(t, kv, stale, reg.now)
	if _, err := reg.Get(t.Context(), id); err != nil {
		t.Fatalf("warm %s: %v", id, err)
	}
	current := reg.watcher.KV()
	raced := &racingUpdateKeyValue{KeyValue: kv, beforeFirstUpdate: func() { putInterest(t, kv, fresh, reg.now) }}
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(raced, current.WatchHandle(), current.Streams()), interestCache{reg})
	reapGone(t, reg, InterestSweep{})
	if raced.updates != 1 {
		t.Fatalf("reaper sent %d updates; want the one stop the registration raced", raced.updates)
	}
	if row, _, err := reg.RefreshAt(t.Context(), id); err != nil || row.Stopped || row.MachineID != fresh.MachineID || row.UpdatedAt != fresh.UpdatedAt {
		t.Fatalf("%s = %+v, %v; want the registration that landed during the stop", id, row, err)
	}
}

// A large row stays readable in full after it stops, with all kept topics and no chunk of
// its previous layout left in the bucket.
func TestAChunkedRowIsStoppedWholeAndLeavesNoChunkOfItsOldLayout(t *testing.T) {
	t.Parallel()
	conn := smallPayloadConn(t)
	clock := &manualClock{at: registryClockStart}
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	kv := rawInterests(t, conn)
	const id = "ses_chunked_stopped"
	topics := kvchunktest.Topics("kept", 400)
	live := upsertOrFail(t, reg, id, append(slices.Clone(topics), "notifications.agent."+id)...)
	old := kvchunktest.LiveChunkKeys(t, kv)
	if len(old) == 0 {
		t.Fatal("the live row was not chunked")
	}

	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapGone(t, reg, InterestSweep{Stopped: 1})
	requireStoppedInterest(t, reg, id, live.UpdatedAt, live.Dir, sortedTopics(topics)...)
	current := kvchunktest.LiveChunkKeys(t, kv)
	if len(current) == 0 {
		t.Fatal("the stopped row should still be chunked")
	}
	for _, key := range old {
		if slices.Contains(current, key) {
			t.Errorf("chunk %s of the live row survived the stop", key)
		}
	}
}

// Every private stream pattern supplies a concrete subject to a row that also follows a team
// topic: a pattern in the private form (private.*.<S>.>) supplies a subject under S in the form of
// project ACME (contracts.PrivateSubject). The reaper keeps the team topic alone, even for
// subjects an earlier row could contain.
func TestAStoppedRowKeepsNoPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	clock := &manualClock{at: registryClockStart}
	reg, kv := clockedRegistry(t, clock)
	const team = "notifications.team.stopped-inventory"
	for i, pattern := range bus.PrivateStreamSubjects() {
		// Sequential: each row uses the parent's registry and moves its clock past the reap allowance.
		t.Run(pattern, func(t *testing.T) {
			public, privateForm := strings.CutPrefix(pattern, contracts.PrivateSubject("*", ""))
			private := strings.TrimSuffix(public, ">") + "stopped-inventory"
			if privateForm {
				private = contracts.PrivateSubject("ACME", private)
			}
			if !bus.StreamCaptures(private) || !bus.ReachesPrivateStreamSubject("ses_inventory", private, nil) {
				t.Fatalf("%q is not a concrete private subject under %q", private, pattern)
			}
			id := "ses_inventory_" + strconv.Itoa(i)
			at := clock.Now().UnixMilli()
			putInterest(t, kv, Interest{SessionID: id, MachineID: "m1", Topics: []string{team, private}, UpdatedAt: at}, reg.now)
			testwait.Until(t, "the private subject fixture to reach the cache", func() (bool, bool) { _, ok := reg.Cached(id); return ok, ok })
			clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
			reapGone(t, reg, InterestSweep{Stopped: 1})
			requireStoppedInterest(t, reg, id, at, "", team)
		})
	}
}

func TestAStoppedRowOfASessionUnchangedForDaysKeepsItsSubscriptionsThirtyDaysFromItsLastHeartbeat(t *testing.T) {
	t.Parallel()
	lastHeartbeat := time.Now().Truncate(time.Millisecond)
	clock := &manualClock{at: lastHeartbeat.Add(-10 * 24 * time.Hour)}
	reg, kv := clockedRegistry(t, clock)
	const id = "ses_unchanged_for_days"
	upsertOrFail(t, reg, id, stoppedTestTopic)
	clock.Set(lastHeartbeat.Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapWithHeartbeat(t, reg, lastHeartbeat.UnixMilli(), InterestSweep{Stopped: 1})
	requireStoppedInterest(t, reg, id, lastHeartbeat.UnixMilli(), "/work/"+id, stoppedTestTopic)
	clock.Set(lastHeartbeat.Add(InterestReapAllowance(StoppedInterestRetention)))
	reapWithHeartbeat(t, reg, lastHeartbeat.UnixMilli(), InterestSweep{})
	requireStoppedInterest(t, reg, id, lastHeartbeat.UnixMilli(), "/work/"+id, stoppedTestTopic)
	clock.Set(clock.Now().Add(time.Millisecond))
	reapWithHeartbeat(t, reg, lastHeartbeat.UnixMilli(), InterestSweep{Reaped: 1})
	requireNoInterest(t, kv, id)
}
