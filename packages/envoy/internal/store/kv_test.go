package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// --- Unit Tests (no NATS needed — test Match() against pre-populated cache) ---

// holding is a registry with no watcher whose cache holds interests, each delivered as a read
// delivers it (interestCache.Apply) and each a row of its key (interestFixture), stamped at its
// clock, a fake standing at registryClockStart.
func holding(t *testing.T, interests map[string]Interest) *Registry {
	t.Helper()
	r := &Registry{index: newSubjectIndex(), now: clocktest.New(registryClockStart).Now}
	r.cache = newInterestCopy(r)
	for sessionID, item := range interests {
		interestCache{r}.Apply(kvwatch.Entry{Key: sessionID, Value: interestFixture(t, sessionID, item, r.now), Revision: 1}, kvwatch.Read{})
	}
	return r
}

// interestFixture is item encoded as the row the registry writes under key: one naming key, a
// machine and the time of its write (boundInterest). A fixture naming no time is stamped at now's
// reading, now being the clock of the registry that reads the row (WithClock, Registry.now), as a
// write that registry made then would be; one naming a time keeps it, which is how a case states
// the row's age, and reads no clock, so a caller whose every row names one may pass a nil now. A
// fixture that is still no row of key fails the test here, so a case written over a session's row
// never runs over a record every reader drops.
func interestFixture(t testing.TB, key string, item Interest, now func() time.Time) []byte {
	t.Helper()
	if item.UpdatedAt == 0 {
		item.UpdatedAt = now().UnixMilli()
	}
	value, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode %s's interest row: %v", key, err)
	}
	if _, err := boundInterest(key, value); err != nil {
		t.Fatalf("the fixture stored under %s is no row of its key: %v", key, err)
	}
	return value
}

// The all-machines walk a publish's recipient count reads returns every session whose topics
// match, whatever machine it registered on, each once however many of its topics match; a session
// whose topics do not match is left out on every machine.
func TestMatchAllMachinesReturnsEachMatchingSessionOnceWhateverItsMachine(t *testing.T) {
	t.Parallel()
	r := holding(t, map[string]Interest{
		"ses_a":     {SessionID: "ses_a", MachineID: "machine-A", Topics: []string{"notifications.team.x.>"}},
		"ses_b":     {SessionID: "ses_b", MachineID: "machine-B", Topics: []string{"notifications.team.x.>", "notifications.team.*.update"}},
		"ses_c":     {SessionID: "ses_c", MachineID: "machine-C", Topics: []string{"notifications.team.x.update"}},
		"ses_other": {SessionID: "ses_other", MachineID: "machine-A", Topics: []string{"notifications.team.y.>"}},
	})

	got := r.MatchAllMachines("notifications.team.x.update")
	ids := make([]string, len(got))
	for i, item := range got {
		ids[i] = item.SessionID
	}
	sort.Strings(ids)
	if want := []string{"ses_a", "ses_b", "ses_c"}; !slices.Equal(ids, want) {
		t.Fatalf("MatchAllMachines = %v, want %v", ids, want)
	}
	if got := r.MatchAllMachines("notifications.team.z.created"); len(got) != 0 {
		t.Fatalf("MatchAllMachines of a topic no session follows = %v, want none", got)
	}
	if got := (&Registry{}).MatchAllMachines("notifications.team.x.update"); len(got) != 0 {
		t.Fatalf("a registry with no index matched %v", got)
	}
}

// --- Unit Tests for mergeForUpsert (pure logic, no NATS) ---
//
// Regression coverage for a silent fallback: an Upsert that treats a transient error from the
// interest bucket's Get as ErrKeyNotFound clobbers durable state with whatever the heartbeat sent
// (only the agent topic), truncating the session's subscriptions to its own topic.

func TestMergeForUpsert_ErrKeyNotFoundCreatesNewEntry(t *testing.T) {
	t.Parallel()
	item := Interest{
		SessionID: "ses_new",
		MachineID: "m1",
		Dir:       "/workspace",
	}

	result, err := mergeForUpsert(Interest{}, natsgo.ErrKeyNotFound, item, 100, InterestPlan{Topics: []string{"topic.fresh"}})
	if err != nil {
		t.Fatalf("ErrKeyNotFound must be treated as new entry, not propagated: %v", err)
	}
	if result.SessionID != "ses_new" {
		t.Fatalf("expected SessionID ses_new, got %q", result.SessionID)
	}
	if result.MachineID != "m1" {
		t.Fatalf("expected MachineID m1, got %q", result.MachineID)
	}
	if len(result.Topics) != 1 || result.Topics[0] != "topic.fresh" {
		t.Fatalf("expected [topic.fresh], got %v", result.Topics)
	}
}

func TestMergeForUpsert_TransientErrorRefusesToWrite(t *testing.T) {
	t.Parallel()
	// This is the regression test for the Atlas dropout bug. A transient KV error
	// (NOT ErrKeyNotFound) MUST propagate up so the caller refuses to silently
	// overwrite durable state with whatever was passed in.
	transient := errors.New("nats: connection lost")
	item := Interest{
		SessionID: "ses_atlas",
		MachineID: "m1",
		Dir:       "/workspace",
	}

	_, err := mergeForUpsert(Interest{}, transient, item, 99, InterestPlan{Topics: []string{"topic.heartbeat"}})
	if err == nil {
		t.Fatal("transient KV error MUST be returned, not silently swallowed")
	}
	if !errors.Is(err, transient) {
		t.Fatalf("expected returned error to wrap transient (%v), got %v", transient, err)
	}
}

// A row stored before the listener refused topics reaching a private stream subject keeps them
// until the session's next registration, which drops them: another session's agent subject, a
// failed-delivery lane wildcard, a controller notice lane of a project whose controller role the
// session does not hold and notifications.> go, while the session's own agent subject, the issue
// topic it followed and the topic it registers now stay. The lane stays for the session whose
// claims name that project's controller role, since the row is the filter of the consumer those
// notices now reach it through.
func TestMergeForUpsert_DropsStoredTopicsReachingAPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_x",
		MachineID: "m1",
		Topics: []string{
			"notifications.agent.ses_other",
			"notifications.agent.ses_x",
			"notifications.dispatch.issue.KEY-1.>",
			"notifications.envoy.exceptions.>",
			"notifications.legion.ACME.controller",
			"notifications.>",
		},
	}
	item := Interest{SessionID: "ses_x", MachineID: "m1"}
	registered := []string{"notifications.agent.ses_x", "notifications.github.acme.widgets.pr.7.>"}
	kept := []string{"notifications.agent.ses_x", "notifications.dispatch.issue.KEY-1.>", "notifications.github.acme.widgets.pr.7.>"}

	for name, tc := range map[string]struct {
		roles []string
		want  []string
	}{
		"no role":                  {want: kept},
		"another project's":        {roles: []string{"legion-OTHER-controller"}, want: kept},
		"the project's controller": {roles: []string{"legion-ACME-controller"}, want: append(slices.Clone(kept), "notifications.legion.ACME.controller")},
	} {
		result, err := mergeForUpsert(cur, nil, item, 7, InterestPlan{Roles: tc.roles, Topics: registered})
		if err != nil {
			t.Fatalf("%s: mergeForUpsert returned unexpected error: %v", name, err)
		}
		want := slices.Sorted(slices.Values(tc.want))
		if !slices.Equal(result.Topics, want) {
			t.Fatalf("%s: merged topics = %v, want %v", name, result.Topics, want)
		}
	}
}

// A session that registers again through another listener moves its row: the machine id and the
// directory the second registration carries are the ones the row keeps, so every reader of the row
// - the fan-out index, the durable path's ownership and the sender stamp of a message the session
// sends (cmd/listener/api.go's senderStamp) - names the listener the session is registered through
// now, not the one it registered through first.
func TestMergeForUpsertMovesTheRowToTheMachineAndDirectoryOfASecondRegistration(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_moved",
		MachineID: "machine-first",
		Dir:       "/work/first",
		Topics:    []string{"notifications.agent.ses_moved"},
	}
	// The listener's subscribe handler's call shape: its own machine id and the body's directory.
	item := Interest{SessionID: "ses_moved", MachineID: "machine-second", Dir: "/work/second"}

	result, err := mergeForUpsert(cur, nil, item, 300, InterestPlan{Topics: []string{"notifications.agent.ses_moved"}})
	if err != nil {
		t.Fatalf("mergeForUpsert returned unexpected error: %v", err)
	}
	if result.MachineID != "machine-second" {
		t.Errorf("MachineID = %q, want the second registration's machine-second", result.MachineID)
	}
	if result.Dir != "/work/second" {
		t.Errorf("Dir = %q, want the second registration's /work/second", result.Dir)
	}
}

// A role claim carries the claiming listener's machine id and no directory (SetRoleWithPrevious),
// so the row keeps the directory the session's registration stored: claiming a role never clears
// the Cwd of the sender stamp.
func TestMergeForUpsertKeepsTheStoredDirectoryForARoleClaimThatCarriesNone(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_claimant",
		MachineID: "machine-first",
		Dir:       "/work/first",
		Topics:    []string{"notifications.agent.ses_claimant"},
	}
	item := Interest{SessionID: "ses_claimant", MachineID: "machine-first"}

	result, err := mergeForUpsert(cur, nil, item, 301, InterestPlan{Topics: []string{"notifications.role.reviewer"}})
	if err != nil {
		t.Fatalf("mergeForUpsert returned unexpected error: %v", err)
	}
	if result.Dir != "/work/first" {
		t.Errorf("Dir = %q, want the stored /work/first: the claim carries no directory", result.Dir)
	}
}

// A request that carries no machine id keeps the stored one: a caller that names no machine says
// nothing about where the session runs, so the row is left naming the listener it has.
func TestMergeForUpsertKeepsTheStoredMachineIDForARequestThatCarriesNone(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_machineless",
		MachineID: "machine-first",
		Dir:       "/work/first",
		Topics:    []string{"notifications.agent.ses_machineless"},
	}
	item := Interest{SessionID: "ses_machineless", Dir: "/work/first"}

	result, err := mergeForUpsert(cur, nil, item, 302, InterestPlan{Topics: []string{"notifications.agent.ses_machineless"}})
	if err != nil {
		t.Fatalf("mergeForUpsert returned unexpected error: %v", err)
	}
	if result.MachineID != "machine-first" {
		t.Errorf("MachineID = %q, want the stored machine-first", result.MachineID)
	}
}

// A plan's Withheld topics leave the stored row, and every other stored topic is kept beside the
// plan's own: the write merges into the row it read, less what the caller's rule withheld.
func TestMergeForUpsertTakesAPlansWithheldTopicsOutOfTheStoredRow(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_withheld",
		MachineID: "m1",
		Topics:    []string{"notifications.agent.ses_withheld", "notifications.github.acme.other.issues", "notifications.team.kept"},
	}
	item := Interest{SessionID: "ses_withheld", MachineID: "m1"}
	plan := InterestPlan{
		Topics:   []string{"notifications.agent.ses_withheld", "notifications.team.added"},
		Withheld: []string{"notifications.github.acme.other.issues"},
	}

	result, err := mergeForUpsert(cur, nil, item, 303, plan)
	if err != nil {
		t.Fatalf("mergeForUpsert returned unexpected error: %v", err)
	}
	want := []string{"notifications.agent.ses_withheld", "notifications.team.added", "notifications.team.kept"}
	if !slices.Equal(result.Topics, want) {
		t.Errorf("Topics = %v, want %v: the withheld topic out, the stored and the planned ones in", result.Topics, want)
	}
}

// --- Integration Tests (a real NATS server) ---

// connectNATS connects to the package's shared NATS server, in the JetStream account
// testnats.URL hands t, where no earlier test made an interest or role bucket. The connection is a
// bus client's (bustest.HeldClient), so the deadlines the bus arms for the bucket calls made on it
// run on that client's clock, held to the test's give-up, and its requests wait to that give-up.
// cleanup closes the client, which ends the connection for good: a close of the connection alone
// would have the client dial another in its place. The test's end closes it too.
// The fixture provisions its server before any store opens (bustest.Fixture).
func connectNATS(t *testing.T) (*natsgo.Conn, func()) {
	t.Helper()
	client := bustest.HeldClient(t, testnats.URL(t))
	return bustest.Fixture(client.Connection()), func() { bustest.Close(t, client) }
}

// putInterest stores item under its own session's key, straight to the bucket, as the row the
// registry writes (interestFixture), stamped at now's reading when it names no time, and returns
// the revision the bucket stored it at.
func putInterest(t *testing.T, kv natsgo.KeyValue, item Interest, now func() time.Time) uint64 {
	t.Helper()
	revision, err := kv.Put(item.SessionID, interestFixture(t, item.SessionID, item, now))
	if err != nil {
		t.Fatalf("failed to put interest: %v", err)
	}
	return revision
}

// waitFor waits, through the shared wait (testwait.Until), until condition reports true, with no
// bound of its own: like every wait of testwait's, it gives up only before the test binary's
// deadline. Its condition names no fact and returns nothing to print, so a wait that can say what
// it waits for, or what it read, calls testwait.Until itself, as waitForMatches does.
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	testwait.Until(t, "observable state", func() (string, bool) {
		if condition() {
			return "the condition held", true
		}
		return "the condition did not hold", false
	})
}

// waitForMatches waits for what, the watcher's delivery of a write the caller made or of the bucket
// Open loaded, until r.Match(machineID, topic) answers wantCount interests, and returns them. A
// give-up prints the last answer.
func waitForMatches(t *testing.T, r *Registry, what, machineID, topic string, wantCount int) []Interest {
	t.Helper()
	var got []Interest
	testwait.Until(t, fmt.Sprintf("%s, so Match(%s, %s) answers %d interests", what, machineID, topic, wantCount), func() (string, bool) {
		matched := r.Match(machineID, topic)
		if len(matched) != wantCount {
			return fmt.Sprintf("Match(%s, %s) = %d interests %+v", machineID, topic, len(matched), matched), false
		}
		got = matched
		return "", true
	})
	return got
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func TestOpen_WatchPopulatesExistingKeys(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	// Pre-populate the KV bucket before Open()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create KV bucket: %v", err)
	}
	// Stamped on the clock the registry reads (WithClock), a fake.
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_preload", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	// Open registry — watch() populates cache asynchronously
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Cache is populated asynchronously by watch(); wait until it is
	got := waitForMatches(t, reg, "the watch to load ses_preload, stored before Open", "m1", "notifications.test", 1)
	if got[0].SessionID != "ses_preload" {
		t.Fatalf("expected ses_preload, got %s", got[0].SessionID)
	}
}

=======
func TestOpen_WatchPopulatesExistingKeys(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	// Pre-populate the KV bucket before Open()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	// Stamped on the clock the registry reads (WithClock), a fake.
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_preload", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	// Open registry — watch() populates cache asynchronously
	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Cache is populated asynchronously by watch(); wait until it is
	got := waitForMatches(t, reg, "the watch to load ses_preload, stored before Open", "m1", "notifications.test", 1)
	if got[0].SessionID != "ses_preload" {
		t.Fatalf("expected ses_preload, got %s", got[0].SessionID)
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestWatch_PropagatesUpsert(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Initially empty
	got := reg.Match("m1", "notifications.test")
	if len(got) != 0 {
		t.Fatalf("expected empty cache initially, got %d", len(got))
	}

	// Upsert writes to KV — the watcher should propagate to cache
	if _, err := reg.Upsert(Interest{SessionID: "ses_new", MachineID: "m1"}, []string{"notifications.test.>"}); err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	// The watcher delivers the upsert to the cache
	got = waitForMatches(t, reg, "the watcher to deliver ses_new's upsert", "m1", "notifications.test.x", 1)
	if got[0].SessionID != "ses_new" {
		t.Fatalf("expected ses_new, got %s", got[0].SessionID)
	}
}

func TestWatch_PropagatesDelete(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	// Pre-populate
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_del", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Verify pre-loaded (async via watch)
	waitForMatches(t, reg, "the watch to load ses_del, stored before Open", "m1", "notifications.test", 1)

	// Delete via KV Delete operation (empty topics = delete all)
	if _, err := reg.Remove(context.Background(), "ses_del", nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}

	// Wait until the cache reflects the delete
	waitForMatches(t, reg, "the watcher to deliver ses_del's removal", "m1", "notifications.test", 0)
}

func TestWatch_PropagatesPurge(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	// Pre-populate
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_purge", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Verify pre-loaded (async via watch)
	waitForMatches(t, reg, "the watch to load ses_purge, stored before Open", "m1", "notifications.test", 1)

	// Purge via NATS KV API (different from Delete — removes all revisions)
	if err := kv.Purge("ses_purge"); err != nil {
		t.Fatalf("Purge failed: %v", err)
	}

	// Wait until the cache reflects the purge
	waitForMatches(t, reg, "the watcher to deliver ses_purge's purge", "m1", "notifications.test", 0)
}

func TestMatch_IndependentOfKVAfterStartup(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client := bustest.HeldClient(t, uri)
	conn := bustest.Fixture(client.Connection())

	// Pre-populate and open
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_survive", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Verify cache is populated via watch() before NATS shutdown
	waitForMatches(t, reg, "the watch to load ses_survive, stored before Open", "m1", "notifications.test", 1)

	// Kill NATS — KV is now unreachable
	bustest.Close(t, client)
	srv.Terminate(t)

	// Match should still return correct results from cache
	got := reg.Match("m1", "notifications.test")
	if len(got) != 1 {
		t.Fatalf("expected 1 result from cache after NATS shutdown, got %d", len(got))
	}
	if got[0].SessionID != "ses_survive" {
		t.Fatalf("expected ses_survive after shutdown, got %s", got[0].SessionID)
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func TestOpen_EmptyBucketSucceeds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open failed on empty bucket: %v", err)
	}

	got := reg.Match("m1", "notifications.test")
	if len(got) != 0 {
		t.Fatalf("expected 0 results from empty registry, got %d", len(got))
	}
}

=======
func TestOpen_EmptyBucketSucceeds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open failed on empty bucket: %v", err)
	}

	got := reg.Match("m1", "notifications.test")
	if len(got) != 0 {
		t.Fatalf("expected 0 results from empty registry, got %d", len(got))
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// --- Cold Cache Tests (KV fallback on cache miss) ---
// These tests construct a Registry with an empty cache but a populated KV bucket,
// guaranteeing the cache is cold. This simulates the warm-up window after serve
// restart when watch() hasn't populated the cache yet.

// coldRegistry creates a Registry with an empty cache backed by the given KV buckets.
// Its watcher is never started, so the cache stays cold for the test's lifetime. Its clock (now)
// and its timer clock (timers) are one fake at registryClockStart that nothing moves, so every
// stamp it writes reads the test's clock and a claim's cleanup window never ends under the parallel
// tests' load; a case that moves time sets a fake of its own (clockedColdRegistry).
func coldRegistry(t *testing.T, conn *natsgo.Conn) (*Registry, natsgo.KeyValue) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	roleKV, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	roles, err := bus.WrapKeyValue(conn, roleKV)
	if err != nil {
		t.Fatalf("wrap the role KV bucket: %v", err)
	}
	still := clocktest.New(registryClockStart)
	r := &Registry{roleKV: roles, now: still.Now, timers: still, index: newSubjectIndex()}
	r.cache = newInterestCopy(r)
	r.chunks = kvchunk.NewChunks(r.now)
	handle, err := bus.WrapKeyValue(conn, kv)
	if err != nil {
		t.Fatalf("wrap the KV bucket: %v", err)
	}
	r.watcher = kvwatch.New("interest registry", handle, interestCache{r})
	return r, kv
}

func TestGet_ColdCacheFallsBackToKV(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_cold", MachineID: "m1", Topics: []string{"topic.a", "topic.b"}}, reg.now)

	item, err := reg.Get(context.Background(), "ses_cold")
	if err != nil {
		t.Fatalf("Get failed on cold cache: %v", err)
	}
	if item.SessionID != "ses_cold" {
		t.Fatalf("expected ses_cold, got %s", item.SessionID)
	}
	sort.Strings(item.Topics)
	if len(item.Topics) != 2 || item.Topics[0] != "topic.a" || item.Topics[1] != "topic.b" {
		t.Fatalf("expected [topic.a topic.b], got %v", item.Topics)
	}
}

// countingGets counts the Gets made through it, each one read of the bucket.
type countingGets struct {
	natsgo.KeyValue
	gets int
}

func (kv *countingGets) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.gets++
	return kv.KeyValue.Get(key)
}

