//go:build natslive

package envoyload

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The raise_partition ladder on a three-server cluster running fanoutproto, on each arm at 2
// partitions, climbed unbroken with rungs of 7 seconds measured over their last 5 and a Batch of 32.
// A base topic stands for the ten-times load: ten sources a second, each one copy to partition 0's
// first session and three to partition 1's sessions, so the offered per-partition rate o is two
// copies a source and partition 0's own rate one. A second topic reaches partition 0's two
// sessions alone. With no delay and a ceiling of 3 rungs, the ladder adds sources only on the
// second topic, each of whose eligible recipients is a session of partition 0, no other partition
// stores a copy of one, the recorded o is rung 0's copies over both partitions by the count and
// that rate times rung 0's mean stored copy size, each later rung offers partition 0 within 5% of
// o × 1.25^k, and the ladder ends with ceiling; each rung carries its window's sender latency, the
// answer times of the publishes answered in it, and fan-out's three streams as their leaders
// answered STREAM.INFO after its window's end and before the next window's start, ENVOY_MAILBOXES
// holding more messages at each than at the one before; and the hot recipient of the whole climb,
// read as a step reads its steady window's, and of each rung is the session the test offered the
// most copies there, the lower id where sessions tie. With fanoutproto's proxies adding 2
// seconds from rung 2 on, partition 0 stores under 90% of its offered copies there, the ladder
// ends after rung 2 with behind, and a drain its bound ends owes the backlog, none lost, which
// fails the whole ladder. With the proxies holding back every copy fanoutproto writes from just
// before rung 1's end until rung 2's window has begun, rung 1 keeps up, copies of sources rung 1
// offered are stored in rung 2's window, and that window stores more copies of partition 0 than it
// offered. With the ladder's publishes capped below its added rate, rung 1 reads driver-limited,
// stored against what it offered, and the ladder ends with driver_limited, not behind.
func TestTheRaisedPartitionLadderRaisesOnlyItsPartitionAndStopsWhereItsOwnerFallsBehind(t *testing.T) {
	for _, layout := range []string{NativeLayoutScan, NativeLayoutRouter} {
		t.Run(layout, func(t *testing.T) { marginLadderRows(t, NativeSetup{Layout: layout, Partitions: 2}) })
	}
}

// The ladder test's rungs and load: each rung's span and measured window, the replicas' Batch,
// the base load's interval, the delay that leaves partition 0's owner behind, and how long after
// rung 2's start the proxies release the copies they held back across rung 1's end: past rung 2's
// 2-second first part, and under the JetStream client's 5-second publish timeout, so that each
// held copy is stored once released. The backlog row holds copies back rather than delaying the
// link, since a one-way delay past the owner's pull wait, at most a checkpoint interval of a
// second, leaves deliveries on pulls the owner gave up, which its durable sends again only after
// its 30-second AckWait, past the window. marginTestBusiest is the busiest second the ladders'
// open loop is bounded from, at least the most sources a second rung 4 adds, about 19.
const (
	marginTestRung        = 7 * time.Second
	marginTestWindow      = 5 * time.Second
	marginTestBatch       = 32
	marginTestBaseEach    = 100 * time.Millisecond
	marginTestDelay       = 2 * time.Second
	marginTestBacklogHold = 2500 * time.Millisecond
	marginTestBusiest     = 20
)

// marginTestCopies is the copies a source of each of the test's two topics gives each partition, as
// the test lays out their followers.
var marginTestCopies = map[string]map[uint32]int{
	"notifications.team.margin-base": {0: 1, 1: 3},
	"notifications.team.margin-zero": {0: 2},
}

