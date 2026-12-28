package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const expiryPassRole = "expiry-pass-held"

type passGate struct {
	due      atomic.Int64
	reached  chan struct{}
	ended    chan error
	open     chan struct{}
	opened   sync.Once
	outlived atomic.Bool
}

func newPassGate(t *testing.T) *passGate {
	gate := &passGate{reached: make(chan struct{}), ended: make(chan error, 1), open: make(chan struct{})}
	t.Cleanup(func() {
		if gate.outlived.Load() {
			t.Errorf("the held call's deadline ended it before the gate opened: the row did not hold the call it names")
		}
	})
	t.Cleanup(gate.release)
	return gate
}

func (g *passGate) arm(skip int64) { g.due.Store(skip + 1) }

func (g *passGate) takes() bool {
	if g.due.Add(-1) != 0 {
		return false
	}
	close(g.reached)
	return true
}

func (g *passGate) wait(ctx context.Context) error {
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		select {
		case <-g.open:
		default:
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				g.outlived.Store(true)
			}
		}
		return ctx.Err()
	}
}

func (g *passGate) release() { g.opened.Do(func() { close(g.open) }) }

func (g *passGate) requireHeld(t *testing.T) {
	t.Helper()
	if g.outlived.Load() {
		t.Fatalf("the held call's deadline ended it before the gate opened: the row did not hold the call it names")
	}
}

type gatedLanes struct {
	KeptLaneReader
	subject string
	gate    *passGate
}

func (g gatedLanes) NextStoredMessage(ctx context.Context, subject string, seq uint64) (_ bus.StoredMessage, err error) {
	if subject == g.subject && g.gate.takes() {
		defer func() { g.gate.ended <- err }()
		if err := g.gate.wait(ctx); err != nil {
			return bus.StoredMessage{}, err
		}
	}
	return g.KeptLaneReader.NextStoredMessage(ctx, subject, seq)
}

type gatedNotices struct {
	KeptExpiryNoticeReader
	gate *passGate
}

func (g gatedNotices) Next(ctx context.Context, sequence uint64) (_ envoybus.KeptExpiryEvent, err error) {
	if g.gate.takes() {
		defer func() { g.gate.ended <- err }()
		if err := g.gate.wait(ctx); err != nil {
			return envoybus.KeptExpiryEvent{}, err
		}
	}
	return g.KeptExpiryNoticeReader.Next(ctx, sequence)
}

type storedNotices struct{ reader *bus.KeptExpiryReader }

func (n storedNotices) Next(ctx context.Context, sequence uint64) (envoybus.KeptExpiryEvent, error) {
	stored, err := n.reader.Next(ctx, sequence)
	if err != nil {
		return envoybus.KeptExpiryEvent{}, err
	}
	return expiryEvent(stored), nil
}

type gatedClaims struct {
	roles.ClaimStore
	role string
	gate *passGate
}

func (c gatedClaims) RoleClaim(ctx context.Context, role string) (_ envoystore.RoleClaim, err error) {
	if role == c.role && c.gate.takes() {
		defer func() { c.gate.ended <- err }()
		if err := c.gate.wait(ctx); err != nil {
			return envoystore.RoleClaim{}, err
		}
	}
	return c.ClaimStore.RoleClaim(ctx, role)
}

type gatedKeeps struct {
	Publisher
	subject string
	gate    *passGate
}

func (p gatedKeeps) WindowUntil(deadline func() time.Time) bus.Sender {
	return gatedKeepWindow{Sender: p.Publisher.WindowUntil(deadline), keeps: p}
}

type gatedKeepWindow struct {
	bus.Sender
	keeps gatedKeeps
}

func (w gatedKeepWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	if subject != w.keeps.subject || !w.keeps.gate.takes() {
		return w.Sender.PublishStoredAsync(subject, item, msgID)
	}
	answer := make(chan error, 1)
	go func() {
		<-w.keeps.gate.open
		answer <- <-w.Sender.PublishStoredAsync(subject, item, msgID)
	}()
	return answer
}

