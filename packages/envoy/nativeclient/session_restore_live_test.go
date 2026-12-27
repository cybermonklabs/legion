//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/publish"
)

// The cases of libs-v-restore-move-go on the live rig (session_live_test.go): the real catch-up
// service on the three-server catch-up cluster, and the session's clock held until the test moves
// it. The host's durable record belongs to the host, not to the library, so each case runs the
// library against a host stand-in with that record (durableHost): the test's own store, outside
// every Session and every NATS server, keyed by the receiving session and the publication digest,
// each entry with the moment the host handled the message on the host's own controlled clock,
// with no eviction by count and each entry kept hostRetention after its handling. Each start of a
// session is one run of the host process over that store (durableHost.run), so a session's restart
// is the host's too, and a restore of NATS (liveRig.restore) takes nothing of the record. What the
// host's agent was shown (durableHost.shown) is what a case judges: each publication once, a retry
// passed as a repeat, and nothing lost. A wait for the service's work moves the session's clock to
// each retry the session arms meanwhile (moveRetries), as the service answers a request
// unavailable when one of its own reads fails.

const (
	// duplicateWindow is the 72 hours after a source's first store within which fan-out may store
	// a copy of it again, and hostMargin the host/NATS clock margin the stand-in declares.
	duplicateWindow = 72 * time.Hour
	hostMargin      = 10 * time.Minute
	// hostRetention is how long the stand-in keeps an entry after the message's handling, on its
	// own clock: the window and the margin.
	hostRetention = duplicateWindow + hostMargin
)

// The steps of the stand-in's handling of a new message after which a run of the host process can
// die: it shows the agent the message and flushes it, then records it, then answers.
const (
	crashBeforeEffect = "before the effect"
	crashAfterEffect  = "after the effect and its flush, before the record"
	crashAfterRecord  = "after the record, before the answer"
)

// hostKey is an entry's key in the host's record: the receiving session and the publication
// digest.
type hostKey struct{ session, digest string }

// durableRecord is the host's durable record: each receiving session's entries, by publication
// digest, each the moment the host handled the message on its clock, and the session's
// initialization marker, set with its first entry. A session whose marker stands and whose entries
// are gone (lose) has lost an initialized record, which the host cannot read as a record that never
// held anything. The role gaps the host recorded are kept apart from the handled messages, by
// receiving session and gap digest, so a gap never reads as a handled message nor one as a gap.
type durableRecord struct {
	mu      sync.Mutex
	entries map[string]map[string]time.Time
	marked  map[string]bool
	// lost is what lose took, which recover puts back: the host's own copy of its record.
	lost map[string]map[string]time.Time
	gaps map[string]map[string]bool
}

func newDurableRecord() *durableRecord {
	return &durableRecord{entries: map[string]map[string]time.Time{}, marked: map[string]bool{}, lost: map[string]map[string]time.Time{}, gaps: map[string]map[string]bool{}}
}

// A gap, like a message, is shown and flushed before its durable record lets a later call answer
// already-applied. It occupies a separate namespace even if a publication digest has the same text.
func (d *durableRecord) recordGap(session, digest string, show func()) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gaps[session] == nil {
		d.gaps[session] = map[string]bool{}
	}
	held := d.gaps[session][digest]
	if !held {
		show()
		d.gaps[session][digest] = true
	}
	return held
}

// readable reports whether the record can say what it holds for session: false while the
// session's marker stands and its entries are gone.
func (d *durableRecord) readable(session string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.marked[session] || d.entries[session] != nil
}

// holds reports whether the record holds key at now, once it has pruned each entry handled more
// than hostRetention before now.
func (d *durableRecord) holds(key hostKey, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, entries := range d.entries {
		maps.DeleteFunc(entries, func(_ string, handled time.Time) bool { return now.Sub(handled) > hostRetention })
	}
	_, ok := d.entries[key.session][key.digest]
	return ok
}

// put records key, handled at now, and its session's marker.
func (d *durableRecord) put(key hostKey, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries[key.session] == nil {
		d.entries[key.session] = map[string]time.Time{}
	}
	d.entries[key.session][key.digest] = now
	d.marked[key.session] = true
}

// lose loses session's entries and keeps its marker, as a host whose record's store is lost while
// its initialization marker stays.
func (d *durableRecord) lose(session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lost[session] = d.entries[session]
	delete(d.entries, session)
}

// recover puts back the entries lose took, as the host restores its record from its own copy.
func (d *durableRecord) recover(session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.entries[session] = d.lost[session]
	delete(d.lost, session)
}

// durableHost is the host side of a test, which outlives every run of the host process: the host's
// own controlled clock, its record, whether its authority is down, what its agent was shown, each
// call the runs had (the rig's host calls, which the rig's waits read), and each copy and gap call
// with the outcome the run answered.
type durableHost struct {
	clock     *clocktest.Fake
	record    *durableRecord
	down      atomic.Bool
	shown     *recorded[shownMessage]
	shownGaps *recorded[nativeclient.Gap]
	calls     *recorded[hostCall]
	answers   *recorded[hostAnswer]
	// begun says whether the host's record holds a begun registration of a context: the rig's
	// own record of it (fakeHost.begin).
	begun     func(ctx string) bool
	questions *recorded[hostQuestion]
	withheld  *recorded[hostWithheld]
	sources   *recorded[savedSourceCall]
}

// shownMessage is a message the host showed its agent: its publication digest, its original
// destination subject and its event id, and whether it showed it as an operator's replay.
type shownMessage struct {
	digest, subject, event string
	replay                 bool
}

// hostAnswer is a copy or gap call of a run, and the outcome the run answered it with.
type hostAnswer struct {
	call    hostCall
	outcome nativeclient.HostOutcome
}

// durableHost is a host for the rig's sessions whose clock stands at the wall clock's moment now
// until the test moves it.
func (r *liveRig) durableHost() *durableHost {
	return &durableHost{clock: clocktest.New(time.Now()), record: newDurableRecord(), shown: &recorded[shownMessage]{}, shownGaps: &recorded[nativeclient.Gap]{}, calls: r.host.calls, answers: &recorded[hostAnswer]{}, begun: r.host.isBegun, questions: r.host.questions, withheld: r.host.withheld, sources: r.host.sources}
}

// run is one run of the host process over the host's record: the Host of one session's start,
// which dies where crash says when crash is not nil.
func (h *durableHost) run(crash *hostCrash) *standIn {
	return &standIn{host: h, record: h.record, crash: crash}
}

// shownOnce fails t unless the host's agent was shown each of ps exactly once, as no replay, and
// no other message but replays.
func (h *durableHost) shownOnce(t *testing.T, ps ...publication) {
	t.Helper()
	want := map[string]int{}
	for _, p := range ps {
		want[p.digest(t)] = 1
	}
	got := map[string]int{}
	var lines []string
	for _, m := range h.shown.all() {
		lines = append(lines, fmt.Sprintf("%s of %.12s (replay %t)", m.event, m.digest, m.replay))
		if !m.replay {
			got[m.digest]++
		}
	}
	if !maps.Equal(got, want) {
		var names []string
		for _, p := range ps {
			names = append(names, fmt.Sprintf("live-event-%d of %.12s", p.n, p.digest(t)))
		}
		t.Fatalf("the host's agent was shown %q, want each of %q once", lines, names)
	}
}

// standIn is one run of the host process. Handle answers wait while the host's authority is down
// or its initialized record is lost; already_applied when its record holds the receiving session
// and the copy's digest; and otherwise it shows the agent the message and flushes it, then records
// it, then answers applied. An operator's replay it shows the agent as a replay, and records
// nothing of it. ReportGap records a role mailbox's gap under its gap digest, apart from handled
// messages, and answers already_applied for one its record holds; any other gap it answers applied.
type standIn struct {
	host   *durableHost
	record *durableRecord
	crash  *hostCrash
}

func (s *standIn) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	outcome, err := s.handle(ctx, c)
	s.host.answers.add(hostAnswer{call: hostCall{copy: &c}, outcome: outcome})
	return outcome, err
}

func (s *standIn) handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	h := s.host
	h.calls.add(hostCall{copy: &c})
	message := shownMessage{digest: c.PublicationDigest, subject: c.Origin.Subject, event: c.Envelope.EventID, replay: c.Replay != ""}
	if message.replay {
		h.shown.add(message)
		return nativeclient.HostApplied, nil
	}
	key := hostKey{session: liveSession, digest: c.PublicationDigest}
	if h.down.Load() || !s.record.readable(key.session) {
		return nativeclient.HostWait, nil
	}
	if s.record.holds(key, h.clock.Now()) {
		return nativeclient.HostAlreadyApplied, nil
	}
	if err := s.dies(ctx, c, crashBeforeEffect); err != nil {
		return nativeclient.HostError, err
	}
	h.shown.add(message)
	if err := s.dies(ctx, c, crashAfterEffect); err != nil {
		return nativeclient.HostError, err
	}
	s.record.put(key, h.clock.Now())
	if err := s.dies(ctx, c, crashAfterRecord); err != nil {
		return nativeclient.HostError, err
	}
	return nativeclient.HostApplied, nil
}

func (s *standIn) ReportGap(_ context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	s.host.calls.add(hostCall{gap: &g})
	outcome := nativeclient.HostApplied
	key := g.RecordKey
	if g.RoleGap != nil {
		key = g.RoleGap.Digest
	}
	if key != "" && s.record.recordGap(liveSession, key, func() { s.host.shownGaps.add(g) }) {
		outcome = nativeclient.HostAlreadyApplied
	}
	s.host.answers.add(hostAnswer{call: hostCall{gap: &g}, outcome: outcome})
	return outcome, nil
}