// marginLadderRows runs the ladder rows on a cluster of setup's arm.
func marginLadderRows(t *testing.T, setup NativeSetup) {
	ctx := testwait.Context(t)
	const base, zero = "notifications.team.margin-base", "notifications.team.margin-zero"
	byPartition := map[uint32][]string{}
	for i := 0; len(byPartition[0]) < 2 || len(byPartition[1]) < 3; i++ {
		sid := fmt.Sprintf("ses_margin_%d", i)
		if p := native.FanoutPartition(sid, setup.Partitions); len(byPartition[p]) < 2+int(p) {
			byPartition[p] = append(byPartition[p], sid)
		}
	}
	follows := map[string][]string{byPartition[0][0]: {base, zero}, byPartition[0][1]: {zero}}
	for _, sid := range byPartition[1] {
		follows[sid] = []string{base}
	}
	sessions := map[string]testnats.CatchupUser{}
	var users []nativeaccounts.Session
	for _, sid := range slices.Sorted(maps.Keys(follows)) {
		seed, public := testnats.User(t)
		sessions[sid] = testnats.CatchupUser{Seed: seed, Public: public}
		users = append(users, nativeaccounts.Session{ID: sid, NKey: public})
	}
	durables := []string{router.Durable()}
	if setup.Layout == NativeLayoutScan {
		durables = nil
		for p := range setup.Partitions {
			durables = append(durables, scan.Durable(p))
		}
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: setup.Partitions, Sessions: users})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(ctx, operators.Conn, setup, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	// fanoutproto dials each server through a proxy of the rig's, which delays it on demand; it is
	// the one replica, so it owns partition 0.
	var proxies []*testnats.Proxy
	var urls []string
	for _, server := range rig.URLs() {
		proxy := testnats.StartProxy(t, server)
		proxies, urls = append(proxies, proxy), append(urls, proxy.URL())
	}
	delay := func(rtt time.Duration) {
		for _, proxy := range proxies {
			proxy.SetLatency(rtt)
		}
	}
	startFanoutProto(t, rig, setup, urls, fanoutBatchSetting+"="+strconv.Itoa(marginTestBatch))
	ledger := newNativeLedger(map[string][]string{})
	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live: func(sid, ctx string) (*nats.Conn, error) {
			prefix, err := native.SessionReplyPrefix(sid, ctx)
			if err != nil {
				return nil, err
			}
			return rig.Connect(t, 2, sessions[sid], nats.CustomInboxPrefix(prefix)), nil
		},
		Stores: operators.Conn, Project: nativeTestProject,
	})
	if err != nil {
		t.Fatalf("the native operations: %v", err)
	}
	driver, err := NewNativeSessions(NativeSessionsConfig{Ops: ops, Seed: 20903, Registered: ledger.Registered, Retired: ledger.Retired})
	if err != nil {
		t.Fatalf("the native driver: %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	for _, sid := range slices.Sorted(maps.Keys(follows)) {
		if err := driver.StartSession(ctx, SessionSpec{ID: sid, Topics: follows[sid], Policy: AnswerPolicy{DoneShare: 1}}); err != nil {
			t.Fatalf("start %s: %v", sid, err)
		}
	}

	// notifications is the publication log, as a run's is (OfferedTracker): every message
	// ENVOY_NOTIFICATIONS stored, at the time the stream stored it, which a publish's answer trails
	// by its round trip. logSince is the log after sequence mark, drained through the last message
	// the stream's leader holds.
	notifications := NewOfferedTracker()
	if err := notifications.ObserveStream(ctx, operators.JetStream(bus.Stream), bus.Stream); err != nil {
		t.Fatal(err)
	}
	logSince := func(mark uint64) ([]StoredMessage, error) {
		var info struct {
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		}
		if err := nativeAPI(ctx, operators.Conn(bus.Stream), "$JS.API.STREAM.INFO."+bus.Stream, nil, &info); err != nil {
			return nil, err
		}
		if err := notifications.DrainTo(ctx, info.State.LastSeq); err != nil {
			return nil, err
		}
		return notifications.StoredAfter(mark), nil
	}
	storedSince := func(t *testing.T, mark uint64) []StoredMessage {
		t.Helper()
		log, err := logSince(mark)
		if err != nil {
			t.Fatal(err)
		}
		return log
	}
	marked := func(t *testing.T) uint64 {
		t.Helper()
		log := storedSince(t, 0)
		if len(log) == 0 {
			return 0
		}
		return log[len(log)-1].StreamSeq
	}
	// answeredAt is when the test read each of its publishes' answers.
	var answeredMu sync.Mutex
	var answeredAt []time.Time
	answeredIn := func(from, to time.Time) int {
		answeredMu.Lock()
		defer answeredMu.Unlock()
		n := 0
		for _, at := range answeredAt {
			if !at.Before(from) && at.Before(to) {
				n++
			}
		}
		return n
	}
	// answers is a workload's answer ledger, which times each publish as a run's step times its
	// own: every publish of the test is one of the margin step's.
	answers, _ := timingTestWorkload(t)
	answers.js = operators.JetStream(bus.Stream)
	scope := answerScope{"margin", 0}
	// Each publish's ids are unique by a count, since the open loops issue several at once.
	var published atomic.Int64
	publish := func(ctx context.Context, subject string) (uint64, error) {
		id := fmt.Sprintf("margin-%d", published.Add(1))
		envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id, Topic: subject, DedupeKey: id, IssuedAt: time.Now().UnixMilli()}
		seq, err := answers.publishOfferedSeq(context.WithValue(ctx, answerScopeKey{}, scope), subject, envelope)
		if err != nil {
			return 0, err
		}
		answeredMu.Lock()
		answeredAt = append(answeredAt, time.Now())
		answeredMu.Unlock()
		return seq, nil
	}
	for _, subject := range []string{base, zero} {
		if _, err := publish(ctx, subject); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Eventually(t, "each session's frame before the ladder", func() bool {
		framed := map[string]bool{}
		for _, f := range driver.Transcripts() {
			framed[f.SessionID] = true
		}
		return len(framed) == len(follows)
	})
	// The base topic's load runs beside every rung, as the ten-times load runs beside the ladder, open
	// loop (offeredLoop): each publish issued at its fixed instant without awaiting the answers before
	// it, so that its rate holds when the node's load moves its publishes' answer times. Each publish
	// holds paused for reading, and a drain of the answer ledger holds it for writing, since the
	// ledger's drain must not run beside a publish's record of its answer.
	loadCtx, stopLoad := context.WithCancel(ctx)
	baseLoad := newOfferedLoop(offeredBound(int(time.Second / marginTestBaseEach)))
	var load sync.WaitGroup
	var paused sync.RWMutex
	load.Go(func() {
		start := time.Now()
		for i := 0; ; i++ {
			due := start.Add(time.Duration(i) * marginTestBaseEach)
			if workloadSleep(loadCtx, time.Until(due)) != nil {
				return
			}
			err := baseLoad.offer(loadCtx, due, fmt.Sprintf("base publish %d", i), func(ctx context.Context) error {
				paused.RLock()
				defer paused.RUnlock()
				_, err := publish(ctx, base)
				return err
			})
			if err != nil {
				if loadCtx.Err() == nil {
					t.Errorf("the base load: %v", err)
				}
				return
			}
		}
	})
	t.Cleanup(func() {
		stopLoad()
		load.Wait()
		if err := baseLoad.wait(); err != nil {
			t.Errorf("the base load: %v", err)
		}
	})

	reach := func(subject string) map[uint32]int { return marginTestCopies[subject] }
	newLadder := func(ceiling, busiest int, publish func(context.Context, string) (uint64, error)) *marginLadder {
		return newMarginLadder(marginLadderConfig{
			sources: sourceMaker{publish: publish, reach: reach, subjects: []string{base, zero}},
			log: func(_ context.Context, from, to time.Time) ([]StoredMessage, error) {
				log, err := logSince(0)
				return slices.DeleteFunc(log, func(m StoredMessage) bool { return m.StoredAt.Before(from) || !m.StoredAt.Before(to) }), err
			},
			eligible: ledger,
			copies:   mailboxCopies(operators.Conn(native.MailboxStream), setup.Partitions),
			last:     streamLastStored(operators.Conn),
			conn:     operators.Conn, partitions: setup.Partitions, router: setup.Layout == NativeLayoutRouter,
			rung: marginTestRung, window: marginTestWindow, ceiling: ceiling, drainBound: 3 * time.Second, busiest: busiest,
		})
	}
	// climb climbs l unbroken from now, beside the base load, after calling at with the time of
	// rung 0's start, and fails t on the climb's error.
	climb := func(t *testing.T, l *marginLadder, at func(start time.Time)) {
		t.Helper()
		start := time.Now()
		if at != nil {
			at(start)
		}
		if err := l.climb(ctx, start, workloadSleep); err != nil {
			t.Fatalf("the climb: %v", err)
		}
	}
	// rungStart is when rung k of a climb from start begins.
	rungStart := func(start time.Time, k int) time.Time { return start.Add(time.Duration(k) * marginTestRung) }
	// copiesIn is every copy ENVOY_MAILBOXES stored from from to to: its source's sequence, the
	// partition of its session, and its stored bytes.
	type mailboxCopy struct {
		source    uint64
		partition uint32
		bytes     uint64
	}
	copiesIn := func(t *testing.T, from, to time.Time) []mailboxCopy {
		t.Helper()
		var copies []mailboxCopy
		read := StoredKindStore{Stream: native.MailboxStream}
		err := readStoredStore(ctx, operators.Conn(native.MailboxStream), &read, time.Time{}, func(subject string, header nats.Header, at time.Time) error {
			if header.Get(native.HeaderMarker) != "" || at.Before(from) || !at.Before(to) || !strings.HasPrefix(subject, native.SessionMailboxPrefix) {
				return nil
			}
			source, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
			if err != nil {
				return fmt.Errorf("a copy on %s names no source: %w", subject, err)
			}
			size, err := storedSize(subject, header)
			if err != nil {
				return err
			}
			sid, _, _ := strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
			copies = append(copies, mailboxCopy{source, native.FanoutPartition(sid, setup.Partitions), size})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return copies
	}
	settled := func(t *testing.T) {
		t.Helper()
		last, _, _, err := readFullStoreStream(ctx, operators.Conn(bus.Stream), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "every checkpoint past the ladder's last source", func() bool {
			checkpoints, router, err := readCheckpoints(ctx, operators.Conn, setup.Partitions, setup.Layout == NativeLayoutRouter)
			return err == nil && lowestCheckpoint(checkpoints, router) >= last.LastSeq
		})
	}

	open := newLadder(2, marginTestBusiest, publish)
	climb(t, open, nil)
	settled(t)
	t.Run("each added source reaches partition 0 alone", func(t *testing.T) {
		if len(open.added) == 0 {
			t.Fatalf("the ladder added no source: %+v", open.record.Rungs)
		}
		for seq, subject := range open.added {
			for _, r := range ledger.EligibleRecipients(StoredMessage{StreamSeq: seq, Subject: subject, StoredAt: time.Now()}).Recipients {
				sid, _, _ := strings.Cut(r.ID, "/")
				if r.Kind != RecipientSession || native.FanoutPartition(sid, setup.Partitions) != 0 {
					t.Errorf("added source %d on %s reaches %s %s, of partition %d, want sessions of partition 0 alone", seq, subject, r.Kind, r.ID, native.FanoutPartition(sid, setup.Partitions))
				}
			}
		}
		found := 0
		for _, c := range copiesIn(t, time.Time{}, time.Now().Add(time.Hour)) {
			if _, ok := open.added[c.source]; !ok {
				continue
			}
			found++
			if c.partition != 0 {
				t.Errorf("partition %d stores a copy of added source %d", c.partition, c.source)
			}
		}
		if found == 0 {
			t.Errorf("ENVOY_MAILBOXES holds no copy of the %d added sources", len(open.added))
		}
	})
	t.Run("o is the copies rung 0 offered every partition over the count and each rung offers its intended rate", func(t *testing.T) {
		if len(open.record.Rungs) == 0 || open.record.OCopiesPerS == nil || open.record.OBytesPerS == nil {
			t.Fatalf("the record holds no rung or no o: %s", workloadRaw(open.record))
		}
		offeredIn := func(from, to time.Time) (all, zeroCopies int) {
			for _, m := range storedSince(t, 0) {
				if m.StoredAt.Before(from) || !m.StoredAt.Before(to) {
					continue
				}
				for p, n := range marginTestCopies[m.Subject] {
					all += n
					if p == 0 {
						zeroCopies += n
					}
				}
			}
			return all, zeroCopies
		}
		r0 := open.record.Rungs[0]
		secs := r0.To.Sub(r0.From).Seconds()
		all, _ := offeredIn(r0.From, r0.To)
		o := float64(all) / float64(setup.Partitions) / secs
		var bytes, copies uint64
		for _, c := range copiesIn(t, r0.From, r0.To) {
			bytes, copies = bytes+c.bytes, copies+1
		}
		if copies == 0 {
			t.Fatalf("ENVOY_MAILBOXES stored no copy in rung 0's window %s to %s", r0.From, r0.To)
		}
		if got := *open.record.OCopiesPerS; math.Abs(got-o) > 1e-9*o {
			t.Errorf("o is %g copies a second, want rung 0's %d copies over %d partitions in %gs, %g", got, all, setup.Partitions, secs, o)
		}
		if got, want := *open.record.OBytesPerS, o*float64(bytes)/float64(copies); math.Abs(got-want) > 1e-9*want {
			t.Errorf("o is %g bytes a second, want %g copies a second times rung 0's mean stored copy, %d bytes over %d copies: %g", got, o, bytes, copies, want)
		}
		for _, r := range open.record.Rungs[1:] {
			want := o * math.Pow(1.25, float64(r.Rung))
			_, zeroCopies := offeredIn(r.From, r.To)
			offered := float64(zeroCopies) / r.To.Sub(r.From).Seconds()
			if math.Abs(r.IntendedCopiesPerS-want) > 1e-9*want || math.Abs(r.OfferedCopiesPerS-offered) > 1e-9*max(offered, 1) {
				t.Errorf("rung %d intends %g and offers partition 0 %g copies a second, want o × 1.25^%d, %g, and the %g its window offered", r.Rung, r.IntendedCopiesPerS, r.OfferedCopiesPerS, r.Rung, want, offered)
			}
			if math.Abs(offered-want) > 0.05*want {
				t.Errorf("rung %d offers partition 0 %g copies a second, more than 5%% from its intended %g", r.Rung, offered, want)
			}
		}
	})
	t.Run("each rung carries the sender latency and stream reads of its own window", func(t *testing.T) {
		paused.Lock()
		_, _, err := answers.writeAnswers(ctx, &answerWindow{scope, time.Time{}, time.Time{}, time.Now()}, open.publishSpans()...)
		paused.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range open.record.Rungs {
			// The test reads each answer just after the ledger records it, so a window's edge can
			// fall between them.
			published := answeredIn(r.From, r.To)
			if p := r.Publish; p == nil || p.Count < published-2 || p.Count > published+2 || p.ByStatus[answerPubAck] != p.Count || p.P99MS == nil {
				t.Errorf("rung %d's publish is %s, want the %d acknowledged publishes of its window", r.Rung, workloadRaw(p), published)
			}
			nextWindow := r.To.Add(marginTestRung - marginTestWindow)
			for _, stream := range []string{topology.ControlStream, native.MailboxStream, bus.Stream} {
				read, ok := r.FanoutStreams[stream]
				if !ok || read.Error != nil || read.Messages == nil || read.Bytes == nil || read.ReadAt.Before(r.To) || !read.ReadAt.Before(nextWindow) {
					t.Errorf("rung %d's read of %s is %s, want one answered from its window's end %s to the next window's start %s", r.Rung, stream, workloadRaw(read), r.To, nextWindow)
				}
			}
			if i == 0 {
				continue
			}
			before, now := open.record.Rungs[i-1].FanoutStreams[native.MailboxStream], r.FanoutStreams[native.MailboxStream]
			if before.Messages == nil || now.Messages == nil || *now.Messages <= *before.Messages {
				t.Errorf("ENVOY_MAILBOXES held %s at rung %d's end and %s at rung %d's, want more messages at the later", workloadRaw(before), i-1, workloadRaw(now), i)
			}
		}
	})
	// mostOffered is the session the test's layout offered the most copies of the sources the stream
	// stored from from to to, one copy of each source on a topic a session follows, the lower
	// session id where sessions tie, with its copies.
	mostOffered := func(t *testing.T, from, to time.Time) (string, int) {
		t.Helper()
		offered := map[string]int{}
		for _, m := range storedSince(t, 0) {
			if m.StoredAt.Before(from) || !m.StoredAt.Before(to) {
				continue
			}
			for sid, topics := range follows {
				if slices.Contains(topics, m.Subject) {
					offered[sid]++
				}
			}
		}
		hot, most := "", 0
		for _, sid := range slices.Sorted(maps.Keys(offered)) {
			if offered[sid] > most {
				hot, most = sid, offered[sid]
			}
		}
		return hot, most
	}
	// hotIs fails t where got is not the hot recipient of a window from from to to: the session the
	// test offered the most copies there, at its copies a second, with copy lag and receipts.
	hotIs := func(t *testing.T, window string, got *HotRecipient, from, to time.Time) {
		t.Helper()
		sid, copies := mostOffered(t, from, to)
		if got == nil || got.SessionID != sid || got.OfferedCopiesPerS != float64(copies)/to.Sub(from).Seconds() || got.CopyLag.Count == 0 || got.ReceiptLatency.Count == 0 {
			t.Errorf("%s's hot recipient is %s, want %s, offered %d copies in %s, with its copies' lag and receipts", window, workloadRaw(got), sid, copies, to.Sub(from))
		}
	}
	t.Run("the step's hot recipient is the session the test offered the most copies", func(t *testing.T) {
		if len(open.record.Rungs) == 0 {
			t.Fatal("the ladder climbed no rung")
		}
		from, to := open.record.Rungs[0].From, open.record.Rungs[len(open.record.Rungs)-1].To
		var stepStored []StoredMessage
		sources := map[uint64]time.Time{}
		for _, m := range storedSince(t, 0) {
			if !m.StoredAt.Before(from) && m.StoredAt.Before(to) {
				stepStored = append(stepStored, m)
				sources[m.StreamSeq] = m.StoredAt
			}
		}
		_, lags := readStoredKinds(ctx, operators.Conn, nil, nil, sources)
		hotIs(t, "the climb", readHotRecipient(stepStored, ledger, to.Sub(from).Seconds(), lags, driver.Transcripts(), nil), from, to)
	})
	t.Run("each rung's hot recipient is the session the test offered the most copies", func(t *testing.T) {
		if err := open.readRungs(ctx, driver.Transcripts(), nil); err != nil {
			t.Fatal(err)
		}
		for _, r := range open.record.Rungs {
			hotIs(t, fmt.Sprintf("rung %d", r.Rung), r.HotRecipient, r.From, r.To)
		}
	})
	t.Run("with no delay and a ceiling of 3 rungs the ladder ends at its ceiling", func(t *testing.T) {
		if stop := open.record.Stop; stop == nil || *stop != marginStopCeiling || len(open.record.Rungs) != 3 {
			t.Errorf("the ladder climbed %s, want %s after 3 rungs", rungReadings(open), marginStopCeiling)
		}
		for _, r := range open.record.Rungs {
			if r.Behind || r.DriverLimited {
				t.Errorf("rung %d reads behind %t and driver-limited %t with no delay: %+v", r.Rung, r.Behind, r.DriverLimited, r)
			}
		}
	})
	t.Run("a delayed owner ends the ladder behind and its drain owes the backlog", func(t *testing.T) {
		mark := marked(t)
		delayed := newLadder(4, marginTestBusiest, publish)
		var slow *time.Timer
		climb(t, delayed, func(start time.Time) {
			slow = time.AfterFunc(time.Until(rungStart(start, 2)), func() { delay(marginTestDelay) })
		})
		defer func() {
			slow.Stop()
			delay(0)
			settled(t)
		}()
		if stop := delayed.record.Stop; stop == nil || *stop != marginStopBehind || len(delayed.record.Rungs) != 3 || !delayed.record.Rungs[2].Behind {
			t.Fatalf("the ladder climbed %s, want %s after rung 2", rungReadings(delayed), marginStopBehind)
		}
		if r := delayed.record.Rungs[2]; r.StoredCopiesPerS >= 0.9*r.OfferedCopiesPerS {
			t.Errorf("rung 2 stored %g of the %g copies a second it offered partition 0, want under 90%%", r.StoredCopiesPerS, r.OfferedCopiesPerS)
		}
		drain, err := delayed.drain(ctx, workloadSleep)
		if err != nil {
			t.Fatalf("the drain: %v", err)
		}
		if drain.Finished || delayed.record.Drain == nil || delayed.record.DrainFinished || delayed.record.LastSource == 0 {
			t.Errorf("the drain is %+v, recorded %+v, want it unfinished under the delay past the last source %d", drain, delayed.record.Drain, delayed.record.LastSource)
		}
		ladder := storedSince(t, mark)
		count := func() StorageToReceiptSummary {
			return (DeliveryAccounting{Owed: func(l LostDelivery) bool { return drain.owes(l, setup.Partitions) }}).CountStorageToReceipt(ladder, ledger, driver.Transcripts(), nil)
		}
		until := time.Now().Add(10 * time.Second)
		for count().Lost > 0 && time.Now().Before(until) {
			testwait.Pause(100 * time.Millisecond)
		}
		counts := count()
		if counts.Owed == nil || *counts.Owed == 0 || counts.Lost != 0 {
			t.Errorf("the ladder's sources count %+v, want the backlog owed and none lost", counts)
		}
		delayed.judge(counts)
		if c := delayed.record.Correctness; c == nil || !c.Failed || c.Owed == 0 || c.Lost != 0 {
			t.Errorf("the ladder's correctness is %+v, want it failed on its owed backlog", c)
		}
	})
	t.Run("a backlog left at a rung is stored in the window of the next rung", func(t *testing.T) {
		carried := newLadder(2, marginTestBusiest, publish)
		var heldMu sync.Mutex
		var held []*testnats.Withheld
		release := func() {
			heldMu.Lock()
			defer heldMu.Unlock()
			for _, w := range held {
				w.Release()
			}
		}
		var rung2 time.Time
		var holdAt, releaseAt *time.Timer
		climb(t, carried, func(start time.Time) {
			rung2 = rungStart(start, 2)
			holdAt = time.AfterFunc(time.Until(rung2.Add(-200*time.Millisecond)), func() {
				heldMu.Lock()
				defer heldMu.Unlock()
				for _, proxy := range proxies {
					held = append(held, proxy.Withhold("", native.HeaderSourceSeq+":"))
				}
			})
			releaseAt = time.AfterFunc(time.Until(rung2.Add(marginTestBacklogHold)), release)
		})
		defer func() {
			holdAt.Stop()
			releaseAt.Stop()
			release()
			settled(t)
		}()
		if len(carried.record.Rungs) != 3 || carried.record.Rungs[1].Behind {
			t.Fatalf("the ladder climbed %s, want rung 1 kept up and rung 2 measured", rungReadings(carried))
		}
		r2 := carried.record.Rungs[2]
		var before uint64
		for _, m := range storedSince(t, 0) {
			if m.StoredAt.Before(rung2) {
				before = max(before, m.StreamSeq)
			}
		}
		carriedOver := 0
		for _, c := range copiesIn(t, r2.From, r2.To) {
			if c.partition == 0 && c.source <= before {
				carriedOver++
			}
		}
		t.Logf("the ladder climbed %s and rung 2's window stored %d copies of partition 0 of sources offered before rung 2 began", rungReadings(carried), carriedOver)
		if carriedOver == 0 {
			t.Errorf("rung 2's window stored no copy of partition 0 of a source offered before rung 2 began, at or below sequence %d", before)
		}
		if r2.StoredCopiesPerS <= r2.OfferedCopiesPerS {
			t.Errorf("rung 2 stored %g copies a second of partition 0 and was offered %g, want more stored than offered: rung 1's backlog in its window", r2.StoredCopiesPerS, r2.OfferedCopiesPerS)
		}
	})
	// A driver whose open loop holds one publish at once, of a step with no busiest second, and whose
	// publish takes 300 ms issues at most about 3.3 sources a second, under rung 1's added rate.
	t.Run("a capped driver reads its rung driver-limited and not behind", func(t *testing.T) {
		capped := newLadder(4, 0, func(ctx context.Context, subject string) (uint64, error) {
			if err := workloadSleep(ctx, 300*time.Millisecond); err != nil {
				return 0, err
			}
			return publish(ctx, subject)
		})
		climb(t, capped, nil)
		settled(t)
		if stop := capped.record.Stop; stop == nil || *stop != marginStopDriverLimited || len(capped.record.Rungs) != 2 {
			t.Fatalf("the ladder climbed %s, want %s after rung 1", rungReadings(capped), marginStopDriverLimited)
		}
		if r := capped.record.Rungs[1]; !r.DriverLimited || r.Behind || r.AtBoundS == 0 || r.OfferedCopiesPerS >= marginLimitedShare*r.IntendedCopiesPerS {
			t.Errorf("rung 1 offers %g of its intended %g copies a second, %g s at its bound, driver-limited %t and behind %t; want it at its bound, under marginLimitedShare, %g, of intended, driver-limited and not behind", r.OfferedCopiesPerS, r.IntendedCopiesPerS, r.AtBoundS, r.DriverLimited, r.Behind, marginLimitedShare)
		}
	})
}

// rungReadings is a ladder's stop and each rung's rates and verdicts, short enough for one failure
// line to hold them all.
func rungReadings(l *marginLadder) string {
	var b strings.Builder
	if stop := l.record.Stop; stop != nil {
		fmt.Fprintf(&b, "to %s:", *stop)
	} else {
		b.WriteString("with no stop:")
	}
	for _, r := range l.record.Rungs {
		fmt.Fprintf(&b, " rung %d intended %.1f offered %.1f stored %.1f copies/s of partition 0, %d added, behind %t, driver-limited %t;", r.Rung, r.IntendedCopiesPerS, r.OfferedCopiesPerS, r.StoredCopiesPerS, r.AddedSources, r.Behind, r.DriverLimited)
	}
	return b.String()
}
