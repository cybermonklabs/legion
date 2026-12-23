package envoyload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// lostTestMailboxIdentity is ENVOY_MAILBOXES' identity in a lostTestRig, which each copy and marker
// names.
const lostTestMailboxIdentity = "mailboxes-1"

// lostTestControlIdentity is ENVOY_CONTROL's identity in a lostTestRig, which each pass record
// names.
const lostTestControlIdentity = "control-1"

// lostTestRig is a native step's streams once it settled, on one server: ENVOY_NOTIFICATIONS of
// identity, which holds the authority index at index, and ENVOY_MAILBOXES, each read through its
// account's operator connection as a native run reads it, and the run's ledger, in which the
// workload's project holds the repositories it was given.
type lostTestRig struct {
	t        *testing.T
	ctx      context.Context
	js       jetstream.JetStream
	identity string
	index    uint64
	w        *loadWorkload
	lastPass uint64
}

func newLostTestRig(t *testing.T, repositories ...string) *lostTestRig {
	t.Helper()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	r := &lostTestRig{t: t, ctx: ctx, js: js, identity: "notifications-1",
		w: &loadWorkload{native: &nativeWorkload{storeConns: map[string]*nats.Conn{}, ledger: newNativeLedger(map[string][]string{workloadProject: repositories})}}}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{native.AuthorityPassSubject, native.AuthorityIndexSubject, contracts.GithubTopicPrefix + ">"},
		Metadata: map[string]string{bus.StreamIDMetadataKey: r.identity}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.>"}, AllowMsgTTL: true}); err != nil {
		t.Fatal(err)
	}
	for _, account := range nativeaccounts.StoreAccounts {
		r.w.native.storeConns[account] = conn
	}
	index, err := listenerwire.EncodeCatchup(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}})
	if err != nil {
		t.Fatal(err)
	}
	r.index = r.publish(native.AuthorityIndexSubject, nil, index)
	return r
}

// follow registers a context of session sid, in the workload's project, following repository's
// GitHub events, and answers it as the ledger names it, <sid>/<ctx>.
func (r *lostTestRig) follow(sid, repository string) string {
	sum := sha256.Sum256([]byte(sid))
	contextID := hex.EncodeToString(sum[:])
	owner, name, _ := strings.Cut(repository, "/")
	r.w.native.ledger.Registered(sid, contextID, []string{workloadProject}, []string{contracts.GithubRepositoryPrefix(owner, name) + ".>"}, NativeRegistration{})
	return sid + "/" + contextID
}

