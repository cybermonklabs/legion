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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func holding(t *testing.T, interests map[string]Interest) *Registry {
	t.Helper()
	r := &Registry{index: newSubjectIndex(), now: clocktest.New(registryClockStart).Now}
	r.cache = newInterestCopy(r)
	for sessionID, item := range interests {
		interestCache{r}.Apply(kvwatch.Entry{Key: sessionID, Value: interestFixture(t, sessionID, item, r.now), Revision: 1}, kvwatch.Read{})
	}
	return r
}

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

func TestMergeForUpsertMovesTheRowToTheMachineAndDirectoryOfASecondRegistration(t *testing.T) {
	t.Parallel()
	cur := Interest{
		SessionID: "ses_moved",
		MachineID: "machine-first",
		Dir:       "/work/first",
		Topics:    []string{"notifications.agent.ses_moved"},
	}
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

func connectNATS(t *testing.T) (*natsgo.Conn, func()) {
	t.Helper()
	client := bustest.HeldClient(t, testnats.URL(t))
	return bustest.Fixture(client.Connection()), func() { bustest.Close(t, client) }
}

func putInterest(t *testing.T, kv natsgo.KeyValue, item Interest, now func() time.Time) uint64 {
	t.Helper()
	revision, err := kv.Put(item.SessionID, interestFixture(t, item.SessionID, item, now))
	if err != nil {
		t.Fatalf("failed to put interest: %v", err)
	}
	return revision
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	testwait.Until(t, "observable state", func() (string, bool) {
		if condition() {
			return "the condition held", true
		}
		return "the condition did not hold", false
	})
}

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

// If this test fails because it is brittle, delete it.
func TestWatch_PropagatesUpsert(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	got := reg.Match("m1", "notifications.test")
	if len(got) != 0 {
		t.Fatalf("expected empty cache initially, got %d", len(got))
	}

	if _, err := reg.Upsert(Interest{SessionID: "ses_new", MachineID: "m1"}, []string{"notifications.test.>"}); err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	got = waitForMatches(t, reg, "the watcher to deliver ses_new's upsert", "m1", "notifications.test.x", 1)
	if got[0].SessionID != "ses_new" {
		t.Fatalf("expected ses_new, got %s", got[0].SessionID)
	}
}

// If this test fails because it is brittle, delete it.
func TestWatch_PropagatesDelete(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create KV bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_del", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	waitForMatches(t, reg, "the watch to load ses_del, stored before Open", "m1", "notifications.test", 1)

	if err := kv.Delete("ses_del"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	waitForMatches(t, reg, "the watcher to deliver ses_del's delete", "m1", "notifications.test", 0)
}

func TestWatch_PropagatesPurge(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create KV bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_purge", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	waitForMatches(t, reg, "the watch to load ses_purge, stored before Open", "m1", "notifications.test", 1)

	if err := kv.Purge("ses_purge"); err != nil {
		t.Fatalf("Purge failed: %v", err)
	}

	waitForMatches(t, reg, "the watcher to deliver ses_purge's purge", "m1", "notifications.test", 0)
}

func TestMatch_IndependentOfKVAfterStartup(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client := bustest.HeldClient(t, uri)
	conn := bustest.Fixture(client.Connection())

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create KV bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putInterest(t, kv, Interest{SessionID: "ses_survive", MachineID: "m1", Topics: []string{"notifications.>"}}, clock.Now)

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	waitForMatches(t, reg, "the watch to load ses_survive, stored before Open", "m1", "notifications.test", 1)

	bustest.Close(t, client)
	srv.Terminate(t)

	got := reg.Match("m1", "notifications.test")
	if len(got) != 1 {
		t.Fatalf("expected 1 result from cache after NATS shutdown, got %d", len(got))
	}
	if got[0].SessionID != "ses_survive" {
		t.Fatalf("expected ses_survive after shutdown, got %s", got[0].SessionID)
	}
}

func coldRegistry(t *testing.T, conn *natsgo.Conn) (*Registry, natsgo.KeyValue) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("failed to get JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create KV bucket: %v", err)
	}
	roleKV, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("failed to create role KV bucket: %v", err)
	}
	roles, err := bus.WrapKeyValue(conn, roleKV)
	if err != nil {
		t.Fatalf("wrap the role KV bucket: %v", err)
	}
	still := clocktest.New(registryClockStart)
	r := &Registry{roleKV: roles, now: still.Now, timers: still, index: newSubjectIndex()}
	r.epochNow = func() time.Time { return r.now() }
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