func (s *standIn) WaitsForNewerReader(_ context.Context, c nativeclient.NewerFormatCopy) error {
	s.host.calls.add(hostCall{newer: &c})
	return nil
}

// ContextIsNew answers new for a context whose registration the host's record never began, and
// known for one it began.
func (s *standIn) ContextIsNew(_ context.Context, session, cid string, seen *time.Time) (bool, error) {
	isNew := !s.host.begun(cid)
	s.host.questions.add(hostQuestion{session: session, context: cid, seen: seen, isNew: isNew})
	return isNew, nil
}

func (s *standIn) WithheldCopies(_ context.Context, session, cid string, count uint64) error {
	s.host.withheld.add(hostWithheld{session: session, context: cid, count: count})
	return nil
}

func (s *standIn) AgentStream(_ context.Context, c nativeclient.AgentStreamControl) ([]byte, error) {
	s.host.calls.add(hostCall{control: &c})
	return nil, nil
}

func (s *standIn) SavedSourcePlace(_ context.Context, session, cid string, source *nativeclient.SourcePlace) {
	s.host.sources.add(savedSourceCall{session: session, context: cid, source: source})
}

// hostCrash is where a run of the host process dies: at step at of its handling of event's copy.
// The run closes reached there and takes no further step: it holds until the session closes, as
// the test closes it, and returns the session's end.
type hostCrash struct {
	event, at string
	reached   chan struct{}
}

func newCrash(event, at string) *hostCrash {
	return &hostCrash{event: event, at: at, reached: make(chan struct{})}
}

// dies holds the run at step at of its handling of c until ctx ends, and returns ctx's error, when
// the run's crash names that step of that copy; else it returns nil at once.
func (s *standIn) dies(ctx context.Context, c nativeclient.Copy, at string) error {
	if s.crash == nil || s.crash.event != c.Envelope.EventID || s.crash.at != at {
		return nil
	}
	close(s.crash.reached)
	<-ctx.Done()
	return ctx.Err()
}

// publication is one logical publish whose copies fan-out stores in a context's mailbox: its
// stated sender, its publication id and its original destination subject, which its digest
// covers; its source in ENVOY_NOTIFICATIONS; and the body its copies carry, the session's nth
// envelope (liveRig.envelope) unless body is set.
type publication struct {
	n         int
	sender    string
	id        native.PublicationID
	subject   string
	source    string
	sourceSeq uint64
	body      []byte
}

// newPublication is the peer session's nth publication to the session's own agent subject, under
// a fresh publication id, from sequence n of the source stream "source-stream".
func newPublication(n int) publication {
	return publication{n: n, sender: peerSession, id: native.MsgIDPublicationID(id.New()), subject: liveSendSubject, source: "source-stream", sourceSeq: uint64(n)}
}

// digest is p's publication digest, as fan-out computes the one each copy carries.
func (p publication) digest(t *testing.T) string {
	t.Helper()
	d, err := native.ComputePublicationDigest(p.sender, p.id, p.subject)
	if err != nil {
		t.Fatalf("the digest of publication %d: %v", p.n, err)
	}
	return d.String()
}

// copyIn stores a copy of p in context ctx's mailbox as fan-out stores one
// (native.BuildFanoutCopyHeader, less its mailbox fence, as catchuptest.Writer.SessionCopy stores a
// copy), with the origin project p's subject names, under ENVOY_MAILBOXES' identity now and with
// the retry nonce nonce, "" for none: fan-out stores a copy the stream still holds again under a
// nonce, which gives it a duplicate id of its own. It returns the sequence the stream stored it at.
func (r *liveRig) copyIn(ctx string, p publication, nonce string) uint64 {
	r.t.Helper()
	mailbox, err := native.SessionMailboxSubject(liveSession, ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	project, _, ok := contracts.SubjectProject(p.subject)
	if !ok || project == contracts.NoProject {
		r.t.Fatalf("publication %d's subject %q names no project", p.n, p.subject)
	}
	header, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   p.subject,
		SourceStreamID:  p.source,
		SourceSeq:       p.sourceSeq,
		Sender:          p.sender,
		PublicationID:   p.id,
		OriginProject:   project,
		MailboxSubject:  mailbox,
		MailboxStreamID: r.writer.MailboxIdentity(),
		SessionContexts: []string{ctx},
		ContextCap:      catchuptest.ContextCap,
		Nonce:           nonce,
	})
	if err != nil {
		r.t.Fatalf("the header of publication %d's copy: %v", p.n, err)
	}
	h := nats.Header(header.Map())
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	body := p.body
	if body == nil {
		body = r.envelope(p.n)
	}
	ack, err := r.operator.PublishMsg(testwait.Context(r.t), &nats.Msg{Subject: mailbox, Header: h, Data: body})
	if err != nil {
		r.t.Fatalf("store publication %d's copy: %v", p.n, err)
	}
	if ack.Duplicate {
		r.t.Fatalf("the stream took publication %d's copy as a duplicate of %d", p.n, ack.Sequence)
	}
	return ack.Sequence
}