type expiryPassCall struct {
	name     string
	gateOn   func(deps *Deps, gate *passGate)
	skip     int64
	recorded bool
	keep     bool
	stored   bool
	notices  bool
}

var expiryPassCalls = []expiryPassCall{
	{
		name: "the read of the expiry notices",
		gateOn: func(deps *Deps, gate *passGate) {
			deps.KeptExpiryNotices = gatedNotices{KeptExpiryNoticeReader: deps.KeptExpiryNotices, gate: gate}
		},
		stored:  true,
		notices: true,
	},
	{
		name: "the read of an expired copy",
		gateOn: func(deps *Deps, gate *passGate) {
			deps.KeptLanes = gatedLanes{KeptLaneReader: deps.KeptLanes, subject: bus.KeptRoleSubject(expiryPassRole), gate: gate}
		},
		skip:     1,
		recorded: true,
		stored:   true,
	},
	{
		name: "the read of a role's holder",
		gateOn: func(deps *Deps, gate *passGate) {
			deps.RoleClaims = gatedClaims{ClaimStore: deps.RoleClaims, role: expiryPassRole, gate: gate}
		},
		recorded: true,
	},
	{
		name: "the send of a keep",
		gateOn: func(deps *Deps, gate *passGate) {
			deps.Publisher = gatedKeeps{Publisher: deps.Publisher, subject: bus.KeptRoleSubject(expiryPassRole), gate: gate}
		},
		recorded: true,
		keep:     true,
	},
}

type expiryPassRow struct {
	proxy        *testnats.Proxy
	database     *store.Store
	counter      *sendCounter
	recorder     *logtest.Recorder
	gate         *passGate
	held         *process
	client       *bus.Client
	notices      *bus.Client
	working      *process
	probes       atomic.Int64
	window       *probeClock
	noticeWindow *probeClock
}

func (r *expiryPassRow) readWindow(call expiryPassCall) *probeClock {
	if call.notices {
		return r.noticeWindow
	}
	return r.window
}