// A read of a session whose interest record a delete ended answers not found from the one Get of
// the bucket that found no record: Get and RefreshAt read no marker revision, which only a write
// planned over the missing record needs (getLatest). The marker read here would fail, on a
// connection already closed, so a read that made it would turn the not-found into a failure,
// which GET /v1/interests/{id} answers 503 rather than 404.
func TestAReadOfADeletedInterestAnswersNotFoundFromOneBucketRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, kv := coldRegistry(t, conn)
	const sessionID = "ses_deleted"
	putInterest(t, kv, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"topic.a"}}, reg.now)
	if err := kv.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's interest record: %v", sessionID, err)
	}
	handle := reg.watcher.KV()
	if latest, err := handle.GetLatest(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) || latest.Revision == 0 {
		t.Fatalf("GetLatest(%s) = %+v, %v; the row needs a delete marker as the key's newest entry", sessionID, latest, err)
	}
	closed := testnats.Connect(t, testnats.URL(t))
	closed.Close()
	streams, err := jetstream.New(closed)
	if err != nil {
		t.Fatalf("open a jetstream context on the closed connection: %v", err)
	}
	counted := &countingGets{KeyValue: kv}
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(counted, handle.WatchHandle(), streams), interestCache{reg})

	if _, err := reg.Get(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(%s) = %v, want nats.ErrKeyNotFound: the read of a deleted record failed on a marker read", sessionID, err)
	}
	if counted.gets != 1 {
		t.Fatalf("Get(%s) read the bucket %d times, want 1", sessionID, counted.gets)
	}
	if _, revision, err := reg.RefreshAt(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) || revision != 0 {
		t.Fatalf("RefreshAt(%s) = revision %d, %v; want revision 0 and nats.ErrKeyNotFound", sessionID, revision, err)
	}
	if counted.gets != 2 {
		t.Fatalf("RefreshAt(%s) read the bucket %d times, want 1", sessionID, counted.gets-1)
	}
}

// A read whose context has already ended still answers from the cache: Get's cache hit never
// consults ctx. Every read that would go to the bucket - a Get that misses, a claim read, and a
// release's read - instead returns ctx's end, naming the call, and a release left that way deletes
// nothing.
func TestReadsWhoseContextHasEndedAnswerOnlyFromTheCache(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_cached", MachineID: "m1", Topics: []string{"topic.a"}}, reg.now)
	if _, err := reg.Get(context.Background(), "ses_cached"); err != nil {
		t.Fatalf("warm the cache: %v", err)
	}
	const role = "reviewer"
	if _, err := reg.SetRole("ses_lapsed", "m1", role, false); err != nil {
		t.Fatalf("seed the role claim: %v", err)
	}
	// The release takes the claim its caller read (releaseReadExpiredRoleClaim), so the claim is
	// read here while a context still answers; what the ended context is held against is the
	// conditional delete that release makes.
	claim, err := reg.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read the claim to release: %v", err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	if item, err := reg.Get(ended, "ses_cached"); err != nil || item.SessionID != "ses_cached" {
		t.Fatalf("cached Get under an ended context = %+v, %v; want the cached interest", item, err)
	}
	if _, err := reg.Get(ended, "ses_uncached"); !errors.Is(err, context.Canceled) || err.Error() != "read ses_uncached's interest record: context canceled" {
		t.Fatalf("uncached Get under an ended context = %v, want it to name the read and wrap context.Canceled", err)
	}
	if _, err := reg.RoleClaim(ended, role); !errors.Is(err, context.Canceled) || err.Error() != "read role reviewer's claim: context canceled" {
		t.Fatalf("RoleClaim under an ended context = %v, want it to name the read and wrap context.Canceled", err)
	}
	release, err := reg.releaseReadExpiredRoleClaim(ended, role, claim, 0)
	if release != ExpiredRoleClaimRetained || !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "release role reviewer's expired claim held by ses_lapsed: ") {
		t.Fatalf("release under an ended context = %v, %v; want retained, naming the release and wrapping context.Canceled", release, err)
	}
	assertRoleHolder(t, reg, role, "ses_lapsed")
}

// A claim record the bucket holds and no read can decode is ErrMalformedRoleClaim, so a caller can
// tell it from a read that did not answer, with the detail of what is wrong kept in the message.
func TestRoleClaimReadsAnUndecodableRecordAsErrMalformedRoleClaim(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	for record, detail := range map[string]string{
		`{"holder_session_id":""}`: "malformed role claim: it names no holder",
		`{"holder_session_id":7}`:  "malformed role claim: json: ",
		"  ":                       "malformed role claim: a legacy record with an empty holder",
	} {
		if _, err := reg.roleKV.Put("reviewer", []byte(record)); err != nil {
			t.Fatalf("store the claim record %q: %v", record, err)
		}
		_, err := reg.RoleClaim(context.Background(), "reviewer")
		if !errors.Is(err, ErrMalformedRoleClaim) || !strings.HasPrefix(err.Error(), detail) {
			t.Fatalf("RoleClaim of %q = %v, want ErrMalformedRoleClaim naming %q", record, err, detail)
		}
	}
}

// An interest record the bucket holds and this build cannot decode is ErrMalformedInterest, so a
// caller can tell it from a read that did not answer, with the decode failure kept in the message,
// and the registry logs it at WARN naming the session. Nothing is cached from it.
func TestGetReadsAnUndecodableInterestRecordAsErrMalformedInterest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	logs, logger := ownLogs()
	reg.log = logger
	const sessionID = "ses_unreadable_interest"
	if _, err := kv.Put(sessionID, []byte("not a json interest record")); err != nil {
		t.Fatalf("store the interest record: %v", err)
	}
	item, err := reg.Get(context.Background(), sessionID)
	if !errors.Is(err, ErrMalformedInterest) || !strings.HasPrefix(err.Error(), "malformed interest record: invalid character ") {
		t.Fatalf("Get of an undecodable record = %+v, %v; want ErrMalformedInterest naming the decode failure", item, err)
	}
	if item.SessionID != "" || item.Topics != nil {
		t.Fatalf("Get of an undecodable record returned %+v, want the zero Interest", item)
	}
	if cached, ok := reg.Cached(sessionID); ok {
		t.Fatalf("the cache holds %+v after an undecodable read", cached)
	}
	for _, want := range []string{"level=WARN", `msg="registry read an interest record it cannot decode"`, "session_id=" + sessionID, "invalid character"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

const undecodableInterestRecord = "not a json interest record"

// storeUndecodableInterest writes a record no build can decode as sessionID's interest record,
// and a claim on role naming sessionID as its holder and roleClaimInstance as the process
// holding it, so a release by that process frees it.
func storeUndecodableInterest(t *testing.T, reg *Registry, kv natsgo.KeyValue, sessionID, role string) {
	t.Helper()
	if _, err := kv.Put(sessionID, []byte(undecodableInterestRecord)); err != nil {
		t.Fatalf("store %s's interest record: %v", sessionID, err)
	}
	claim, err := json.Marshal(RoleClaim{HolderSessionID: sessionID, ClaimedAt: 1, ClientInstanceID: roleClaimInstance})
	if err != nil {
		t.Fatalf("encode the claim on %s: %v", role, err)
	}
	if _, err := reg.roleKV.Put(role, claim); err != nil {
		t.Fatalf("store the claim on %s: %v", role, err)
	}
}

// Removing every topic of a session whose interest record this build cannot decode deletes the
// record and releases the session's role claims, as it does for a record that decodes: failing on
// the read would leave nothing that can clear the record.
func TestRemoveAllDeletesAnUndecodableInterestRecordAndReleasesItsRoles(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	const sessionID = "ses_undecodable_remove_all"
	storeUndecodableInterest(t, reg, kv, sessionID, "reviewer")
	if _, err := reg.Remove(context.Background(), sessionID, nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove(%s, nil) over an undecodable record: %v", sessionID, err)
	}
	if entry, err := kv.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket's %s key after Remove = %v, %v; want ErrKeyNotFound", sessionID, entry, err)
	}
	if holder, err := reg.RoleHolder("reviewer"); err != nil || holder != "" {
		t.Fatalf("reviewer's holder after Remove = %q, %v; want the claim released", holder, err)
	}
}

// Removing some topics of a session whose interest record this build cannot decode releases the
// role claims those topics name and leaves the record as it is, logged at WARN naming the session:
// the record routes none of its topics here, so there is nothing to take out of it.
func TestRemoveTopicsLeavesAnUndecodableInterestRecordAndReleasesTheirRoles(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	logs, logger := ownLogs()
	reg.log = logger
	const sessionID = "ses_undecodable_remove_topics"
	storeUndecodableInterest(t, reg, kv, sessionID, "reviewer")
	if _, err := reg.Remove(context.Background(), sessionID, []string{"notifications.role.reviewer"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove(%s, its role topic) over an undecodable record: %v", sessionID, err)
	}
	if holder, err := reg.RoleHolder("reviewer"); err != nil || holder != "" {
		t.Fatalf("reviewer's holder after Remove = %q, %v; want the claim released", holder, err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil || string(entry.Value()) != undecodableInterestRecord {
		t.Fatalf("the bucket's %s record after Remove = %v, %v; want it unchanged", sessionID, entry, err)
	}
	for _, want := range []string{"level=WARN", `msg="registry left an interest record it cannot decode unchanged"`, "session_id=" + sessionID} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

// A subscribe over an interest record this build cannot decode writes the record it asks for,
// without the undecodable record's topics, and logs the replacement at WARN naming the session: the
// session's own subscribe is the authority on its record. The session's role claims live in the
// role bucket, so they are kept.
func TestUpsertReplacesAnUndecodableInterestRecord(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	logs, logger := ownLogs()
	reg.log = logger
	const sessionID = "ses_undecodable_upsert"
	storeUndecodableInterest(t, reg, kv, sessionID, "reviewer")
	item, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", Dir: "/workspace"},
		[]string{"topic.fresh", "notifications.agent." + sessionID})
	if err != nil {
		t.Fatalf("Upsert over an undecodable record: %v", err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record after Upsert: %v", sessionID, err)
	}
	var stored Interest
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("the record Upsert wrote does not decode: %q: %v", entry.Value(), err)
	}
	want := "notifications.agent." + sessionID + " topic.fresh"
	if got := strings.Join(stored.Topics, " "); got != want || stored.MachineID != "m1" || stored.Dir != "/workspace" {
		t.Fatalf("the record Upsert wrote = %+v, want topics %q on m1 in /workspace", stored, want)
	}
	if got := strings.Join(item.Topics, " "); got != want {
		t.Fatalf("Upsert returned topics %q, want %q", got, want)
	}
	if holder, err := reg.RoleHolder("reviewer"); err != nil || holder != sessionID {
		t.Fatalf("reviewer's holder after Upsert = %q, %v; want the claim kept for %s", holder, err, sessionID)
	}
	for _, want := range []string{"level=WARN", `msg="registry replaced an interest record it cannot decode"`, "session_id=" + sessionID} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

// A role claim goes through over an interest record this build cannot decode, the claimant's or
// the role's previous holder's: the claimant's record is replaced by one naming the role, and the
// previous holder's is left as it is.
func TestSetRoleClaimsOverUndecodableInterestRecords(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	reg.log = slog.New(slog.DiscardHandler)
	const (
		claimant = "ses_undecodable_claimant"
		previous = "ses_undecodable_previous"
	)
	if _, err := kv.Put(claimant, []byte(undecodableInterestRecord)); err != nil {
		t.Fatalf("store %s's interest record: %v", claimant, err)
	}
	storeUndecodableInterest(t, reg, kv, previous, "reviewer")
	item, err := reg.SetRole(claimant, "m1", "reviewer", false)
	if err != nil {
		t.Fatalf("SetRole over undecodable records: %v", err)
	}
	if got := strings.Join(item.Topics, " "); got != "notifications.role.reviewer" {
		t.Fatalf("SetRole returned topics %q, want the role topic", got)
	}
	if holder, err := reg.RoleHolder("reviewer"); err != nil || holder != claimant {
		t.Fatalf("reviewer's holder after SetRole = %q, %v; want %s", holder, err, claimant)
	}
	entry, err := kv.Get(claimant)
	if err != nil {
		t.Fatalf("read %s's record after SetRole: %v", claimant, err)
	}
	var stored Interest
	if err := json.Unmarshal(entry.Value(), &stored); err != nil || strings.Join(stored.Topics, " ") != "notifications.role.reviewer" {
		t.Fatalf("%s's record after SetRole = %q, %v; want it to decode with the role topic", claimant, entry.Value(), err)
	}
	if entry, err := kv.Get(previous); err != nil || string(entry.Value()) != undecodableInterestRecord {
		t.Fatalf("%s's record after SetRole = %v, %v; want it unchanged", previous, entry, err)
	}
}

func TestUpsert_TransientGetErrorPropagatesAndDoesNotClobber(t *testing.T) {
	t.Parallel()
	// Integration regression for the Atlas dropout bug: when the interest bucket's Get fails
	// transiently (not ErrKeyNotFound), Upsert MUST return the error rather
	// than silently writing a truncated state to KV.
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{
		SessionID: "ses_atlas",
		MachineID: "m1",
		Dir:       "/workspace",
		Topics:    []string{"topic.agent", "topic.github.pr.>"},
	}, reg.now)

	// Close the NATS connection BEFORE the cache has been warmed for this key.
	// coldRegistry skips the eager load, so the cache is empty and Upsert will
	// fall through to the interest bucket's Get, which now returns a transient error.
	cleanup()

	_, err := reg.Upsert(
		Interest{SessionID: "ses_atlas", MachineID: "m1", Dir: "/workspace"},
		[]string{"topic.agent"}, // heartbeat-shaped payload
	)
	if err == nil {
		t.Fatal("Upsert must return error when KV is unreachable; silent fallback is the bug")
	}
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("transient KV failure must not be conflated with ErrKeyNotFound; got: %v", err)
	}
}

func TestUpsert_ColdCacheMergesWithExistingKVEntry(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)

	// Pre-populate KV with existing session that has topics A and B
	putInterest(t, kv, Interest{
		SessionID: "ses_merge",
		MachineID: "m1",
		Dir:       "/workspace",
		Topics:    []string{"topic.a", "topic.b"},
	}, reg.now)

	// Upsert with topic C — cache is cold, must read from KV to merge
	result, err := reg.Upsert(Interest{SessionID: "ses_merge", MachineID: "m1"}, []string{"topic.c"})
	if err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	// Must have all three topics merged (not just the new one)
	expected := []string{"topic.a", "topic.b", "topic.c"}
	if len(result.Topics) != 3 {
		t.Fatalf("expected 3 topics after merge, got %d: %v", len(result.Topics), result.Topics)
	}
	for i, want := range expected {
		if result.Topics[i] != want {
			t.Fatalf("topic[%d]: expected %s, got %s (full: %v)", i, want, result.Topics[i], result.Topics)
		}
	}

	// Also verify MachineID and Dir were preserved from the KV entry
	if result.MachineID != "m1" {
		t.Fatalf("expected MachineID m1, got %s", result.MachineID)
	}
	if result.Dir != "/workspace" {
		t.Fatalf("expected Dir /workspace, got %s", result.Dir)
	}

	// Also verify the persisted KV entry matches the returned struct
	entry, err := kv.Get("ses_merge")
	if err != nil {
		t.Fatalf("KV Get failed after Upsert: %v", err)
	}
	var persisted Interest
	if err := json.Unmarshal(entry.Value(), &persisted); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(persisted.Topics) != 3 {
		t.Fatalf("expected 3 persisted topics, got %d: %v", len(persisted.Topics), persisted.Topics)
	}
	for i, want := range expected {
		if persisted.Topics[i] != want {
			t.Fatalf("persisted topic[%d]: expected %s, got %s", i, want, persisted.Topics[i])
		}
	}
}

// manualClock is a registry clock (WithClock) the test moves by hand.
type manualClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// Set moves the clock to at.
func (c *manualClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

// clockedRegistry opens a registry on the clock, over an interest bucket no earlier test wrote,
// waits for its cache, and returns it with that bucket.
func clockedRegistry(t *testing.T, clock *manualClock) (*Registry, natsgo.KeyValue) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("interest cache not ready: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("interest bucket: %v", err)
	}
	return reg, kv
}

// interestRevision is the bucket's revision of the session's interest row.
func interestRevision(t *testing.T, kv natsgo.KeyValue, sessionID string) uint64 {
	t.Helper()
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("get interest %s: %v", sessionID, err)
	}
	return entry.Revision()
}

// upsertOrFail upserts the heartbeat-shaped item and topics and returns what Upsert returned.
func upsertOrFail(t *testing.T, reg *Registry, sessionID string, topics ...string) Interest {
	t.Helper()
	item, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work/" + sessionID}, topics)
	if err != nil {
		t.Fatalf("Upsert %s: %v", sessionID, err)
	}
	return item
}