// snapshot snapshots stream, as an operator's backup of NATS does (testnats.SnapshotStream).
func (r *liveRig) snapshot(stream string) testnats.StreamSnapshot {
	r.t.Helper()
	snap, err := testnats.SnapshotStream(testwait.Context(r.t), r.operator.Conn(), stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return snap
}

// restore restores stream from snap, as an operator's restore of NATS does: it deletes the stream
// and restores the snapshot in its place (testnats.RestoreStream), so the stream holds what the
// snapshot held, at its sequences, and nothing stored after it; and it waits until every member
// has applied the restored stream. A restore is made again when its first data message meets no
// responders, since the client's member may not know yet of the server's listener for that message.
func (r *liveRig) restore(stream string, snap testnats.StreamSnapshot) {
	r.t.Helper()
	testwait.Until(r.t, "the restore of "+stream, func() (error, bool) {
		if err := r.operator.DeleteStream(testwait.Context(r.t), stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			r.t.Fatalf("delete %s: %v", stream, err)
		}
		err := testnats.RestoreStream(testwait.Context(r.t), r.operator.Conn(), stream, snap)
		return err, err == nil
	})
	r.cluster.AwaitStreamApplied(r.t, testnats.CatchupStoreAccount, stream)
}

// awaitServed waits until a direct get through each member reads a position of the context that
// holds reports true of: a restored positions stream answers direct gets once its copies have taken
// the restore on, and a session's start reads its position by one.
func (r *liveRig) awaitServed(what string, holds func(native.NativePosition) bool) {
	r.t.Helper()
	key, err := native.NativePositionKeySubject(liveSession, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(r.t, testnats.CatchupStoreAccount, positionsDirectGet+key)
	for member := range r.cluster.Servers {
		reader := r.cluster.Connect(r.t, member, r.cluster.Session(r.t, liveSession, r.ctx))
		testwait.Until(r.t, fmt.Sprintf("%s, read through member %d", what, member), func() (string, bool) {
			read, err := nativeclient.ReadPosition(testwait.Context(r.t), reader, liveSession, r.ctx)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%+v", read.Position), read.Position != nil && holds(*read.Position)
		})
	}
}

// receipts is each position write of context ctx the session sent that handled a copy or passed
// one as a repeat, as receiptLine writes it, in the order it sent them. A session whose start
// found a position confirmed it first (confirmed), by writing it again, which is no receipt.
func receipts(t *testing.T, all []carried, ctx string, confirmed bool) []string {
	t.Helper()
	written := positionsWritten(t, all, ctx)
	if confirmed && len(written) > 0 {
		written = written[1:]
	}
	var lines []string
	for _, p := range written {
		if p.Outcome == native.OutcomeHandled || p.Outcome == native.OutcomeRepeat {
			lines = append(lines, receiptLine(p.MailboxSeq, p.Outcome, p.Repeats))
		}
	}
	return lines
}

// receiptLine is a position write that handled the copy at seq or passed it as a repeat: its
// mailbox_seq, its outcome and its repeats.
func receiptLine(seq uint64, outcome native.PositionOutcome, repeats uint64) string {
	return fmt.Sprintf("mailbox_seq %d %s, repeats %d", seq, outcome, repeats)
}

// awaitReceipts waits until the session's wire holds len(want) receipts of context ctx
// (receipts, after the start's confirmation when confirmed), and fails t unless they are want, in
// order.
func awaitReceipts(t *testing.T, tap *wireTap, ctx string, confirmed bool, want ...string) {
	t.Helper()
	got := awaitRecorded(t, fmt.Sprintf("%d receipts on the session's wire", len(want)), tap.carried, func(all []carried) ([]string, bool) {
		lines := receipts(t, all, ctx, confirmed)
		return lines, len(lines) >= len(want)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("the session wrote the receipts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// libs-v-restore-move-go, "restore/retry", "independent durable host record" and "restart"
// (libs-v-restore-move: "Snapshot through 50, durably handle P at 60, restart, restore and retry
// at 51 within 72 hours of first store ... Include rebuilt handled copies, unhandled retained
// sources, reused source sequences"), with the mutants "Sequence-only", "process-only" and
// "NATS-restored record". The session handles publications 1 and 2 in its context's mailbox, and
// NATS snapshots ENVOY_MAILBOXES then; publications 3 and P are stored after it, and the session
// handles them too, its position at P. The session and the host process restart, and NATS restores
// the stream from the snapshot under a new identity, which loses 3 and P. Within 72 hours of P's
// first store on the host's clock, fan-out stores P again at the first sequence after the
// snapshot; then U, a source no copy of which was made before, at the old position's sequence and
// with publication 3's source sequence under the restored source stream; then 3 again. The
// restarted session takes the stream_replaced path and reads the restored stream from its start:
// the host gets each copy with its publication's digest and original destination subject, answers
// already_applied for 1, 2, P and 3 from its record, which lives outside the session and NATS, and
// applied for U. The session writes each already_applied copy as a repeat, raising repeats, and U
// as handled, and the agent was shown each publication once. Catches: a session that filters the
// restored stream by the old stream's sequences, which loses U; a host record that does not outlive
// the host process, or that a restore of NATS takes back to the snapshot, which shows P and 3 a
// second time; and a session that writes a host's repeat as a handled receipt.
func TestLibsVRestoreMoveARestoredMailboxRetriesHandledCopiesAsRepeatsAndHandsOnTheRest(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	p1, p2, p3, P := newPublication(1), newPublication(2), newPublication(3), newPublication(4)
	first := []uint64{r.copyIn(r.ctx, p1, ""), r.copyIn(r.ctx, p2, "")}
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(nil) })
	r.hostShown(0, copyLine(first[0], 1), copyLine(first[1], 2))
	r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == first[1] })
	snap := r.snapshot(native.MailboxStream)
	later := []uint64{r.copyIn(r.ctx, p3, ""), r.copyIn(r.ctx, P, "")}
	r.hostShown(2, copyLine(later[0], 3), copyLine(later[1], 4))
	r.positionOf(r.ctx, "P's write", func(p native.NativePosition) bool { return p.MailboxSeq == later[1] })
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	host.clock.Advance(duplicateWindow - time.Hour)
	r.restore(native.MailboxStream, snap)
	identity := id.New()
	r.writer.SetMailboxIdentity(identity)
	U := newPublication(5)
	U.source, U.sourceSeq = "source-restored", p3.sourceSeq
	rebuilt := []uint64{r.copyIn(r.ctx, P, ""), r.copyIn(r.ctx, U, ""), r.copyIn(r.ctx, p3, "")}
	if rebuilt[0] != first[1]+1 || rebuilt[1] != later[1] {
		t.Fatalf("the restored stream stored P, U and 3 at %v, want P at %d, after the snapshot, and U at the old position %d", rebuilt, first[1]+1, later[1])
	}
	tap := newWireTap()
	r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(4, "gap "+native.GapKindStreamReplaced+" "+identity, "gap "+native.GapKindRetention+" "+identity,
		copyLine(first[0], 1), copyLine(first[1], 2), copyLine(rebuilt[0], 4), copyLine(rebuilt[1], 5), copyLine(rebuilt[2], 3))
	awaitReceipts(t, tap, r.ctx, true,
		receiptLine(first[0], native.OutcomeRepeat, 1), receiptLine(first[1], native.OutcomeRepeat, 2),
		receiptLine(rebuilt[0], native.OutcomeRepeat, 3), receiptLine(rebuilt[1], native.OutcomeHandled, 3),
		receiptLine(rebuilt[2], native.OutcomeRepeat, 4))
	if p := r.positionOf(r.ctx, "3's repeat", func(p native.NativePosition) bool { return p.MailboxSeq == rebuilt[2] }); p.Repeats != 4 || p.MailboxStreamID != identity {
		t.Fatalf("the position key holds %s with repeats %d, want 3's under %s with repeats 4", writeLine(p), p.Repeats, identity)
	}
	bySeq := map[uint64]publication{first[0]: p1, first[1]: p2, rebuilt[0]: P, rebuilt[1]: U, rebuilt[2]: p3}
	for _, c := range r.host.calls.all()[4:] {
		if c.copy == nil {
			continue
		}
		p := bySeq[c.copy.MailboxSeq]
		if c.copy.PublicationDigest != p.digest(t) || c.copy.Origin.Subject != p.subject || c.copy.MailboxSubject != r.mailbox {
			t.Fatalf("the host got the copy at %d of %s as digest %s, origin %s, want publication %d's digest %s and destination %s", c.copy.MailboxSeq, c.copy.MailboxSubject, c.copy.PublicationDigest, c.copy.Origin.Subject, p.n, p.digest(t), p.subject)
		}
	}
	host.shownOnce(t, p1, p2, p3, P, U)
}

// libs-v-restore-move-go, "position rollback/loss" (libs-v-restore-move: "positions restored to 45
// with the stream through 50 and missing positions"). The session handles the mailbox's copies and
// the host process restarts with it; then either NATS restores envoy_session_positions from a
// snapshot taken while the position stood two copies back, or the context's position key is
// purged. The restarted session reads from the position it finds, its start's restored one or none
// (a registration again, from read_seq 0), and the host answers already_applied for every copy
// it handled before: the session writes each as a repeat, raising repeats, and the agent was shown
// each publication once. Catches: a session that takes a position behind its mailbox as copies the
// host never had, or that writes a host's repeat as a handled receipt, and a host record that does
// not outlive the host process.
func TestLibsVRestoreMoveARolledBackOrLostPositionPassesHandledCopiesAsRepeats(t *testing.T) {
	t.Parallel()
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		host := r.durableHost()
		ps := []publication{newPublication(1), newPublication(2), newPublication(3), newPublication(4)}
		seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], "")}
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(nil) })
		r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
		r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
		r.readsEnded()
		snap := r.snapshot(positionsStream)
		seqs = append(seqs, r.copyIn(r.ctx, ps[2], ""), r.copyIn(r.ctx, ps[3], ""))
		r.hostShown(2, copyLine(seqs[2], 3), copyLine(seqs[3], 4))
		r.positionOf(r.ctx, "copy 4's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[3] })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		r.restore(positionsStream, snap)
		r.awaitServed("the restored position at copy 2", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
		tap := newWireTap()
		r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			tap.on(cfg)
			cfg.Host = host.run(nil)
		})
		r.hostShown(4, copyLine(seqs[2], 3), copyLine(seqs[3], 4))
		awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[2], native.OutcomeRepeat, 1), receiptLine(seqs[3], native.OutcomeRepeat, 2))
		r.positionOf(r.ctx, "copy 4's repeat, durable", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[3] && p.Repeats == 2 })
		host.shownOnce(t, ps...)
	})
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		host := r.durableHost()
		ps := []publication{newPublication(1), newPublication(2)}
		seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], "")}
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(nil) })
		r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
		r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		stream, err := r.operator.Stream(testwait.Context(t), positionsStream)
		if err != nil {
			t.Fatalf("open %s: %v", positionsStream, err)
		}
		if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject(keySubject(t, r.ctx))); err != nil {
			t.Fatalf("purge the context's position key: %v", err)
		}
		tap := newWireTap()
		r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			tap.on(cfg)
			cfg.Host = host.run(nil)
		})
		r.until("both copies at the restarted session's host", func() bool { return len(copiesAfter(r.host.calls.all(), 2)) >= 2 })
		admitted := r.registrationOn(tap)
		written := positionsWritten(t, tap.carried.all(), r.ctx)
		if len(written) == 0 || written[0].Outcome != native.OutcomeRegistered || written[0].ReadSeq != 0 ||
			written[0].RegistrationSeq != admitted.Commit.RegistrationSeq || written[0].RegistrationStream != admitted.Commit.RegistrationStream {
			t.Fatalf("the restarted session wrote %+v, want its registration first at read_seq 0 under commit %+v", written, admitted.Commit)
		}
		if got, want := copiesAfter(r.host.calls.all(), 2), []uint64{seqs[0], seqs[1]}; !slices.Equal(got, want) {
			t.Fatalf("with its position purged, the restarted session's host had the copies %v, want %v once each", got, want)
		}
		awaitReceipts(t, tap, r.ctx, false, receiptLine(seqs[0], native.OutcomeRepeat, 1), receiptLine(seqs[1], native.OutcomeRepeat, 2))
		r.positionOf(r.ctx, "copy 2's repeat, durable", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] && p.Repeats == 2 })
		host.shownOnce(t, ps...)
	})
}

// copiesAfter is the mailbox sequence of each copy among calls after the first skip calls, in the
// order the host had them.
func copiesAfter(calls []hostCall, skip int) []uint64 {
	var seqs []uint64
	for _, c := range calls[min(skip, len(calls)):] {
		if c.copy != nil {
			seqs = append(seqs, c.copy.MailboxSeq)
		}
	}
	return seqs
}