func startExpiryPassRow(t *testing.T, name string, call expiryPassCall, fake *clocktest.Fake, silent bool) *expiryPassRow {
	t.Helper()
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	row := &expiryPassRow{proxy: testnats.StartProxy(t, url), database: storetest.Open(t), counter: &sendCounter{}, recorder: recorder, gate: newPassGate(t)}
	windows := fake
	if !silent {
		windows = clocktest.New(time.Time{})
	}
	row.window = &probeClock{Clock: windows, fake: windows}
	row.noticeWindow = &probeClock{Clock: windows, fake: windows}
	seedIssue(t, row.database, "T-1", nil)
	row.held = startProcessWith(t, name, row.database, row.proxy.URL(), row.counter, func(client *bus.Client, deps *Deps) {
		row.client = client
		holders := roles.NewBuckets(client, roles.Windows{})
		deps.RoleClaims, deps.Sessions, deps.KeptLanes = holders, holders, client
		notices, err := bus.ConnectKeptExpiryReader([]string{row.proxy.URL()}, bus.WithName(name+"-notices"),
			bus.WithWindowClock(row.noticeWindow), bus.WithStartCheck(func(client *bus.Client) error {
				row.notices = client
				return nil
			}))
		if err != nil {
			t.Fatalf("connect %s's notice reader: %v", name, err)
		}
		t.Cleanup(notices.Close)
		deps.KeptExpiryNotices = storedNotices{reader: notices}
		call.gateOn(deps, row.gate)
		deps.Publisher = &probeHook{Publisher: deps.Publisher, probing: func() { row.probes.Add(1) }}
	}, func(o *Outbox) {
		if silent {
			row.window.setOutbox(o)
		} else {
			o.clock = fake
		}
	}, bus.WithWindowClock(row.window), bus.WithPublishAcknowledgementClock(clocktest.New(time.Time{})))
	waitFor(t, "the first process taking the publisher hold", row.held.outbox.Publishing)
	row.working = startProcess(t, "working", storetest.SecondProcess(t, row.database), url, row.counter)
	reader, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the row's own NATS client: %v", err)
	}
	t.Cleanup(reader.Close)

	routed := routedEvent(t, row.database, row.held.broker, "T-2", expiryPassRole, model.Actor{Kind: "user", ID: "alice"})
	row.held.broker.Publish(routed)
	waitFor(t, "the holder publishing the event routed to the role", func() bool {
		return publishedAt(t, row.database, routed.ID) != nil
	})
	lane := keptLane(t, reader, expiryPassRole)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", expiryPassRole, len(lane))
	}
	row.gate.arm(call.skip)
	expire(t, reader, expiryPassRole, lane[0])
	writeMessage(t, row.held, "wakes the holder's expiry pass")
	testwait.Receive(t, "the holder's expiry pass reaching "+call.name, row.gate.reached)
	if call.recorded {
		if rows := expiryRows(t, row.database, routed.ID, expiryPassRole); len(rows) != 1 || rows[0].settled {
			t.Fatalf("event %d's expiries are %+v while %s is held, want the notice's one recorded and owed its keep", routed.ID, rows, call.name)
		}
	}
	t.Logf("the holder's expiry pass is held at %s", call.name)
	return row
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxCutFromNATSInItsExpiryPassReleasesThePublisher(t *testing.T) {
	for _, call := range expiryPassCalls {
		t.Run(call.name, func(t *testing.T) {
			fake := clocktest.New(time.Time{})
			row := startExpiryPassRow(t, "cut", call, fake, false)
			row.proxy.Cut()
			graceEnd := fake.Now().Add(natsLossGrace)
			waitFor(t, "the cut process's client reporting itself disconnected", func() bool { return !row.client.Connected() })
			waitFor(t, "the cut process's notice reader reporting itself disconnected", func() bool { return !row.notices.Connected() })
			row.gate.release()
			if !call.keep {
				err := testwait.Receive(t, "the held read ending at the cut", row.gate.ended)
				if errors.Is(err, context.DeadlineExceeded) ||
					(!errors.Is(err, context.Canceled) && !errors.Is(err, bus.ErrReconnecting)) {
					t.Fatalf("held read ended with %v, want cancellation by the pass or reconnect refusal, not its deadline", err)
				}
			}
			fake.AwaitArmedAt(t, "the grace after the expiry pass ended at the cut", graceEnd)
			crossDeadline(fake, graceEnd, func() {
				if row.held.outbox.hold.Load() == nil {
					t.Fatal("the cut process released the hold before the grace ended")
				}
			})
			waitFor(t, "the cut process releasing the publisher hold at the grace deadline", func() bool {
				return row.held.outbox.hold.Load() == nil
			})
			row.gate.requireHeld(t)
			t.Logf("the cut process released the publisher hold at the grace deadline inside %s", call.name)
			event := writeMessage(t, row.working, "after the cut")
			requireTakenOverAfterCut(t, row.recorder, row.held, row.working, event)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxWhoseNATSGoesSilentInItsExpiryPassGivesThePublisherToTheOther(t *testing.T) {
	for _, call := range expiryPassCalls {
		t.Run(call.name, func(t *testing.T) {
			fake := clocktest.New(time.Time{})
			row := startExpiryPassRow(t, "silent", call, fake, true)
			row.proxy.Freeze()
			t.Cleanup(row.proxy.Restore)
			due := fake.Now().Add(probeTimeout)
			event := writeMessage(t, row.working, "after the silence")
			fake.AwaitArmedAt(t, "the expiry watcher's first probe", due)
			crossDeadline(fake, due, func() {
				if probes := row.probes.Load(); probes != 0 {
					t.Fatalf("the expiry watcher made %d probes before its first probe was due", probes)
				}
				row.requireStillHeld(t, event)
				row.gate.release()
				if call.stored {
					row.readWindow(call).awaitConfirmedReadFlush(t)
				}
			})
			probeEnd := due.Add(probeTimeout)
			waitFor(t, "the watcher's probe proceeding from the connection wait to the flush", func() bool {
				return row.window.flushingSince(due)
			})
			fake.AwaitArmedAt(t, "the expiry watcher's probe flush", probeEnd)
			crossDeadline(fake, probeEnd, func() { row.requireStillHeld(t, event) })
			waitFor(t, "the working process publishing the event at the failed probe's deadline", func() bool {
				return row.working.outbox.Publishing() && publishedAt(t, row.database, event.ID) != nil
			})
			row.gate.requireHeld(t)
			requireNoTakeBackWhileSilent(t, row.recorder, row.held, row.working, row.window)
		})
	}
}

func (r *expiryPassRow) requireStillHeld(t *testing.T, event model.Event) {
	t.Helper()
	if r.held.outbox.hold.Load() == nil || !r.client.Connected() || publishedAt(t, r.database, event.ID) != nil {
		t.Fatal("before the probe's deadline, want the silent client connected, its hold still held and the event unpublished")
	}
}

type answeredOnce struct {
	publishOnly
	probes   atomic.Int32
	answered chan struct{}
}

func (p *answeredOnce) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *answeredOnce) PublishAsync(item contracts.Envelope) <-chan error {
	return answered(fmt.Errorf("test publisher serves no publish (to %q)", item.Topic))
}

func (p *answeredOnce) Probe(time.Duration) error {
	if p.probes.Add(1) == 1 {
		close(p.answered)
		return nil
	}
	return fmt.Errorf("test connection: %w: the flush probe got no answer", bus.ErrUnavailable)
}

func TestAnExpiryPassThatReturnsAfterAnAnsweredProbeIsProbedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed bool
	}{
		{name: "reporting no failure", failed: false},
		{name: "reporting a failure", failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				publisher := &answeredOnce{answered: make(chan struct{})}
				outbox := New(Deps{Publisher: publisher})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				pass, endPass := context.WithCancel(ctx)
				defer endPass()
				returned := make(chan bool, 1)
				watched := make(chan expiryPassEnd, 1)
				began := time.Now()
				go func() { watched <- outbox.watchExpiryPass(ctx, nil, returned, endPass, began) }()

				testwait.Receive(t, "the first probe answering", publisher.answered)
				synctest.Wait()
				if probes := publisher.probes.Load(); probes != 1 {
					t.Fatalf("the watcher made %d probes before the pass returned, want only the first probe", probes)
				}
				returned <- row.failed
				end := testwait.Receive(t, "the watcher's answer once the pass returned", watched)
				if end != expiryPassSilent {
					t.Fatalf("the watcher answered %d, want expiryPassSilent (%d); it made %d probes, want 2",
						end, expiryPassSilent, publisher.probes.Load())
				}
				if probes := publisher.probes.Load(); probes != 2 {
					t.Fatalf("the watcher made %d probes, want 2: the scheduled probe and the one at the pass's return", probes)
				}
				if pass.Err() == nil {
					t.Fatal("the watcher answered silent and left the pass's context standing, want it ended")
				}
			})
		})
	}
}

