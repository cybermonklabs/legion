package store

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	sharedHolder = "ses_shared_renewal"
	sharedRole   = "shared-renewal-role"
	sharedWindow = contracts.SessionLiveWindow

	sharedRequestWait = 5 * time.Second
)

var errSharedRenewalCause = errors.New("the interest bucket did not answer the registration")

func createListenerState(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.ListenerStateBucket, History: 1, TTL: topology.ListenerStateMaxAge,
		Storage: natsgo.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("create the listener state bucket: %v", err)
	}
	return kv
}

func openPod(t *testing.T, clock *clocktest.Fake, machineID string, logs *logtest.Buffer) *Registry {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	return openPodOn(t, conn, clock, machineID, logs)
}

func openPodOn(t *testing.T, conn *natsgo.Conn, clock *clocktest.Fake, machineID string, logs *logtest.Buffer, more ...OpenOption) *Registry {
	t.Helper()
	options := append([]OpenOption{WithClock(clock.Now)}, more...)
	if machineID != "" {
		options = append(options, WithSharedRenewalFailures(bus.ListenerDurable(machineID), sharedWindow))
	}
	if logs != nil {
		options = append(options, WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	}
	return openRegistry(t, conn, options...)
}

func sharedFailure(t *testing.T, reg *Registry, role, sessionID string) (RenewalFailure, bool) {
	t.Helper()
	failure, failed, err := reg.RenewalFailedFor(testwait.Context(t), role, sessionID, sharedWindow)
	if err != nil {
		t.Fatalf("RenewalFailedFor(%s, %s): %v", role, sessionID, err)
	}
	return failure, failed
}

func awaitSharedFailure(t *testing.T, reg *Registry, role, sessionID string) RenewalFailure {
	t.Helper()
	return testwait.Until(t, "the pod to read the failure another pod of its machine recorded", func() (RenewalFailure, bool) {
		return sharedFailure(t, reg, role, sessionID)
	})
}

func TestEveryPodOfAMachineReadsTheRenewalFailureOneOfThemRecorded(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(registryClockStart)
	a := openPod(t, clock, "m1", nil)
	createListenerState(t, a.roleKV.Conn())
	b := openPod(t, clock, "m1", nil)
	otherMachine := openPod(t, clock, "m2", nil)
	unshared := openPod(t, clock, "", nil)

	if failure, failed := sharedFailure(t, b, sharedRole, sharedHolder); failed {
		t.Fatalf("before any pod recorded a failure, pod B reads %+v", failure)
	}
	recorded := clock.Now()
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	own := requireRenewalFailure(t, a, sharedRole, sharedHolder, recorded, errSharedRenewalCause)

	read := awaitSharedFailure(t, b, sharedRole, sharedHolder)
	if !read.At.Equal(recorded) || read.Err.Error() != own.Err.Error() {
		t.Fatalf("pod B reads the failure as at %s, %q; want pod A's record at %s, %q", read.At, read.Err, recorded, own.Err)
	}
	if failure, failed := b.RenewalFailedWithin(sharedRole, sharedHolder, sharedWindow); failed {
		t.Fatalf("pod B's own record holds %+v: it recorded no failure, so its answer must come from the machine's shared record", failure)
	}
	for _, other := range []struct {
		reg             *Registry
		role, sessionID string
		why             string
	}{
		{b, sharedRole, "ses_another_holder", "another session"},
		{b, "another-role", sharedHolder, "another role"},
		{otherMachine, sharedRole, sharedHolder, "a pod of another machine"},
		{unshared, sharedRole, sharedHolder, "a registry opened without WithSharedRenewalFailures"},
	} {
		if failure, failed := sharedFailure(t, other.reg, other.role, other.sessionID); failed {
			t.Errorf("%s reads %s's failure for %s as %+v, want none", other.why, other.role, other.sessionID, failure)
		}
	}

	clock.Set(recorded.Add(sharedWindow - time.Millisecond))
	if _, failed := sharedFailure(t, b, sharedRole, sharedHolder); !failed {
		t.Fatalf("pod B reads no failure %s after it was recorded, inside the %s window", sharedWindow-time.Millisecond, sharedWindow)
	}
	clock.Set(recorded.Add(sharedWindow))
	for name, reg := range map[string]*Registry{"pod A": a, "pod B": b} {
		if failure, failed := sharedFailure(t, reg, sharedRole, sharedHolder); failed {
			t.Errorf("%s reads %+v one whole window after it was recorded, want none", name, failure)
		}
	}
}

func TestASharedRenewalFailureReadThatFailsIsAnError(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(registryClockStart)
	missing := openPod(t, clock, "m1", nil)
	if failure, failed, err := missing.RenewalFailedFor(testwait.Context(t), sharedRole, sharedHolder, sharedWindow); err == nil || failed {
		t.Fatalf("with no %s bucket the read answers %+v, %v, %v; want the error", bus.ListenerStateBucket, failure, failed, err)
	} else {
		t.Logf("with no bucket the read answers: %v", err)
	}

	kv := createListenerState(t, missing.roleKV.Conn())
	a := openPod(t, clock, "m1", nil)
	b := openPod(t, clock, "m1", nil)
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	awaitSharedFailure(t, b, sharedRole, sharedHolder)
	key := bus.ListenerRenewalFailurePrefix(bus.ListenerDurable("m1")) + RenewalFailureDigest(sharedRole, sharedHolder)

	if _, err := kv.Put(key, []byte("{not json")); err != nil {
		t.Fatalf("put an undecodable record: %v", err)
	}
	if failure, failed, err := b.RenewalFailedFor(testwait.Context(t), sharedRole, sharedHolder, sharedWindow); err == nil || failed {
		t.Fatalf("an undecodable record answers %+v, %v, %v; want the error", failure, failed, err)
	}

	foreign, err := json.Marshal(sharedRenewalRecord{Role: "another-role", SessionID: sharedHolder, At: clock.Now().UnixMilli(), Error: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(key, foreign); err != nil {
		t.Fatalf("put another role's record under the key: %v", err)
	}
	if failure, failed := sharedFailure(t, b, sharedRole, sharedHolder); failed {
		t.Fatalf("a record of another role under the key answers %+v, want none", failure)
	}

	js, err := missing.roleKV.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the listener state bucket: %v", err)
	}
	if failure, failed, err := b.RenewalFailedFor(testwait.Context(t), sharedRole, sharedHolder, sharedWindow); err == nil || failed {
		t.Fatalf("after the bucket was deleted the read answers %+v, %v, %v; want the error", failure, failed, err)
	} else {
		t.Logf("after the bucket was deleted the read answers: %v", err)
	}
	if failure, failed, err := a.RenewalFailedFor(testwait.Context(t), sharedRole, sharedHolder, sharedWindow); err != nil || !failed {
		t.Fatalf("pod A answers %+v, %v, %v; want its own record, read before the bucket", failure, failed, err)
	}
}

func TestAPodWritesAFailureAgainAfterAWriteThatFailed(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(registryClockStart)
	logs := &logtest.Buffer{}
	a := openPod(t, clock, "m1", logs)
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	testwait.Until(t, "pod A to log that it could not share the failure", func() (string, bool) {
		text := logs.String()
		return text, strings.Contains(text, "not shared with the machine's other pods")
	})

	createListenerState(t, a.roleKV.Conn())
	b := openPod(t, clock, "m1", nil)
	awaitSharedFailure(t, b, sharedRole, sharedHolder)
	testwait.Until(t, "pod A to log that it shares its failures again", func() (string, bool) {
		text := logs.String()
		return text, strings.Contains(text, "shared with the machine's other pods again")
	})
}

func TestASharedRecordFollowsThePodToTheConnectionItMovedTo(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(registryClockStart)
	a := openPod(t, clock, "m1", nil)
	createListenerState(t, a.roleKV.Conn())
	first, closeFirst := connectNATS(t)
	b := openPodOn(t, first, clock, "m1", nil)
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	awaitSharedFailure(t, b, sharedRole, sharedHolder)

	second, closeSecond := connectNATS(t)
	t.Cleanup(closeSecond)
	if err := b.Rewatch(testwait.Context(t), second); err != nil {
		t.Fatalf("move pod B's registry to a new connection: %v", err)
	}
	closeFirst()
	if failure, failed, err := b.RenewalFailedFor(testwait.Context(t), sharedRole, sharedHolder, sharedWindow); err != nil || !failed {
		t.Fatalf("after pod B moved to a new connection and closed the first, its read answers %+v, %v, %v; want pod A's failure", failure, failed, err)
	}

	b.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{"moved-role"}, nil)
	awaitSharedFailure(t, a, "moved-role", sharedHolder)
}

func TestAPodWhoseGrantRefusesTheSharedRecordAnswersFromItsOwn(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	keys := "$KV." + bus.ListenerStateBucket + ".renewal.>"
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.DIRECT.GET.KV_"+bus.ListenerStateBucket+"."+keys, keys)
	admin := bustest.HeldClient(t, uri)
	t.Cleanup(func() { bustest.Close(t, admin) })
	createListenerState(t, bustest.Fixture(admin.Connection()))
	denied := func() *natsgo.Conn {
		client := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
		t.Cleanup(func() { bustest.Close(t, client) })
		return bustest.Fixture(client.Connection())
	}
	clock := clocktest.New(registryClockStart)
	aLogs, bLogs := &logtest.Buffer{}, &logtest.Buffer{}
	a := openPodOn(t, denied(), clock, "m1", aLogs, WithRequestWait(sharedRequestWait))
	b := openPodOn(t, denied(), clock, "m1", bLogs, WithRequestWait(sharedRequestWait))

	recorded := clock.Now()
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	if failure, failed := sharedFailure(t, a, sharedRole, sharedHolder); !failed || !failure.At.Equal(recorded) {
		t.Fatalf("pod A answers %+v (%v), want its own record at %s", failure, failed, recorded)
	}
	timedRead := func(why string) time.Duration {
		t.Helper()
		start := time.Now()
		if failure, failed := sharedFailure(t, b, sharedRole, sharedHolder); failed {
			t.Fatalf("pod B, refused the shared record, answers %+v %s, want its own record, which holds none", failure, why)
		}
		return time.Since(start)
	}
	if took := timedRead("at its first read"); took < sharedRequestWait/2 {
		t.Fatalf("pod B's first refused read took %s; a refusal is known only once the %s request wait ends, so the read reached no server", took, sharedRequestWait)
	}
	if took := timedRead("inside the hold"); took >= sharedRequestWait/2 {
		t.Fatalf("pod B's read right after a refused one took %s, want an answer from its own record without a read", took)
	}
	clock.Advance(sharedRenewalDeniedHold)
	if took := timedRead("once the hold ended"); took < sharedRequestWait/2 {
		t.Fatalf("pod B's read %s after a refused one took %s; want a read of the server again", sharedRenewalDeniedHold, took)
	}
	const notGranted = "listener renewal failure records are not granted"
	if got := strings.Count(bLogs.String(), notGranted); got != 1 {
		t.Fatalf("pod B logged %q %d times over two refused reads and one held, want once:\n%s", notGranted, got, bLogs.String())
	}
	testwait.Until(t, "pod A to log that the refused write did not share the failure", func() (string, bool) {
		text := aLogs.String()
		return text, strings.Contains(text, "not shared with the machine's other pods")
	})
}

func TestALateWriteOfAnOlderFailureLeavesTheNewerOneEveryPodReads(t *testing.T) {
	sharedRenewalRetryFirst, sharedRenewalRetryMost = time.Hour, time.Hour
	t.Cleanup(func() { sharedRenewalRetryFirst, sharedRenewalRetryMost = time.Second, 30*time.Second })
	clock := clocktest.New(registryClockStart)
	logs := &logtest.Buffer{}
	a := openPod(t, clock, "m1", logs)
	older := clock.Now()
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	testwait.Until(t, "pod A to log that its write failed", func() (string, bool) {
		text := logs.String()
		return text, strings.Contains(text, "not shared with the machine's other pods")
	})

	createListenerState(t, a.roleKV.Conn())
	b, c := openPod(t, clock, "m1", nil), openPod(t, clock, "m1", nil)
	clock.Advance(10 * time.Second)
	newer := clock.Now()
	b.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	testwait.Until(t, "pod C to read pod B's newer failure", func() (time.Time, bool) {
		failure, failed := sharedFailure(t, c, sharedRole, sharedHolder)
		return failure.At, failed && failure.At.Equal(newer)
	})
	if strings.Contains(logs.String(), "shared with the machine's other pods again") {
		t.Fatalf("pod A's older failure was written before pod B's newer one, so the case did not order the writes:\n%s", logs.String())
	}
	a.sharedFailures.share(renewalFailureKey{role: sharedRole, sessionID: sharedHolder})
	testwait.Until(t, "pod A's write of its older failure to land after pod B's", func() (string, bool) {
		text := logs.String()
		return text, strings.Contains(text, "shared with the machine's other pods again")
	})

	clock.Set(older.Add(sharedWindow + time.Millisecond))
	if failure, failed := sharedFailure(t, c, sharedRole, sharedHolder); !failed || !failure.At.Equal(newer) {
		t.Fatalf("one window after pod A's older failure pod C reads %+v (%v), want pod B's newer failure at %s, which pod B still refuses on", failure, failed, newer)
	}
}

func TestAFlushThatWritesNothingLogsNoRecovery(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	s := &sharedRenewalFailures{
		recorded: func(renewalFailureKey) (RenewalFailure, bool) { return RenewalFailure{}, false },
		log:      slog.New(slog.NewJSONHandler(logs, nil)),
		pending:  map[renewalFailureKey]struct{}{{role: sharedRole, sessionID: sharedHolder}: {}},
		unshared: true,
	}
	if !s.flush(t.Context()) {
		t.Fatal("a flush of a key the pod no longer holds asks for a retry, want none")
	}
	if !s.unshared || strings.Contains(logs.String(), "again") {
		t.Fatalf("a flush that wrote nothing cleared the unshared state (%v) or logged a recovery:\n%s", !s.unshared, logs.String())
	}
}

func TestAPodWritesAgainAFailureItHoldsBeforeTheBucketRemovesIt(t *testing.T) {
	sharedRenewalRefresh = 100 * time.Millisecond
	t.Cleanup(func() { sharedRenewalRefresh = topology.ListenerStateMaxAge / 2 })
	clock := clocktest.New(registryClockStart)
	a := openPod(t, clock, "m1", nil)
	kv := createListenerState(t, a.roleKV.Conn())
	b := openPod(t, clock, "m1", nil)
	a.RecordRenewalFailures(sharedHolder, errSharedRenewalCause, []string{sharedRole}, nil)
	awaitSharedFailure(t, b, sharedRole, sharedHolder)

	if err := kv.Delete(bus.ListenerRenewalFailurePrefix(bus.ListenerDurable("m1")) + RenewalFailureDigest(sharedRole, sharedHolder)); err != nil {
		t.Fatalf("remove the record as the bucket's age would: %v", err)
	}
	awaitSharedFailure(t, b, sharedRole, sharedHolder)

	clock.Advance(sharedWindow)
	testwait.Until(t, "pod A's refresh to drop its failure once it is one window old, with no reaper and no guard read", func() (bool, bool) {
		_, held := a.renewalFailures.get(renewalFailureKey{role: sharedRole, sessionID: sharedHolder})
		return held, !held
	})
}