// libs-v-restore-move-go, "changed context" (libs-v-restore-move: "Repeat with a new context/copy
// id, another restart"), with the mutant "copy-id". The session handles publication P in its
// context's mailbox; then it restarts, with the host process, in a context of a wider scope, whose
// mailbox fan-out gives a copy of P under that mailbox's own copy id. The new context registers
// with the real service and reads its mailbox, and the host gets P's copy with P's digest, which
// its record holds for the receiving session: it answers already_applied, the session writes the
// new context's position as a repeat, and the agent was shown P once. Catches: a library that hands
// the host a key with the copy id or the context in it, which shows P a second time.
func TestLibsVRestoreMoveANewContextsCopyOfAHandledPublicationIsARepeat(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	P := newPublication(1)
	seq := r.copyIn(r.ctx, P, "")
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(nil) })
	r.hostShown(0, copyLine(seq, 1))
	r.positionOf(r.ctx, "P's write", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	moved := contextOf(t, "DOCS", "INFRA")
	again := r.copyIn(moved, P, "")
	mailbox, err := native.SessionMailboxSubject(liveSession, moved)
	if err != nil {
		t.Fatal(err)
	}
	tap := newWireTap()
	name := "nativeclient-moved-" + t.Name()
	r.startWith(r.cluster.URLs(), name, func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Token = tokenOf("DOCS", "INFRA")
		cfg.NATS = append(r.cluster.Session(t, liveSession, moved).Options(t), nats.Name(name))
		cfg.Host = host.run(nil)
	})
	var got *nativeclient.Copy
	r.until("P's copy in the new context's mailbox at the host", func() bool {
		for _, c := range r.host.calls.all()[1:] {
			if c.copy != nil {
				got = c.copy
				return true
			}
		}
		return false
	})
	if got.MailboxSubject != mailbox || got.MailboxSeq != again || got.PublicationDigest != P.digest(t) {
		t.Fatalf("the new context's host got the copy at %d of %s with digest %s, want P's copy at %d of %s with P's digest %s", got.MailboxSeq, got.MailboxSubject, got.PublicationDigest, again, mailbox, P.digest(t))
	}
	awaitReceipts(t, tap, moved, false, receiptLine(again, native.OutcomeRepeat, 1))
	r.positionOf(moved, "the new context's repeat, durable", func(p native.NativePosition) bool { return p.MailboxSeq == again && p.Repeats == 1 })
	host.shownOnce(t, P)
	questions := r.host.questions.all()
	if len(questions) != 1 || questions[0].context != moved || !questions[0].isNew {
		t.Fatalf("the moved context's questions %+v, want one answered new for %s", questions, moved)
	}
	if gaps := r.contextGaps(); len(gaps) != 0 {
		t.Fatalf("the proved-new context got gaps %+v, want none", gaps)
	}
}

// libs-v-restore-move-go, "distinct publication" (libs-v-restore-move: "distinct publications of
// one event"), with the mutant "event-id". The mailbox holds copies of two publications of one
// event: one envelope, under two publication ids. The host gets both, each with its own
// publication's digest, and shows each: the session writes each handled, and the agent was shown
// each publication once. Catches: a library that keys the host's record by the event id, whose
// second publication the host answers already_applied and the agent never sees.
func TestLibsVRestoreMoveDistinctPublicationsOfOneEventAreEachShownOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	event := r.envelope(1)
	one, other := newPublication(1), newPublication(1)
	one.body, other.body, other.sourceSeq = event, event, 2
	seqs := []uint64{r.copyIn(r.ctx, one, ""), r.copyIn(r.ctx, other, "")}
	tap := newWireTap()
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 1))
	awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[0], native.OutcomeHandled, 0), receiptLine(seqs[1], native.OutcomeHandled, 0))
	host.shownOnce(t, one, other)
}

// libs-v-restore-move-go, "authority outage" / "unavailable/lost initialized records wait"
// (libs-v-restore-move: "Stop the authority ...: handling and position wait"), with the mutant
// "unavailable-authority delivery". The mailbox holds copies 1 and 2, and the host's authority is
// down: the host answers wait for copy 1 and shows nothing. The session moves nothing: it gets
// copy 1 to the host again after each Periods.Retry on its clock, never copy 2, and its view and
// its position key stay at 0, with no receipt written. Once the authority is back, the next retry
// brings copy 1, which the host shows and records, then copy 2, and the session writes each
// handled. Catches: a session that advances past a copy its host could not record, which loses it,
// and one that hands the host the next copy while the one before waits.
func TestLibsVRestoreMoveAnUnavailableAuthorityHoldsHandlingAndThePosition(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	host.down.Store(true)
	ps := []publication{newPublication(1), newPublication(2)}
	seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], "")}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[0], 1), copyLine(seqs[0], 1))
	if v := r.view(s, "the host's wait taken", func(v nativeclient.ContextView) bool { return v.HostWaiting }); v.MailboxSeq != r.marker || v.ReadSeq != r.marker {
		t.Fatalf("with the host's authority down, the session's position is %+v, want it at its marker %d", v, r.marker)
	}
	if p, _, _ := r.storedPosition(r.ctx); p.MailboxSeq != r.marker {
		t.Fatalf("with the host's authority down, the position key holds %s", writeLine(p))
	}
	if got := receipts(t, tap.carried.all(), r.ctx, true); len(got) != 0 {
		t.Fatalf("with the host's authority down, the session wrote the receipts %q", got)
	}
	if shown := host.shown.all(); len(shown) != 0 {
		t.Fatalf("with its authority down, the host showed its agent %+v", shown)
	}

	host.down.Store(false)
	r.until("both copies shown to the host's agent", func() bool { return len(host.shown.all()) == 2 })
	got := copiesAfter(r.host.calls.all(), 0)
	if last := len(got) - 1; got[last] != seqs[1] || slices.ContainsFunc(got[:last], func(seq uint64) bool { return seq != seqs[0] }) {
		t.Fatalf("the host had the copies %v, want copy %d until the host took it, then copy %d", got, seqs[0], seqs[1])
	}
	awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[0], native.OutcomeHandled, 0), receiptLine(seqs[1], native.OutcomeHandled, 0))
	host.shownOnce(t, ps...)
}

// libs-v-restore-move-go, "marker/loss" (libs-v-restore-move: "lose an initialized record while
// retaining its marker: handling and position wait"), with the mutant "missing-marker fallback".
// The session handles copy 1, and the host process dies after it recorded copy 2 and before its
// answer, so the position stays at copy 1. Then the host's record of the session is lost while its
// initialization marker stays, and the session and the host process restart: the host answers wait
// for copy 2, which the session gets to the host again after each Periods.Retry, and its view and
// position key stay at copy 1. Once the host has its record back, copy 2 is answered
// already_applied, written as a repeat, and copy 3 handled; the agent was shown each copy once.
// Catches: a host that reads a lost initialized record as one that never held anything, which shows
// copy 2 a second time, and a session that advances while its host waits.
func TestLibsVRestoreMoveALostInitializedRecordHoldsHandlingUntilItIsBack(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	ps := []publication{newPublication(1), newPublication(2), newPublication(3)}
	seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], ""), r.copyIn(r.ctx, ps[2], "")}
	crash := newCrash("live-event-2", crashAfterRecord)
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(crash) })
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	testwait.Receive(t, "the host's death after copy 2's record", crash.reached)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	host.record.lose(liveSession)
	tap := newWireTap()
	restarted := r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(2, copyLine(seqs[1], 2), copyLine(seqs[1], 2), copyLine(seqs[1], 2))
	if v := r.view(restarted, "the host's wait taken", func(v nativeclient.ContextView) bool { return v.HostWaiting }); v.MailboxSeq != seqs[0] {
		t.Fatalf("with the host's record lost, the session's position is %+v, want it at copy 1, %d", v, seqs[0])
	}
	if p, _, _ := r.storedPosition(r.ctx); p.MailboxSeq != seqs[0] {
		t.Fatalf("with the host's record lost, the position key holds %s, want copy 1, %d", writeLine(p), seqs[0])
	}
	if got := receipts(t, tap.carried.all(), r.ctx, true); len(got) != 0 {
		t.Fatalf("with the host's record lost, the session wrote the receipts %q", got)
	}

	host.record.recover(liveSession)
	r.until("copy 3 shown to the host's agent", func() bool { return len(host.shown.all()) == 3 })
	got := copiesAfter(r.host.calls.all(), 2)
	if last := len(got) - 1; got[last] != seqs[2] || slices.ContainsFunc(got[:last], func(seq uint64) bool { return seq != seqs[1] }) {
		t.Fatalf("after the restart the host had the copies %v, want copy %d until the host took it, then copy %d", got, seqs[1], seqs[2])
	}
	awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[1], native.OutcomeRepeat, 1), receiptLine(seqs[2], native.OutcomeHandled, 1))
	host.shownOnce(t, ps...)
}

// libs-v-restore-move-go, "72-hour-after-handling retention with clock margin" (libs-v-restore-move:
// "Handle at hour 70 after first store, retain the record, retry at hour 80: already-applied is
// required whenever the key remains ... test both clock-skew signs and no count eviction"), with the
// mutants "count eviction" and "premature pruning". On the host's controlled clock P is first
// stored at hour 0; the session handles it, and restarts with the host process; then fan-out
// stores P again under a retry nonce, and the restarted session gets that copy to the host. In
// turn: P is handled at hour 70 and retried at hour 80; the host's clock reads a margin behind the
// first store at the handling, and the retry comes at hour 72, so the host counts 72 hours and the
// margin; it reads a margin ahead at the handling, so it counts 72 hours less the margin; and the
// record takes 10,000 entries of other sessions after P's. Each time the host answers
// already_applied, the session writes the retry as a repeat, and the agent was shown P once.
// Catches: a host record that prunes an entry before 72 hours after its handling and the margin,
// or that evicts by count, which shows P a second time.
func TestLibsVRestoreMoveTheRecordHoldsSeventyTwoHoursAfterHandlingPlusTheClockMargin(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// handled and retried are the host's clock at P's handling and at its retry, from its
		// first store; later is how many entries of other sessions the record takes after P's.
		handled, retried time.Duration
		later            int
	}{
		{"handled at hour 70 and retried at hour 80", 70 * time.Hour, 80 * time.Hour, 0},
		{"the host's clock a margin behind at the handling", -hostMargin, duplicateWindow, 0},
		{"the host's clock a margin ahead at the handling", hostMargin, duplicateWindow, 0},
		{"ten thousand later entries", 0, time.Hour, 10000},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			host := r.durableHost()
			stored := host.clock.Now()
			P := newPublication(1)
			first := r.copyIn(r.ctx, P, "")
			host.clock.Set(stored.Add(c.handled))
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(nil) })
			r.hostShown(0, copyLine(first, 1))
			r.positionOf(r.ctx, "P's write", func(p native.NativePosition) bool { return p.MailboxSeq == first })
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			for i := range c.later {
				host.record.put(hostKey{session: fmt.Sprintf("ses_other_%d", i), digest: fmt.Sprintf("%064x", i)}, host.clock.Now())
			}
			host.clock.Set(stored.Add(c.retried))
			retry := r.copyIn(r.ctx, P, id.New())
			tap := newWireTap()
			r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = host.run(nil)
			})
			r.hostShown(1, copyLine(retry, 1))
			awaitReceipts(t, tap, r.ctx, true, receiptLine(retry, native.OutcomeRepeat, 1))
			host.shownOnce(t, P)
		})
	}
}