type handedNotices struct {
	KeptExpiryNoticeReader
	handed []uint64
}

func (n *handedNotices) Next(ctx context.Context, sequence uint64) (envoybus.KeptExpiryEvent, error) {
	notice, err := n.KeptExpiryNoticeReader.Next(ctx, sequence)
	if err == nil {
		n.handed = append(n.handed, notice.Sequence)
	}
	return notice, err
}

type noticedCopies struct {
	rig    *roleRig
	outbox *Outbox
	ids    []string
}

type storedNotice struct {
	event    model.Event
	role     string
	sequence uint64
}

func (n *noticedCopies) store(t *testing.T, issue, role string) storedNotice {
	t.Helper()
	n.rig.silent(t, contracts.RoleTopicPrefix+role)
	event := n.rig.routedEvent(t, issue, role, model.Actor{Kind: "user", ID: "alice"})
	n.outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, n.rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	id := "role-expired:" + lane[0].MsgID + ":" + role
	n.ids = append(n.ids, id)
	return storedNotice{event, role, storeNotice(t, n.rig.client, expiryNoticeOf(t, role, lane[0]), id)}
}

func (n *noticedCopies) requireRecorded(t *testing.T, notices ...storedNotice) {
	t.Helper()
	for _, notice := range notices {
		if rows := expiryRows(t, n.rig.database, notice.event.ID, notice.role); len(rows) != 1 || rows[0].attempt != 1 {
			t.Fatalf("the outbox recorded %+v for role %s, want attempt 1's expiry once", rows, notice.role)
		}
	}
	if marks := expiryMarks(t, n.rig.database); !slices.Equal(marks, slices.Sorted(slices.Values(n.ids[:len(marks)]))) || len(marks) != len(notices) {
		t.Fatalf("the receipt marks are %q, want those of the %d recorded notices of %q", marks, len(notices), n.ids)
	}
	if cursor, want := expiryCursor(t, n.rig.database), notices[len(notices)-1].sequence; cursor != int64(want) {
		t.Fatalf("the expiry cursor is %d, want the last recorded notice's sequence %d", cursor, want)
	}
}