// A heartbeat that changes nothing writes the interest row only once the row is
// InterestRefreshAge old: before that Upsert returns the stored row, UpdatedAt and all, and the
// bucket gains no revision; at that age, and past it, the row is written and restamped.
func TestUpsertWritesAnUnchangedRowOnlyOnceItIsInterestRefreshAgeOld(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := &manualClock{at: start}
	reg, kv := clockedRegistry(t, clock)
	topics := []string{"notifications.agent.ses_hb", "notifications.team.heartbeat"}

	upsertOrFail(t, reg, "ses_hb", topics...)
	created := interestRevision(t, kv, "ses_hb")
	for _, after := range []time.Duration{90 * time.Second, 180 * time.Second, 270 * time.Second, InterestRefreshAge - time.Millisecond} {
		clock.Set(start.Add(after))
		got := upsertOrFail(t, reg, "ses_hb", topics...)
		if revision := interestRevision(t, kv, "ses_hb"); revision != created {
			t.Fatalf("unchanged heartbeat %v after the write moved the row from revision %d to %d", after, created, revision)
		}
		if got.UpdatedAt != start.UnixMilli() {
			t.Fatalf("unchanged heartbeat %v after the write returned updated_at %d, want the stored row's %d", after, got.UpdatedAt, start.UnixMilli())
		}
	}

	refreshed := start.Add(InterestRefreshAge)
	clock.Set(refreshed)
	if got := upsertOrFail(t, reg, "ses_hb", topics...); got.UpdatedAt != refreshed.UnixMilli() {
		t.Fatalf("heartbeat at InterestRefreshAge returned updated_at %d, want %d", got.UpdatedAt, refreshed.UnixMilli())
	}
	if revision := interestRevision(t, kv, "ses_hb"); revision != created+1 {
		t.Fatalf("heartbeat at InterestRefreshAge left revision %d, want one write (%d)", revision, created+1)
	}

	clock.Set(refreshed.Add(90 * time.Second))
	upsertOrFail(t, reg, "ses_hb", topics...)
	if revision := interestRevision(t, kv, "ses_hb"); revision != created+1 {
		t.Fatalf("heartbeat 90s after the refresh moved the row to revision %d, want %d", revision, created+1)
	}

	clock.Set(refreshed.Add(InterestRefreshAge + time.Minute))
	upsertOrFail(t, reg, "ses_hb", topics...)
	if revision := interestRevision(t, kv, "ses_hb"); revision != created+2 {
		t.Fatalf("heartbeat past InterestRefreshAge left revision %d, want one more write (%d)", revision, created+2)
	}
	entry, err := kv.Get("ses_hb")
	if err != nil {
		t.Fatalf("get ses_hb: %v", err)
	}
	var stored Interest
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode ses_hb: %v", err)
	}
	if want := refreshed.Add(InterestRefreshAge + time.Minute).UnixMilli(); stored.UpdatedAt != want {
		t.Fatalf("stored updated_at = %d, want the last write's %d", stored.UpdatedAt, want)
	}
}

// A heartbeat that adds a topic is written at once, however young the row; one that re-sends the
// stored topics in another order changes nothing, since the merge sorts them.
func TestUpsertWritesAChangedTopicSetAtOnce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := &manualClock{at: start}
	reg, kv := clockedRegistry(t, clock)

	upsertOrFail(t, reg, "ses_topics", "notifications.agent.ses_topics")
	created := interestRevision(t, kv, "ses_topics")

	clock.Set(start.Add(time.Second))
	got := upsertOrFail(t, reg, "ses_topics", "notifications.team.new", "notifications.agent.ses_topics")
	if revision := interestRevision(t, kv, "ses_topics"); revision != created+1 {
		t.Fatalf("a new topic left revision %d, want one write (%d)", revision, created+1)
	}
	if want := []string{"notifications.agent.ses_topics", "notifications.team.new"}; !slices.Equal(got.Topics, want) || got.UpdatedAt != start.Add(time.Second).UnixMilli() {
		t.Fatalf("Upsert with a new topic returned %+v, want topics %v stamped now", got, want)
	}

	clock.Set(start.Add(2 * time.Second))
	upsertOrFail(t, reg, "ses_topics", "notifications.team.new", "notifications.agent.ses_topics")
	upsertOrFail(t, reg, "ses_topics", "notifications.agent.ses_topics", "notifications.team.new")
	if revision := interestRevision(t, kv, "ses_topics"); revision != created+1 {
		t.Fatalf("re-sending the stored topics moved the row to revision %d, want %d", revision, created+1)
	}
}

// A row stored with a null topic list is not the [] a write would store, so the first heartbeat
// over it writes it once, however young it is, and the next one finds it unchanged.
func TestUpsertWritesARowStoredWithNullTopicsOnce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := &manualClock{at: start}
	reg, kv := clockedRegistry(t, clock)
	putInterest(t, kv, Interest{SessionID: "ses_null", MachineID: "m1", Dir: "/work/ses_null", UpdatedAt: start.UnixMilli()}, reg.now)
	stored := interestRevision(t, kv, "ses_null")

	clock.Set(start.Add(time.Second))
	upsertOrFail(t, reg, "ses_null")
	if revision := interestRevision(t, kv, "ses_null"); revision != stored+1 {
		t.Fatalf("Upsert over a null topic list left revision %d, want one write (%d)", revision, stored+1)
	}
	entry, err := kv.Get("ses_null")
	if err != nil {
		t.Fatalf("get ses_null: %v", err)
	}
	if !bytes.Contains(entry.Value(), []byte(`"topics":[]`)) {
		t.Fatalf("stored row = %s, want an empty topic list", entry.Value())
	}

	clock.Set(start.Add(2 * time.Second))
	upsertOrFail(t, reg, "ses_null")
	if revision := interestRevision(t, kv, "ses_null"); revision != stored+1 {
		t.Fatalf("Upsert over the rewritten row moved it to revision %d, want %d", revision, stored+1)
	}
}

func TestRemove_ColdCacheReadsFromKV(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_rm", MachineID: "m1", Topics: []string{"topic.a", "topic.b", "topic.c"}}, reg.now)

	// Remove topic B — cache is cold, must read from KV
	if _, err := reg.Remove(context.Background(), "ses_rm", []string{"topic.b"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}

	// Verify KV now has [topic.a, topic.c]
	entry, err := kv.Get("ses_rm")
	if err != nil {
		t.Fatalf("KV Get failed after Remove: %v", err)
	}
	var item Interest
	if err := json.Unmarshal(entry.Value(), &item); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(item.Topics) != 2 || item.Topics[0] != "topic.a" || item.Topics[1] != "topic.c" {
		t.Fatalf("expected [topic.a topic.c], got %v", item.Topics)
	}
}

// A heartbeat whose body leaves out the controller notice lane its row holds keeps that lane in
// both the plan and the row written from it: PlanInterest reads the controller's claim for the
// stored row's lane as well as for the topics the registration names, so the filter the listener
// builds from the plan and the row its write stores are one set. The plan reads the claim record
// the grant wrote, so nothing waits for the role claim copy to follow it.
func TestPlanInterestKeepsTheControllerLaneAHeartbeatOmits(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const (
		sessionID = "ses_controller"
		role      = "legion-acme-controller"
		lane      = "notifications.legion.acme.controller"
	)
	own := contracts.LegacyAgentSubject(sessionID)
	if _, err := reg.SetRole(sessionID, "m1", role, false); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	ctx := context.Background()
	registered, err := reg.PlanInterest(ctx, sessionID, []string{lane, own})
	if err != nil {
		t.Fatalf("plan the registration that names the lane: %v", err)
	}
	if !slices.Contains(registered.Topics, lane) {
		t.Fatalf("planned topics %v, want the lane %s the holder registered", registered.Topics, lane)
	}
	if _, _, err := reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, registered, nil); err != nil {
		t.Fatalf("write the registration: %v", err)
	}

	heartbeat, err := reg.PlanInterest(ctx, sessionID, []string{own})
	if err != nil {
		t.Fatalf("plan the heartbeat that omits the lane: %v", err)
	}
	if !slices.Contains(heartbeat.Topics, lane) {
		t.Fatalf("planned topics %v after a heartbeat that omits the lane, want it kept: they are the consumer's filter", heartbeat.Topics)
	}
	stored, _, err := reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, heartbeat, nil)
	if err != nil {
		t.Fatalf("write the heartbeat: %v", err)
	}
	if !slices.Equal(stored.Topics, heartbeat.Topics) {
		t.Fatalf("stored topics %v, want the planned %v: the row and the filter built from the plan must name one set", stored.Topics, heartbeat.Topics)
	}
}

// storedInterest reads sessionID's row from the interest bucket itself, which is what the next
// registration, the reaper and every other listener read, rather than from this registry's cache.
func storedInterest(t *testing.T, conn *natsgo.Conn, sessionID string) Interest {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.InterestBucket, err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's stored row: %v", sessionID, err)
	}
	var item Interest
	if err := json.Unmarshal(entry.Value(), &item); err != nil {
		t.Fatalf("decode %s's stored row: %v", sessionID, err)
	}
	return item
}

// A registration's write stores its plan at the revision the plan was read at and is refused when
// the bucket holds another, so an unsubscribe that lands between the two is not undone: its
// caller plans again from the row the bucket now holds and writes that
// (PlanInterestAfterConflict, which the listener's registration route calls in the loop that also
// filters the session's consumer on each plan). Seconds pass in that window: the route plans
// first, then creates or re-filters the consumer, each bus call waiting up to 5 s, and writes the
// plan after (cmd/listener's subscribeHandler). The daemon's fire-and-forget unsubscribe at the
// end of a role can race its next heartbeat in that window.
func TestUpsertPlannedKeepsAnUnsubscribeThatOutranItsPlan(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const (
		sessionID = "ses_unsubscribe_race"
		followed  = "notifications.dispatch.issue.KEY-1.>"
	)
	own := contracts.LegacyAgentSubject(sessionID)
	ctx := context.Background()
	registration, err := reg.PlanInterest(ctx, sessionID, []string{followed, own})
	if err != nil {
		t.Fatalf("plan the registration that follows the issue: %v", err)
	}
	first, _, err := reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, registration, nil)
	if err != nil {
		t.Fatalf("write the registration that follows the issue: %v", err)
	}
	if !slices.Contains(first.Topics, followed) {
		t.Fatalf("stored topics %v, want the issue topic the registration named", first.Topics)
	}

	// The heartbeat plans the row as it stands, the issue topic its body leaves out included.
	plan, err := reg.PlanInterest(ctx, sessionID, []string{own})
	if err != nil {
		t.Fatalf("plan the heartbeat: %v", err)
	}
	if !slices.Contains(plan.Topics, followed) {
		t.Fatalf("planned topics %v, want the issue topic the row holds", plan.Topics)
	}
	// The unsubscribe lands while the route is still giving the session its consumer.
	if _, err := reg.Remove(ctx, sessionID, []string{followed}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("unsubscribe from the issue topic: %v", err)
	}

	if _, _, err := reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, plan, nil); !errors.Is(err, ErrInterestPlanConflict) {
		t.Fatalf("the write of a plan the unsubscribe outran answered %v, want %v", err, ErrInterestPlanConflict)
	}
	again, err := reg.PlanInterestAfterConflict(ctx, sessionID, []string{own})
	if err != nil {
		t.Fatalf("plan the heartbeat again after the refused write: %v", err)
	}
	answered, _, err := reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, again, nil)
	if err != nil {
		t.Fatalf("write the heartbeat the second plan decided: %v", err)
	}
	if slices.Contains(answered.Topics, followed) {
		t.Fatalf("the write answered topics %v; the unsubscribe removed %s, so the registration must not write it back", answered.Topics, followed)
	}
	stored := storedInterest(t, conn, sessionID)
	if slices.Contains(stored.Topics, followed) {
		t.Fatalf("the stored row holds topics %v; the unsubscribe removed %s, and nothing removes it a second time", stored.Topics, followed)
	}
	if !slices.Contains(stored.Topics, own) {
		t.Fatalf("the stored row holds topics %v, want the session's own agent subject %s the heartbeat named", stored.Topics, own)
	}
}

// An unsubscribe and a role claim rewrite the session's row too, and neither keeps a topic the row
// stored before the listener refused topics reaching a private stream subject: another session's
// agent subject and a failed-delivery lane are dropped, so Match stops fanning that lane out to the
// session, while its own agent subject and the issue topic it follows stay.
func TestRemoveAndSetRole_DropStoredTopicsReachingAPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	const lane = "notifications.envoy.exceptions.notifications.agent.ses_other"
	stale := []string{
		"notifications.agent.ses_other",
		"notifications.agent.ses_stale",
		"notifications.dispatch.issue.KEY-1.>",
		"notifications.envoy.exceptions.>",
		"topic.gone",
	}
	for name, write := range map[string]func(*Registry) ([]string, error){
		"unsubscribe": func(reg *Registry) ([]string, error) {
			_, err := reg.Remove(context.Background(), "ses_stale", []string{"topic.gone"}, releasedByItsProcess, nil)
			return []string{"notifications.agent.ses_stale", "notifications.dispatch.issue.KEY-1.>"}, err
		},
		"role set": func(reg *Registry) ([]string, error) {
			_, err := reg.SetRole("ses_stale", "m1", "reviewer", false)
			return []string{"notifications.agent.ses_stale", "notifications.dispatch.issue.KEY-1.>", "notifications.role.reviewer", "topic.gone"}, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			reg, kv := coldRegistry(t, conn)
			putInterest(t, kv, Interest{SessionID: "ses_stale", MachineID: "m1", Topics: stale}, reg.now)
			// Get caches the stored row, so Match fans the lane out to the session before the write.
			if _, err := reg.Get(context.Background(), "ses_stale"); err != nil {
				t.Fatalf("read the seeded row: %v", err)
			}
			if matched := reg.Match("m1", lane); len(matched) != 1 {
				t.Fatalf("Match(%s) before the write = %v, want the seeded session", lane, matched)
			}

			want, err := write(reg)
			if err != nil {
				t.Fatalf("write the row: %v", err)
			}

			entry, err := kv.Get("ses_stale")
			if err != nil {
				t.Fatalf("read the stored row: %v", err)
			}
			var item Interest
			if err := json.Unmarshal(entry.Value(), &item); err != nil {
				t.Fatalf("decode the stored row: %v", err)
			}
			got := slices.Sorted(slices.Values(item.Topics))
			if !slices.Equal(got, want) {
				t.Fatalf("stored topics = %v, want %v", got, want)
			}
			if matched := reg.Match("m1", lane); len(matched) != 0 {
				t.Fatalf("Match(%s) = %v, want no session", lane, matched)
			}
		})
	}
}

func TestSetRole_ClaimNewRole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)

	got, err := reg.SetRole("ses_role_a", "m1", "legion-controller", false)
	if err != nil {
		t.Fatalf("SetRole failed: %v", err)
	}

	if got.SessionID != "ses_role_a" {
		t.Fatalf("expected session ses_role_a, got %s", got.SessionID)
	}
	if got.MachineID != "m1" {
		t.Fatalf("expected machine m1, got %s", got.MachineID)
	}
	if len(got.Topics) != 1 || got.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected role topic on returned interest, got %v", got.Topics)
	}

	entry, err := reg.roleKV.Get("legion-controller")
	if err != nil {
		t.Fatalf("roleKV.Get failed: %v", err)
	}
	var claim RoleClaim
	if err := json.Unmarshal(entry.Value(), &claim); err != nil {
		t.Fatalf("decode role claim: %v", err)
	}
	if claim.HolderSessionID != "ses_role_a" {
		t.Fatalf("role holder = %q, want ses_role_a", claim.HolderSessionID)
	}

	persisted, err := reg.Get(context.Background(), "ses_role_a")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if len(persisted.Topics) != 1 || persisted.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected persisted role topic, got %v", persisted.Topics)
	}
}

func TestSetRole_TransferRole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_old", MachineID: "m1", Topics: []string{"notifications.role.legion-controller", "notifications.slack.>"}}, reg.now)
	if _, err := reg.roleKV.Put("legion-controller", []byte("ses_old")); err != nil {
		t.Fatalf("failed to seed role bucket: %v", err)
	}

	got, err := reg.SetRole("ses_new", "m2", "legion-controller", false)
	if err != nil {
		t.Fatalf("SetRole failed: %v", err)
	}

	if got.SessionID != "ses_new" {
		t.Fatalf("expected session ses_new, got %s", got.SessionID)
	}
	if got.MachineID != "m2" {
		t.Fatalf("expected machine m2, got %s", got.MachineID)
	}

	oldEntry, err := kv.Get("ses_old")
	if err != nil {
		t.Fatalf("Get old holder failed: %v", err)
	}
	var oldHolder Interest
	if err := json.Unmarshal(oldEntry.Value(), &oldHolder); err != nil {
		t.Fatalf("unmarshal old holder failed: %v", err)
	}
	if len(oldHolder.Topics) != 1 || oldHolder.Topics[0] != "notifications.slack.>" {
		t.Fatalf("expected old holder to lose only role topic, got %v", oldHolder.Topics)
	}

	newEntry, err := kv.Get("ses_new")
	if err != nil {
		t.Fatalf("Get new holder failed: %v", err)
	}
	var newHolder Interest
	if err := json.Unmarshal(newEntry.Value(), &newHolder); err != nil {
		t.Fatalf("unmarshal new holder failed: %v", err)
	}
	if len(newHolder.Topics) != 1 || newHolder.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected new holder to gain role topic, got %v", newHolder.Topics)
	}

	entry, err := reg.roleKV.Get("legion-controller")
	if err != nil {
		t.Fatalf("roleKV.Get failed: %v", err)
	}
	var claim RoleClaim
	if err := json.Unmarshal(entry.Value(), &claim); err != nil {
		t.Fatalf("decode role claim: %v", err)
	}
	if claim.HolderSessionID != "ses_new" {
		t.Fatalf("role holder = %q, want ses_new", claim.HolderSessionID)
	}
}

func TestSetRole_Idempotent(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_same", MachineID: "m1", Topics: []string{"notifications.role.legion-controller"}}, reg.now)
	if _, err := reg.roleKV.Put("legion-controller", []byte("ses_same")); err != nil {
		t.Fatalf("failed to seed role bucket: %v", err)
	}

	got, err := reg.SetRole("ses_same", "m1", "legion-controller", false)
	if err != nil {
		t.Fatalf("SetRole failed: %v", err)
	}

	if len(got.Topics) != 1 || got.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected single role topic, got %v", got.Topics)
	}

	persisted, err := reg.Get(context.Background(), "ses_same")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if len(persisted.Topics) != 1 || persisted.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected persisted single role topic, got %v", persisted.Topics)
	}
}

func TestRemove_ReleasesRoleClaimAfterSameSessionReplacement(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	claimRoleAs(t, reg, "ses_role", "m1", "legion-controller", roleClaimInstance)
	claimRoleAs(t, reg, "ses_role", "m1", "legion-reviewer", roleClaimInstance)
	if _, err := reg.Remove(context.Background(), "ses_role", []string{"notifications.role.legion-controller"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove controller role: %v", err)
	}

	if _, err := reg.roleKV.Get("legion-controller"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("controller role holder still exists: %v", err)
	}
}

func TestSetRole_OldHolderMissing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	if _, err := reg.roleKV.Put("legion-controller", []byte("ses_missing")); err != nil {
		t.Fatalf("failed to seed role bucket: %v", err)
	}

	got, err := reg.SetRole("ses_fresh", "m1", "legion-controller", false)
	if err != nil {
		t.Fatalf("SetRole failed: %v", err)
	}

	if got.SessionID != "ses_fresh" {
		t.Fatalf("expected session ses_fresh, got %s", got.SessionID)
	}
	if len(got.Topics) != 1 || got.Topics[0] != "notifications.role.legion-controller" {
		t.Fatalf("expected returned role topic, got %v", got.Topics)
	}

	assertRoleHolder(t, reg, "legion-controller", "ses_fresh")
}

// --- Reaper Tests (cross-reference sessions for stale interest cleanup) ---