// libs-v-restore-move-go, "crash" (libs-v-restore-move: "Crash before effect, after effect/flush
// before record, and after record before receipt: the middle crash may repeat without a
// transaction, but no message is lost"), with "restart" and the mutant "record-before-effect".
// The host process dies at one of the three steps of its handling of copy 1, and the session with
// it, before any receipt; the session and the host process restart, and the session gets copy 1
// to the host again: the host shows it (before the effect), shows it a second time (after the
// effect, before the record), or answers already_applied (after the record), and the session
// writes it handled, handled or as a repeat, then handles copy 2. Copy 1 was shown at least once
// in each run, twice only where the host died between its effect and its record. Catches: a host
// that records a message before it shows it, which loses copy 1 when it dies between the two, and a
// session that writes a receipt before its host's answer.
func TestLibsVRestoreMoveACrashAtAnyStepOfHandlingLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		at      string
		times   int
		outcome native.PositionOutcome
		repeats uint64
	}{
		{crashBeforeEffect, 1, native.OutcomeHandled, 0},
		{crashAfterEffect, 2, native.OutcomeHandled, 0},
		{crashAfterRecord, 1, native.OutcomeRepeat, 1},
	} {
		t.Run(c.at, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			host := r.durableHost()
			ps := []publication{newPublication(1), newPublication(2)}
			seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], "")}
			crash := newCrash("live-event-1", c.at)
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host.run(crash) })
			r.hostShown(0, copyLine(seqs[0], 1))
			testwait.Receive(t, "the host's death "+c.at, crash.reached)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			tap := newWireTap()
			r.startWith(r.cluster.URLs(), "nativeclient-restarted-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = host.run(nil)
			})
			r.hostShown(1, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
			awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[0], c.outcome, c.repeats), receiptLine(seqs[1], native.OutcomeHandled, c.repeats))
			times := map[string]int{}
			for _, m := range host.shown.all() {
				times[m.digest]++
			}
			if times[ps[0].digest(t)] != c.times || times[ps[1].digest(t)] != 1 {
				t.Fatalf("with the host dead %s, its agent was shown copy 1 %d times and copy 2 %d times, want %d and 1", c.at, times[ps[0].digest(t)], times[ps[1].digest(t)], c.times)
			}
		})
	}
}

// libs-v-restore-move-go, "return" (libs-v-restore-move: "retired/unknown return with follows/one
// gap"), with the mutant "dropped follows", and the order the Verification's preamble sets: a
// library that registers before its host's report succeeds fails. The context's registration, made
// with one follow, is retired by the real service (a retirement committed on its head) or unknown
// to it (its head key deleted, as collection deletes it), and the session's host holds two
// follows. The host holds its answer to the report (fakeHost.reportHold), and while it holds it no
// registration is on the session's wire (unregisteredWhileTheReportIsHeld). Then the session shows
// the host the copy stored meanwhile, and nothing more; it sends one registration, which
// acknowledges the binding of the challenge it was given under a change id it never sent and no
// record of the context holds (acknowledgedAnew), and carries the host's follows; the real service
// commits the new registration in force with them, the one the session reads under. Catches: a
// session that registers before its host's report succeeds, one that registers again with no
// follows or the old ones, which leaves the context following nothing it held, one that
// acknowledges another binding or reuses a change id, and one that shows the return as no gap or as
// more than one.
func TestLibsVRestoreMoveARetiredOrUnknownReturnRegistersWithTheFollowsAndShowsOneGap(t *testing.T) {
	t.Parallel()
	follows := []string{liveSendSubject, contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment")}
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			r.endRegistration(code)
			kind := nativeclient.GapContextRetired
			if code == listenerwire.CatchupRefusalUnknown {
				kind = nativeclient.GapContextUnknown
			}
			var recorded []string
			for _, record := range r.writer.Records(liveSession, r.ctx) {
				if record.Value != nil {
					recorded = append(recorded, record.Value.Change.ID, record.Value.Registration.ID)
				}
			}
			seq := r.store(1)
			tap := newWireTap()
			r.host.reportHold = make(chan struct{})
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Topics = slices.Clone(follows)
			})
			r.unregisteredWhileTheReportIsHeld(s, tap, r.ctx)
			want := []string{"gap " + kind + " " + r.writer.MailboxIdentity(), copyLine(seq, 1)}
			r.hostShown(0, want...)
			v := r.awaitView(s, "the copy's write under the registration again", func(v nativeclient.ContextView) bool {
				return v.Registered && v.MailboxSeq == seq && !v.Reading
			})
			r.positionOf(r.ctx, "the copy's write", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
			if got := shown(r.host.calls.all()); !slices.Equal(got, want) {
				t.Fatalf("the host was shown %q, want the one gap and the copy, %q", got, want)
			}
			sent := sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx))
			if len(sent) != 1 {
				t.Fatalf("the session sent %d registrations, want one", len(sent))
			}
			request := acknowledgedAnew(t, tap, r.ctx)
			if slices.Contains(recorded, request.Change) {
				t.Fatalf("the registration again went under change %s, which a record of the context holds, want a new one", request.Change)
			}
			if !slices.Equal(request.Topics, follows) {
				t.Fatalf("the registration again carries the follows %q, want the host's %q", request.Topics, follows)
			}
			head := r.headInForce(r.ctx)
			if head.Change.Kind != listenerwire.CatchupChangeRegistration || head.Registration.ContextRetirementPair == nil || head.Registration.Seq != v.RegistrationSeq || !slices.Equal(head.Follows, headFollows(t, follows...)) {
				t.Fatalf("the service holds the head %+v, want the registration the session reads under, %d, following %q", head, v.RegistrationSeq, follows)
			}
		})
	}
}

// replayIdentity is the operator identity of the replay subject the replay test asks on.
const replayIdentity = "operator-replay"