// An expiry pass takes no time from the outbox's loop while only the notice reader's connection is
// lost. The pass's clock stands still, so a pass that waits for the connection does not end by its
// own bound. It counts as no failure, logs no error and moves no cursor. The next pass with the
// connection back reads the notices stored meanwhile from that cursor, each of them once.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnExpiryPassLeavesTheNoticesWhileOnlyTheirReaderIsCut(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	proxy := testnats.StartProxy(t, rig.url)
	reads := &handedNotices{KeptExpiryNoticeReader: connectNotices(t, proxy.URL())}
	deps := rig.deps()
	deps.KeptExpiryNotices = reads
	outbox := holding(t, deps)
	copies := &noticedCopies{rig: rig, outbox: outbox}
	before := copies.store(t, "T-1", "expiry-reader-before")
	outbox.passKeptExpiries(ctx, unfenced{})
	copies.requireRecorded(t, before)

	proxy.Cut()
	first, second := copies.store(t, "T-2", "expiry-reader-cut"), copies.store(t, "T-3", "expiry-reader-still-cut")
	outbox.clock, reads.handed = clocktest.New(time.Time{}), nil
	full, failed, silent := outbox.passKeptExpiriesWhileNATSAnswers(ctx, unfenced{})

	if ctx.Err() != nil {
		t.Fatal("the pass held the outbox's loop for the reader's connection until the test's own end")
	}
	if full || failed || silent {
		t.Fatalf("the pass answered full=%t failed=%t silent=%t, want none of them", full, failed, silent)
	}
	for _, record := range recorder.Records() {
		if record.Level >= slog.LevelError {
			t.Errorf("the outbox logged an error: %s", record.Message)
		}
	}
	copies.requireRecorded(t, before)

	proxy.Restore()
	bustest.AwaitKeptExpiries(t, reads.KeptExpiryNoticeReader.Next)
	outbox.passKeptExpiriesWhileNATSAnswers(ctx, unfenced{})
	outbox.passKeptExpiriesWhileNATSAnswers(ctx, unfenced{})

	copies.requireRecorded(t, before, first, second)
	if want := []uint64{first.sequence, second.sequence}; !slices.Equal(reads.handed, want) {
		t.Fatalf("the reader handed over the notices %d once it was back, want %d, each once", reads.handed, want)
	}
}