func TestInterestReaper(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now

	// Create interests for alive and dead sessions (both updated 10 min ago on the registry's clock)
	tenMinutesAgo := start.Add(-10 * time.Minute).UnixMilli()
	putInterest(t, kv, Interest{SessionID: "ses_alive", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: tenMinutesAgo}, reg.now)
	putInterest(t, kv, Interest{SessionID: "ses_dead", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: tenMinutesAgo}, reg.now)

	// Warm cache via Get (coldRegistry has no watch())
	if _, err := reg.Get(context.Background(), "ses_alive"); err != nil {
		t.Fatalf("Get ses_alive failed: %v", err)
	}
	if _, err := reg.Get(context.Background(), "ses_dead"); err != nil {
		t.Fatalf("Get ses_dead failed: %v", err)
	}

	// Reap with 0 grace window: a dead session's row older than InterestRefreshAge (this
	// one is 10 minutes old) is reaped, and the live session's row is kept.
	sweep, err := reg.Reap(t.Context(), func(sessionID string) (bool, error) {
		return sessionID == "ses_alive", nil
	}, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want one delete", sweep)
	}

	// ses_alive should still exist in KV
	if _, err := kv.Get("ses_alive"); err != nil {
		t.Fatalf("ses_alive should still exist: %v", err)
	}

	// ses_dead should be deleted from KV
	if _, err := kv.Get("ses_dead"); err != natsgo.ErrKeyNotFound {
		t.Fatalf("ses_dead should be deleted, got err: %v", err)
	}
}
func TestReapKeepsRoleClaimsForSessionRecovery(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now
	const (
		sessionID = "ses_reap_role"
		role      = "legion-controller"
	)
	if _, err := reg.SetRole(sessionID, "example-host", role, false); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	stale, err := reg.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Get role interest: %v", err)
	}
	stale.UpdatedAt = start.Add(-(InterestRefreshAge + time.Minute)).UnixMilli()
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("marshal stale interest: %v", err)
	}
	entry, err := reg.watcher.KV().Get(sessionID)
	if err != nil {
		t.Fatalf("get durable interest: %v", err)
	}
	revision, err := reg.watcher.KV().Update(sessionID, raw, entry.Revision())
	if err != nil {
		t.Fatalf("make interest stale: %v", err)
	}
	interestCache{reg}.Apply(kvwatch.Entry{Key: sessionID, Value: raw, Revision: revision}, kvwatch.Read{})

	sweep, err := reg.Reap(t.Context(), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want one delete", sweep)
	}
	assertRoleHolder(t, reg, role, sessionID)
}

func TestReleaseReadExpiredRoleClaimDoesNotReportReleaseAfterConcurrentChange(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	registry, _ := coldRegistry(t, conn)
	registry.now = clocktest.New(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)).Now
	const role = "legion-controller"
	if _, err := registry.SetRole("ses_lapsed", "example-host", role, false); err != nil {
		t.Fatalf("seed lapsed role claim: %v", err)
	}
	roleKV := registry.roleKV
	registry.roleKV = withTwin(&racingDeleteKeyValue{
		KeyValue: roleKV.Legacy(),
		beforeFirstDelete: func() {
			entry, err := roleKV.Get(role)
			if err != nil {
				t.Fatalf("read lapsed role claim: %v", err)
			}
			replacement, err := json.Marshal(RoleClaim{
				HolderSessionID: "ses_replacement",
				ClaimedAt:       registry.now().UnixMilli(),
			})
			if err != nil {
				t.Fatalf("marshal replacement role claim: %v", err)
			}
			if _, err := roleKV.Update(role, replacement, entry.Revision()); err != nil {
				t.Fatalf("replace lapsed role claim: %v", err)
			}
		},
		err: natsgo.ErrKeyExists,
	}, registry.roleKV)

	// The release is handed the claim its caller read, as the reaper's pass hands it the claim it
	// read to find the holder gone (ReapRoleClaims).
	claim, err := registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read the lapsed role claim to release: %v", err)
	}
	release, err := registry.releaseReadExpiredRoleClaim(context.Background(), role, claim, 0)
	if err != nil {
		t.Fatalf("release lapsed role claim: %v", err)
	}
	if release != ExpiredRoleClaimSuperseded {
		t.Fatalf("release outcome = %v, want superseded", release)
	}
	assertRoleHolder(t, registry, role, "ses_replacement")
}

func TestReleaseReadExpiredRoleClaimDoesNotReportReleaseAfterConcurrentRemoval(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	registry, _ := coldRegistry(t, conn)
	const role = "legion-controller"
	if _, err := registry.SetRole("ses_lapsed", "example-host", role, false); err != nil {
		t.Fatalf("seed lapsed role claim: %v", err)
	}
	roleKV := registry.roleKV
	registry.roleKV = withTwin(&racingDeleteKeyValue{
		KeyValue: roleKV.Legacy(),
		beforeFirstDelete: func() {
			entry, err := roleKV.Get(role)
			if err != nil {
				t.Fatalf("read lapsed role claim: %v", err)
			}
			if err := roleKV.Delete(role, natsgo.LastRevision(entry.Revision())); err != nil {
				t.Fatalf("remove lapsed role claim: %v", err)
			}
		},
		err: natsgo.ErrKeyNotFound,
	}, registry.roleKV)

	claim, err := registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read the lapsed role claim to release: %v", err)
	}
	release, err := registry.releaseReadExpiredRoleClaim(context.Background(), role, claim, 0)
	if err != nil {
		t.Fatalf("release lapsed role claim: %v", err)
	}
	if release != ExpiredRoleClaimMissing {
		t.Fatalf("release outcome = %v, want missing", release)
	}
	assertRoleHolder(t, registry, role, "")
}

func TestReaperGraceWindow(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	fixed := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return fixed }

	// Dead sessions whose rows were last written 14, exactly 15, and 16 minutes ago: the
	// listener's grace (InterestReapGrace) plus InterestRefreshAge is 15 minutes, and only a
	// row strictly older than that is reaped.
	rows := map[string]time.Duration{
		"ses_14m": 14 * time.Minute,
		"ses_15m": 15 * time.Minute,
		"ses_16m": 16 * time.Minute,
	}
	for sid, age := range rows {
		putInterest(t, kv, Interest{SessionID: sid, MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: fixed.Add(-age).UnixMilli()}, reg.now)
		// Warm cache
		if _, err := reg.Get(context.Background(), sid); err != nil {
			t.Fatalf("Get %s failed: %v", sid, err)
		}
	}

	sweep, err := reg.Reap(t.Context(), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), InterestReapGrace)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want only the 16-minute row deleted", sweep)
	}

	for _, sid := range []string{"ses_14m", "ses_15m"} {
		if _, err := kv.Get(sid); err != nil {
			t.Fatalf("%s should still exist within grace window plus refresh age: %v", sid, err)
		}
	}
	if _, err := kv.Get("ses_16m"); err != natsgo.ErrKeyNotFound {
		t.Fatalf("ses_16m should be deleted, got err: %v", err)
	}
}

// A session that heartbeats every 90 seconds and then pauses keeps its interest row as it did when
// every heartbeat wrote the row: the unchanged row is not rewritten for up to InterestRefreshAge,
// so its UpdatedAt lags the last heartbeat, but the listener's reaper counts its grace
// (InterestReapGrace, plus InterestRefreshAge in Reap) from the later of the row's last write and
// the session's last heartbeat, and changes nothing within that grace, long after the session
// row's 5-minute TTL has made the session dead. A session back under the same id at 6 or at 9
// minutes finds its row and topics. The one that does not come back has its row stopped once the
// grace from its last heartbeat has passed, stamped with that heartbeat, and finds its kept topic
// when it comes back 55 minutes after its last heartbeat.
func TestAPausedSessionKeepsItsInterestThroughTheReapGrace(t *testing.T) {
	t.Parallel()
	const sessionTTL = 5 * time.Minute // the session bucket's MaxAge, the liveness clock
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	clock := &manualClock{at: start}
	reg, kv := clockedRegistry(t, clock)
	const github = "notifications.github.acme.widgets.pr.>"
	ids := []string{"ses_back6", "ses_back9", "ses_gone"}
	lastHeartbeat := map[string]time.Time{}
	heartbeat := func(sessionID string, topics ...string) Interest {
		t.Helper()
		lastHeartbeat[sessionID] = clock.Now()
		return upsertOrFail(t, reg, sessionID, topics...)
	}
	isAlive := func(sessionID string) (bool, error) {
		return clock.Now().Sub(lastHeartbeat[sessionID]) < sessionTTL, nil
	}
	heartbeatAt := func(sessionID string) int64 { return lastHeartbeat[sessionID].UnixMilli() }
	reapNothing := func(when string) {
		t.Helper()
		sweep, err := reg.Reap(t.Context(), isAlive, heartbeatAt, InterestReapGrace)
		if err != nil {
			t.Fatalf("%s: Reap: %v", when, err)
		}
		if sweep != (InterestSweep{}) {
			t.Fatalf("%s: Reap = %+v, want no changes", when, sweep)
		}
		if _, err := kv.Get("ses_gone"); err != nil {
			t.Fatalf("%s: ses_gone's interest row is gone: %v", when, err)
		}
	}

	revisions := map[string]uint64{}
	for _, id := range ids {
		heartbeat(id, "notifications.agent."+id, github)
		revisions[id] = interestRevision(t, kv, id)
	}
	for beat := 1; beat <= 3; beat++ {
		clock.Set(start.Add(time.Duration(beat) * 90 * time.Second))
		for _, id := range ids {
			heartbeat(id, "notifications.agent."+id, github)
			if revision := interestRevision(t, kv, id); revision != revisions[id] {
				t.Fatalf("heartbeat %d moved %s's unchanged row from revision %d to %d", beat, id, revisions[id], revision)
			}
		}
		reapNothing(fmt.Sprintf("heartbeat %d", beat))
	}
	last := clock.Now()

	for _, after := range []time.Duration{90 * time.Second, sessionTTL, 6 * time.Minute, 9 * time.Minute, InterestReapGrace - time.Millisecond, InterestReapGrace} {
		clock.Set(last.Add(after))
		if alive, _ := isAlive("ses_gone"); after >= sessionTTL && alive {
			t.Fatalf("ses_gone is alive %v after its last heartbeat, past the session TTL", after)
		}
		reapNothing(fmt.Sprintf("%v after the last heartbeat", after))
		var back string
		switch after {
		case 6 * time.Minute:
			back = "ses_back6"
		case 9 * time.Minute:
			back = "ses_back9"
		default:
			continue
		}
		if alive, _ := isAlive(back); alive {
			t.Fatalf("%s is alive %v after its last heartbeat, past the session TTL", back, after)
		}
		got := heartbeat(back, "notifications.agent."+back)
		if want := []string{"notifications.agent." + back, github}; !slices.Equal(got.Topics, want) {
			t.Fatalf("%s back %v after its last heartbeat has topics %v, want %v", back, after, got.Topics, want)
		}
	}

	// The reaper keeps the row that never came back until it is InterestReapGrace plus
	// InterestRefreshAge past its session's last heartbeat, and then stops it with that heartbeat
	// as its UpdatedAt. It clears the machine and keeps the topic.
	clock.Set(last.Add(InterestReapGrace + InterestRefreshAge))
	reapNothing("the reap grace after the last heartbeat")
	clock.Set(last.Add(InterestReapGrace + InterestRefreshAge + time.Millisecond))
	sweep, err := reg.Reap(t.Context(), isAlive, heartbeatAt, InterestReapGrace)
	if err != nil {
		t.Fatalf("final Reap: %v", err)
	}
	if sweep != (InterestSweep{Stopped: 1}) {
		t.Fatalf("final Reap = %+v, want only ses_gone stopped", sweep)
	}
	entry, err := kv.Get("ses_gone")
	if err != nil {
		t.Fatalf("ses_gone's row after the final Reap: %v, want it kept", err)
	}
	var stopped Interest
	if err := json.Unmarshal(entry.Value(), &stopped); err != nil {
		t.Fatalf("decode ses_gone's row: %v", err)
	}
	if !stopped.Stopped || stopped.MachineID != "" || stopped.Dir != "/work/ses_gone" || stopped.UpdatedAt != last.UnixMilli() || !slices.Equal(stopped.Topics, []string{github}) {
		t.Fatalf("ses_gone after the final Reap = %+v, want it stopped with %s, its directory and its last heartbeat's time", stopped, github)
	}
	clock.Set(last.Add(55 * time.Minute))
	if got, want := heartbeat("ses_gone", "notifications.agent.ses_gone"), []string{"notifications.agent.ses_gone", github}; !slices.Equal(got.Topics, want) || got.Stopped || got.MachineID != "m1" {
		t.Fatalf("ses_gone back 55 minutes on has %+v, want topics %v on m1", got, want)
	}
}

// upsertWhileReaping upserts item on another goroutine while a reaper pass calls isAlive, and
// waits for it to return (testwait.Returns), failing the test when it failed. A pass that held the
// interest lock there would keep it from returning, and the wait then gives up naming that lock.
func upsertWhileReaping(t *testing.T, reg *Registry, item Interest, topics []string) bool {
	t.Helper()
	var err error
	testwait.Returns(t, fmt.Sprintf("Upsert(%s) to return while Reap calls isAlive, which it cannot while the pass holds the interest lock", item.SessionID), func() {
		_, err = reg.Upsert(item, topics)
	})
	if err != nil {
		t.Errorf("Upsert(%s) during the reaper pass: %v", item.SessionID, err)
		return false
	}
	return true
}

func TestReapCallsIsAliveWithoutHoldingTheInterestLock(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now
	putInterest(t, kv, Interest{SessionID: "ses_dead", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: start.Add(-10 * time.Minute).UnixMilli()}, reg.now)
	if _, err := reg.Get(context.Background(), "ses_dead"); err != nil {
		t.Fatalf("Get ses_dead failed: %v", err)
	}

	upserted := false
	sweep, err := reg.Reap(t.Context(), func(sessionID string) (bool, error) {
		if sessionID == "ses_dead" {
			upserted = upsertWhileReaping(t, reg, Interest{SessionID: "ses_other", MachineID: "m1"}, []string{"notifications.agent.ses_other"})
		}
		return false, nil
	}, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if !upserted {
		t.Fatal("isAlive never upserted ses_other")
	}
	if sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want one delete", sweep)
	}
	if _, err := kv.Get("ses_dead"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("ses_dead should be deleted, got err: %v", err)
	}
	if _, err := kv.Get("ses_other"); err != nil {
		t.Fatalf("ses_other, upserted during the pass, should exist: %v", err)
	}
}

func TestReapKeepsAnInterestReupsertedDuringThePass(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now
	putInterest(t, kv, Interest{SessionID: "ses_back", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: start.Add(-10 * time.Minute).UnixMilli()}, reg.now)
	if _, err := reg.Get(context.Background(), "ses_back"); err != nil {
		t.Fatalf("Get ses_back failed: %v", err)
	}

	// The session heartbeats again while the pass is deciding it is dead.
	sweep, err := reg.Reap(t.Context(), func(sessionID string) (bool, error) {
		if sessionID == "ses_back" {
			upsertWhileReaping(t, reg, Interest{SessionID: "ses_back", MachineID: "m1"}, []string{"notifications.agent.ses_back"})
		}
		return false, nil
	}, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if sweep != (InterestSweep{}) {
		t.Fatalf("Reap = %+v, want no changes", sweep)
	}
	if _, err := kv.Get("ses_back"); err != nil {
		t.Fatalf("ses_back, re-upserted during the pass, should exist: %v", err)
	}
	if _, err := reg.Get(context.Background(), "ses_back"); err != nil {
		t.Fatalf("ses_back should stay cached: %v", err)
	}
}

func TestReapKeepsAnInterestWrittenAfterItsRecheck(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now
	putInterest(t, kv, Interest{SessionID: "ses_raced", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: start.Add(-10 * time.Minute).UnixMilli()}, reg.now)
	if _, err := reg.Get(context.Background(), "ses_raced"); err != nil {
		t.Fatalf("Get ses_raced failed: %v", err)
	}
	// Another listener's write lands after the pass re-checked the candidate and before its delete
	// reaches the bucket.
	fresh := Interest{SessionID: "ses_raced", MachineID: "m2", Topics: []string{"notifications.>"}, UpdatedAt: start.UnixMilli()}
	current := reg.watcher.KV()
	reg.watcher = kvwatch.New("interest registry", withTwin(&putBeforeDeleteKeyValue{
		KeyValue:     kv,
		beforeDelete: func() { putInterest(t, kv, fresh, reg.now) },
	}, current), interestCache{reg})

	sweep, err := reg.Reap(t.Context(), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if sweep != (InterestSweep{}) {
		t.Fatalf("Reap = %+v, want no changes", sweep)
	}
	entry, err := kv.Get("ses_raced")
	if err != nil {
		t.Fatalf("ses_raced, written before the delete landed, should exist: %v", err)
	}
	var got Interest
	if err := json.Unmarshal(entry.Value(), &got); err != nil {
		t.Fatalf("decode ses_raced: %v", err)
	}
	if got.MachineID != "m2" {
		t.Fatalf("ses_raced = %+v, want the write that landed during the pass", got)
	}
}

// putBeforeDeleteKeyValue runs beforeDelete before its first Delete reaches the bucket, and then
// sends that Delete as it was asked to.
type putBeforeDeleteKeyValue struct {
	natsgo.KeyValue

	deletes      int
	beforeDelete func()
}

func (kv *putBeforeDeleteKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deletes++
	if kv.deletes == 1 {
		kv.beforeDelete()
	}
	return kv.KeyValue.Delete(key, opts...)
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func TestPing_HealthyConnReturnsNil(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := reg.Ping(); err != nil {
		t.Fatalf("Ping on healthy conn returned error: %v", err)
	}
}

=======
func TestPing_HealthyConnReturnsNil(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := reg.Ping(); err != nil {
		t.Fatalf("Ping on healthy conn returned error: %v", err)
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestPing_ClosedConnReturnsError(t *testing.T) {
	t.Parallel()
	// A closed KV handle must remain observable through Ping so /healthz can
	// report the unavailable dependency while NATS reconnects.
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := reg.Ping(); err != nil {
		t.Fatalf("sanity: Ping before close returned error: %v", err)
	}

	cleanup()

	if err := reg.Ping(); err == nil {
		t.Fatal("Ping after conn close should return error")
	}
}

// --- Cache readiness tests ---
//
// The initial-cache-warmup race: after Open() returns, watch() populates the cache
// asynchronously, and events arriving in that window get "no matching
// interests" even when the durable KV entry has subscribers.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func TestWaitForCacheReady_ReturnsAfterInitialScan(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady timed out on a healthy registry: %v", err)
	}
}

=======
func TestWaitForCacheReady_ReturnsAfterInitialScan(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady timed out on a healthy registry: %v", err)
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestWaitForCacheReady_PrePopulatedKVIsVisibleAfterReady(t *testing.T) {
	t.Parallel()
	// The whole point of this gate: after WaitForCacheReady returns, every
	// existing KV entry must be findable via Match without falling through to
	// "no matching interests".
	conn, cleanup := connectNATS(t)
	defer cleanup()

	// Pre-populate KV via a temporary registry, then Close conn to release
	// any watcher state.
	reg1, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}
	if err := reg1.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("first WaitForCacheReady: %v", err)
	}
	if _, err := reg1.Upsert(Interest{SessionID: "ses_pre", MachineID: "m1"}, []string{"topic.pre"}); err != nil {
		t.Fatalf("pre-populate Upsert failed: %v", err)
	}

	// Second registry on the same bucket — simulates listener restart against
	// existing KV state.
	reg2, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	if err := reg2.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("second WaitForCacheReady: %v", err)
	}

	// Critical: Match must find the pre-populated entry IMMEDIATELY after
	// WaitForCacheReady returns (no further sleeps).
	got := reg2.Match("m1", "topic.pre")
	if len(got) != 1 || got[0].SessionID != "ses_pre" {
		t.Fatalf("expected pre-populated entry visible after WaitForCacheReady; got %v", got)
	}
}

func TestRemoveWritesThroughCache(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const sessionID = "ses_remove"
	if _, err := reg.Upsert(
		Interest{SessionID: sessionID, MachineID: "example-host"},
		[]string{"notifications.a", "notifications.b"},
	); err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}
	if _, err := reg.Remove(context.Background(), sessionID, []string{"notifications.b"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("unsubscribe failed: %v", err)
	}
	if _, err := reg.Upsert(
		Interest{SessionID: sessionID, MachineID: "example-host"},
		[]string{"notifications.a"},
	); err != nil {
		t.Fatalf("heartbeat re-registration failed: %v", err)
	}

	item, err := reg.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Get after unsubscribe and heartbeat: %v", err)
	}
	assertInterestTopics(t, item, "notifications.a")
	if got := reg.Match("example-host", "notifications.b"); len(got) != 0 {
		t.Fatalf("removed topic must not route after heartbeat, got %v", got)
	}
}