// libs-v-restore-move-go, "replay" (libs-v-restore-move: "marked replay without position change"),
// with the mutant "replay position writes". The session handles copies 1 and 2; then an operator
// asks the real service's replay of the context's mailbox from its start, and the service sends a
// replay frame of each copy on the context's live subject. The host gets copies 1 and 2 again,
// each marked with the operator's identity, and shows them as replays; the session writes nothing
// for them, so the one position write it sends after copy 2's receipt is copy 3's, stored next, at
// repeats 0, and the agent was shown each publication once beside the two replays. Catches: a
// session that writes a position, of any outcome, or raises repeats, for a replay's copy, or that
// hands it to the host unmarked, which the host takes for a retry of a handled message.
func TestLibsVRestoreMoveAnOperatorReplayReachesTheHostAsAReplayAndMovesNoPosition(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	ps := []publication{newPublication(1), newPublication(2), newPublication(3)}
	seqs := []uint64{r.copyIn(r.ctx, ps[0], ""), r.copyIn(r.ctx, ps[1], "")}
	tap := newWireTap()
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })

	subject, err := listenerwire.CatchupReplaySubject(replayIdentity)
	if err != nil {
		t.Fatal(err)
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupReplayRequest{RequestID: id.New(), SessionID: liveSession, ContextID: r.ctx, AfterSeq: 0})
	if err != nil {
		t.Fatal(err)
	}
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	reply, err := operator.RequestWithContext(testwait.Context(t), subject, body)
	if err != nil {
		t.Fatalf("ask the replay as the operator: %v", err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](reply.Data)
	if err != nil || answer.Result == nil || answer.Result.LastFrameSeq != seqs[1] {
		t.Fatalf("the replay was answered %s (%v), want a result whose last frame is %d", reply.Data, err, seqs[1])
	}
	r.hostShown(2, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	for _, c := range r.host.calls.all()[2:4] {
		if c.copy.Replay != replayIdentity {
			t.Fatalf("the host got the replay's copy at %d marked %q, want the operator's identity %q", c.copy.MailboxSeq, c.copy.Replay, replayIdentity)
		}
	}

	seqs = append(seqs, r.copyIn(r.ctx, ps[2], ""))
	r.hostShown(4, copyLine(seqs[2], 3))
	awaitReceipts(t, tap, r.ctx, true, receiptLine(seqs[0], native.OutcomeHandled, 0), receiptLine(seqs[1], native.OutcomeHandled, 0), receiptLine(seqs[2], native.OutcomeHandled, 0))
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	last := slices.IndexFunc(written, func(p native.NativePosition) bool {
		return p.MailboxSeq == seqs[1] && p.Outcome == native.OutcomeHandled
	})
	if after := written[last+1:]; len(after) != 1 || after[0].MailboxSeq != seqs[2] || after[0].Outcome != native.OutcomeHandled || after[0].Repeats != 0 {
		lines := make([]string, len(after))
		for i, p := range after {
			lines[i] = fmt.Sprintf("%s, repeats %d", writeLine(p), p.Repeats)
		}
		t.Fatalf("after copy %d's receipt the session wrote\n%s\nwant copy %d's receipt alone: the replays write no position", seqs[1], strings.Join(lines, "\n"), seqs[2])
	}
	host.shownOnce(t, ps...)
	replays := 0
	for _, m := range host.shown.all() {
		if m.replay {
			replays++
		}
	}
	if replays != 2 {
		t.Fatalf("the host's agent was shown %d replays, want copies 1 and 2 once each", replays)
	}
}

// libs-v-restore-move-go, "profile-decoding" (libs-v-restore-move: "admission-profile decoding
// only"). A token answer, as the token service sends it, is decoded and a session of the context
// it names started with it on real NATS, once for an answer naming the native profile and once for
// one naming another: each session reads its context's copy to the host, and each exposes the
// admission profile and its version as the answer named them, as data, and nothing else of the
// session differs. Catches: a library that selects a transport by the profile, which refuses or
// routes elsewhere the session of the other profile, and one that exposes a profile of its own in
// place of the decoded one.
func TestLibsVRestoreMoveTheAdmissionProfileIsDecodedAndExposedAsDataAlone(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	for i, profile := range []struct{ name, version string }{{"native", "1"}, {"legacy", "2"}} {
		text := fmt.Sprintf(`{"admission_profile":%q,"admission_profile_version":%q,"scope":"person","read_only":false,"approve_only":false,"projects":["INFRA"]}`, profile.name, profile.version)
		token, err := native.DecodeTokenAnswer([]byte(text))
		if err != nil {
			t.Fatalf("decode the token answer %s: %v", text, err)
		}
		seq := r.store(i + 1)
		s := r.startWith(r.cluster.URLs(), fmt.Sprintf("nativeclient-%s-%s", profile.name, t.Name()), func(cfg *nativeclient.SessionConfig) { cfg.Token = token })
		r.hostShown(i, copyLine(seq, i+1))
		if got := s.Token(); got.AdmissionProfile != profile.name || got.AdmissionProfileVersion != profile.version || got.Scope != "person" || !slices.Equal(got.Projects, []string{"INFRA"}) {
			t.Fatalf("the session started on %s exposes %+v", text, got)
		}
		if s.Context() != r.ctx {
			t.Fatalf("the session of the %s profile runs context %s, want %s", profile.name, s.Context(), r.ctx)
		}
		r.positionOf(r.ctx, "the copy's write", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// libs-v-restore-move-go, "body" with the mutant "an empty delivered body" (libs-v-restore-move:
// "empty/oversized send refusal ... empty delivery fail too"): no empty message reaches a
// recipient. The context's mailbox holds a copy of no body, as a publisher outside the library can
// store one, and a valid copy after it: the session dead-letters the empty copy through the real
// service and shows the host the valid one alone. The session's own send of an envelope with no
// text to read, a blank payload_summary and no payload, is refused as an envelope that does not
// validate before anything goes out, and the stream holds nothing on its subject. Catches: a
// session that hands its host a copy of no body as a message, and one that sends a message with no
// text.
func TestLibsVRestoreMoveNoEmptyBodyIsSentOrShownToTheHost(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	empty := r.plant(plantedCopy{origin: liveSendSubject, project: "INFRA"})
	seq := r.store(2)
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	r.hostShown(0, copyLine(seq, 2))
	r.positionOf(r.ctx, "the valid copy's write", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
	if calls := shown(r.host.calls.all()); len(calls) != 1 {
		t.Fatalf("the host was shown %q, want the valid copy alone", calls)
	}
	records := r.deadLetters()
	if len(records) != 1 || records[0].MailboxSeq != empty || records[0].Reason != nativeclient.CountEnvelopeRefused {
		t.Fatalf("the service holds the dead letters %+v, want the empty copy's at %d, refused %s", records, empty, nativeclient.CountEnvelopeRefused)
	}

	env := liveSendEnvelope(liveSendSubject, "agent", 3)
	env.PayloadSummary, env.Payload = " ", ""
	_, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), env)
	refusedAs(t, err, publish.ReasonEnvelope)
	if n := r.sentOn(liveSendSubject); n != 0 {
		t.Fatalf("the stream holds %d messages on %s after the empty send", n, liveSendSubject)
	}
}

// libs-v-merged-view-go, markerless forced restart case 4, both runs, on the real catch-up service,
// whose tail answer names restored_through from the stream's recovery record. N stays connected
// across the restore, so its first frame under the new identity starts the one tail read: the
// proxy holds that request while the new stream holds that one frame of N's, and the frames stored
// after it start no other. Catches: a library that starts the tail read at a later frame, or one
// for each frame, waiting for a marker before taking the identity, the old position or watermark
// kept, activation at the kept marker, which loses the owed sibling copy, and a handled copy shown
// again.
func TestLibsVMarkerlessRestoreRestartsTheViewBeforeCopiesAndKeepsTheHostsDigestRecord(t *testing.T) {
	t.Parallel()
	for _, kept := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept-marker=%t", kept), func(t *testing.T) {
			t.Parallel()
			runMarkerlessRestore(t, kept, false)
		})
	}
}

// libs-v-merged-view-go case 6 on the real service: invalid recovery metadata makes its first tail
// answer unavailable; the retry, after the record is valid, decides case 4's second run. Catches:
// a refusal taken as an answer with no restored_through, which activates at the kept marker.
func TestLibsVMarkerlessRestoreAnUnavailableTailWaitsForTheRecordedBoundary(t *testing.T) {
	t.Parallel()
	runMarkerlessRestore(t, true, true)
}