// A notice reader whose connection is up and answers nothing holds the outbox's loop for one read's
// bound: the next pass, whose clock stands still, asks that connection nothing. The publisher's own
// connection answers its probe, so the reader's silence does not give the publisher hold up, and it
// is no failure of the pass. Once the connection has changed, the notice is read from the cursor.
func TestASilentExpiryReaderHoldsOneReadAndKeepsThePublisherHold(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	proxy := testnats.StartProxy(t, rig.url)
	deps := rig.deps()
	reader := connectNotices(t, proxy.URL())
	deps.KeptExpiryNotices = reader
	outbox := holding(t, deps)
	copies := &noticedCopies{rig: rig, outbox: outbox}
	before := copies.store(t, "T-1", "expiry-reader-answers")
	outbox.passKeptExpiries(ctx, unfenced{})
	notice := copies.store(t, "T-2", "expiry-reader-silent")
	timers := clocktest.New(time.Time{})
	outbox.clock = timers
	withheld := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, "")

	type answer struct{ full, failed, silent bool }
	pass := func() answer {
		full, failed, silent := outbox.passKeptExpiriesWhileNATSAnswers(ctx, unfenced{})
		return answer{full, failed, silent}
	}
	bound := timers.Now().Add(probeTimeout)
	first := make(chan answer, 1)
	go func() { first <- pass() }()
	testwait.Receive(t, "the read reaching the proxy", withheld.Held())
	timers.AwaitArmedCountAt(t, "the pass's own bound and its read's", bound, 2)
	timers.Set(bound)
	if got := testwait.Receive(t, "the pass whose read has no answer", first); got != (answer{}) {
		t.Fatalf("the pass answered %+v, want neither full nor failed, and the publisher hold kept", got)
	}
	if got := pass(); got != (answer{}) || ctx.Err() != nil {
		t.Fatalf("the pass after it answered %+v (the test's context: %v), want an answer at once", got, ctx.Err())
	}
	copies.requireRecorded(t, before)

	proxy.Cut()
	withheld.Release()
	proxy.Restore()
	bustest.AwaitKeptExpiries(t, reader.Next)
	pass()
	copies.requireRecorded(t, before, notice)
}

// While the notice reader is away, the holder runs the expiry pass alone again each
// retry.BaseDelay, with no scan of events: the reader's return wakes nothing itself, and the notices
// would otherwise wait for the next tick of keptExpiryReadEvery.
func TestTheHolderLooksForTheExpiryReaderEachSecondWithNoScan(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	proxy := testnats.StartProxy(t, rig.url)
	deps := rig.deps()
	deps.KeptExpiryNotices, deps.Listen = connectNotices(t, proxy.URL()), rig.database.Pool.Listener
	proxy.Cut()
	outbox, timers := New(deps), clocktest.New(time.Time{})
	stop, atRest := runResting(t, outbox, timers)
	t.Cleanup(stop)

	look := timers.Now().Add(retry.BaseDelay)
	timers.AwaitArmedAt(t, "the look for the reader after the hold's first pass", look)
	atRest("the outbox resting after the hold's first scan")
	claims := outbox.claims.Load()
	for range 3 {
		timers.Set(look)
		look = look.Add(retry.BaseDelay)
		timers.AwaitArmedAt(t, "the next look for the reader", look)
	}
	if ran := outbox.claims.Load() - claims; ran != 0 {
		t.Fatalf("the looks for the reader ran %d claims of events, want none", ran)
	}

	const role = "expiry-reader-returns"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	waitFor(t, "the event's kept copy", func() bool { return len(keptLane(t, rig.client, role)) == 1 })
	storeNotice(t, rig.client, expiryNoticeOf(t, role, keptLane(t, rig.client, role)[0]), "role-expired:returns:nonce")
	proxy.Restore()
	waitFor(t, "the notice recorded after the reader's return", func() bool {
		timers.Advance(retry.BaseDelay)
		return len(expiryRows(t, rig.database, event.ID, role)) == 1
	})
}