func TestRemoveAllClearsCache(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const sessionID = "ses_remove_all"
	if _, err := reg.Upsert(
		Interest{SessionID: sessionID, MachineID: "example-host"},
		[]string{"notifications.a", "notifications.b"},
	); err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}
	if _, err := reg.Remove(context.Background(), sessionID, nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("unsubscribe all failed: %v", err)
	}

	if _, err := reg.Get(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get after unsubscribe all error = %v, want ErrKeyNotFound", err)
	}
	if got := reg.Match("example-host", "notifications.a"); len(got) != 0 {
		t.Fatalf("unsubscribed session must not route, got %v", got)
	}
}
func TestRemoveAllReleasesRoleClaims(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		sessionID = "ses_remove_all_role"
		role      = "legion-controller"
	)
	claimRoleAs(t, reg, sessionID, "example-host", role, roleClaimInstance)
	if _, err := reg.Remove(context.Background(), sessionID, nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove all: %v", err)
	}
	assertRoleHolder(t, reg, role, "")
}

// A claim an earlier build stored is a bare session id naming no process, so every release of
// the session that holds it frees it, the administrator's forced removal here among them
// (RoleReleaseAuthority.frees). The claim is released though the session's interest record
// never named its topic, which is what this case is about: the sweep reads the role bucket's
// own keys.
func TestRemoveAllReleasesRoleClaimMissingFromInterest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		sessionID = "ses_remove_orphaned_role"
		role      = "legion-controller"
	)
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, []string{"notifications.agent." + sessionID}); err != nil {
		t.Fatalf("Upsert interest: %v", err)
	}
	if _, err := reg.roleKV.Put(role, []byte(sessionID)); err != nil {
		t.Fatalf("seed orphaned role claim: %v", err)
	}
	if _, err := reg.Remove(context.Background(), sessionID, nil, RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("Remove all: %v", err)
	}
	assertRoleHolder(t, reg, role, "")
}

func TestSetRoleRollsBackWhenInterestUpsertFails(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	const (
		oldSession = "ses_old"
		newSession = "ses_new"
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
	)
	putInterest(t, kv, Interest{
		SessionID: oldSession,
		MachineID: "example-host",
		Topics:    []string{roleTopic, "notifications.slack.>"},
	}, reg.now)
	if _, err := reg.roleKV.Put(role, []byte(oldSession)); err != nil {
		t.Fatalf("seed role claim: %v", err)
	}

	// The claimant has no row, so the write that merges its role topic in is the conditional
	// write at the revision its read answered, 0 for a key that holds no entry (UpsertWithin,
	// putInterestAt): an Update the bucket refuses over any entry.
	useKV(t, reg, &failingKeyValue{
		KeyValue:     kv,
		failUpdateAt: 1,
		err:          errors.New("injected interest write failure"),
	})
	if _, err := reg.SetRole(newSession, "example-host", role, false); err == nil {
		t.Fatal("SetRole must return the failed interest upsert")
	}

	assertRoleHolder(t, reg, role, oldSession)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	assertInterestMissing(t, reg, newSession)
}

// A hard claim writes with the revision of the record it read (store.Registry.SetRoleWithPrevious)
// and retries only a conflict, so a genuine failure of that write is still a failure: the claim is
// refused, the old holder keeps the role, and the claimant's role topic is rolled back.
func TestSetRoleLeavesInterestWhenRoleWriteFails(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	const (
		oldSession = "ses_old"
		newSession = "ses_new"
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
	)
	putInterest(t, kv, Interest{
		SessionID: oldSession,
		MachineID: "example-host",
		Topics:    []string{roleTopic, "notifications.slack.>"},
	}, reg.now)
	if _, err := reg.roleKV.Put(role, []byte(oldSession)); err != nil {
		t.Fatalf("seed role claim: %v", err)
	}

	reg.roleKV = withTwin(&failingKeyValue{
		KeyValue:     reg.roleKV.Legacy(),
		failUpdateAt: 1,
		err:          errors.New("injected role write failure"),
	}, reg.roleKV)
	if _, err := reg.SetRole(newSession, "example-host", role, false); err == nil {
		t.Fatal("SetRole must return the failed role update")
	}

	assertRoleHolder(t, reg, role, oldSession)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	assertInterestMissing(t, reg, newSession)
}

// A soft claim of an unheld role writes its claim conditionally, at revision 0 where the role's
// key holds no entry (an Update the bucket refuses over any entry), so a genuine failure of that
// write is still a failure: nothing holds the role and the claimant's role topic is rolled back.
func TestSetRoleRollsBackWhenTheRoleWriteOverNoClaimFails(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		sessionID = "ses_new"
		role      = "legion-controller"
	)
	reg.roleKV = withTwin(&failingKeyValue{
		KeyValue:     reg.roleKV.Legacy(),
		failUpdateAt: 1,
		err:          errors.New("injected role write failure"),
	}, reg.roleKV)
	if _, err := reg.SetRole(sessionID, "example-host", role, true); err == nil {
		t.Fatal("SetRole must return the failed role write")
	}

	assertRoleHolder(t, reg, role, "")
	assertInterestMissing(t, reg, sessionID)
}

// A claim that landed is the success: the old holder's role topic a failed cleanup leaves gives it
// no role, since the claim alone says who holds one, so the failure is logged at WARN and not
// returned.
func TestSetRoleSucceedsWhenOldHolderCleanupFails(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	logs, logger := ownLogs()
	reg.log = logger
	const (
		oldSession = "ses_old"
		newSession = "ses_new"
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
	)
	putInterest(t, kv, Interest{
		SessionID: oldSession,
		MachineID: "example-host",
		Topics:    []string{roleTopic, "notifications.slack.>"},
	}, reg.now)
	if _, err := reg.roleKV.Put(role, []byte(oldSession)); err != nil {
		t.Fatalf("seed role claim: %v", err)
	}

	// The cleanup of the old holder's role topic is a compare-and-swap on the row the bucket
	// holds (removeInterestTopics), the second update this handle sees: the claimant has no row
	// of its own, so the write before it is the update at revision 0 that stores one
	// (UpsertWithin, putInterestAt).
	useKV(t, reg, &failingKeyValue{
		KeyValue:     kv,
		failUpdateAt: 2,
		err:          errors.New("injected old-holder cleanup failure"),
	})
	if _, err := reg.SetRole(newSession, "example-host", role, false); err != nil {
		t.Fatalf("SetRole returned %v after its claim landed, want success", err)
	}

	assertRoleHolder(t, reg, role, newSession)
	assertInterestTopicsForSession(t, reg, newSession, roleTopic)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	logtest.AwaitLogged(t, logs, "the WARN line for the old holder's failed cleanup",
		"level=WARN", "role=legion-controller", "old_session_id=ses_old", "new_session_id=ses_new")
	t.Logf("old-holder cleanup warning: %s", strings.TrimSpace(logs.String()))
}

func TestWatcherEvictsMalformedValue(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	logs, logger := ownLogs()
	reg, err := openOnScanClock(t, t.Context(), conn, WithLogger(logger))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const (
		sessionID = "ses_malformed"
		machineID = "example-host"
		topic     = "notifications.malformed"
	)
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: machineID}, []string{topic}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	waitForMatches(t, reg, "the watcher to deliver ses_malformed's upsert", machineID, topic, 1)

	revision, err := reg.watcher.KV().Put(sessionID, []byte("{"))
	if err != nil {
		t.Fatalf("put malformed value: %v", err)
	}
	waitForMatches(t, reg, "the watcher to evict ses_malformed for its malformed value", machineID, topic, 0)
	if _, err := reg.Get(context.Background(), sessionID); err == nil {
		t.Fatal("Get must not return a route after its watched value is malformed")
	}

	logtest.AwaitLogged(t, logs, "the watcher's WARN line for ses_malformed's malformed value",
		"level=WARN", "key="+sessionID, "revision="+strconv.FormatUint(revision, 10))
	t.Logf("interest watcher malformed-value warning: %s", strings.TrimSpace(logs.String()))
}

// useKV rebuilds the registry's watcher over kv, a wrapper of its interest bucket handle that
// watches through the handle's own jetstream one, so the registry writes interests through kv from
// here on. A write the registry sends under its caller's context goes through the jetstream handle,
// so kv's jetstream twin is installed there when kv has one, and the bucket's own jetstream handle
// when it has none (withTwin). The replaced watcher is stopped first. The new one logs where the
// registry does (Registry.log: the logger Open was given, or a test's own on a registry built
// without Open), as Open's own watcher does, and where slog.Default() points for a registry with
// none. Its Rewatch looks the bucket up with the time left to the shared give-up as its wait
// (kvwatch.WithRequestWait, untilGiveUp), as the watcher of an Open through openOnScanClock does,
// so a lookup the server answers late is not ended at kvwatch's own 10 s.
func useKV(t *testing.T, r *Registry, kv natsgo.KeyValue) {
	t.Helper()
	base := r.watcher.KV()
	r.watcher.Stop()
	r.watcher = kvwatch.New("interest registry", withTwin(kv, base), interestCache{r}, kvwatch.WithRequestWait(untilGiveUp(t)), kvwatch.WithLogger(r.log))
	r.watcher.Start()
	if err := r.watcher.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the rebuilt watcher: %v", err)
	}
}

type failingKeyValue struct {
	natsgo.KeyValue

	failUpdateAt int
	failPutAt    int
	updates      int
	puts         int
	err          error
}

func (kv *failingKeyValue) Put(key string, value []byte) (uint64, error) {
	kv.puts++
	if kv.failPutAt == kv.puts {
		return 0, kv.err
	}
	return kv.KeyValue.Put(key, value)
}

func (kv *failingKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	kv.updates++
	if kv.failUpdateAt == kv.updates {
		return 0, kv.err
	}
	return kv.KeyValue.Update(key, value, revision)
}

func assertRoleHolder(t *testing.T, reg *Registry, role, want string) {
	t.Helper()
	got, err := reg.RoleHolder(role)
	if err != nil {
		t.Fatalf("RoleHolder(%q): %v", role, err)
	}
	if got != want {
		t.Fatalf("RoleHolder(%q) = %q, want %q", role, got, want)
	}
}

func assertInterestTopicsForSession(t *testing.T, reg *Registry, sessionID string, want ...string) {
	t.Helper()
	item, err := reg.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Get(%q): %v", sessionID, err)
	}
	assertInterestTopics(t, item, want...)
}

func assertInterestTopics(t *testing.T, item Interest, want ...string) {
	t.Helper()
	got := append([]string(nil), item.Topics...)
	sort.Strings(got)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if len(got) != len(sortedWant) {
		t.Fatalf("topics = %v, want %v", got, sortedWant)
	}
	for i := range sortedWant {
		if got[i] != sortedWant[i] {
			t.Fatalf("topics = %v, want %v", got, sortedWant)
		}
	}
}

func assertInterestMissing(t *testing.T, reg *Registry, sessionID string) {
	t.Helper()
	if _, err := reg.Get(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(%q) error = %v, want ErrKeyNotFound", sessionID, err)
	}
}

// ownLogs is a logger of the test's own, writing text lines (slog.NewTextHandler), and the buffer
// it writes: Open takes the logger through WithLogger, and a registry built without Open
// (coldRegistry) in its log field, which WithLogger fills and Registry.logger reads. The test reads
// the buffer, and the process's default logger stays as it was, so the test runs beside the others.
func ownLogs() (*lockedBuffer, *slog.Logger) {
	logs := &lockedBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, nil))
}

type lockedBuffer = logtest.Buffer

// A soft claim's write over no claim is conditional, and the claim that beat it to the key was
// this very process's own concurrent claim: the role is held by the process that asked for it, so
// the call is the success it would have been had it won, not *ErrRoleHeld against itself and not
// a failure.
//
// Both claims name one process, because the claim that stands is read as the claimant's own
// concurrent success only where it names the claimant's process as well as its session
// (RoleClaim.HeldByProcess, SetRoleWithPrevious): a session id names no process, and the rows
// for the other two shapes - a second process of that session id, and a claimant that states
// none - are TestAClaimWhoseWriteFailedIsSuccessOnlyForTheClaimantsOwnProcess.
func TestSetRoleSoftTreatsSameProcessCASConflictAsConcurrentSuccess(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		sessionID = "ses_role"
		role      = "legion-controller"
		roleTopic = "notifications.role.legion-controller"
	)
	claim := RoleClaimRequest{SessionID: sessionID, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role, Soft: true}
	racingKV := &racingWriteOverNoEntry{KeyValue: reg.roleKV.Legacy()}
	reg.roleKV = withTwin(racingKV, reg.roleKV)

	var concurrent Interest
	var concurrentErr error
	racingKV.beforeFirstWrite = func() {
		concurrent, concurrentErr = reg.SetRoleWithPrevious(context.Background(), claim)
	}
	first, firstErr := reg.SetRoleWithPrevious(context.Background(), claim)

	if concurrentErr != nil {
		t.Fatalf("concurrent SetRole: %v", concurrentErr)
	}
	if firstErr != nil {
		t.Fatalf("racing SetRole: %v", firstErr)
	}
	assertInterestTopics(t, concurrent, roleTopic)
	assertInterestTopics(t, first, roleTopic)
	assertRoleHolder(t, reg, role, sessionID)
	assertInterestTopicsForSession(t, reg, sessionID, roleTopic)
}