func runMarkerlessRestore(t *testing.T, keptMarker, unavailable bool) {
	t.Helper()
	r := newLiveRig(t, true)
	oldIdentity := r.writer.MailboxIdentity()
	if keptMarker {
		r.position()
	} else {
		r.registeredPosition()
	}
	kept := r.marker
	host := r.durableHost()
	p1, p2, p3, P, U, sibling, further := newPublication(1), newPublication(2), newPublication(3), newPublication(4), newPublication(5), newPublication(6), newPublication(7)
	first := []uint64{r.copyIn(r.ctx, p1, ""), r.copyIn(r.ctx, p2, "")}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(0, copyLine(first[0], 1), copyLine(first[1], 2))
	active := r.awaitView(s, "N's first read under the old identity", func(v nativeclient.ContextView) bool {
		return v.MailboxSeq == first[1] && !v.Reading
	})
	if active.Activated != keptMarker || active.MailboxStreamID != oldIdentity {
		t.Fatalf("N before restore: %+v, want it activated %t under %s", active, keptMarker, oldIdentity)
	}
	r.positionOf(r.ctx, "the snapshot's last handled copy", func(p native.NativePosition) bool { return p.MailboxSeq == first[1] })
	through := r.writer.MailboxTail()
	snap := r.snapshot(native.MailboxStream)
	if !keptMarker {
		r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
		// A copy stored during the read that ends at the marker would come in it and live too.
		r.awaitView(s, "N activated at its marker", func(v nativeclient.ContextView) bool { return v.Activated && !v.Reading })
	}
	later := []uint64{r.copyIn(r.ctx, p3, ""), r.copyIn(r.ctx, P, "")}
	r.hostShown(2, copyLine(later[0], 3), copyLine(later[1], 4))
	old := r.positionOf(r.ctx, "the old position and watermark", func(p native.NativePosition) bool { return p.MailboxSeq == later[1] })
	if old.ReadSeq == 0 || old.AccountedAt.IsZero() {
		t.Fatalf("N's old position %+v has no position or watermark", old)
	}
	r.awaitView(s, "the old read ended", func(v nativeclient.ContextView) bool { return !v.Reading && v.MailboxSeq == later[1] })
	r.readsEnded()
	host.shownOnce(t, p1, p2, p3, P)
	tailSubject := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	tailsBefore := len(sentOn(tap.carried.all(), tailSubject))
	base := len(tap.carried.all())
	hold := proxy.Withhold(tailSubject, "")
	defer hold.Release()
	r.restore(native.MailboxStream, snap)
	identity := id.New()
	recovery := listenerwire.CatchupRecoveryRecord{
		RecoveryID: id.New(), PreviousStreamID: oldIdentity, StreamID: identity, RestoredThrough: through,
	}
	r.writer.RestoreMailboxes(recovery)
	if unavailable {
		setRestoreMetadata(t, r, identity, "{")
	}
	rebuilt := []uint64{r.copyIn(r.ctx, P, "")}
	r.awaitView(s, "N's first frame under the new identity taken", func(v nativeclient.ContextView) bool {
		return slices.Contains(v.Live, rebuilt[0])
	})
	r.flushed(s)
	if n := len(sentOn(tap.carried.all(), tailSubject)) - tailsBefore; n != 1 {
		t.Fatalf("N's first frame under the new identity started %d tail reads, want one", n)
	}
	testwait.Receive(t, "the tail request N's first frame under the new identity started", hold.Held())
	rebuilt = append(rebuilt, r.copyIn(r.ctx, U, ""), r.copyIn(r.ctx, p3, ""))
	var owed uint64
	if keptMarker {
		owed = r.copyIn(contextOf(t, "DOCS", "INFRA"), sibling, "")
	}
	copiedAgain := storeRestoreMarker(t, r, r.registration)
	if rebuilt[1] > old.MailboxSeq || copiedAgain <= through || kept > through || (keptMarker && (owed <= kept || owed >= copiedAgain)) {
		t.Fatalf("restore fixture: unhandled copy %d, old position %d, kept marker %d, boundary %d, sibling %d, copied-again marker %d", rebuilt[1], old.MailboxSeq, kept, through, owed, copiedAgain)
	}
	reader := &bus.Client{Conn: r.operator.Conn()}
	for seq := uint64(1); seq <= copiedAgain; seq++ {
		item, err := reader.MessageAt(testwait.Context(t), native.MailboxStream, seq)
		if err != nil {
			t.Fatal(err)
		}
		if marker := nats.Header(item.Header).Get(native.HeaderMarker); marker == native.MarkerRebuildComplete || nats.Header(item.Header).Get(native.HeaderGapKind) == native.GapKindStreamReplaced {
			t.Fatalf("markerless mailbox contains %s at %d: %v", marker, seq, item.Header)
		}
	}
	r.awaitView(s, "N's later frames under the new identity taken", func(v nativeclient.ContextView) bool {
		return slices.Contains(v.Live, copiedAgain)
	})
	r.flushed(s)
	if n := len(sentOn(tap.carried.all(), tailSubject)) - tailsBefore; n != 1 {
		t.Fatalf("the new stream's frames started %d tail reads before an answer, want one", n)
	}
	beforeRetry := r.clock.Armed()
	hold.Release()
	_, _, prefix := r.subjects()
	if unavailable {
		refused := awaitRecorded(t, "unavailable tail on the canonical wire", tap.carried, func(all []carried) (listenerwire.CatchupTailAnswer, bool) {
			sent := sentOn(all, tailSubject)
			if len(sent) <= tailsBefore {
				return listenerwire.CatchupTailAnswer{}, false
			}
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](sent[tailsBefore].body)
			if err != nil {
				t.Fatal(err)
			}
			return deliveredAnswer(all, prefix, req.RequestID, func(a listenerwire.CatchupTailAnswer) bool {
				return a.RequestID == req.RequestID && a.Refusal != nil
			})
		})
		if refused.Refusal.Code != listenerwire.CatchupRefusalUnavailable || refused.Result != nil {
			t.Fatalf("metadata read answered %+v, want unavailable only", refused)
		}
		retry := time.Duration(*refused.Refusal.RetryAfterMs) * time.Millisecond
		writes := func() int {
			return len(positionsWritten(t, tap.carried.all()[base:], r.ctx))
		}
		testwait.Until(t, "the refused tail processed", func() (struct{}, bool) {
			armed := slices.ContainsFunc(r.clock.Armed(), func(at time.Time) bool {
				return !slices.Contains(beforeRetry, at) && !at.After(r.clock.Now().Add(retry))
			})
			return struct{}{}, armed || len(r.host.calls.all()) > 4 || writes() > 0
		})
		v, err := s.View(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if v.Held != oldIdentity || v.MailboxStreamID != oldIdentity || v.MailboxSeq != old.MailboxSeq || v.ReadSeq != old.ReadSeq || len(r.host.calls.all()) != 4 || writes() != 0 {
			t.Fatalf("unavailable established identity, wrote position, activated or delivered: view %+v, host %q, %d position writes", v, shown(r.host.calls.all()), writes())
		}
		r.writer.RestoreMailboxes(recovery)
	}
	tail := r.tailResult(tap, tailSubject, prefix, tailsBefore)
	if tail.MailboxStreamID != identity || tail.TailSeq != copiedAgain || tail.RestoredThrough == nil || *tail.RestoredThrough != through {
		t.Fatalf("tail on the real wire %+v, want new identity %s at %d with restored_through %d", tail, identity, copiedAgain, through)
	}
	if n := len(sentOn(tap.carried.all(), tailSubject)) - tailsBefore; unavailable && n != 2 {
		t.Fatalf("after unavailable the library sent %d tail reads for the new identity, want the refused one and one retry", n)
	}
	var reset native.NativePosition
	r.until("the first position write under the new identity", func() bool {
		for _, p := range positionsWritten(t, tap.carried.all()[base:], r.ctx) {
			if p.MailboxStreamID == identity {
				reset = p
				return true
			}
		}
		return false
	})
	if reset.MailboxSeq != 0 || reset.ReadSeq != 0 || reset.AccountedSeq != 0 || !reset.AccountedAt.IsZero() || reset.Outcome != native.OutcomeGap {
		t.Fatalf("first new-identity position %+v, want zero position, no watermark and outcome gap", reset)
	}
	wantCalls := []string{"gap " + native.GapKindStreamReplaced + " " + identity, "gap " + native.GapKindRetention + " " + identity,
		copyLine(first[0], 1), copyLine(first[1], 2), copyLine(rebuilt[0], 4), copyLine(rebuilt[1], 5), copyLine(rebuilt[2], 3)}
	wantSeqs := []uint64{first[0], first[1], rebuilt[0], rebuilt[1], rebuilt[2]}
	// The live frame of a marker that activates N comes again in the read it starts, one repeat.
	repeats := old.Repeats
	wantReceipts := []string{
		receiptLine(first[0], native.OutcomeRepeat, repeats+1), receiptLine(first[1], native.OutcomeRepeat, repeats+2),
		receiptLine(rebuilt[0], native.OutcomeRepeat, repeats+3), receiptLine(rebuilt[1], native.OutcomeHandled, repeats+3),
		receiptLine(rebuilt[2], native.OutcomeRepeat, repeats+4),
	}
	if keptMarker {
		wantCalls = append(wantCalls, copyLine(owed, 6))
		wantSeqs = append(wantSeqs, owed)
		wantReceipts = append(wantReceipts, receiptLine(rebuilt[2], native.OutcomeHandled, repeats+4))
	}
	r.hostShown(4, wantCalls...)
	r.awaitView(s, "the copied-again registration marker passed", func(v nativeclient.ContextView) bool {
		return v.ReadSeq >= copiedAgain && !v.Reading
	})
	gotReceipts := receipts(t, tap.carried.all()[base:], r.ctx, false)
	if !slices.Equal(gotReceipts, wantReceipts) {
		t.Fatalf("restored receipts %q, want %q", gotReceipts, wantReceipts)
	}
	var copies []hostAnswer
	for _, answer := range host.answers.all()[4:] {
		if answer.call.copy != nil {
			copies = append(copies, answer)
		}
	}
	if len(copies) != len(wantSeqs) {
		t.Fatalf("host answered %d restored copies, want all %v", len(copies), wantSeqs)
	}
	for i, answer := range copies {
		want := nativeclient.HostAlreadyApplied
		if i == 3 || i == 5 {
			want = nativeclient.HostApplied
		}
		if answer.call.copy.MailboxSeq != wantSeqs[i] || answer.outcome != want {
			t.Fatalf("restored copy %d: sequence %d answered %s, want sequence %d answered %s", i, answer.call.copy.MailboxSeq, answer.outcome, wantSeqs[i], want)
		}
	}
	assertLiveAfterRestore(t, r, s, tap, copiedAgain, further)
	shownOnce := []publication{p1, p2, p3, P, U, further}
	if keptMarker {
		shownOnce = append(shownOnce, sibling)
	}
	host.shownOnce(t, shownOnce...)
}

func setRestoreMetadata(t *testing.T, r *liveRig, identity, text string) {
	t.Helper()
	stream, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	info.Config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = text
	if _, err := r.operator.UpdateStream(testwait.Context(t), info.Config); err != nil {
		t.Fatal(err)
	}
}

// storeRestoreMarker stores in the context's mailbox, under the identity ENVOY_MAILBOXES holds, the
// marker of the registration whose record is at registration that fan-out's rebuild stores again,
// with the header native.BuildFanoutMarkerHeader builds less its mailbox fence. The marker keeps
// its copy id, which the restored stream answers as a duplicate of a marker the restore kept, so it
// goes under a nonce, as fan-out stores it again; it returns the sequence the stream stored it at.
func storeRestoreMarker(t *testing.T, r *liveRig, registration uint64) uint64 {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind: native.MarkerRegistration, MailboxSubject: r.mailbox, MailboxStreamID: r.writer.MailboxIdentity(),
		SourceStreamID: r.writer.NotificationsIdentity(), SourceSeq: registration, Nonce: id.New(),
		RegistrationOrigin: r.writer.NotificationsIdentity(), RegistrationRevision: 1, NotificationsStreamID: r.writer.NotificationsIdentity(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := nats.Header(header.Map())
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	ack, err := r.operator.PublishMsg(testwait.Context(t), &nats.Msg{Subject: r.mailbox, Header: h})
	if err != nil || ack.Duplicate {
		t.Fatalf("store the marker of registration %d again: %+v, %v", registration, ack, err)
	}
	return ack.Sequence
}

func assertLiveAfterRestore(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, point uint64, p publication) {
	t.Helper()
	countDrops := func() int {
		n := 0
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountNotInView || c.Reason == nativeclient.CountDuplicate {
				n++
			}
		}
		return n
	}
	readSubject := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	beforeReads := len(sentOn(tap.carried.all(), readSubject))
	beforeCalls := len(r.host.calls.all())
	beforeDrops := countDrops()
	seq := r.copyIn(r.ctx, p, "")
	r.hostShown(beforeCalls, copyLine(seq, p.n))
	r.awaitView(s, "the further copy handled live", func(v nativeclient.ContextView) bool { return v.MailboxSeq == seq && !v.Reading })
	if reads := sentOn(tap.carried.all(), readSubject); len(reads) != beforeReads {
		t.Fatalf("further copy %d started a merged read: %d reads before, %d after", seq, beforeReads, len(reads))
	}
	if drops := countDrops(); drops != beforeDrops {
		t.Fatalf("further copy's live frame was dropped: %d before, %d after", beforeDrops, drops)
	}
	if got, known := r.activation(s); !known || got != point {
		t.Fatalf("activation (%d,%t), want marker %d", got, known, point)
	}
}