type countingGets struct {
	natsgo.KeyValue
	gets int
}

func (kv *countingGets) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.gets++
	return kv.KeyValue.Get(key)
}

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

// If this test fails because it is brittle, delete it.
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
	if _, _, err := reg.SetRole("ses_lapsed", "m1", role, false); err != nil {
		t.Fatalf("seed the role claim: %v", err)
	}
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
	item, _, err := reg.SetRole(claimant, "m1", "reviewer", false)
	if err != nil {
		t.Fatalf("SetRole over undecodable records: %v", err)
	}
	if item.SessionID != claimant || item.Topics == nil || len(item.Topics) != 0 {
		t.Fatalf("SetRole answered %+v, want %s with an empty topic list", item, claimant)
	}
	if holder, err := reg.RoleHolder("reviewer"); err != nil || holder != claimant {
		t.Fatalf("reviewer's holder after SetRole = %q, %v; want %s", holder, err, claimant)
	}
	if entry, err := kv.Get(claimant); err != nil || string(entry.Value()) != undecodableInterestRecord {
		t.Fatalf("%s's record after SetRole = %v, %v; want it unchanged", claimant, entry, err)
	}
	if entry, err := kv.Get(previous); err != nil || string(entry.Value()) != undecodableInterestRecord {
		t.Fatalf("%s's record after SetRole = %v, %v; want it unchanged", previous, entry, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestUpsert_TransientGetErrorPropagatesAndDoesNotClobber(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{
		SessionID: "ses_atlas",
		MachineID: "m1",
		Dir:       "/workspace",
		Topics:    []string{"topic.agent", "topic.github.pr.>"},
	}, reg.now)

	cleanup()

	_, err := reg.Upsert(
		Interest{SessionID: "ses_atlas", MachineID: "m1", Dir: "/workspace"},
		[]string{"topic.agent"},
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

	putInterest(t, kv, Interest{
		SessionID: "ses_merge",
		MachineID: "m1",
		Dir:       "/workspace",
		Topics:    []string{"topic.a", "topic.b"},
	}, reg.now)

	result, err := reg.Upsert(Interest{SessionID: "ses_merge", MachineID: "m1"}, []string{"topic.c"})
	if err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	expected := []string{"topic.a", "topic.b", "topic.c"}
	if len(result.Topics) != 3 {
		t.Fatalf("expected 3 topics after merge, got %d: %v", len(result.Topics), result.Topics)
	}
	for i, want := range expected {
		if result.Topics[i] != want {
			t.Fatalf("topic[%d]: expected %s, got %s (full: %v)", i, want, result.Topics[i], result.Topics)
		}
	}

	if result.MachineID != "m1" {
		t.Fatalf("expected MachineID m1, got %s", result.MachineID)
	}
	if result.Dir != "/workspace" {
		t.Fatalf("expected Dir /workspace, got %s", result.Dir)
	}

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

type manualClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *manualClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func clockedRegistry(t *testing.T, clock *manualClock) (*Registry, natsgo.KeyValue) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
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

func interestRevision(t *testing.T, kv natsgo.KeyValue, sessionID string) uint64 {
	t.Helper()
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("get interest %s: %v", sessionID, err)
	}
	return entry.Revision()
}

func upsertOrFail(t *testing.T, reg *Registry, sessionID string, topics ...string) Interest {
	t.Helper()
	item, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work/" + sessionID}, topics)
	if err != nil {
		t.Fatalf("Upsert %s: %v", sessionID, err)
	}
	return item
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

	if _, err := reg.Remove(context.Background(), "ses_rm", []string{"topic.b"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}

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

// If this test fails because it is brittle, delete it.
func TestPlanInterestKeepsTheControllerLaneAHeartbeatOmits(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const (
		sessionID = "ses_controller"
		role      = "legion-acme-controller"
		lane      = "notifications.legion.acme.controller"
	)
	own := contracts.LegacyAgentSubject(sessionID)
	if _, _, err := reg.SetRole(sessionID, "m1", role, false); err != nil {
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

func TestUpsertPlannedKeepsAnUnsubscribeThatOutranItsPlan(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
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

	plan, err := reg.PlanInterest(ctx, sessionID, []string{own})
	if err != nil {
		t.Fatalf("plan the heartbeat: %v", err)
	}
	if !slices.Contains(plan.Topics, followed) {
		t.Fatalf("planned topics %v, want the issue topic the row holds", plan.Topics)
	}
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
			_, _, err := reg.SetRole("ses_stale", "m1", "reviewer", false)
			return []string{"notifications.agent.ses_stale", "notifications.dispatch.issue.KEY-1.>", "notifications.role.reviewer", "topic.gone"}, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			reg, kv := coldRegistry(t, conn)
			putInterest(t, kv, Interest{SessionID: "ses_stale", MachineID: "m1", Topics: stale}, reg.now)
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

	registerBeforeClaim(t, reg, "ses_role_a", "m1")
	got, _, err := reg.SetRole("ses_role_a", "m1", "legion-controller", false)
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

	registerBeforeClaim(t, reg, "ses_new", "m2")
	got, _, err := reg.SetRole("ses_new", "m2", "legion-controller", false)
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

func TestListReturnsInterestsInSessionOrder(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	for _, id := range []string{"ses_charlie", "ses_alpha", "ses_bravo"} {
		if _, err := reg.Upsert(Interest{SessionID: id, MachineID: "test-machine", Dir: "/test"},
			[]string{"notifications.test.>"}); err != nil {
			t.Fatal(err)
		}
	}
	items := testwait.Until(t, "three interests in the registry", func() ([]Interest, bool) {
		items, err := reg.List()
		return items, err == nil && len(items) == 3
	})
	got := []string{items[0].SessionID, items[1].SessionID, items[2].SessionID}
	if want := []string{"ses_alpha", "ses_bravo", "ses_charlie"}; !slices.Equal(got, want) {
		t.Fatalf("listed sessions = %v, want %v", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestSetRole_Idempotent(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_same", MachineID: "m1", Topics: []string{"notifications.role.legion-controller"}}, reg.now)
	if _, err := reg.roleKV.Put("legion-controller", []byte("ses_same")); err != nil {
		t.Fatalf("failed to seed role bucket: %v", err)
	}

	got, _, err := reg.SetRole("ses_same", "m1", "legion-controller", false)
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

// If this test fails because it is brittle, delete it.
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

	registerBeforeClaim(t, reg, "ses_fresh", "m1")
	got, _, err := reg.SetRole("ses_fresh", "m1", "legion-controller", false)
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

func TestInterestReaper(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, kv := coldRegistry(t, conn)
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	reg.now = clocktest.New(start).Now

	tenMinutesAgo := start.Add(-10 * time.Minute).UnixMilli()
	putInterest(t, kv, Interest{SessionID: "ses_alive", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: tenMinutesAgo}, reg.now)
	putInterest(t, kv, Interest{SessionID: "ses_dead", MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: tenMinutesAgo}, reg.now)

	if _, err := reg.Get(context.Background(), "ses_alive"); err != nil {
		t.Fatalf("Get ses_alive failed: %v", err)
	}
	if _, err := reg.Get(context.Background(), "ses_dead"); err != nil {
		t.Fatalf("Get ses_dead failed: %v", err)
	}

	sweep, err := reg.Reap(t.Context(), func(sessionID string) (bool, error) {
		return sessionID == "ses_alive", nil
	}, interestLastWrite(reg), 0)
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want one delete", sweep)
	}

	if _, err := kv.Get("ses_alive"); err != nil {
		t.Fatalf("ses_alive should still exist: %v", err)
	}

	if _, err := kv.Get("ses_dead"); err != natsgo.ErrKeyNotFound {
		t.Fatalf("ses_dead should be deleted, got err: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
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
	registerBeforeClaim(t, reg, sessionID, "example-host")
	if _, _, err := reg.SetRole(sessionID, "example-host", role, false); err != nil {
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
	if _, _, err := registry.SetRole("ses_lapsed", "example-host", role, false); err != nil {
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
	if _, _, err := registry.SetRole("ses_lapsed", "example-host", role, false); err != nil {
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

	rows := map[string]time.Duration{
		"ses_14m": 14 * time.Minute,
		"ses_15m": 15 * time.Minute,
		"ses_16m": 16 * time.Minute,
	}
	for sid, age := range rows {
		putInterest(t, kv, Interest{SessionID: sid, MachineID: "m1", Topics: []string{"notifications.>"}, UpdatedAt: fixed.Add(-age).UnixMilli()}, reg.now)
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

func TestAPausedSessionKeepsItsInterestThroughTheReapGrace(t *testing.T) {
	t.Parallel()
	const sessionTTL = 5 * time.Minute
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

func TestPing_ClosedConnReturnsError(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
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

func TestWaitForCacheReady_PrePopulatedKVIsVisibleAfterReady(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg1, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}
	if err := reg1.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("first WaitForCacheReady: %v", err)
	}
	if _, err := reg1.Upsert(Interest{SessionID: "ses_pre", MachineID: "m1"}, []string{"topic.pre"}); err != nil {
		t.Fatalf("pre-populate Upsert failed: %v", err)
	}

	reg2, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	if err := reg2.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("second WaitForCacheReady: %v", err)
	}

	got := reg2.Match("m1", "topic.pre")
	if len(got) != 1 || got[0].SessionID != "ses_pre" {
		t.Fatalf("expected pre-populated entry visible after WaitForCacheReady; got %v", got)
	}
}

// If this test fails because it is brittle, delete it.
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

func TestRemoveAllLeavesARowWithNoTopicsThatRoutesNothing(t *testing.T) {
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

	assertInterestTopicsForSession(t, reg, sessionID)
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

// If this test fails because it is brittle, delete it.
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

	registerBeforeClaim(t, reg, newSession, "example-host")
	useKV(t, reg, &failingKeyValue{
		KeyValue:     kv,
		failUpdateAt: 1,
		err:          errors.New("injected interest write failure"),
	})
	if _, _, err := reg.SetRole(newSession, "example-host", role, false); err == nil {
		t.Fatal("SetRole must return the failed interest upsert")
	}

	assertRoleHolder(t, reg, role, oldSession)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	assertInterestTopicsForSession(t, reg, newSession)
}

// If this test fails because it is brittle, delete it.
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
	if _, _, err := reg.SetRole(newSession, "example-host", role, false); err == nil {
		t.Fatal("SetRole must return the failed role update")
	}

	assertRoleHolder(t, reg, role, oldSession)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	assertInterestMissing(t, reg, newSession)
}

// If this test fails because it is brittle, delete it.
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
	if _, _, err := reg.SetRole(sessionID, "example-host", role, true); err == nil {
		t.Fatal("SetRole must return the failed role write")
	}

	assertRoleHolder(t, reg, role, "")
	assertInterestMissing(t, reg, sessionID)
}

// If this test fails because it is brittle, delete it.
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

	useKV(t, reg, &failingKeyValue{
		KeyValue:     kv,
		failUpdateAt: 1,
		err:          errors.New("injected old-holder cleanup failure"),
	})
	if _, _, err := reg.SetRole(newSession, "example-host", role, false); err != nil {
		t.Fatalf("SetRole returned %v after its claim landed, want success", err)
	}

	assertRoleHolder(t, reg, role, newSession)
	assertInterestMissing(t, reg, newSession)
	assertInterestTopicsForSession(t, reg, oldSession, roleTopic, "notifications.slack.>")
	logtest.AwaitLogged(t, logs, "the WARN line for the old holder's failed cleanup",
		"level=WARN", "role=legion-controller", "old_session_id=ses_old", "new_session_id=ses_new")
	t.Logf("old-holder cleanup warning: %s", strings.TrimSpace(logs.String()))
}

// If this test fails because it is brittle, delete it.
func TestWatcherEvictsMalformedValue(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	logs, logger := ownLogs()
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithLogger(logger))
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

func ownLogs() (*lockedBuffer, *slog.Logger) {
	logs := &lockedBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, nil))
}

type lockedBuffer = logtest.Buffer

// If this test fails because it is brittle, delete it.
func TestSetRoleConcurrentHardClaimsOfOneRoleAllLand(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	reg.epochNow = time.Now
	const (
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
		claimants  = 24
		idTemplate = "ses_claimant_%02d"
	)
	for i := range claimants {
		registerBeforeClaim(t, reg, fmt.Sprintf(idTemplate, i), "example-host")
	}
	errs := make([]error, claimants)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range claimants {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, errs[i] = reg.SetRole(fmt.Sprintf(idTemplate, i), "example-host", role, false)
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

func TestSetRoleSoft_TakesUnheldAndSupersedableRolesAndRefusesItsOwnHolderUnlessListed(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "sre"

	registerBeforeClaim(t, reg, "ses_first", "m1")
	registerBeforeClaim(t, reg, "ses_resumed", "m1")
	if _, _, err := reg.SetRole("ses_first", "m1", role, true); err != nil {
		t.Fatalf("soft claim of unheld role: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	_, _, err := reg.SetRole("ses_first", "m1", role, true)
	var held *ErrRoleHeld
	if !errors.As(err, &held) || held.Role != role || held.Holder != "ses_first" {
		t.Fatalf("soft re-assert under the holder's own session id = %+v, %v; want *ErrRoleHeld naming ses_first", held, err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	passHolderEpoch(t, reg, role)
	if _, _, err := reg.SetRole("ses_first", "m1", role, true, "ses_first"); err != nil {
		t.Fatalf("soft re-assert of own role the caller listed: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_first")

	passHolderEpoch(t, reg, role)
	if _, _, err := reg.SetRole("ses_resumed", "m1", role, true, "ses_first"); err != nil {
		t.Fatalf("soft claim over supersedable holder: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_resumed")
	assertInterestTopicsForSession(t, reg, "ses_resumed", "notifications.role.sre")
}

// If this test fails because it is brittle, delete it.
func TestSetRoleSoft_RefusesLiveHolderAndLeavesClaimUntouched(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "sre"
	if _, _, err := reg.SetRole("ses_live", "m1", role, false); err != nil {
		t.Fatalf("seed holder: %v", err)
	}

	_, _, err := reg.SetRole("ses_stale_transcript", "m1", role, true)
	var held *ErrRoleHeld
	if !errors.As(err, &held) {
		t.Fatalf("expected *ErrRoleHeld, got %v", err)
	}
	if held.Role != role || held.Holder != "ses_live" {
		t.Fatalf("ErrRoleHeld = %+v, want role=%s holder=ses_live", held, role)
	}
	assertRoleHolder(t, reg, role, "ses_live")
	if _, err := reg.Get(context.Background(), "ses_stale_transcript"); err == nil {
		t.Fatal("refused soft claim left an interest row behind")
	}

	passHolderEpoch(t, reg, role)
	if _, _, err := reg.SetRole("ses_stale_transcript", "m1", role, false); err != nil {
		t.Fatalf("hard claim after refusal: %v", err)
	}
	assertRoleHolder(t, reg, role, "ses_stale_transcript")
}

func TestSetRoleOldHolderCleanupDoesNotDeleteNewerClaim(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const role = "release-captain"
	if _, _, err := reg.SetRole("ses_a", "m1", role, false); err != nil {
		t.Fatalf("seed A: %v", err)
	}

	racing := &afterRoleWriteKeyValue{KeyValue: reg.roleKV.Legacy()}
	reg.roleKV = withTwin(racing, reg.roleKV)
	racing.after = func() {
		racing.after = nil
		passHolderEpoch(t, reg, role)
		if _, _, err := reg.SetRole("ses_a", "m1", role, false); err != nil {
			t.Fatalf("A re-claim during B's claim: %v", err)
		}
	}
	passHolderEpoch(t, reg, role)
	if _, _, err := reg.SetRole("ses_b", "m1", role, false); err != nil {
		t.Fatalf("B claim: %v", err)
	}

	assertRoleHolder(t, reg, role, "ses_a")
}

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

	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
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

func (kv *racingDeleteKeyValue) DeleteWithHeader(_ context.Context, key string, revision uint64, _ natsgo.Header) error {
	return kv.Delete(key, natsgo.LastRevision(revision))
}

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

func (kv *interleavingWriteKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	return kv.wrote(kv.KeyValue.Update(key, value, last))
}

// If this test fails because it is brittle, delete it.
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
	if deleted, err := reg.deleteInterestAt(context.Background(), sessionID, entry.Revision(), kvchunk.Layout{}, nil); err != nil || !deleted {
		t.Fatalf("delete the interest at revision %d = %t, %v; want it deleted", entry.Revision(), deleted, err)
	}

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

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestTheRegistryClockStampsWhatItRecords(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	at := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(func() time.Time { return at }))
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
	if _, _, err := reg.SetRole("ses_clock", "m1", "clock-role", false); err != nil {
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

func TestRewatchOntoARecreatedBucketRefillsTheCache(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	kvwatchtest.AwaitFollowing(t, "the registry's first read of the interest bucket to complete", reg.watcher)
	reg.watcher.End(testwait.Context(t))
	held := &holdingCache{Cache: interestCache{reg}}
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

// If this test fails because it is brittle, delete it.
func TestARewatchThatCannotOpenTheRoleBucketMovesNothing(t *testing.T) {
	t.Parallel()
	first, closeFirst := connectNATS(t)
	defer closeFirst()
	reg, err := openOnScanClock(t, t.Context(), first, WithReplicas(1))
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

// If this test fails because it is brittle, delete it.
func TestARewatchWhoseInterestWatcherCannotMoveMovesNothing(t *testing.T) {
	t.Parallel()
	first, closeFirst := connectNATS(t)
	defer closeFirst()
	reg, err := openOnScanClock(t, t.Context(), first, WithReplicas(1))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, err := reg.SetRole("ses_role_holder", "m1", "reviewer", false); err != nil {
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

// If this test fails because it is brittle, delete it.
func TestOpeningTheRegistryReadsEveryRoleRevisionWithoutAGetPerKey(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	const claims = 64
	clock := clocktest.New(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC))
	want := map[string]uint64{}
	for i := range claims + 1 {
		role := fmt.Sprintf("role-%03d", i)
		revision := putRoleClaim(t, rawRoles, role, fmt.Sprintf("ses_%03d", i), clock.Now)
		want[role] = revision
	}
	deleted := fmt.Sprintf("role-%03d", claims)
	if err := rawRoles.Delete(deleted); err != nil {
		t.Fatalf("delete %s: %v", deleted, err)
	}
	delete(want, deleted)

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

	registry, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clock.Now))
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

func pending(t *testing.T, sub *natsgo.Subscription) int {
	t.Helper()
	count, _, err := sub.Pending()
	if err != nil {
		t.Fatalf("pending on %s: %v", sub.Subject, err)
	}
	return count
}

const stagedAhead = 24 * time.Hour

func putRoleClaim(t *testing.T, kv natsgo.KeyValue, role, holder string, now func() time.Time) uint64 {
	t.Helper()
	revision, err := putRoleClaimOffTest(kv, role, holder, now)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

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

// If this test fails because it is brittle, delete it.
func TestOpeningTheRegistryLogsHowManyRoleClaimsItRestored(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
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
	if _, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithLogger(logger), WithClock(clock.Now)); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	want := fmt.Sprintf(`msg="restored role claims" restored=%d delete_markers=%d`, claims, markers)
	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("the restart logged no line saying how much of the role bucket it read.\nwant: %s\ngot:\n%s", want, got)
	}
}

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

// If this test fails because it is brittle, delete it.
func TestARoleRevisionScanThatEndsEarlyIsAnErrorNotAShortSnapshot(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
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

type stopSignalledWatcher struct {
	jetstream.KeyWatcher

	kv stopSignalledKV
}

func (w stopSignalledWatcher) Stop() error {
	w.kv.once.Do(func() { close(w.kv.stopped) })
	return w.KeyWatcher.Stop()
}