// Every honest hard claim of one role lands, however many of them are made at once. A hard claim
// is last-claim-wins and has no refusal in its contract, so no claimant may be answered a failure
// because another's claim landed first: the conditional write this once made answered all but one
// of a burst with JetStream's wrong last sequence (nats.ErrKeyExists), which POST /v1/roles/set
// wrote as a 500. The role ends held by one of the claimants, and that holder's interest row names
// the role topic: no cleanup takes the topic from the session that ended up holding the role.
func TestSetRoleConcurrentHardClaimsOfOneRoleAllLand(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
		claimants  = 24
		idTemplate = "ses_claimant_%02d"
	)
	errs := make([]error, claimants)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range claimants {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = reg.SetRole(fmt.Sprintf(idTemplate, i), "example-host", role, false)
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("%s: concurrent hard claim of %s returned %v, want the claim it is promised", fmt.Sprintf(idTemplate, i), role, err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	holder, err := reg.RoleHolder(role)
	if err != nil {
		t.Fatalf("read the role's holder after %d concurrent claims: %v", claimants, err)
	}
	claimed := false
	for i := range claimants {
		claimed = claimed || holder == fmt.Sprintf(idTemplate, i)
	}
	if !claimed {
		t.Fatalf("after %d concurrent claims the role is held by %q, want one of the claimants", claimants, holder)
	}
	assertInterestTopicsForSession(t, reg, holder, roleTopic)
}

// A soft claim takes an unheld role and a role whose holder the caller listed as supersedable,
// and nothing else - its own holder's session id included. A session id names no process, so a
// claim arriving under the id that already holds the role is weighed by its caller like any
// other (POST /v1/roles/set, which reads the standing claim's own process and renewal) and
// reaches this call listed or refused.
func TestSetRoleSoft_TakesUnheldAndSupersedableRolesAndRefusesItsOwnHolderUnlessListed(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "sre"

	// Unheld: a soft claim takes it.
	if _, err := reg.SetRole("ses_first", "m1", role, true); err != nil {
		t.Fatalf("soft claim of unheld role: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	// The holder's own session id, unlisted: refused, since this call cannot tell the process
	// that made the standing claim from a second one that resumed its session id.
	_, err := reg.SetRole("ses_first", "m1", role, true)
	var held *ErrRoleHeld
	if !errors.As(err, &held) || held.Role != role || held.Holder != "ses_first" {
		t.Fatalf("soft re-assert under the holder's own session id = %+v, %v; want *ErrRoleHeld naming ses_first", held, err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	// The same claim with that holder listed: the caller vouched for it, and the claim lands.
	if _, err := reg.SetRole("ses_first", "m1", role, true, "ses_first"); err != nil {
		t.Fatalf("soft re-assert of own role the caller listed: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	// Supersedable: the caller vouches that ses_first is dead; the claim moves.
	if _, err := reg.SetRole("ses_resumed", "m1", role, true, "ses_first"); err != nil {
		t.Fatalf("soft claim over supersedable holder: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_resumed")
	assertInterestTopicsForSession(t, reg, "ses_resumed", "notifications.role.sre")
}

func TestSetRoleSoft_RefusesLiveHolderAndLeavesClaimUntouched(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "sre"
	if _, err := reg.SetRole("ses_live", "m1", role, false); err != nil {
		t.Fatalf("seed holder: %v", err)
	}

	_, err := reg.SetRole("ses_stale_transcript", "m1", role, true)
	var held *ErrRoleHeld
	if !errors.As(err, &held) {
		t.Fatalf("expected *ErrRoleHeld, got %v", err)
	}
	if held.Role != role || held.Holder != "ses_live" {
		t.Fatalf("ErrRoleHeld = %+v, want role=%s holder=ses_live", held, role)
	}
	assertRoleHolder(t, reg, role, "ses_live")
	// The refused claimant gained no role topic: nothing was written for it.
	if _, err := reg.Get(context.Background(), "ses_stale_transcript"); err == nil {
		t.Fatal("refused soft claim left an interest row behind")
	}

	// A hard claim from the same session still wins: soft is opt-in per call.
	if _, err := reg.SetRole("ses_stale_transcript", "m1", role, false); err != nil {
		t.Fatalf("hard claim after refusal: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_stale_transcript")
}

func TestSetRoleOldHolderCleanupDoesNotDeleteNewerClaim(t *testing.T) {
	t.Parallel()
	// Interleaving: role at A. B claims — its role-row write lands (row -> B)
	// — and before B's cleanup of A runs, A re-claims (row -> A). B's cleanup
	// must not delete A's fresh claim. The previous implementation released
	// through the role row whenever its holder equalled the old session, which
	// is exactly A here, so the role ended unheld with both calls succeeding.
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "release-captain"
	if _, err := reg.SetRole("ses_a", "m1", role, false); err != nil {
		t.Fatalf("seed A: %v", err)
	}

	// B's role-row write is what makes B the holder; fire A's re-claim right
	// after it lands and before B proceeds to old-holder cleanup.
	racing := &afterRoleWriteKeyValue{KeyValue: reg.roleKV.Legacy()}
	reg.roleKV = withTwin(racing, reg.roleKV)
	racing.after = func() {
		racing.after = nil
		if _, err := reg.SetRole("ses_a", "m1", role, false); err != nil {
			t.Fatalf("A re-claim during B's claim: %v", err)
		}
	}
	if _, err := reg.SetRole("ses_b", "m1", role, false); err != nil {
		t.Fatalf("B claim: %v", err)
	}

	// A claimed last: A holds the role and the row still exists.
	assertRoleHolder(t, reg, role, "ses_a")
}

// afterRoleWriteKeyValue runs after, once, when a claim write lands: a hard claim's unconditional
// Put, or a soft claim's conditional Update.
type afterRoleWriteKeyValue struct {
	natsgo.KeyValue

	after func()
}

func (kv *afterRoleWriteKeyValue) Put(key string, value []byte) (uint64, error) {
	revision, err := kv.KeyValue.Put(key, value)
	if err == nil && kv.after != nil {
		kv.after()
	}
	return revision, err
}

func (kv *afterRoleWriteKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	revision, err := kv.KeyValue.Update(key, value, last)
	if err == nil && kv.after != nil {
		kv.after()
	}
	return revision, err
}

func TestRemoveDoesNotOverwriteNewerWatcherValue(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const (
		sessionID = "ses_revision"
		machineID = "example-host"
	)
	if _, err := reg.Upsert(
		Interest{SessionID: sessionID, MachineID: machineID},
		[]string{"notifications.a", "notifications.b"},
	); err != nil {
		t.Fatalf("initial Upsert: %v", err)
	}
	waitForMatches(t, reg, "the watcher to deliver ses_revision's upsert", machineID, "notifications.a", 1)

	interestKV := reg.watcher.KV()
	useKV(t, reg, &interleavingWriteKeyValue{
		KeyValue: interestKV.Legacy(),
		afterFirstWrite: func() {
			putInterest(t, interestKV.Legacy(), Interest{
				SessionID: sessionID,
				MachineID: machineID,
				Topics:    []string{"notifications.remote"},
			}, reg.now)
			waitForMatches(t, reg, "the watcher to deliver the remote write of ses_revision", machineID, "notifications.remote", 1)
		},
	})
	if _, err := reg.Remove(context.Background(), sessionID, []string{"notifications.b"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	item, err := reg.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Get after interleaving: %v", err)
	}
	assertInterestTopics(t, item, "notifications.remote")
	if got := reg.Match(machineID, "notifications.a"); len(got) != 0 {
		t.Fatalf("older write-through must not restore notifications.a: %v", got)
	}
}

// racingWriteOverNoEntry loses the first write through it over a key that holds no entry - an
// Update at revision 0, the write a plan that found no entry makes (putInterestAt,
// SetRoleWithPrevious) - to whatever beforeFirstWrite stores: it runs that and answers the
// refusal the bucket would, nats.ErrKeyExists.
type racingWriteOverNoEntry struct {
	natsgo.KeyValue

	writes           int
	beforeFirstWrite func()
}

func (kv *racingWriteOverNoEntry) Update(key string, value []byte, revision uint64) (uint64, error) {
	if revision == 0 && kv.racing() {
		return 0, natsgo.ErrKeyExists
	}
	return kv.KeyValue.Update(key, value, revision)
}

// racing counts a write over no entry and reports whether it is the first, once beforeFirstWrite
// has run for it.
func (kv *racingWriteOverNoEntry) racing() bool {
	kv.writes++
	if kv.writes != 1 {
		return false
	}
	kv.beforeFirstWrite()
	return true
}

type racingDeleteKeyValue struct {
	natsgo.KeyValue

	deletes           int
	beforeFirstDelete func()
	err               error
}

func (kv *racingDeleteKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deletes++
	if kv.deletes == 1 {
		kv.beforeFirstDelete()
		return kv.err
	}
	return kv.KeyValue.Delete(key, opts...)
}

// interleavingWriteKeyValue runs afterFirstWrite once the first write through it (Put, Create or
// Update) has landed, before the registry applies its write-through.
type interleavingWriteKeyValue struct {
	natsgo.KeyValue

	writes          int
	afterFirstWrite func()
}

func (kv *interleavingWriteKeyValue) wrote(revision uint64, err error) (uint64, error) {
	if err != nil {
		return 0, err
	}
	kv.writes++
	if kv.writes == 1 {
		kv.afterFirstWrite()
	}
	return revision, nil
}

func (kv *interleavingWriteKeyValue) Put(key string, value []byte) (uint64, error) {
	return kv.wrote(kv.KeyValue.Put(key, value))
}

func (kv *interleavingWriteKeyValue) Create(key string, value []byte) (uint64, error) {
	return kv.wrote(kv.KeyValue.Create(key, value))
}

// The write removeInterestTopics makes is conditional on the revision of the row it read, so the
// interleaved write is driven from here too.
func (kv *interleavingWriteKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	return kv.wrote(kv.KeyValue.Update(key, value, last))
}

func TestDeleteHistoryFailureSuppressesStaleWatcherUpdate(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	const (
		sessionID = "ses_delete"
		machineID = "example-host"
		topic     = "notifications.delete"
	)
	if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: machineID}, []string{topic}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("Get seeded interest: %v", err)
	}

	useKV(t, reg, &historyFailKeyValue{
		KeyValue: kv,
		err:      errors.New("injected history failure"),
	})
	if err := reg.removeInterestTopics(context.Background(), sessionID, nil, nil); err != nil {
		t.Fatalf("remove all: %v", err)
	}

	// This is the same cache mutation performed by a WatchAll update that was
	// queued before the delete marker. Its older revision must stay rejected.
	interestCache{reg}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})

	if got := reg.Match(machineID, topic); len(got) != 0 {
		t.Fatalf("stale watcher update restored deleted route: %v", got)
	}
	if _, err := reg.Get(context.Background(), sessionID); err == nil {
		t.Fatal("Get returned a session restored by a stale watcher update")
	}
}

type historyFailKeyValue struct {
	natsgo.KeyValue

	err error
}

func (kv *historyFailKeyValue) History(string, ...natsgo.WatchOpt) ([]natsgo.KeyValueEntry, error) {
	return nil, kv.err
}

// TestMain removes the NATS server the package's tests share (testnats.Main).
// Each test and subtest that connects takes an account of its own (testnats.URL).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// The registry's clock stamps what it records: an interest's UpdatedAt and a role claim's
// ClaimedAt come from the clock Open was given, as the grace window does.
func TestTheRegistryClockStampsWhatItRecords(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	at := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	reg, err := openOnScanClock(t, t.Context(), conn, WithClock(func() time.Time { return at }))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	interest, err := reg.Upsert(Interest{SessionID: "ses_clock", MachineID: "m1"}, []string{"notifications.agent.ses_clock"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if interest.UpdatedAt != at.UnixMilli() {
		t.Fatalf("interest UpdatedAt = %d, want the registry clock's %d", interest.UpdatedAt, at.UnixMilli())
	}
	if _, err := reg.SetRole("ses_clock", "m1", "clock-role", false); err != nil {
		t.Fatalf("set role: %v", err)
	}
	claim, err := reg.RoleClaim(context.Background(), "clock-role")
	if err != nil {
		t.Fatalf("role claim: %v", err)
	}
	if claim.ClaimedAt != at.UnixMilli() {
		t.Fatalf("role ClaimedAt = %d, want the registry clock's %d", claim.ClaimedAt, at.UnixMilli())
	}
}

// A rebuild onto an interest bucket that was deleted and created again reads the new bucket while
// the cache keeps every interest it had: the new bucket's values replace the old ones as they are
// delivered, and an interest the new bucket does not hold stays until the read completes, and is
// then swept. The recreated stream numbers its revisions from 1, so a cache still fenced by the old
// bucket's revisions would keep an old value for every key the new bucket has not yet written past.
func TestRewatchOntoARecreatedBucketRefillsTheCache(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The registry is rebuilt as rebuiltRegistry rebuilds one, less its delayingKV, which this row
	// never delays, and its fake clock, against which this row reads no stamp: the first watcher
	// completes a read of the empty buckets and is ended, so nothing more reaches the cache through
	// it, and the watcher that replaces it has a holdingCache in front of the cache, so the row can
	// hold the new bucket's read before its sweep.
	reg, err := openOnScanClock(t, t.Context(), conn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	kvwatchtest.AwaitFollowing(t, "the registry's first read of the interest bucket to complete", reg.watcher)
	reg.watcher.End(testwait.Context(t))
	held := &holdingCache{Cache: interestCache{reg}}
	// No stream probe: the watcher would read the recreated bucket by itself (confirmStream,
	// armReread), which leaves the row unable to tell whether Rewatch reads it.
	reg.watcher = kvwatch.New("interest registry", reg.watcher.KV(), held, kvwatch.WithRequestWait(untilGiveUp(t)), kvwatch.WithStreamProbeInterval(0))
	reg.watcher.Start()
	kvwatchtest.AwaitFollowing(t, "the started watcher to complete its read of the interest bucket", reg.watcher)
	for i := range 20 {
		if _, err := reg.Upsert(Interest{SessionID: "ses_a", MachineID: "m1"}, []string{fmt.Sprintf("notifications.old.%d", i)}); err != nil {
			t.Fatalf("upsert ses_a: %v", err)
		}
	}
	if _, err := reg.Upsert(Interest{SessionID: "ses_ghost", MachineID: "m1"}, []string{"notifications.ghost"}); err != nil {
		t.Fatalf("upsert ses_ghost: %v", err)
	}
	waitForMatches(t, reg, "the watcher to deliver ses_ghost's upsert", "m1", "notifications.ghost", 1)

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("delete the interest bucket: %v", err)
	}
	// Through the rig's retry, as every other delete-then-create of one name in this module is:
	// nats-server answers a delete before it has removed the account's streams directory, and a
	// create inside that window is refused. The role bucket Open made is still in this account, so
	// the directory is not being removed here — but that is a fact about this test's neighbours,
	// not about the call, and the retry does not depend on it.
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	putInterest(t, recreated, Interest{SessionID: "ses_a", MachineID: "m1", Topics: []string{"notifications.new"}}, reg.now)
	putInterest(t, recreated, Interest{SessionID: "ses_b", MachineID: "m1", Topics: []string{"notifications.b"}}, reg.now)
	var swept []string
	completion := held.holdCompletion(t, func() { swept = cachedIDs(reg) })
	rewatchWhileGated(t, reg, conn)
	testwait.Receive(t, "a read of the new bucket to deliver every record", completion.reached)
	if got := reg.Match("m1", "notifications.ghost"); len(got) != 1 {
		t.Fatalf("during the read the cache dropped ses_ghost before the read completed: %v", got)
	}
	if got := reg.Match("m1", "notifications.new"); len(got) != 1 {
		t.Fatalf("during the read ses_a = %v, want the new bucket's value as delivered", got)
	}
	if got := reg.Match("m1", "notifications.old.0"); len(got) != 0 {
		t.Fatalf("during the read the old bucket's ses_a is still matched: %v", got)
	}
	if got := reg.Match("m1", "notifications.b"); len(got) != 1 {
		t.Fatalf("during the read ses_b = %v, want it as delivered", got)
	}

	completion.open()
	testwait.Receive(t, "the read's sweep", completion.done)
	if want := []string{"ses_a", "ses_b"}; !slices.Equal(swept, want) {
		t.Fatalf("cached right after the sweep = %v, want the new bucket's %v", swept, want)
	}
	kvwatchtest.AwaitFollowing(t, "the rebuilt watcher to follow the recreated bucket", reg.watcher)
	if got := reg.Match("m1", "notifications.ghost"); len(got) != 0 {
		t.Fatalf("the cache kept a session the recreated bucket does not hold: %v", got)
	}
}

// A Rewatch that cannot open the role bucket on the new connection moves nothing: the interest
// watcher and both bucket handles stay on the connection they were on, so the registry keeps
// working there instead of writing interests through one connection and roles through another.
func TestARewatchThatCannotOpenTheRoleBucketMovesNothing(t *testing.T) {
	t.Parallel()
	first, closeFirst := connectNATS(t)
	defer closeFirst()
	reg, err := openOnScanClock(t, t.Context(), first)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	js, err := first.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	roles, roleWatch := reg.roles(), reg.roleWatcher.KV()
	roleWatcher := reg.roleWatcher
	second, closeSecond := connectNATS(t)
	if err := reg.Rewatch(context.Background(), second); err == nil {
		t.Fatal("Rewatch onto a connection without the role bucket succeeded")
	}
	closeSecond()
	if _, err := reg.Upsert(Interest{SessionID: "ses_still_first", MachineID: "m1"}, []string{"notifications.agent.x"}); err != nil {
		t.Fatalf("Upsert after the failed Rewatch: %v; the interest handle moved to the closed connection", err)
	}
	// WatchErr was the interest watcher's error alone when this test was written. It now joins the
	// role claim watcher's, which ends on its own here because the test deleted its bucket, so the
	// interest watcher's is read directly, and the role side is held to moving nothing too.
	if err := reg.watcher.Err(); err != nil {
		t.Fatalf("the interest watcher's error after the failed Rewatch: %v; it moved to the closed connection", err)
	}
	if reg.roles() != roles || reg.roleWatcher.KV() != roleWatch {
		t.Fatal("a Rewatch that could not open the role bucket moved a role bucket handle")
	}
	if reg.roleWatcher != roleWatcher {
		t.Fatal("a Rewatch that could not open the role bucket replaced the role claim watcher")
	}
}

// A Rewatch whose interest watcher cannot move moves nothing either: the role handle and the role
// claim watcher stay on the connection they were on, so the registry does not read and write the
// two buckets through different connections, and the role claim view still answers there.
func TestARewatchWhoseInterestWatcherCannotMoveMovesNothing(t *testing.T) {
	t.Parallel()
	first, closeFirst := connectNATS(t)
	defer closeFirst()
	reg, err := openOnScanClock(t, t.Context(), first)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := reg.SetRole("ses_role_holder", "m1", "reviewer", false); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	waitForHeld(t, reg, "ses_role_holder", "reviewer")
	js, err := first.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("delete the interest bucket: %v", err)
	}
	roles, roleWatch := reg.roles(), reg.roleWatcher.KV()
	roleWatcher := reg.roleWatcher
	second, closeSecond := connectNATS(t)
	if err := reg.Rewatch(context.Background(), second); err == nil {
		t.Fatal("Rewatch onto a connection without the interest bucket succeeded")
	}
	closeSecond()
	if reg.roles() != roles || reg.roleWatcher.KV() != roleWatch {
		t.Fatal("a Rewatch whose interest watcher could not move moved a role bucket handle")
	}
	if reg.roleWatcher != roleWatcher {
		t.Fatal("a Rewatch whose interest watcher could not move replaced the role claim watcher")
	}
	if got, err := reg.RolesHeldBy("ses_role_holder"); err != nil || !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("after the failed Rewatch RolesHeldBy = %v, %v; want [reviewer] from the view on the first connection", got, err)
	}
	if _, err := reg.RoleClaim(context.Background(), "reviewer"); err != nil {
		t.Fatalf("a role claim read after the failed Rewatch: %v; the role handle moved to the closed connection", err)
	}
}

// Opening the registry snapshots the revision of every stored role claim, so a claim restored by a
// restart keeps its holder's grace while the bucket still holds the revision the restart read. It
// must read them in one pass over the bucket rather than one round trip per key, and the snapshot
// it ends up with must be the bucket's: every claim at the revision stored for it, no entry for a
// deleted key, and the grace those revisions exist for.
func TestOpeningTheRegistryReadsEveryRoleRevisionWithoutAGetPerKey(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	const claims = 64
	// The claims are stamped on the registry's clock, the test's own, which Open is given below and
	// which nothing moves.
	clock := clocktest.New(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC))
	want := map[string]uint64{}
	for i := range claims + 1 {
		role := fmt.Sprintf("role-%03d", i)
		revision := putRoleClaim(t, rawRoles, role, fmt.Sprintf("ses_%03d", i), clock.Now)
		want[role] = revision
	}
	// A deleted claim leaves a marker on its subject, which the bucket keeps until something
	// purges it. The marker is not a claim and gets no grace.
	deleted := fmt.Sprintf("role-%03d", claims)
	if err := rawRoles.Delete(deleted); err != nil {
		t.Fatalf("delete %s: %v", deleted, err)
	}
	delete(want, deleted)

	// Every read of one key is a request the store sends on this connection: a direct get when the
	// bucket allows one, a stream message get otherwise.
	gets, err := conn.SubscribeSync(fmt.Sprintf("$JS.API.DIRECT.GET.KV_%s.>", bus.RoleClaimBucket))
	if err != nil {
		t.Fatalf("watch direct gets: %v", err)
	}
	defer func() { _ = gets.Unsubscribe() }()
	legacyGets, err := conn.SubscribeSync(fmt.Sprintf("$JS.API.STREAM.MSG.GET.KV_%s", bus.RoleClaimBucket))
	if err != nil {
		t.Fatalf("watch stream message gets: %v", err)
	}
	defer func() { _ = legacyGets.Unsubscribe() }()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watches: %v", err)
	}

	registry, err := openOnScanClock(t, t.Context(), conn, WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after Open: %v", err)
	}
	if sent := pending(t, gets) + pending(t, legacyGets); sent != 0 {
		t.Fatalf("Open sent %d per-key reads of the role bucket holding %d claims; want none, one pass over the bucket", sent, claims)
	}

	if len(registry.restoredRoleRevisions) != len(want) {
		t.Fatalf("Open restored %d role revisions, want %d", len(registry.restoredRoleRevisions), len(want))
	}
	for role, revision := range want {
		if got := registry.restoredRoleRevisions[role]; got != revision {
			t.Fatalf("restored revision of %s = %d, want the stored %d", role, got, revision)
		}
	}
	// What the snapshot is for, through the caller that reads it: an absent holder keeps its claim
	// for one session TTL after the restart, and a key the bucket no longer holds has none to keep.
	// The release is handed the claim its caller read, as the reaper's pass hands it the claim it
	// read to find the holder gone (ReapRoleClaims), and a session TTL of stagedAhead on the
	// registry's clock, which has not moved since the open.
	release := func(role string) (ExpiredRoleClaimRelease, error) {
		t.Helper()
		claim, err := registry.RoleClaim(context.Background(), role)
		if err != nil {
			return ExpiredRoleClaimRetained, err
		}
		return registry.releaseReadExpiredRoleClaim(context.Background(), role, claim, stagedAhead)
	}
	if got, err := release("role-000"); err != nil || got != ExpiredRoleClaimRetained {
		t.Fatalf("restored claim within its grace = %v, %v; want it retained", got, err)
	}
	if got, err := release(deleted); err != nil || got != ExpiredRoleClaimMissing {
		t.Fatalf("deleted claim = %v, %v; want it missing", got, err)
	}
}

// pending counts the requests sub has received. A flush of the connection (FlushWithContext) has
// already round-tripped every request the store sent, so the server has echoed each one back to sub
// before this reads the count.
func pending(t *testing.T, sub *natsgo.Subscription) int {
	t.Helper()
	count, _, err := sub.Pending()
	if err != nil {
		t.Fatalf("pending on %s: %v", sub.Subject, err)
	}
	return count
}

// stagedAhead is the session TTL a row of this package hands the release of a role claim the
// registry restored at its open (releaseReadExpiredRoleClaim), when the row means the claim to be
// within the grace a restart owes its holder: the release keeps such a claim for one session TTL
// after the open, on the registry's clock. It is staged state for that clock, not a wait: a day, so
// the restored claim reads within its grace whatever moves the row makes of the clock it gives the
// registry (WithClock) before it asks.
const stagedAhead = 24 * time.Hour

// putRoleClaim stores holder's claim on role straight to the role bucket kv, stamped at now's
// reading, and returns its revision. now is the clock of the registry that reads the claim
// (WithClock, Registry.now): a pass weighs a claim's renewal by that stamp against that clock
// (Registry.ClaimRenewedWithin), so the two are one clock's readings.
func putRoleClaim(t *testing.T, kv natsgo.KeyValue, role, holder string, now func() time.Time) uint64 {
	t.Helper()
	revision, err := putRoleClaimOffTest(kv, role, holder, now)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// putRoleClaimOffTest is putRoleClaim for a goroutine that is not the test's, where FailNow may
// not run: it answers a claim it could not store as an error, which the caller hands to the test's
// goroutine.
func putRoleClaimOffTest(kv natsgo.KeyValue, role, holder string, now func() time.Time) (uint64, error) {
	value, err := json.Marshal(RoleClaim{HolderSessionID: holder, ClaimedAt: now().UnixMilli()})
	if err != nil {
		return 0, fmt.Errorf("encode claim: %w", err)
	}
	revision, err := kv.Put(role, value)
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", role, err)
	}
	return revision, nil
}

// A restart's own log says how much of the role bucket it read. The SRE reading a staging restart
// (listener ready 84 s after the update began) could not tell from the logs whether the revision
// scan had completed, because nothing recorded its size. The two counts are disjoint on purpose:
// restored is the claims that got their grace back, delete_markers is what the scan streamed past
// to find them and is what grows without bound. A single total of both would read as claims the
// restart failed to restore, which is the misreading this whole issue was filed on.
func TestOpeningTheRegistryLogsHowManyRoleClaimsItRestored(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	const (
		claims  = 5
		markers = 3
	)
	clock := clocktest.New(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC))
	for i := range claims {
		putRoleClaim(t, rawRoles, fmt.Sprintf("role-%d", i), fmt.Sprintf("ses_%d", i), clock.Now)
	}
	for i := range markers {
		gone := fmt.Sprintf("gone-%d", i)
		putRoleClaim(t, rawRoles, gone, "ses_gone", clock.Now)
		if err := rawRoles.Delete(gone); err != nil {
			t.Fatalf("delete %s: %v", gone, err)
		}
	}

	logs, logger := ownLogs()
	if _, err := openOnScanClock(t, t.Context(), conn, WithLogger(logger), WithClock(clock.Now)); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	want := fmt.Sprintf(`msg="restored role claims" restored=%d delete_markers=%d`, claims, markers)
	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("the restart logged no line saying how much of the role bucket it read.\nwant: %s\ngot:\n%s", want, got)
	}
}

// earlyEndKV hands out a watcher over the real bucket whose scan ends early, the two ways a scan of
// the jetstream watcher can. With ended set, its subscription ends after `after` entries, before
// the nil marker, and nats.go closes its updates (a closed connection, an ordered consumer it could
// not recreate). Without, the scan delivers `after` entries and then nothing more, a stalled scan
// only the scan's own idle bound ends.
type earlyEndKV struct {
	jetstream.KeyValue

	after int
	ended bool
}

func (k earlyEndKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		forwarded := 0
		for entry := range watcher.Updates() {
			if forwarded < k.after {
				forwarded++
				updates <- entry
				continue
			}
			if k.ended {
				_ = watcher.Stop()
				for range watcher.Updates() {
				}
				return
			}
		}
	}()
	return &earlyEndWatcher{KeyWatcher: watcher, updates: updates}, nil
}

type earlyEndWatcher struct {
	jetstream.KeyWatcher

	updates chan jetstream.KeyValueEntry
}

func (w *earlyEndWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// A revision snapshot that ends before the bucket's keys are all delivered is not a snapshot: the
// claims it missed are still in the bucket, and each one is a restored holder that would lose the
// grace a restart owes it and be released a session TTL early. A scan ends early two ways and they
// look different to the caller - a closed updates channel, and a scan that stops delivering, which
// the scan's own idle bound ends. Neither may return what the scan managed to read; Open returns
// the error unchanged, failing the start as a failed read did when this was one Get per key. The
// scan's idle bound runs on a fake clock of each case's own (roleRevisions' idleClock), which only
// the stalled case moves: a scan that ends on its own never sees it fire, and the stalled one sees
// it fire only once it has been handed its one entry.
func TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	claimed := clocktest.New(registryClockStart)
	for i := range 4 {
		putRoleClaim(t, rawRoles, fmt.Sprintf("role-%d", i), fmt.Sprintf("ses_%d", i), claimed.Now)
	}
	roles, err := bus.WrapKeyValue(conn, rawRoles)
	if err != nil {
		t.Fatalf("wrap the role bucket: %v", err)
	}
	const idle = 200 * time.Millisecond

	for _, ending := range []struct {
		name  string
		ended bool
		want  string
		fault error
	}{
		{name: "the subscription ends mid-scan", ended: true, want: "ended after 1 entries"},
		{name: "the scan stalls past its idle bound", want: "delivered nothing for 200ms after 1 entries", fault: kvwatch.ErrScanTimedOut},
	} {
		// Sequential: both endings scan the parent's role bucket.
		t.Run(ending.name, func(t *testing.T) {
			clock := clocktest.New(registryClockStart)
			handed := make(chan struct{})
			handle := bus.NewKeyValue(rawRoles, earlyEndKV{KeyValue: roles.WatchHandle(), after: 1, ended: ending.ended}, roles.Streams())
			type scanned struct {
				revisions map[string]uint64
				err       error
			}
			done := make(chan scanned, 1)
			go func() {
				revisions, _, err := roleRevisions(t.Context(), handle, idle, clock, slog.Default(), func(claims int) {
					if claims == 1 {
						close(handed)
					}
				})
				done <- scanned{revisions: revisions, err: err}
			}()
			if !ending.ended {
				// The scan arms its idle bound again as it takes its one entry, and nothing comes
				// after it.
				testwait.Receive(t, "the scan to be handed the one claim its watch delivers", handed)
				due := clock.Now().Add(idle)
				clock.AwaitArmedAt(t, "the scan's idle bound", due)
				clock.Set(due)
			}
			result := testwait.Receive(t, "the scan to return", done)
			if result.err == nil {
				t.Fatalf("a scan that ended after 1 of 4 claims returned %d revisions and no error", len(result.revisions))
			}
			if result.revisions != nil {
				t.Fatalf("a failed scan returned %d revisions; a partial snapshot must not reach the registry", len(result.revisions))
			}
			if !strings.Contains(result.err.Error(), ending.want) {
				t.Fatalf("error = %q, want it to say %q: how the scan ended and how many entries it read", result.err, ending.want)
			}
			if ending.fault != nil && !errors.Is(result.err, ending.fault) {
				t.Fatalf("error = %q, want it to carry %v", result.err, ending.fault)
			}
		})
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// createScan reads the client's side of a stalling link for the create of the watch's consumer, the
// request whose subject begins with trigger, and records the sid of the client's subscription to
// the deliver subject that create names (the consumer config's deliver_subject, in the request's
// JSON body). A push consumer's delivery carries the stored message's own subject, so the sid is
// what tells the watch's deliveries from the rest. nats.go's ordered watcher subscribes to the
// deliver subject before it sends the create, so the SUB line is among what came before it, and the
// server delivers nothing before the create has reached it, so the sid is recorded before any
// delivery comes.
type createScan struct {
	trigger []byte
	deliver *atomic.Pointer[string]
	seen    []byte
}

func (s *createScan) Write(p []byte) (int, error) {
	if s.deliver.Load() != nil {
		return len(p), nil
	}
	s.seen = append(s.seen, p...)
	at := bytes.Index(s.seen, s.trigger)
	if at < 0 {
		return len(p), nil
	}
	named := deliverSubjectField.FindSubmatch(s.seen[at:])
	if named == nil {
		return len(p), nil
	}
	sub := bytes.Index(s.seen, []byte("SUB "+string(named[1])+" "))
	if sub < 0 {
		return len(p), nil
	}
	end := bytes.Index(s.seen[sub:], []byte("\r\n"))
	if end < 0 {
		return len(p), nil
	}
	line := strings.Fields(string(s.seen[sub : sub+end]))
	sid := line[len(line)-1]
	s.deliver.Store(&sid)
	s.seen = nil
	return len(p), nil
}

// deliverSubjectField is the deliver subject in a consumer create's JSON body.
var deliverSubjectField = regexp.MustCompile(`"deliver_subject":"([^"]+)"`)

// heldDeliveries relays the server's side of a stalling link to the client frame by frame. Every
// frame passes as it comes (INFO, PING, PONG, +OK, -ERR, and each MSG or HMSG for a subscription
// other than the watch's, the answer to the consumer create among them) but the watch's own
// deliveries, told by the sid createScan recorded: the first budget of them pass, and every later
// one is held, in order, until the link is released (stallingLink.release), and then sent on in
// order ahead of any frame after it. Passing an API answer ahead of held deliveries is valid
// protocol, since NATS orders messages within one subscription only. It keeps taking the server's
// bytes, so the server never blocks and never sees a slow consumer; the watch simply gets nothing
// more until the release.
type heldDeliveries struct {
	to      io.Writer
	deliver *atomic.Pointer[string]
	budget  int
	link    *stallingLink

	mu sync.Mutex
	// pending is the bytes of a frame not yet whole; passed counts the deliveries passed, and held
	// is the frames kept, in order, heldFrames of them.
	pending    []byte
	passed     int
	held       []byte
	heldFrames int
	released   bool
}

func (r *heldDeliveries) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.releaseLocked(); err != nil {
		return 0, err
	}
	r.pending = append(r.pending, p...)
	for {
		size, sid, whole := natsFrame(r.pending)
		if !whole {
			break
		}
		if err := r.relayLocked(r.pending[:size], sid); err != nil {
			return 0, err
		}
		r.pending = r.pending[size:]
	}
	r.pending = append([]byte(nil), r.pending...)
	return len(p), nil
}

// relayLocked passes frame to the client, or holds it when it is a delivery to the watch past the
// budget, or follows one held. sid is the frame's subscription, empty for a frame that is no
// message.
func (r *heldDeliveries) relayLocked(frame []byte, sid string) error {
	deliver := r.deliver.Load()
	if r.released || deliver == nil || sid != *deliver {
		_, err := r.to.Write(frame)
		return err
	}
	if len(r.held) == 0 && r.passed < r.budget {
		r.passed++
		_, err := r.to.Write(frame)
		return err
	}
	if len(r.held) == 0 {
		r.link.held.Store(true)
		go r.releaseOn(r.link.released)
	}
	r.held = append(r.held, frame...)
	r.heldFrames++
	r.link.waiting.Add(1)
	return nil
}

// releaseLocked sends on what was held once the link is released, before any later frame.
func (r *heldDeliveries) releaseLocked() error {
	if r.released {
		return nil
	}
	select {
	case <-r.link.released:
	default:
		return nil
	}
	r.released = true
	held, frames := r.held, r.heldFrames
	r.held, r.heldFrames = nil, 0
	if len(held) == 0 {
		return nil
	}
	if _, err := r.to.Write(held); err != nil {
		return err
	}
	r.link.waiting.Add(-int64(frames))
	return nil
}

// releaseOn sends on what was held once released closes, should no later frame come to do it.
func (r *heldDeliveries) releaseOn(released <-chan struct{}) {
	<-released
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.releaseLocked()
}

// natsFrame reads the first frame of b, a server's side of the NATS protocol: its size and, for a
// MSG or HMSG, the sid of the subscription it is for, and whether b holds it whole. A message is its
// control line ("MSG <subject> <sid> [reply] <size>", "HMSG <subject> <sid> [reply] <header size>
// <total size>"), its payload of the line's last size and a CRLF; every other frame (INFO, PING,
// PONG, +OK, -ERR) is its line. A message line whose size does not parse makes the rest of b one
// frame, so a stream this does not read is relayed as it is rather than held.
func natsFrame(b []byte) (size int, sid string, whole bool) {
	end := bytes.Index(b, []byte("\r\n"))
	if end < 0 {
		return 0, "", false
	}
	line := strings.Fields(string(b[:end]))
	if len(line) < 4 || (line[0] != "MSG" && line[0] != "HMSG") {
		return end + 2, "", true
	}
	payload, err := strconv.Atoi(line[len(line)-1])
	if err != nil || payload < 0 {
		return len(b), "", true
	}
	size = end + 2 + payload + 2
	if len(b) < size {
		return 0, "", false
	}
	return size, line[2], true
}

// stallingLink is a link stallingProxy relays: its URL, whether it has begun to hold the watch's
// deliveries and how many it holds now, and the release of that hold, which is the test's to make
// and is made at the test's end in any case.
type stallingLink struct {
	url       string
	held      atomic.Bool
	waiting   atomic.Int64
	released  chan struct{}
	releasing sync.Once
}

// holding reports whether the link has begun to hold the watch's deliveries.
func (l *stallingLink) holding() bool { return l.held.Load() }

// stillHeld is how many of the watch's deliveries the link holds and has not sent on.
func (l *stallingLink) stillHeld() int64 { return l.waiting.Load() }

// release sends on what the link holds, and relays every later frame as it comes.
func (l *stallingLink) release() { l.releasing.Do(func() { close(l.released) }) }

// stallingProxy forwards a NATS connection to target, a relayed link that goes quiet mid-scan and
// comes back: once the client creates the watch named by trigger, the watch gets budget deliveries
// and then nothing more until the test releases the link, while every other frame, the answer to
// the create among them, comes as it comes (heldDeliveries).
func stallingProxy(t *testing.T, target, trigger string, budget int) *stallingLink {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	link := &stallingLink{url: "nats://" + listener.Addr().String(), released: make(chan struct{})}
	t.Cleanup(link.release)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			deliver := &atomic.Pointer[string]{}
			go func() {
				defer func() { _ = server.Close() }()
				_, _ = io.Copy(server, io.TeeReader(client, &createScan{trigger: []byte(trigger), deliver: deliver}))
			}()
			go func() {
				defer func() { _ = client.Close() }()
				_, _ = io.Copy(&heldDeliveries{to: client, deliver: deliver, budget: budget, link: link}, server)
			}()
		}
	}()
	return link
}