// With no recovery record, the tail answer leaves restored_through out and N activates at its
// registration marker. With a recovery record whose boundary is 0, the restore kept nothing, so
// fan-out stores the owed sibling copy, then N's registration marker again, then a copy of N's own
// subject, then rebuild_complete: N activates at the re-stored marker, and the host is shown the
// sibling copy and N's own copy. Each run then takes a further copy live. Catches: waiting for a
// boundary when the field is absent, and activating only at a rebuild_complete, which drops N's
// own copy.
func TestLibsVRestoreBoundaryAbsentAndZeroActivateAtTheirOwnMarkers(t *testing.T) {
	t.Parallel()
	for _, zero := range []bool{false, true} {
		t.Run(fmt.Sprintf("present-zero=%t", zero), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			oldIdentity := r.writer.MailboxIdentity()
			first, second := r.store(1), r.store(2)
			tap := newWireTap()
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
			r.hostShown(0, copyLine(first, 1), copyLine(second, 2))
			r.awaitView(s, "old stream read ended", func(v nativeclient.ContextView) bool { return v.MailboxSeq == second && !v.Reading })
			r.readsEnded()
			tailSubject := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
			tailsBefore := len(sentOn(tap.carried.all(), tailSubject))
			hold := proxy.Withhold(tailSubject, "")
			defer hold.Release()
			r.replaceMailboxes()
			identity := id.New()
			if zero {
				r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: id.New(), PreviousStreamID: oldIdentity, StreamID: identity})
			} else {
				r.writer.SetMailboxIdentity(identity)
			}
			owed := r.copyIn(contextOf(t, "DOCS", "INFRA"), newPublication(3), "")
			point := storeRestoreMarker(t, r, r.registration)
			shown := []string{"gap " + native.GapKindStreamReplaced + " " + identity, "gap " + native.GapKindRetention + " " + identity, copyLine(owed, 3)}
			further := newPublication(4)
			if zero {
				own := r.copyIn(r.ctx, newPublication(4), "")
				r.writer.Marker(liveSession, r.ctx, native.MarkerRebuildComplete, "", "")
				shown = append(shown, copyLine(own, 4))
				further = newPublication(5)
			}
			testwait.Receive(t, "the new marker's identity tail", hold.Held())
			hold.Release()
			_, _, prefix := r.subjects()
			tail := r.tailResult(tap, tailSubject, prefix, tailsBefore)
			if tail.MailboxStreamID != identity || (tail.RestoredThrough != nil) != zero || (zero && *tail.RestoredThrough != 0) {
				t.Fatalf("boundary answer %+v, want present-zero %t under %s", tail, zero, identity)
			}
			r.hostShown(2, shown...)
			r.awaitView(s, "the merged read ended past the activation marker", func(v nativeclient.ContextView) bool { return v.ReadSeq >= point && !v.Reading })
			assertLiveAfterRestore(t, r, s, tap, point, further)
		})
	}
}

// libs-v-restore-move-go reload-state case, its second run and its three added contexts on the real
// service and a role-service stand-in. Each own-mailbox retention gap names exactly the issue state
// of the applied follows; the role gap names none, and the held follow change is not applied. In
// the first run the document followed is of DOCS, a project no other follow names, so naming it
// adds an entry; in the second the context follows only a GitHub repository and a Dispatch
// document, beside its direct mail and the role mail it holds, and its gap report names nothing.
// Expected rows are written by hand from the shared classification's rules. Each gap report is
// compared whole: its kind, its range, its stream identity, the role gap's marker and its reload
// list, and no other field. The context's next stored copy is the next thing the host is shown
// after the direct mail. Catches: a library that names the document or the GitHub follow, direct
// mail or role mail as reloadable; a gap report that names a lost message by its position or
// digest, or sets any other field; and a library that, because the list is not empty, gives the
// host a copy for the gap or reports the gap again as resolved.
func TestLibsVRestoreMoveGapReloadStateUsesOnlyAppliedIssueFollows(t *testing.T) {
	t.Parallel()
	const (
		document = "notifications.dispatch.document.DOCS.design.updated"
		github   = "notifications.github.example.repo.>"
	)
	for _, tc := range []struct {
		name    string
		follows []string
		want    []nativeclient.IssueState
		// role holds a role mailbox, which meets a gap; pending holds a follow change unapplied.
		role, pending bool
	}{
		{
			name: "mixed-applied-and-pending",
			follows: []string{
				"notifications.dispatch.issue.INFRA.INFRA-1.>",
				"notifications.dispatch.issue.INFRA-2.>",
				"notifications.dispatch.issue.INFRA.>",
				"notifications.dispatch.issue.*.*.>",
				document,
				github,
			},
			want: []nativeclient.IssueState{
				{Kind: "scope"},
				{Kind: "project", Project: "INFRA"},
				{Kind: "issue", Project: "INFRA", Key: "INFRA-1"},
				{Kind: "issue", Project: "INFRA", Key: "INFRA-2"},
			},
			role:    true,
			pending: true,
		},
		{name: "github-document-direct-and-role-mail", follows: []string{github, document}, role: true},
		{name: "project-event-filter", follows: []string{"notifications.dispatch.issue.QA.*.comment.created"},
			want: []nativeclient.IssueState{{Kind: "project", Project: "QA"}}},
		{name: "old-wildcard-filter", follows: []string{"notifications.dispatch.issue.*.comment.created"},
			want: []nativeclient.IssueState{{Kind: "scope"}}},
		{name: "dispatch-wide", follows: []string{"notifications.dispatch.>"},
			want: []nativeclient.IssueState{{Kind: "scope"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.registration = r.writer.ContextRecord(listenerwire.CatchupContextRecord{
				SessionID: liveSession, ContextID: r.ctx, Kind: listenerwire.CatchupContextRegistration,
				Change: id.New(), Scope: liveToken.Scope, Projects: liveToken.Projects, Topics: tc.follows,
				MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
			})
			revision := r.writer.Position(liveSession, r.ctx, native.NativePosition{
				MailboxStreamID: r.writer.MailboxIdentity(), RegistrationSeq: r.registration, Outcome: native.OutcomeRegistered,
			})
			r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
			direct := r.store(8)
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			readHold := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), "")
			defer readHold.Release()
			var role *roleService
			if tc.role {
				role = newRoleService(r)
			}
			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				cfg.Topics = slices.Clone(tc.follows)
				if role != nil {
					cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 0)}
				}
			})
			testwait.Receive(t, "the initial read held before its retention gap", readHold.Held())
			var followDone <-chan error
			cancel := func() {}
			if tc.pending {
				followHold := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbFollow, r.ctx), "")
				defer followHold.Release()
				var ctx context.Context
				ctx, cancel = context.WithCancel(testwait.Context(t))
				defer cancel()
				followDone = topicCall(func() error {
					return s.Follow(ctx, r.ctx, []string{"notifications.dispatch.issue.OPS.OPS-99.>"})
				})
				testwait.Receive(t, "the unapplied follow held on the wire", followHold.Held())
				pendingTopic(t, "the unapplied follow", followDone)
			}
			readHold.Release()
			r.hostShown(0, r.gapLine(), copyLine(direct, 8))
			r.awaitView(s, "the retention read completed", func(v nativeclient.ContextView) bool { return !v.Reading && v.MailboxSeq == direct })
			next := r.store(9)
			r.hostShown(0, r.gapLine(), copyLine(direct, 8), copyLine(next, 9))
			var own nativeclient.Gap
			for _, call := range r.host.calls.all() {
				if call.gap != nil && call.gap.RoleGap == nil {
					own = *call.gap
					break
				}
			}
			wantOwn := nativeclient.Gap{Kind: native.GapKindRetention, MailboxStreamID: r.writer.MailboxIdentity(), FirstSeq: direct, ReloadableIssueState: tc.want}
			if !reflect.DeepEqual(own, wantOwn) {
				t.Fatalf("own gap %+v, want %+v: retention from %d with exactly the reloadable issue state", own, wantOwn, direct)
			}
			if role != nil {
				role.push(stored{seq: 12, gapKind: native.GapKindRetention, from: 4, through: 9})
				g := awaitRecorded(t, "the role retention gap", r.host.calls, func(calls []hostCall) (nativeclient.Gap, bool) {
					for _, call := range calls {
						if call.gap != nil && call.gap.RoleGap != nil {
							return *call.gap, true
						}
					}
					return nativeclient.Gap{}, false
				})
				from, through := uint64(4), uint64(9)
				digest, err := native.GapRangeDigest(role.subject, r.writer.MailboxIdentity(), from, through)
				if err != nil {
					t.Fatal(err)
				}
				want := nativeclient.Gap{
					Kind: native.GapKindRetention, MailboxStreamID: r.writer.MailboxIdentity(), MailboxSubject: role.subject, MailboxSeq: 12,
					RoleGap: &native.FrameGap{Kind: native.GapKindRetention, Form: native.GapFormRange, From: &from, Through: &through, Digest: digest},
				}
				state := g.ReloadableIssueState
				g.ReloadableIssueState = nil
				if len(state) != 0 || !reflect.DeepEqual(g, want) {
					got, _ := json.Marshal(g.RoleGap)
					wanted, _ := json.Marshal(want.RoleGap)
					t.Fatalf("role gap %+v %s with reloadable state %+v, want %+v %s: retention (4,9] under its marker 12 and no reloadable state", g, got, state, want, wanted)
				}
			}
			if tc.pending {
				pendingTopic(t, "the unapplied follow", followDone)
				cancel()
				if err := testwait.Receive(t, "the cancelled follow caller", followDone); !errors.Is(err, context.Canceled) {
					t.Fatalf("pending follow caller returned %v, want context cancellation", err)
				}
			}
		})
	}
}