// source stores a push to repository as a native step stores one and answers it as the harness's
// ordered consumer records it.
func (r *lostTestRig) source(repository string) StoredMessage {
	owner, name, _ := strings.Cut(repository, "/")
	subject := contracts.GithubSubject(owner, name, "push")
	seq := r.publish(subject, nil, workloadRaw(nativeSource("load-lost", subject, "Load workload")))
	stream, err := r.js.Stream(r.ctx, bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	msg, err := stream.GetMsg(r.ctx, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	return StoredMessage{StreamSeq: seq, Subject: subject, StoredAt: msg.Time}
}

// pass stores a pass record whose read of the workload's project ended in outcome, named as
// fan-out's authority writer names one before its reads (fanouttest.NamedPass): both stores'
// identities and the sequence and stored time of ENVOY_NOTIFICATIONS' newest message.
func (r *lostTestRig) pass(outcome listenerwire.CatchupPassOutcome) {
	stream, err := r.js.Stream(r.ctx, bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := stream.Info(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	newest, err := stream.GetMsg(r.ctx, info.State.LastSeq)
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{PredecessorSeq: r.lastPass, AuthorityIndexSeq: r.index,
		Projects:        []listenerwire.CatchupPassProject{{Project: workloadProject, Outcome: outcome}},
		ControlStreamID: lostTestControlIdentity, NotificationsStreamID: r.identity, CoveredSeq: newest.Sequence, CoveredAt: newest.Time})
	if err != nil {
		r.t.Fatal(err)
	}
	r.lastPass = r.publish(native.AuthorityPassSubject, nil, data)
}

// mailbox is recipient's mailbox subject and its context.
func (r *lostTestRig) mailbox(recipient string) (string, string) {
	sid, contextID, _ := strings.Cut(recipient, "/")
	subject, err := native.SessionMailboxSubject(sid, contextID)
	if err != nil {
		r.t.Fatal(err)
	}
	return subject, contextID
}

// copy stores fan-out's copy of src, stored on origin, into recipient's mailbox, as fan-out writes
// one, and answers its sequence.
func (r *lostTestRig) copy(recipient string, src StoredMessage, origin string) uint64 {
	subject, contextID := r.mailbox(recipient)
	headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{SourceSubject: origin, SourceStreamID: r.identity, SourceSeq: src.StreamSeq,
		PublicationID: native.PositionPublicationID(r.identity, src.StreamSeq), MailboxSubject: subject, MailboxStreamID: lostTestMailboxIdentity,
		SessionContexts: []string{contextID}, ContextCap: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publish(subject, headers, []byte("copy"))
}

// withheldMarker stores fan-out's repository_withheld marker of src into recipient's mailbox, as
// fan-out writes one, and answers its sequence.
func (r *lostTestRig) withheldMarker(recipient string, src StoredMessage) uint64 {
	subject, _ := r.mailbox(recipient)
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{Kind: native.GapKindRepositoryWithheld, MailboxSubject: subject,
		MailboxStreamID: lostTestMailboxIdentity, GapStreamID: r.identity, GapFirstSeq: src.StreamSeq})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publish(subject, headers, nil)
}

func (r *lostTestRig) publish(subject string, headers native.Headers, data []byte) uint64 {
	msg := &nats.Msg{Subject: subject, Data: data}
	if headers != nil {
		msg.Header = nats.Header(headers.Map())
	}
	ack, err := r.js.PublishMsg(r.ctx, msg)
	if err != nil {
		r.t.Fatalf("store on %s: %v", subject, err)
	}
	return ack.Sequence
}

// lostBy is lost by recipient.
func lostBy(lost []LostDelivery) map[string]LostDelivery {
	by := map[string]LostDelivery{}
	for _, l := range lost {
		by[l.SessionID] = l
	}
	return by
}

// Once a native step settled, the guard reads each lost delivery's recipient mailbox at
// ENVOY_MAILBOXES' leader for fan-out's copy of its source, named by the source's stream identity,
// sequence and subject: a delivery whose copy the mailbox holds, unread, is stored, with the copy's
// sequence and storage time; one whose copy the mailbox never held is absent, though the mailbox
// holds another source's copy and a copy of the same sequence from another subject; and one whose
// recipient names no mailbox is unreadable. The deliveries stay lost, and the step counts each state.
func TestTheLostDeliveryGuardReadsEachRecipientsMailboxForItsCopy(t *testing.T) {
	t.Parallel()
	const repository = "load/gh-r1-g0"
	r := newLostTestRig(t, repository)
	unread, never, unnamed := r.follow("ses_lost_unread", repository), r.follow("ses_lost_never", repository), r.follow("ses.lost.unnamed", repository)
	other, src := r.source(repository), r.source(repository)
	copied := r.copy(unread, src, src.Subject)
	r.copy(never, other, other.Subject)
	r.copy(never, src, contracts.GithubSubject("load", "gh-r1-g1", "push"))
	stream, err := r.js.Stream(r.ctx, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetMsg(r.ctx, copied)
	if err != nil {
		t.Fatal(err)
	}

	counts, lost, copies := r.w.countNativeDeliveries(r.ctx, DeliveryAccounting{}, []StoredMessage{src}, nil, nil)

	if counts.Lost != 3 || counts.Withheld == nil || *counts.Withheld != 0 || counts.Reread == nil || *counts.Reread != 0 ||
		copies != (LostCopies{Stored: 1, Absent: 1, Unreadable: 1}) {
		t.Errorf("the step counts %d lost, withheld %s, reread %s and copies %+v; want 3 lost, none withheld or reread, one copy in each state",
			counts.Lost, workloadRaw(counts.Withheld), workloadRaw(counts.Reread), copies)
	}
	by := lostBy(lost)
	if c := by[unread].Copy; c == nil || c.State != LostCopyStored || c.MailboxSeq != copied || c.StoredAt == nil || !c.StoredAt.Equal(stored.Time) {
		t.Errorf("the delivery whose copy is stored unread reads %s, want stored at %d at %s", workloadRaw(c), copied, stored.Time)
	}
	if c := by[never].Copy; c == nil || c.State != LostCopyAbsent || c.MailboxSeq != 0 || c.WithheldMarkerSeq != 0 {
		t.Errorf("the delivery whose copy was never stored reads %s, want absent", workloadRaw(c))
	}
	if c := by[unnamed].Copy; c == nil || c.State != LostCopyUnreadable || c.Error == "" {
		t.Errorf("the delivery whose recipient names no mailbox reads %s, want unreadable with its error", workloadRaw(c))
	}
}

// A GitHub delivery whose recipient holds fan-out's repository_withheld marker of its source counts
// withheld, not lost, where ENVOY_NOTIFICATIONS' pass records show no pass fresh enough for its
// project: the newest pass before it failed to read the workload's project. One with a marker under a
// pass that read the project counts lost, and its reading names the marker.
func TestAWithheldGitHubDeliveryCountsWithheldOnlyUnderAStalePass(t *testing.T) {
	t.Parallel()
	const staleRepository, freshRepository = "load/gh-r1-g0", "load/gh-r1-g1"
	r := newLostTestRig(t, staleRepository, freshRepository)
	stale, fresh := r.follow("ses_held_stale", staleRepository), r.follow("ses_held_fresh", freshRepository)
	r.pass(listenerwire.CatchupPassFailed)
	underStale := r.source(staleRepository)
	r.pass(listenerwire.CatchupPassSucceeded)
	underFresh := r.source(freshRepository)
	r.withheldMarker(stale, underStale)
	marker := r.withheldMarker(fresh, underFresh)

	counts, lost, copies := r.w.countNativeDeliveries(r.ctx, DeliveryAccounting{}, []StoredMessage{underStale, underFresh}, nil, nil)

	if counts.Withheld == nil || *counts.Withheld != 1 || counts.Lost != 1 || copies != (LostCopies{Absent: 1}) {
		t.Errorf("the step counts withheld %s, %d lost and copies %+v; want the delivery under the stale pass withheld and the one under the fresh pass lost", workloadRaw(counts.Withheld), counts.Lost, copies)
	}
	if c := lostBy(lost)[fresh].Copy; len(lost) != 1 || c == nil || c.State != LostCopyAbsent || c.WithheldMarkerSeq != marker {
		t.Errorf("the step's lost deliveries are %s, want the one under the fresh pass alone, absent with its marker at %d", workloadRaw(lost), marker)
	}
}

// The pass records show a GitHub source stale by fan-out's freshness rule: where the newest record
// before the source was stored within protocol.FreshnessWindow of it, the source is stale unless a
// record that read one of its projects was too; where none was, the first record after the source
// decides, and a source no record follows yet is stale by none.
func TestThePassRecordsShowAGitHubSourceStaleByFanOutsFreshnessRule(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 21, 3, 6, 27, 0, time.UTC)
	pass := func(seq uint64, before time.Duration, read ...string) nativePass {
		p := nativePass{seq: seq, at: at.Add(-before), read: map[string]bool{}}
		for _, project := range read {
			p.read[project] = true
		}
		return p
	}
	const seq = 100
	for _, row := range []struct {
		name   string
		passes []nativePass
		stale  bool
	}{
		{"a fresh pass read the project", []nativePass{pass(90, 30*time.Second, "LOAD")}, false},
		{"a fresh pass read another project alone", []nativePass{pass(90, 30*time.Second, "OTHER")}, true},
		{"the read of the project is older than the window", []nativePass{pass(80, 90*time.Second, "LOAD"), pass(90, 30*time.Second)}, true},
		{"the read of the project is at the window's edge", []nativePass{pass(80, protocol.FreshnessWindow, "LOAD"), pass(90, time.Second)}, false},
		{"a pass stored after the source at a lower sequence", []nativePass{pass(90, -time.Second, "LOAD")}, false},
		{"no fresh pass, and the next pass read the project", []nativePass{pass(80, 2*time.Minute), pass(110, -10*time.Second, "LOAD")}, false},
		{"no fresh pass, and the next pass did not read it", []nativePass{pass(80, 2*time.Minute, "LOAD"), pass(110, -10*time.Second)}, true},
		{"no pass before, and the next pass did not read it", []nativePass{pass(110, -10*time.Second)}, true},
		{"no fresh pass and none after yet", []nativePass{pass(80, 2*time.Minute)}, false},
	} {
		if got := nativePassStale(row.passes, seq, at, []string{"LOAD"}); got != row.stale {
			t.Errorf("%s: stale %t, want %t", row.name, got, row.stale)
		}
	}
}