// The listener's own failure, through real nats.go: a link that goes quiet partway through the
// revision scan and then comes back must fail Open, not open the registry on the claims that
// happened to arrive. The scan's idle timer (kvwatch.ScanExistingKeysOn) ends a quiet scan as
// ErrScanTimedOut, where a reader that took whatever had arrived for a finished scan would restore
// a snapshot missing most of the bucket, and every claim it misses is a
// restored holder released a session TTL early. Which error Open reports depends on how it reads
// the bucket; that it reports one is the contract. The deterministic halves of both endings,
// including that the timeout is carried, are in
// TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot.
//
// The stall shape is load-bearing and a weaker one hides the defect, so do not simplify it to a
// link that stays down. stallingProxy lets the watch have its first deliveries and then holds the
// rest until the test releases them, and the scan's timers run on a fake clock the test moves
// (roleScanSeams.clock): once the link has gone quiet, the test moves the clock past the scan's idle
// bound, which ends the scan while the link holds, and it releases the link once the scan has
// stopped its watch. The stalled flush below has to answer, and the link to have sent on every
// delivery it held ahead of the flush's PONG, before Open's outcome is judged, so a hold that never
// releases reds this test instead of passing it. That catches a hold that never releases and
// nothing subtler. The proxy holds the watch's deliveries alone, frame by frame, counted from the
// first, so the answer to the create of the watch's consumer always passes, whenever the consumer's
// first entries reach the client: a hold that kept that answer would fail the watch on its own
// request deadline ("could not be made: context deadline exceeded"), and the run would pass
// whatever the scan did. Two other ways of reading the bucket, and this package's own, against this
// test as it ran on the real clock, with its hold of 13 s and Open's 10 s JetStream MaxWait:
//
//	Keys() plus a Get per key             FAIL  "restoring 232 of 400 claims", err=nil
//	one watch, closed-channel check only  FAIL  "restoring 232 of 400 claims", err=nil
//	this build                            PASS  "the bucket's watch stopped after 232
//	                                            keys: nats: key watcher timed out
//	                                            waiting for initial keys"
//
// How far each partial scan gets varies with the link; that it completes and returns no error is
// the constant. A hold that never releases, the weakening, reds here on the count of what the link
// still holds after a flush behind its release (stallingLink.stillHeld): "the link still held ...".
// The flush itself answers either way, since the link holds the watch's deliveries alone and passes
// the flush's PONG.
//
// Keys() is itself a watch carrying a timer of nats.go's own, so a Get per key does not escape it.
// With a stall that never recovers all three would pass, the Get per key because those Gets then
// time out on a dead link — a second route to a failed start that hides the first — and that is the
// run the count of what the link still holds refuses.
//
// The FAIL rows are nats.go's timers on the real clock, which no clock of this package moves, so
// this test is a demonstration, and it is not the regression lock. The lock is
// TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot, which is deterministic, cannot pass
// vacuously, and fails on either of those two readings.
func TestOpenFailsWhenTheRoleRevisionScanStalls(t *testing.T) {
	t.Parallel()
	// The bucket is the test's own server's, its claims written at once (startRoleScanServer).
	const claims = 400
	server := startRoleScanServer(t, claimsOnly(claims))
	target, err := url.Parse(server.uri)
	if err != nil {
		t.Fatalf("read the server's URL: %v", err)
	}
	// The watch gets its first delivered claims of the 400, and then nothing until the release.
	const delivered = 50
	link := stallingProxy(t, target.Host, "$JS.API.CONSUMER.CREATE.KV_"+bus.RoleClaimBucket, delivered)
	proxy, err := url.Parse(link.url)
	if err != nil {
		t.Fatalf("read the proxy's URL: %v", err)
	}
	proxy.User = target.User
	client := bustest.HeldClient(t, proxy.String())
	stalled := bustest.Fixture(client.Connection())
	defer bustest.Close(t, client)

	// The scan's timers run on a fake clock the test moves, and its watch says when the scan stops
	// it; the probe reads the scan's runs, their watches and the claims handed for the moves past its
	// polls (scanProbe).
	clock := clocktest.New(registryClockStart)
	probe := &scanProbe{clock: clock}
	stopped := make(chan struct{})
	signalled := func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), stopSignalledKV{KeyValue: kv.WatchHandle(), stopped: stopped, once: &sync.Once{}}, kv.Streams())
	}
	seams := probe.seams(clock, signalled)
	done := make(chan openResult, 1)
	go func() {
		registry, err := Open(t.Context(), stalled, WithReplicas(1), WithRequestWait(client.RequestWait()), withRoleScanSeams(seams))
		done <- openResult{registry: registry, err: err}
	}()
	// The link goes quiet once the watch has had its deliveries, and the scan has read every one of
	// them before the test moves its clock.
	testwait.Until(t, "the link to go quiet partway through the role claim scan, and the scan to take what came before", func() (string, bool) {
		held, claims := link.holding(), probe.claimsHanded()
		return fmt.Sprintf("holding %t, %d claims handed", held, claims), held && claims >= delivered
	})
	// Only the scan's own idle bound ends a scan whose link went quiet. The test moves the clock to
	// the latest timer the scan has armed but its deadline, which a run that meets no reconnect does
	// not read, until the scan stops its watch: while the run reads, that is the run's idle bound,
	// which ends the run once no entry that arrived before the hold is left to arm it again, and the
	// move fires on its way the polls of the connection, whose readings the run takes and goes on.
	// The test does not tell the idle bound by its distance from the clock's present: an entry the
	// run takes while a move is under way arms it again at whatever moment that move has reached.
	testwait.Until(t, "the scan to stop its watch, the scan's clock moved to the latest timer it armed", func() (string, bool) {
		select {
		case <-stopped:
			return "the watch stopped", true
		default:
		}
		armed, moved := clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			_, deadline := probe.pace.between()
			var latest time.Time
			for _, due := range armed {
				if due.After(now) && !due.Equal(deadline) {
					latest = due
				}
			}
			return latest, !latest.IsZero()
		})
		return fmt.Sprintf("armed %v, moved %t", armed, moved), false
	})
	// The link comes back, and has to have before Open's outcome means anything: a stall that stays
	// down fails every build, main by its per-key Gets timing out, so this run could not tell them
	// apart.
	link.release()
	var result openResult
	testwait.Until(t, "Open to return, the scan's clock moved past each poll of the connection it waits for", func() (string, bool) {
		select {
		case result = <-done:
			return "Open returned", true
		default:
		}
		armed, moved := clock.SetWhen(probe.pace.anyPoll)
		return fmt.Sprintf("armed %v, moved %t", armed, moved), false
	})
	if err := stalled.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("the stalled connection did not answer a flush after Open returned, so this run cannot tell a build that fails the stalled scan from one that returns part of the bucket: %v", err)
	}
	if held := link.stillHeld(); held != 0 {
		t.Fatalf("the link still held %d of the watch's deliveries after a flush behind its release, so it never came back and this run cannot tell a build that fails the stalled scan from one that returns part of the bucket", held)
	}
	if result.err == nil {
		t.Cleanup(result.registry.StopWatch)
		t.Fatalf("Open succeeded over a link that stopped mid-scan, restoring %d of %d claims; the rest lose their grace", len(result.registry.restoredRoleRevisions), claims)
	}
	t.Logf("Open over a stalled link that came back: %v", result.err)
}

=======
// createScan reads the client's side of a stalling link for the create of the watch's consumer, the
// request whose subject begins with trigger, and records the sid of the client's subscription to
// the deliver subject that create names (the consumer config's deliver_subject, in the request's
// JSON body). A push consumer's delivery carries the stored message's own subject, so the sid is
// what tells the watch's deliveries from the rest. nats.go's ordered watcher subscribes to the
// deliver subject before it sends the create, so the SUB line is among what came before it, and the
// server delivers nothing before the create has reached it, so the sid is recorded before any
// delivery comes.
type createScan struct {
	trigger []byte
	deliver *atomic.Pointer[string]
	seen    []byte
}

func (s *createScan) Write(p []byte) (int, error) {
	if s.deliver.Load() != nil {
		return len(p), nil
	}
	s.seen = append(s.seen, p...)
	at := bytes.Index(s.seen, s.trigger)
	if at < 0 {
		return len(p), nil
	}
	named := deliverSubjectField.FindSubmatch(s.seen[at:])
	if named == nil {
		return len(p), nil
	}
	sub := bytes.Index(s.seen, []byte("SUB "+string(named[1])+" "))
	if sub < 0 {
		return len(p), nil
	}
	end := bytes.Index(s.seen[sub:], []byte("\r\n"))
	if end < 0 {
		return len(p), nil
	}
	line := strings.Fields(string(s.seen[sub : sub+end]))
	sid := line[len(line)-1]
	s.deliver.Store(&sid)
	s.seen = nil
	return len(p), nil
}

// deliverSubjectField is the deliver subject in a consumer create's JSON body.
var deliverSubjectField = regexp.MustCompile(`"deliver_subject":"([^"]+)"`)

// heldDeliveries relays the server's side of a stalling link to the client frame by frame. Every
// frame passes as it comes (INFO, PING, PONG, +OK, -ERR, and each MSG or HMSG for a subscription
// other than the watch's, the answer to the consumer create among them) but the watch's own
// deliveries, told by the sid createScan recorded: the first budget of them pass, and every later
// one is held, in order, until the link is released (stallingLink.release), and then sent on in
// order ahead of any frame after it. Passing an API answer ahead of held deliveries is valid
// protocol, since NATS orders messages within one subscription only. It keeps taking the server's
// bytes, so the server never blocks and never sees a slow consumer; the watch simply gets nothing
// more until the release.
type heldDeliveries struct {
	to      io.Writer
	deliver *atomic.Pointer[string]
	budget  int
	link    *stallingLink

	mu sync.Mutex
	// pending is the bytes of a frame not yet whole; passed counts the deliveries passed, and held
	// is the frames kept, in order, heldFrames of them.
	pending    []byte
	passed     int
	held       []byte
	heldFrames int
	released   bool
}

func (r *heldDeliveries) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.releaseLocked(); err != nil {
		return 0, err
	}
	r.pending = append(r.pending, p...)
	for {
		size, sid, whole := natsFrame(r.pending)
		if !whole {
			break
		}
		if err := r.relayLocked(r.pending[:size], sid); err != nil {
			return 0, err
		}
		r.pending = r.pending[size:]
	}
	r.pending = append([]byte(nil), r.pending...)
	return len(p), nil
}

// relayLocked passes frame to the client, or holds it when it is a delivery to the watch past the
// budget, or follows one held. sid is the frame's subscription, empty for a frame that is no
// message.
func (r *heldDeliveries) relayLocked(frame []byte, sid string) error {
	deliver := r.deliver.Load()
	if r.released || deliver == nil || sid != *deliver {
		_, err := r.to.Write(frame)
		return err
	}
	if len(r.held) == 0 && r.passed < r.budget {
		r.passed++
		_, err := r.to.Write(frame)
		return err
	}
	if len(r.held) == 0 {
		r.link.held.Store(true)
		go r.releaseOn(r.link.released)
	}
	r.held = append(r.held, frame...)
	r.heldFrames++
	r.link.waiting.Add(1)
	return nil
}

// releaseLocked sends on what was held once the link is released, before any later frame.
func (r *heldDeliveries) releaseLocked() error {
	if r.released {
		return nil
	}
	select {
	case <-r.link.released:
	default:
		return nil
	}
	r.released = true
	held, frames := r.held, r.heldFrames
	r.held, r.heldFrames = nil, 0
	if len(held) == 0 {
		return nil
	}
	if _, err := r.to.Write(held); err != nil {
		return err
	}
	r.link.waiting.Add(-int64(frames))
	return nil
}

// releaseOn sends on what was held once released closes, should no later frame come to do it.
func (r *heldDeliveries) releaseOn(released <-chan struct{}) {
	<-released
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.releaseLocked()
}

// natsFrame reads the first frame of b, a server's side of the NATS protocol: its size and, for a
// MSG or HMSG, the sid of the subscription it is for, and whether b holds it whole. A message is its
// control line ("MSG <subject> <sid> [reply] <size>", "HMSG <subject> <sid> [reply] <header size>
// <total size>"), its payload of the line's last size and a CRLF; every other frame (INFO, PING,
// PONG, +OK, -ERR) is its line. A message line whose size does not parse makes the rest of b one
// frame, so a stream this does not read is relayed as it is rather than held.
func natsFrame(b []byte) (size int, sid string, whole bool) {
	end := bytes.Index(b, []byte("\r\n"))
	if end < 0 {
		return 0, "", false
	}
	line := strings.Fields(string(b[:end]))
	if len(line) < 4 || (line[0] != "MSG" && line[0] != "HMSG") {
		return end + 2, "", true
	}
	payload, err := strconv.Atoi(line[len(line)-1])
	if err != nil || payload < 0 {
		return len(b), "", true
	}
	size = end + 2 + payload + 2
	if len(b) < size {
		return 0, "", false
	}
	return size, line[2], true
}

// stallingLink is a link stallingProxy relays: its URL, whether it has begun to hold the watch's
// deliveries and how many it holds now, and the release of that hold, which is the test's to make
// and is made at the test's end in any case.
type stallingLink struct {
	url       string
	held      atomic.Bool
	waiting   atomic.Int64
	released  chan struct{}
	releasing sync.Once
}

// holding reports whether the link has begun to hold the watch's deliveries.
func (l *stallingLink) holding() bool { return l.held.Load() }

// stillHeld is how many of the watch's deliveries the link holds and has not sent on.
func (l *stallingLink) stillHeld() int64 { return l.waiting.Load() }

// release sends on what the link holds, and relays every later frame as it comes.
func (l *stallingLink) release() { l.releasing.Do(func() { close(l.released) }) }

// stallingProxy forwards a NATS connection to target, a relayed link that goes quiet mid-scan and
// comes back: once the client creates the watch named by trigger, the watch gets budget deliveries
// and then nothing more until the test releases the link, while every other frame, the answer to
// the create among them, comes as it comes (heldDeliveries).
func stallingProxy(t *testing.T, target, trigger string, budget int) *stallingLink {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	link := &stallingLink{url: "nats://" + listener.Addr().String(), released: make(chan struct{})}
	t.Cleanup(link.release)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			deliver := &atomic.Pointer[string]{}
			go func() {
				defer func() { _ = server.Close() }()
				_, _ = io.Copy(server, io.TeeReader(client, &createScan{trigger: []byte(trigger), deliver: deliver}))
			}()
			go func() {
				defer func() { _ = client.Close() }()
				_, _ = io.Copy(&heldDeliveries{to: client, deliver: deliver, budget: budget, link: link}, server)
			}()
		}
	}()
	return link
}

// The listener's own failure, through real nats.go: a link that goes quiet partway through the
// revision scan and then comes back must fail Open, not open the registry on the claims that
// happened to arrive. The scan's idle timer (kvwatch.ScanExistingKeysOn) ends a quiet scan as
// ErrScanTimedOut, where a reader that took whatever had arrived for a finished scan would restore
// a snapshot missing most of the bucket, and every claim it misses is a
// restored holder released a session TTL early. Which error Open reports depends on how it reads
// the bucket; that it reports one is the contract. The deterministic halves of both endings,
// including that the timeout is carried, are in
// TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot.
//
// The stall shape is load-bearing and a weaker one hides the defect, so do not simplify it to a
// link that stays down. stallingProxy lets the watch have its first deliveries and then holds the
// rest until the test releases them, and the scan's timers run on a fake clock the test moves
// (roleScanSeams.clock): once the link has gone quiet, the test moves the clock past the scan's idle
// bound, which ends the scan while the link holds, and it releases the link once the scan has
// stopped its watch. The stalled flush below has to answer, and the link to have sent on every
// delivery it held ahead of the flush's PONG, before Open's outcome is judged, so a hold that never
// releases reds this test instead of passing it. That catches a hold that never releases and
// nothing subtler. The proxy holds the watch's deliveries alone, frame by frame, counted from the
// first, so the answer to the create of the watch's consumer always passes, whenever the consumer's
// first entries reach the client: a hold that kept that answer would fail the watch on its own
// request deadline ("could not be made: context deadline exceeded"), and the run would pass
// whatever the scan did. Two other ways of reading the bucket, and this package's own, against this
// test as it ran on the real clock, with its hold of 13 s and Open's 10 s JetStream MaxWait:
//
//	Keys() plus a Get per key             FAIL  "restoring 232 of 400 claims", err=nil
//	one watch, closed-channel check only  FAIL  "restoring 232 of 400 claims", err=nil
//	this build                            PASS  "the bucket's watch stopped after 232
//	                                            keys: nats: key watcher timed out
//	                                            waiting for initial keys"
//
// How far each partial scan gets varies with the link; that it completes and returns no error is
// the constant. A hold that never releases, the weakening, reds here on the count of what the link
// still holds after a flush behind its release (stallingLink.stillHeld): "the link still held ...".
// The flush itself answers either way, since the link holds the watch's deliveries alone and passes
// the flush's PONG.
//
// Keys() is itself a watch carrying a timer of nats.go's own, so a Get per key does not escape it.
// With a stall that never recovers all three would pass, the Get per key because those Gets then
// time out on a dead link — a second route to a failed start that hides the first — and that is the
// run the count of what the link still holds refuses.
//
// The FAIL rows are nats.go's timers on the real clock, which no clock of this package moves, so
// this test is a demonstration, and it is not the regression lock. The lock is
// TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot, which is deterministic, cannot pass
// vacuously, and fails on either of those two readings.
func TestOpenFailsWhenTheRoleRevisionScanStalls(t *testing.T) {
	t.Parallel()
	// The bucket is the test's own server's, its claims written at once (startRoleScanServer).
	const claims = 400
	server := startRoleScanServer(t, claimsOnly(claims))
	target, err := url.Parse(server.uri)
	if err != nil {
		t.Fatalf("read the server's URL: %v", err)
	}
	// The watch gets its first delivered claims of the 400, and then nothing until the release.
	const delivered = 50
	link := stallingProxy(t, target.Host, "$JS.API.CONSUMER.CREATE.KV_"+bus.RoleClaimBucket, delivered)
	proxy, err := url.Parse(link.url)
	if err != nil {
		t.Fatalf("read the proxy's URL: %v", err)
	}
	proxy.User = target.User
	client := bustest.HeldClient(t, proxy.String())
	stalled := bustest.Fixture(client.Connection())
	defer bustest.Close(t, client)

	// The scan's timers run on a fake clock the test moves, and its watch says when the scan stops
	// it; the probe reads the scan's runs, their watches and the claims handed for the moves past its
	// polls (scanProbe).
	clock := clocktest.New(registryClockStart)
	probe := &scanProbe{clock: clock}
	stopped := make(chan struct{})
	signalled := func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), stopSignalledKV{KeyValue: kv.WatchHandle(), stopped: stopped, once: &sync.Once{}}, kv.Streams())
	}
	seams := probe.seams(clock, signalled)
	done := make(chan openResult, 1)
	go func() {
		registry, err := Open(t.Context(), stalled, WithRequestWait(client.RequestWait()), withRoleScanSeams(seams))
		done <- openResult{registry: registry, err: err}
	}()
	// The link goes quiet once the watch has had its deliveries, and the scan has read every one of
	// them before the test moves its clock.
	testwait.Until(t, "the link to go quiet partway through the role claim scan, and the scan to take what came before", func() (string, bool) {
		held, claims := link.holding(), probe.claimsHanded()
		return fmt.Sprintf("holding %t, %d claims handed", held, claims), held && claims >= delivered
	})
	// Only the scan's own idle bound ends a scan whose link went quiet. The test moves the clock to
	// the latest timer the scan has armed but its deadline, which a run that meets no reconnect does
	// not read, until the scan stops its watch: while the run reads, that is the run's idle bound,
	// which ends the run once no entry that arrived before the hold is left to arm it again, and the
	// move fires on its way the polls of the connection, whose readings the run takes and goes on.
	// The test does not tell the idle bound by its distance from the clock's present: an entry the
	// run takes while a move is under way arms it again at whatever moment that move has reached.
	testwait.Until(t, "the scan to stop its watch, the scan's clock moved to the latest timer it armed", func() (string, bool) {
		select {
		case <-stopped:
			return "the watch stopped", true
		default:
		}
		armed, moved := clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			_, deadline := probe.pace.between()
			var latest time.Time
			for _, due := range armed {
				if due.After(now) && !due.Equal(deadline) {
					latest = due
				}
			}
			return latest, !latest.IsZero()
		})
		return fmt.Sprintf("armed %v, moved %t", armed, moved), false
	})
	// The link comes back, and has to have before Open's outcome means anything: a stall that stays
	// down fails every build, main by its per-key Gets timing out, so this run could not tell them
	// apart.
	link.release()
	var result openResult
	testwait.Until(t, "Open to return, the scan's clock moved past each poll of the connection it waits for", func() (string, bool) {
		select {
		case result = <-done:
			return "Open returned", true
		default:
		}
		armed, moved := clock.SetWhen(probe.pace.anyPoll)
		return fmt.Sprintf("armed %v, moved %t", armed, moved), false
	})
	if err := stalled.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("the stalled connection did not answer a flush after Open returned, so this run cannot tell a build that fails the stalled scan from one that returns part of the bucket: %v", err)
	}
	if held := link.stillHeld(); held != 0 {
		t.Fatalf("the link still held %d of the watch's deliveries after a flush behind its release, so it never came back and this run cannot tell a build that fails the stalled scan from one that returns part of the bucket", held)
	}
	if result.err == nil {
		t.Cleanup(result.registry.StopWatch)
		t.Fatalf("Open succeeded over a link that stopped mid-scan, restoring %d of %d claims; the rest lose their grace", len(result.registry.restoredRoleRevisions), claims)
	}
	t.Logf("Open over a stalled link that came back: %v", result.err)
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// stopSignalledKV hands out the bucket's watches with each Stop signalled on stopped before the
// stop itself: kvwatch.scanFirstDelivery, through drainScan, stops its watch as its scan ends,
// complete, timed out or ended by its context.
type stopSignalledKV struct {
	jetstream.KeyValue

	stopped chan struct{}
	once    *sync.Once
}

func (k stopSignalledKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return stopSignalledWatcher{KeyWatcher: watcher, kv: k}, nil
}

// stopSignalledWatcher is a watch stopSignalledKV handed out.
type stopSignalledWatcher struct {
	jetstream.KeyWatcher

	kv stopSignalledKV
}

func (w stopSignalledWatcher) Stop() error {
	w.kv.once.Do(func() { close(w.kv.stopped) })
	return w.KeyWatcher.Stop()
}
