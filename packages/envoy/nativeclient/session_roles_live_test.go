//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The role cases on real NATS: a Session of the live rig's context holds role architect of project
// INFRA, granted to it at the epoch pair (1, 7), with the real catch-up service answering the
// context's own tail checks and reads. A stand-in for the role service, on an operator connection
// of the store account, subscribes the context's exact role subjects: the ordered role read
// (native.RoleCatchupSubject), which it answers from the items it stores, each item's catch-up
// frame on the context's live subject before the canonical answer, and the receipt and lease-read
// subjects (native.RoleSessionSubject), whose requests it records for the test to answer through
// the contracts' canonical codecs. It sends live role frames to the context's live subject at the
// pair it holds, as the role service sends them to the holder context: the session holds no role
// subscription. The stand-in and the session's proxy are on member 0, so the session takes the
// stand-in's frames and answers in the order the stand-in sent them. The host's durable record
// keeps handled messages, by publication digest, apart from recorded gaps, by gap digest, and
// answers already_applied for a repeat. The session's clock is held, and the test moves it to each
// deadline a case needs.

// roleCall is one request the stand-in took, with the message whose reply subject answers it.
type roleCall[T any] struct {
	req T
	msg *nats.Msg
}

// roleService is the role service's stand-in.
type roleService struct {
	t       *testing.T
	conn    *nats.Conn
	live    string
	subject string

	mu         sync.Mutex
	stream     string
	generation uint64
	epoch      uint64
	// position is the mailbox's committed position at the pair the stand-in holds, writes each
	// lease write a commit made, and noops each same-pair duplicate it answered with no write.
	position    uint64
	writes      []uint64
	noops       []native.RoleReceiptRequest
	deadLetters []native.RoleReceiptRequest
	// items is the role mailbox as the role service stores it, and gaps the gaps its role read
	// answers name, each at or below the answer's last_seq.
	items []stored
	gaps  []native.FrameGap
	// floor is the project's expiry floor: a role read's answer names each copy at or below it as
	// an expired gap, and no frame carries it.
	floor uint64
	// lose, when not nil, says that a message of the stand-in's nth role read (from 1) is lost on
	// its way: the frame msg of the item at seq, or the read's answer for seq 0.
	lose func(n int, seq uint64, msg *nats.Msg) bool
	// holdReads leaves each role read to the test, which serves it with serve.
	holdReads bool
	// during, when not nil, runs as the stand-in serves its nth role read (from 1), after the
	// page's frames and before its answer.
	during func(n int, req native.RoleCatchupRequest)
	served int
	role   string
	beside *roleService

	reads    *recorded[roleCall[native.RoleCatchupRequest]]
	pages    *recorded[servedPage]
	receipts *recorded[roleCall[native.RoleReceiptRequest]]
	leases   *recorded[roleCall[native.RoleLeaseReadRequest]]
}

// servedPage is a role read the stand-in answered: its request, the sequences of its frames in
// order, each frame's size as the role service measures it, and its answer's last_seq.
type servedPage struct {
	req     native.RoleCatchupRequest
	seqs    []uint64
	sizes   []int
	lastSeq uint64
}

// newRoleService subscribes the stand-in to the context's role subjects, at the epoch pair (1, 7)
// and the identity of the rig's ENVOY_MAILBOXES, and returns it once every member has its interest.
func newRoleService(r *liveRig) *roleService {
	t := r.t
	t.Helper()
	subject, err := native.RoleMailboxSubject(roleProject, roleName)
	if err != nil {
		t.Fatal(err)
	}
	live, _, _ := r.subjects()
	svc := &roleService{
		t: t, conn: r.cluster.Connect(t, 0, r.cluster.Operator), live: live, subject: subject,
		stream: r.writer.MailboxIdentity(), generation: 1, epoch: 7,
		reads:    &recorded[roleCall[native.RoleCatchupRequest]]{},
		pages:    &recorded[servedPage]{},
		receipts: &recorded[roleCall[native.RoleReceiptRequest]]{},
		leases:   &recorded[roleCall[native.RoleLeaseReadRequest]]{},
	}
	t.Cleanup(func() {
		before := svc.conn.LastError()
		if err := svc.conn.Drain(); err != nil {
			t.Errorf("drain the role service stand-in: %v", err)
			return
		}
		testwait.Until(t, "the role service stand-in to answer the requests it holds", func() (string, bool) {
			return svc.conn.Status().String(), svc.conn.IsClosed()
		})
		if err := svc.conn.LastError(); err != nil && err != before {
			t.Errorf("the role service stand-in's drain ended with %v", err)
		}
	})
	read, err := native.RoleCatchupSubject(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := native.RoleSessionSubject(native.RoleSessionVerbRead, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	standInSubscribe(t, svc.conn, read, native.DecodeRoleCatchupRequest, func(c roleCall[native.RoleCatchupRequest]) {
		svc.reads.add(c)
		svc.mu.Lock()
		held := svc.holdReads
		svc.mu.Unlock()
		if !held {
			svc.serve(c)
		}
	})
	standInSubscribe(t, svc.conn, receipt, native.DecodeRoleReceiptRequest, svc.receipts.add)
	standInSubscribe(t, svc.conn, lease, native.DecodeRoleLeaseReadRequest, svc.leases.add)
	for _, s := range []string{read, receipt, lease} {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, s)
	}
	return svc
}

// standInSubscribe subscribes conn to subject, and gives take each request it decodes. It runs on
// nats.go's goroutine, so a request it cannot decode fails the test without stopping it.
func standInSubscribe[T any](t *testing.T, conn *nats.Conn, subject string, decode func([]byte) (T, error), take func(roleCall[T])) {
	t.Helper()
	if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		req, err := decode(msg.Data)
		if err != nil {
			t.Errorf("the role service stand-in cannot decode the request %s on %s: %v", msg.Data, subject, err)
			return
		}
		take(roleCall[T]{req: req, msg: msg})
	}); err != nil {
		t.Fatalf("subscribe the role service stand-in to %s: %v", subject, err)
	}
}

func (svc *roleService) set(f func(*roleService)) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	f(svc)
}

// storedHeader is the header the role service stores on item under identity stream.
func (svc *roleService) storedHeader(item stored, stream string) (map[string][]string, error) {
	if item.gapKind == "" {
		h, err := native.BuildRoleCopyHeader(native.RoleCopy{
			OriginSubject:   roleOrigin,
			Sender:          "s9",
			PublicationID:   native.MsgIDPublicationID(item.publication),
			OriginProject:   roleProject,
			MailboxSubject:  svc.subject,
			MailboxStreamID: stream,
			Predecessor:     item.pred,
		})
		return h.Map(), err
	}
	h := map[string][]string{
		native.HeaderNatsTTL:         {native.RoleCopyTTL},
		native.HeaderMailboxStreamID: {stream},
		native.HeaderRolePredecessor: {native.FormatSequence(item.pred)},
		native.HeaderMarker:          {native.MarkerGap},
		native.HeaderGapKind:         {item.gapKind},
	}
	switch {
	case item.through != 0:
		h[native.HeaderGapFrom] = []string{native.FormatSequence(item.from)}
		h[native.HeaderGapThrough] = []string{native.FormatSequence(item.through)}
	case item.gapKind != native.GapKindLost:
		h[native.HeaderGapSeq] = []string{native.FormatSequence(item.covered)}
	}
	return h, nil
}

// frame is the service frame in of item, stored under identity stream.
func (svc *roleService) frame(in native.ServiceFrame, item stored, stream string) (*nats.Msg, error) {
	stored, err := svc.storedHeader(item, stream)
	if err != nil {
		return nil, err
	}
	in.Stored = native.StoredCopy{Subject: svc.subject, Sequence: item.seq, StoredAt: storedAt(item.seq), Headers: stored}
	in.ReadStreamID = stream
	h, err := native.BuildServiceFrame(in)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: svc.live, Header: nats.Header(h.Map())}
	switch {
	case item.body != nil:
		msg.Data = item.body
	case item.gapKind == "":
		msg.Data = envelopeBody(svc.t, item.seq)
	}
	return msg, nil
}

// roleFrame is the live role frame of item at the stand-in's identity and epoch pair.
func (svc *roleService) roleFrame(item stored) *nats.Msg {
	svc.t.Helper()
	svc.mu.Lock()
	stream, generation, epoch := svc.stream, svc.generation, svc.epoch
	svc.mu.Unlock()
	return svc.roleFrameAt(item, stream, generation, epoch)
}

func (svc *roleService) roleFrameAt(item stored, stream string, generation, epoch uint64) *nats.Msg {
	svc.t.Helper()
	msg, err := svc.frame(native.ServiceFrame{Kind: native.FrameKindRole, Holder: liveSession, HolderGeneration: generation, HolderEpoch: epoch}, item, stream)
	if err != nil {
		svc.t.Fatalf("the live role frame of %+v: %v", item, err)
	}
	return msg
}

// push sends the live role frame of each item at the stand-in's identity and epoch pair.
func (svc *roleService) push(items ...stored) {
	svc.t.Helper()
	for _, item := range items {
		svc.send(svc.roleFrame(item))
	}
}

func (svc *roleService) send(msg *nats.Msg) {
	svc.t.Helper()
	if err := svc.conn.PublishMsg(msg); err != nil {
		svc.t.Fatalf("publish on %s: %v", msg.Subject, err)
	}
}

// serviceFrameBytes is msg's size as the role service measures a frame against a request's byte
// bound: its header block and body, with one NATS control line at its longest and the CRLF after
// the payload, as native.RoleServiceFrameMaxBytes counts the largest frame.
func serviceFrameBytes(msg *nats.Msg) (int, error) {
	var h native.Headers
	for name, values := range msg.Header {
		for _, value := range values {
			h = append(h, native.HeaderField{Name: name, Value: value})
		}
	}
	block, err := native.EncodeHeaderBlock(h)
	return len(block) + len(msg.Data) + native.NatsMaxControlLineBytes + len("\r\n"), err
}

// serve answers role read c as the role service does: the catch-up frame of each stored item above
// its requested position, each chained to the one before, up to the first of the request's bounds
// it reaches, then its answer, which names the frames it sent, the end of the page's range and the
// gaps at or below that end. A copy at or below the project's expiry floor counts toward the frame
// bound and goes as a gap of the answer, with no frame. It runs on the subscription's goroutine
// unless reads are held.
func (svc *roleService) serve(c roleCall[native.RoleCatchupRequest]) {
	svc.mu.Lock()
	beside := svc.beside
	svc.mu.Unlock()
	if beside != nil && c.req.Role == beside.role {
		beside.serve(c)
		return
	}
	role := roleName
	if svc.role != "" {
		role = svc.role
	}
	svc.mu.Lock()
	svc.served++
	n, during, lose, floor := svc.served, svc.during, svc.lose, svc.floor
	stream, items, gaps := svc.stream, slices.Clone(svc.items), slices.Clone(svc.gaps)
	svc.mu.Unlock()
	req := c.req
	if req.Project != roleProject || req.Role != role {
		svc.t.Errorf("role read %+v, want a read of %s %s", req, roleProject, role)
		return
	}
	page := servedPage{req: req, lastSeq: req.Position}
	head := req.Position
	var named []native.FrameGap
	var bytes int64
	for _, item := range items {
		if item.seq <= req.Position {
			continue
		}
		if len(page.seqs)+len(named) == req.MaxFrames {
			break
		}
		if item.gapKind == "" && item.seq <= floor {
			named, page.lastSeq = append(named, scalarGap(native.GapKindExpired, item.seq)), item.seq
			continue
		}
		msg, err := svc.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: req.Request, LastSequence: head}, item, stream)
		var size int
		if err == nil {
			size, err = serviceFrameBytes(msg)
		}
		if err != nil {
			svc.t.Errorf("the role read's frame of %+v: %v", item, err)
			return
		}
		if bytes+int64(size) > req.MaxBytes {
			break
		}
		if lose == nil || !lose(n, item.seq, msg) {
			if err := svc.conn.PublishMsg(msg); err != nil {
				svc.t.Errorf("the role read's frame of %+v: %v", item, err)
				return
			}
		}
		bytes += int64(size)
		page.seqs, page.sizes, page.lastSeq, head = append(page.seqs, item.seq), append(page.sizes, size), item.seq, item.seq
	}
	if during != nil {
		during(n, req)
	}
	for _, g := range gaps {
		highest := g.CoveredSeq
		if g.Form == native.GapFormRange {
			highest = g.Through
		}
		if *highest <= page.lastSeq {
			named = append(named, g)
		}
	}
	if lose != nil && lose(n, 0, nil) {
		return
	}
	data, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: req.Request, MailboxStreamID: stream, Frames: len(page.seqs), LastSeq: page.lastSeq, Gaps: named}, req)
	if err == nil {
		err = c.msg.Respond(data)
	}
	if err != nil {
		svc.t.Errorf("the role read's answer: %v", err)
		return
	}
	svc.pages.add(page)
}

// answer answers receipt c with text, which the contracts' canonical decoder takes.
func (svc *roleService) answer(c roleCall[native.RoleReceiptRequest], text string) {
	svc.t.Helper()
	if _, err := native.DecodeRoleReceiptAnswer([]byte(text)); err != nil {
		svc.t.Fatalf("DecodeRoleReceiptAnswer(%s): %v", text, err)
	}
	if err := c.msg.Respond([]byte(text)); err != nil {
		svc.t.Fatalf("answer receipt %+v: %v", c.req, err)
	}
}

// decide commits a receipt at the held pair only above the committed position. A same-pair
// duplicate returns the current position without a lease write; another pair is refused.
func (svc *roleService) decide(c roleCall[native.RoleReceiptRequest]) native.RoleReceiptAnswer {
	svc.t.Helper()
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if c.req.HolderGeneration != svc.generation || c.req.HolderEpoch != svc.epoch {
		return native.RoleReceiptAnswer{Outcome: native.ReceiptOutcomeRefused, ReceiptSeq: c.req.ReceiptSeq, Reason: native.ReceiptRefusalOtherPair}
	}
	if c.req.ReceiptSeq > svc.position {
		svc.position = c.req.ReceiptSeq
		if c.req.Refusal != nil {
			svc.deadLetters = append(svc.deadLetters, c.req)
		}
		svc.writes = append(svc.writes, svc.position)
	} else {
		svc.noops = append(svc.noops, c.req)
	}
	return native.RoleReceiptAnswer{Outcome: native.ReceiptOutcomeSuccess, ReceiptSeq: c.req.ReceiptSeq, Position: svc.position}
}

func (svc *roleService) commit(c roleCall[native.RoleReceiptRequest]) {
	svc.t.Helper()
	data, err := native.EncodeRoleReceiptAnswer(svc.decide(c))
	if err != nil {
		svc.t.Fatal(err)
	}
	svc.answer(c, string(data))
}

func (svc *roleService) wantWrites(want ...uint64) {
	svc.t.Helper()
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if !slices.Equal(svc.writes, want) {
		svc.t.Fatalf("the role service wrote lease positions %v, want %v", svc.writes, want)
	}
}

func (svc *roleService) wantNoops(want ...uint64) {
	svc.t.Helper()
	svc.mu.Lock()
	defer svc.mu.Unlock()
	var got []uint64
	for _, r := range svc.noops {
		got = append(got, r.ReceiptSeq)
	}
	if !slices.Equal(got, want) {
		svc.t.Fatalf("the role service answered no-op receipts %v, want %v", got, want)
	}
}

// answerLease answers lease read c with read, as the contracts' canonical codec writes it.
func (svc *roleService) answerLease(c roleCall[native.RoleLeaseReadRequest], read native.RoleLeaseRead) {
	svc.t.Helper()
	if want := (native.RoleLeaseReadRequest{Role: roleName, Project: roleProject}); c.req != want {
		svc.t.Fatalf("lease read %+v, want one of %+v", c.req, want)
	}
	text, err := native.EncodeRoleLeaseRead(read)
	if err != nil {
		svc.t.Fatal(err)
	}
	if err := c.msg.Respond(text); err != nil {
		svc.t.Fatalf("answer the lease read: %v", err)
	}
}

// heldBy is a lease of the role held by the live session at (generation, epoch).
func heldBy(generation, epoch uint64) native.RoleLeaseRead {
	return native.RoleLeaseRead{
		Result:           native.LeaseResultLease,
		Holder:           &native.RoleLeaseHolder{Session: liveSession, ClientInstanceID: liveInstance, HolderState: native.HolderLive},
		HolderGeneration: generation,
		HolderEpoch:      epoch,
		ServingSide:      native.ServingRoleService,
	}
}

// nth waits for the nth call (from 1) of calls that matches, and returns it.
func nth[T any](t *testing.T, what string, calls *recorded[roleCall[T]], n int, matches func(T) bool) roleCall[T] {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("%s %d", what, n), calls, func(all []roleCall[T]) (roleCall[T], bool) {
		seen := 0
		for _, c := range all {
			if matches(c.req) {
				if seen++; seen == n {
					return c, true
				}
			}
		}
		return roleCall[T]{}, false
	})
}

// receipt waits for the nth receipt the stand-in took of seq, and returns it.
func (svc *roleService) receipt(seq uint64, n int) roleCall[native.RoleReceiptRequest] {
	svc.t.Helper()
	return nth(svc.t, fmt.Sprintf("the role receipt of %d", seq), svc.receipts, n, func(r native.RoleReceiptRequest) bool { return r.ReceiptSeq == seq })
}

// receiptsOf is how many receipts of seq the stand-in has taken.
func (svc *roleService) receiptsOf(seq uint64) int {
	n := 0
	for _, c := range svc.receipts.all() {
		if c.req.ReceiptSeq == seq {
			n++
		}
	}
	return n
}

func (svc *roleService) lease(n int) roleCall[native.RoleLeaseReadRequest] {
	svc.t.Helper()
	return nth(svc.t, "the lease read", svc.leases, n, func(native.RoleLeaseReadRequest) bool { return true })
}

func (svc *roleService) read(n int) roleCall[native.RoleCatchupRequest] {
	svc.t.Helper()
	return nth(svc.t, "the ordered role read", svc.reads, n, func(native.RoleCatchupRequest) bool { return true })
}

// roleLine is the line of host answer a for the role mailbox subject: "copy <seq>", "gap <kind>
// <covered>", "gap retention (<from>,<through>]", or "gap <kind>" for a gap of no digest; false for
// a call of another mailbox, the context's own.
func roleLine(subject string, a hostAnswer) (string, bool) {
	switch c := a.call; {
	case c.copy != nil:
		return fmt.Sprintf("copy %d", c.copy.MailboxSeq), c.copy.MailboxSubject == subject
	case c.gap.MailboxSubject != subject:
		return "", false
	case c.gap.RoleGap == nil:
		return "gap " + c.gap.Kind, true
	case c.gap.RoleGap.Form == native.GapFormRange:
		return fmt.Sprintf("gap %s (%d,%d]", c.gap.Kind, *c.gap.RoleGap.From, *c.gap.RoleGap.Through), true
	default:
		return fmt.Sprintf("gap %s %d", c.gap.Kind, *c.gap.RoleGap.CoveredSeq), true
	}
}

// roleLines is what answers showed of the role mailbox subject: what the host took as new where
// repeat is false, and what it answered already_applied for where repeat is true.
func roleLines(subject string, answers []hostAnswer, repeat bool) []string {
	var out []string
	for _, a := range answers {
		if line, ok := roleLine(subject, a); ok && (a.outcome == nativeclient.HostAlreadyApplied) == repeat {
			out = append(out, line)
		}
	}
	return out
}

// roleLive is a session of the live rig's context holding the role, with the stand-in and the
// host, whose durable record keeps the role gaps it recorded apart from the messages it handled.
type roleLive struct {
	*liveRig
	s     *nativeclient.Session
	proxy *testnats.Proxy
	svc   *roleService
	host  *durableHost
}

// liveHeldRole is the role as its granted claim names it: held by the live session at its
// presence's client instance, at (generation, epoch), with project INFRA's handled position and
// expiry floor at position.
func liveHeldRole(generation, epoch, position uint64) nativeclient.HeldRole {
	return nativeclient.HeldRole{Role: roleName, Claim: listenerwire.RoleClaimAnswer{
		Protocol:         1,
		Holder:           listenerwire.RoleClaimHolder{Session: liveSession, ClientInstanceID: liveInstance},
		HolderGeneration: generation,
		HolderEpoch:      epoch,
		Projects:         map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: position, ExpiryFloor: position}},
	}}
}

// newRoleLive starts a session holding the role at (1, 7) with project INFRA at position, through a
// proxy to member 0 that records the subjects it carries, and returns once its first role read has
// ended.
func newRoleLive(t *testing.T, position uint64) *roleLive {
	t.Helper()
	return startRoleLive(t, liveHeldRole(1, 7, position))
}

// startRoleLive starts a session holding held, after preparing the stand-in's mailbox.
func startRoleLive(t *testing.T, held nativeclient.HeldRole, prepare ...func(*roleService)) *roleLive {
	t.Helper()
	return startRoleLiveWith(t, held, nil, prepare...)
}

// startRoleLiveWith is startRoleLive with configure's changes, when it is not nil, to the
// session's config.
func startRoleLiveWith(t *testing.T, held nativeclient.HeldRole, configure func(*nativeclient.SessionConfig), prepare ...func(*roleService)) *roleLive {
	t.Helper()
	r := startRoleSession(t, held, configure, prepare...)
	if read, from := r.svc.read(1), held.Claim.Projects[roleProject].HandledPosition; read.req.Position != from {
		t.Fatalf("the first role read %+v, want the mailbox from its handled position %d", read.req, from)
	}
	r.awaitRole("the first role read's end", func(v nativeclient.RoleView) bool { return !v.Reading && v.MailboxStreamID != "" })
	// The stand-in's live frames reach the session only through the session's own subscription.
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, r.svc.live)
	return r
}

// startRoleSession starts a session holding held, with configure's changes, when it is not nil,
// to its config, after preparing the stand-in's mailbox. It returns once the session has started,
// with its first role read perhaps under way.
func startRoleSession(t *testing.T, held nativeclient.HeldRole, configure func(*nativeclient.SessionConfig), prepare ...func(*roleService)) *roleLive {
	t.Helper()
	lr := newLiveRig(t, true)
	lr.position()
	svc := newRoleService(lr)
	svc.position = held.Claim.Projects[roleProject].HandledPosition
	for _, f := range prepare {
		f(svc)
	}
	r := &roleLive{liveRig: lr, svc: svc, host: lr.durableHost(),
		proxy: testnats.StartProxy(t, lr.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())}
	r.s = lr.startWith([]string{r.proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = r.host.run(nil)
		cfg.Roles = []nativeclient.HeldRole{held}
		if configure != nil {
			configure(cfg)
		}
	})
	return r
}

// lines is what the host showed of the role mailbox: new where repeat is false, answered
// already_applied where it is true.
func (r *roleLive) lines(repeat bool) []string {
	return roleLines(r.svc.subject, r.host.answers.all(), repeat)
}

func (r *roleLive) roleView() nativeclient.RoleView {
	r.t.Helper()
	v, ok, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, r.ctx, roleProject, roleName)
	if err != nil || !ok {
		r.t.Fatalf("the session's view of its role mailbox: held %t, %v", ok, err)
	}
	return v
}

// awaitRole waits until holds reports true of the session's view of its role mailbox.
func (r *roleLive) awaitRole(what string, holds func(nativeclient.RoleView) bool) nativeclient.RoleView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.RoleView, bool) {
		v := r.roleView()
		return v, holds(v)
	})
}

// wantShown waits until the host has been shown as many new items of the role mailbox as want
// holds, and requires them to be want, in order.
func (r *roleLive) wantShown(want ...string) {
	r.t.Helper()
	got := awaitRecorded(r.t, fmt.Sprintf("the host shown %q", want), r.host.answers, func(all []hostAnswer) ([]string, bool) {
		shown := roleLines(r.svc.subject, all, false)
		return shown, len(shown) >= len(want)
	})
	if !slices.Equal(got, want) {
		r.t.Fatalf("the host was shown %q of the role mailbox, want %q", got, want)
	}
}

// wantRepeats waits until the host has answered as many repeats of the role mailbox as want holds,
// and requires them to be want, in order.
func (r *roleLive) wantRepeats(want ...string) {
	r.t.Helper()
	if len(want) == 0 {
		for _, answer := range r.host.answers.all() {
			if answer.call.copy != nil && answer.call.copy.MailboxSubject == r.svc.subject && answer.outcome == nativeclient.HostAlreadyApplied {
				r.t.Fatalf("the host received role copy %d again, want each copy to reach Handle once", answer.call.copy.MailboxSeq)
			}
		}
		return
	}
	got := awaitRecorded(r.t, fmt.Sprintf("the host's repeats %q", want), r.host.answers, func(all []hostAnswer) ([]string, bool) {
		repeats := roleLines(r.svc.subject, all, true)
		return repeats, len(repeats) >= len(want)
	})
	if !slices.Equal(got, want) {
		r.t.Fatalf("the host answered already_applied for %q of the role mailbox, want %q", got, want)
	}
}

// gapOf is the first role mailbox gap the host was shown under line.
func (r *roleLive) gapOf(line string) nativeclient.Gap {
	r.t.Helper()
	for _, a := range r.host.answers.all() {
		if got, ok := roleLine(r.svc.subject, a); ok && got == line && a.call.gap != nil {
			return *a.call.gap
		}
	}
	r.t.Fatalf("the host was shown no %q", line)
	return nativeclient.Gap{}
}

// wantReceipt waits for the nth receipt of seq and requires it to be the handled receipt at
// (generation, epoch).
func (r *roleLive) wantReceipt(seq uint64, n int, generation, epoch uint64) roleCall[native.RoleReceiptRequest] {
	r.t.Helper()
	c := r.svc.receipt(seq, n)
	if want := request(seq, generation, epoch); !c.req.Equal(want) {
		r.t.Fatalf("receipt %+v (refusal %+v), want the handled receipt %+v", c.req, c.req.Refusal, want)
	}
	return c
}

// noRecordNames requires that no receipt the session sent and no copy it gave the host names any
// of seqs, and that the host's record of handled messages holds no gap it was shown.
func (r *roleLive) noRecordNames(seqs ...uint64) {
	r.t.Helper()
	if v := r.roleView(); slices.Contains(seqs, v.Pending) && v.Pending != 0 {
		r.t.Fatalf("pending receipt %d names a gap or descriptor among %v", v.Pending, seqs)
	}
	for _, c := range r.svc.receipts.all() {
		if slices.Contains(seqs, c.req.ReceiptSeq) {
			r.t.Fatalf("receipt %+v names a gap or a descriptor among %v", c.req, seqs)
		}
	}
	for _, line := range append(r.lines(false), r.lines(true)...) {
		for _, seq := range seqs {
			if line == fmt.Sprintf("copy %d", seq) {
				r.t.Fatalf("copy %d went to the host as a handled message", seq)
			}
		}
	}
	for _, a := range r.host.answers.all() {
		if g := a.call.gap; g != nil && g.RoleGap != nil && r.host.record.holds(hostKey{session: liveSession, digest: g.RoleGap.Digest}, r.host.clock.Now()) {
			r.t.Fatalf("the host's record holds the gap %+v %+v as a handled message", *g, *g.RoleGap)
		}
	}
}

// fireWithin moves the session's clock to the one deadline it holds from from to to, once it holds
// one there, which fires that timer; and returns the moment it moved to.
func (r *roleLive) fireWithin(what string, from, to time.Time) time.Time {
	r.t.Helper()
	r.clock.AwaitArmedWhere(r.t, what, func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool { return !at.Before(from) && !at.After(to) })
	})
	at := armedWithin(r.t, r.clock, what, from, to)
	if now := r.clock.Now(); now.After(at) {
		at = now
	}
	r.advanceTo(at)
	return at
}

// reconnect cuts the session's connection and, once the session has lost it, lets it dial again.
func (r *roleLive) reconnect() {
	r.t.Helper()
	r.proxy.Cut()
	r.view(r.s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	r.proxy.Restore()
	r.clock.Advance(liveReconnect)
}

// handled40 sends live copy 40, whose predecessor is 30, while receipt 30 is pending: the host
// handles it and its receipt waits behind 30's.
func (r *roleLive) handled40() {
	r.t.Helper()
	n := len(r.lines(false))
	r.svc.push(roleCopy(40, 30))
	awaitRecorded(r.t, "copy 40 at the host", r.host.answers, func(all []hostAnswer) (struct{}, bool) {
		return struct{}{}, len(roleLines(r.svc.subject, all, false)) > n
	})
	if shown := r.lines(false); shown[len(shown)-1] != "copy 40" {
		r.t.Fatalf("the host was shown %q, want copy 40 last", shown)
	}
	if v := r.awaitRole("receipt 40 queued", func(v nativeclient.RoleView) bool { return len(v.Queued) > 0 || v.Pending != 30 }); v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) {
		r.t.Fatalf("role view %+v, want receipt 30 pending and 40 queued behind it", v)
	}
}

// commit30Then40 commits receipt 30, which releases receipt 40, and then commits 40.
func (r *roleLive) commit30Then40(c roleCall[native.RoleReceiptRequest]) {
	r.t.Helper()
	r.svc.commit(c)
	c40 := r.wantReceipt(40, 1, c.req.HolderGeneration, c.req.HolderEpoch)
	r.svc.commit(c40)
	r.awaitRole("receipts 30 and 40 complete at position 40", func(v nativeclient.RoleView) bool {
		return v.Committed == 40 && v.Pending == 0 && len(v.Queued) == 0
	})
	if n := r.svc.receiptsOf(40); n != 1 {
		r.t.Fatalf("the session sent %d receipts of 40, want one", n)
	}
}

// retryThenCommit plays the receipt half of cases 1 and 2 on receipt first of 30: the stand-in
// answers it with a retry, live copy 40 arrives and is handled while 30 is pending, the same
// receipt of 30 goes again once the session's clock reaches the retry's interval, and the stand-in
// commits 30 and then 40.
func (r *roleLive) retryThenCommit(first roleCall[native.RoleReceiptRequest]) {
	r.t.Helper()
	before := r.clock.Now()
	r.svc.answer(first, retry(30, 1500))
	r.handled40()
	if n := r.svc.receiptsOf(30); n != 1 {
		r.t.Fatalf("receipt 30 went %d times before its retry's interval passed", n)
	}
	wait := 1500 * time.Millisecond
	r.fireWithin("receipt 30's retry", before.Add(wait), before.Add(wait+20*time.Second))
	again := r.svc.receipt(30, 2)
	if !again.req.Equal(first.req) {
		r.t.Fatalf("the resend %+v, want the same receipt %+v", again.req, first.req)
	}
	r.commit30Then40(again)
	r.svc.wantWrites(30, 40)
}

// libs-v-role-retention-go case 1 on real NATS: copy 30 carries predecessor 20, which the mailbox
// no longer holds, and the role read it starts answers with an expired gap for 20. The host is
// shown the gap for 20 before copy 30, as a gap under the scalar gap digest of 20, and nothing
// names 20 as handled; the first receipt of 30 is answered with a retry, copy 40 is handled
// meanwhile, and 30 goes again, the same receipt, before 40. Catches: a session that delivers 30
// past an unread gap, reports the gap as a handled message, drops the pending receipt after a
// retry, or sends receipt 40 while 30 is pending.
func TestLibsVRoleRetentionCase1AnExpiredGapOfARoleReadGoesBeforeTheCopyAboveIt(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.svc.set(func(svc *roleService) {
		svc.items = []stored{roleCopy(30, 20)}
		svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
	})
	r.svc.push(roleCopy(30, 20))
	if read := r.svc.read(2); read.req.Position != 10 {
		t.Fatalf("role read %+v, want the mailbox from its committed position 10", read.req)
	}
	r.wantShown("gap expired 20", "copy 30")
	gap := r.gapOf("gap expired 20")
	if want, _ := native.GapDigest(r.svc.subject, r.svc.stream, 20); gap.RoleGap.Digest != want || gap.MailboxSubject != r.svc.subject {
		t.Fatalf("gap %+v %+v, want the scalar gap digest of 20 under %s", gap, gap.RoleGap, r.svc.stream)
	}
	r.noRecordNames(20)
	r.retryThenCommit(r.wantReceipt(30, 1, 1, 7))
	r.wantShown("gap expired 20", "copy 30", "copy 40")
	r.noRecordNames(20)
}

// libs-v-role-retention-go case 2 on real NATS: the stand-in sends 20's gap as a live role frame
// ahead of copy 30, once each as expired, lost and retention; in the expired run the role read
// after a reconnect then reports a retention gap for the same 20, which the host answers
// already_applied, since the gap digest has no kind in it. The host is shown one gap for 20, of the
// kind sent first, before 30; receipts then go as in case 1. Catches: a session that keys a gap
// with its kind and shows 20 twice, and the receipt faults of case 1.
func TestLibsVRoleRetentionCase2ALiveGapFrameOf20GoesBefore30UnderOneDigestForEveryKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{native.GapKindExpired, native.GapKindLost, native.GapKindRetention} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRoleLive(t, 10)
			gap20 := roleGap(20, 10, kind, 20)
			r.svc.set(func(svc *roleService) { svc.items = []stored{gap20, roleCopy(30, 20)} })
			r.svc.push(gap20)
			r.wantShown("gap " + kind + " 20")
			if kind == native.GapKindExpired {
				r.svc.set(func(svc *roleService) { svc.gaps = []native.FrameGap{scalarGap(native.GapKindRetention, 20)} })
				r.reconnect()
				if read := r.svc.read(2); read.req.Position != 20 {
					t.Fatalf("role read %+v after the reconnect, want the mailbox from the recorded gap 20", read.req)
				}
				r.wantRepeats("gap retention 20")
			} else {
				r.svc.push(roleCopy(30, 20))
			}
			r.wantShown("gap "+kind+" 20", "copy 30")
			// Before receipt 30: a receipt of 20 would go first and hold receipt 30 behind it.
			r.noRecordNames(20)
			r.retryThenCommit(r.wantReceipt(30, 1, 1, 7))
			r.noRecordNames(20)
		})
	}
}

// libs-v-role-retention-go case 3 on real NATS: the stand-in commits receipt 30 but its answer is
// lost while the connection stays up, so only the receipt's deadline on the session's clock starts
// recovery: a lease read naming this session at the same pair sends the same receipt again, and the
// same-pair duplicate's success, which the contracts' canonical decoder reads, completes it at
// position 30 and, in the variant where the stand-in's position is already 40, at position 40,
// above the receipt's sequence, with receipt 40 then answered with the duplicate success at 40. A
// lease read with no answer starts the same recovery again, and the first one's late answer does
// nothing. Catches: a session that recovers only on a reconnect, cannot decode the no-op resend's
// success, completes a success only when its position equals the receipt's sequence, or sends
// receipt 40 while 30 is pending.
func TestLibsVRoleRetentionCase3OnlyTheReceiptDeadlineStartsRecoveryOnALiveConnection(t *testing.T) {
	t.Parallel()
	// lost leaves receipt 30's answer lost with 40 queued, and returns the first receipt, the lease
	// read its deadline sent, and the moment the clock moved to.
	lost := func(t *testing.T) (*roleLive, roleCall[native.RoleReceiptRequest], roleCall[native.RoleLeaseReadRequest], time.Time) {
		r := newRoleLive(t, 10)
		r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 10), roleCopy(40, 30)} })
		before := r.clock.Now()
		r.svc.push(roleCopy(30, 10))
		first := r.wantReceipt(30, 1, 1, 7)
		if a := r.svc.decide(first); a.Outcome != native.ReceiptOutcomeSuccess || a.Position != 30 {
			t.Fatalf("the silent commit answered %+v, want success at 30", a)
		}
		r.svc.wantWrites(30)
		sent := r.clock.Now()
		r.handled40()
		if n := len(r.svc.leases.all()); n != 0 {
			t.Fatalf("the session read the lease %d times before receipt 30's deadline", n)
		}
		moved := r.fireWithin("receipt 30's deadline", before.Add(sessionPeriods.RoleAnswer), sent.Add(sessionPeriods.RoleAnswer))
		lease := r.svc.lease(1)
		if n := r.svc.receiptsOf(30); n != 1 {
			t.Fatalf("receipt 30 went %d times before the lease read's answer", n)
		}
		return r, first, lease, moved
	}
	again := func(r *roleLive, first roleCall[native.RoleReceiptRequest], n int) roleCall[native.RoleReceiptRequest] {
		r.t.Helper()
		c := r.svc.receipt(30, n)
		if !c.req.Equal(first.req) {
			r.t.Fatalf("the resend %+v, want the same receipt %+v", c.req, first.req)
		}
		return c
	}
	t.Run("the same-pair duplicate at position 30", func(t *testing.T) {
		t.Parallel()
		r, first, lease, _ := lost(t)
		r.svc.answerLease(lease, heldBy(1, 7))
		r.commit30Then40(again(r, first, 2))
		r.svc.wantWrites(30, 40)
		r.svc.wantNoops(30)
	})
	t.Run("the position already at 40", func(t *testing.T) {
		t.Parallel()
		r, first, lease, _ := lost(t)
		r.svc.set(func(svc *roleService) { svc.position = 40 })
		r.svc.answerLease(lease, heldBy(1, 7))
		r.svc.commit(again(r, first, 2))
		c40 := r.wantReceipt(40, 1, 1, 7)
		if v := r.roleView(); v.Committed != 40 || v.Pending != 40 {
			t.Fatalf("role view %+v, want receipt 30 complete at position 40 and receipt 40 sent", v)
		}
		r.svc.commit(c40)
		r.awaitRole("both receipts complete at 40", func(v nativeclient.RoleView) bool {
			return v.Committed == 40 && v.Pending == 0 && len(v.Queued) == 0
		})
		r.svc.wantWrites(30)
		r.svc.wantNoops(30, 40)
	})
	t.Run("a lease read with no answer", func(t *testing.T) {
		t.Parallel()
		r, first, lease, moved := lost(t)
		r.fireWithin("the lease read's deadline", moved.Add(sessionPeriods.RoleAnswer), moved.Add(sessionPeriods.RoleAnswer+20*time.Second))
		second := r.svc.lease(2)
		r.svc.answerLease(lease, heldBy(1, 7))
		r.countOf(nativeclient.CountReplyUnmatched, 1)
		if v := r.roleView(); v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) {
			t.Fatalf("role view %+v after the first lease read's late answer, want receipt 30 pending with 40 queued", v)
		}
		if n := r.svc.receiptsOf(30); n != 1 {
			t.Fatalf("the first lease read's late answer sent receipt 30 again (%d sends)", n)
		}
		r.svc.answerLease(second, heldBy(1, 7))
		r.commit30Then40(again(r, first, 2))
		r.svc.wantWrites(30, 40)
		r.svc.wantNoops(30)
	})
}

// libs-v-role-retention-go case 4 on real NATS: the connection drops while receipt 30 is pending,
// with 40 queued; after the reconnect a lease read names the same holder and pair, the same receipt
// of 30 goes again, and 30 and 40 then commit. Catches: a session that drops the pending receipt
// with the connection, or sends receipt 40 while 30's result is unknown.
func TestLibsVRoleRetentionCase4AReconnectReadsTheLeaseAndSendsTheSameReceiptAgain(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 10), roleCopy(40, 30)} })
	r.svc.push(roleCopy(30, 10))
	first := r.wantReceipt(30, 1, 1, 7)
	r.handled40()
	r.reconnect()
	lease := r.svc.lease(1)
	if v := r.roleView(); v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) || r.svc.receiptsOf(30) != 1 {
		t.Fatalf("role view %+v after the reconnect, want receipt 30 pending, unsent, with 40 queued", v)
	}
	r.svc.answerLease(lease, heldBy(1, 7))
	again := r.svc.receipt(30, 2)
	if !again.req.Equal(first.req) {
		t.Fatalf("the resend %+v, want the same receipt %+v", again.req, first.req)
	}
	r.commit30Then40(again)
	r.svc.wantWrites(30, 40)
}

// libs-v-role-retention-go case 5 on real NATS: at committed position 20, with copies 30 and 40
// handled, receipt 30's first answer is lost and its resend, after a lease read naming the same
// pair, is refused for the old pair, since another session took the role: the receipt and its queue
// end, nothing is marked handled and no position moves, and a live frame of the old pair is
// dropped. A later claim at the newer pair (1, 9), whose lease still names 20, reads 30 and 40
// again, which the host answers already_applied. With the newer pair's receipt 30 held and 40
// queued, the old pair's late success to its first receipt of 30 arrives on that receipt's own
// reply subject: it completes nothing and releases no receipt 40; only the newer pair's own answer
// to 30 releases 40, which commits at that pair. Catches: a session that keeps the old pair's
// queue, or lets the old success release the newer pair's queue.
func TestLibsVRoleRetentionCase5ARefusedPairEndsItsQueueAndALaterEpochStartsFromItsLease(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 20)
	r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 20), roleCopy(40, 30)} })
	before := r.clock.Now()
	r.svc.push(roleCopy(30, 20))
	old30 := r.wantReceipt(30, 1, 1, 7)
	sent := r.clock.Now()
	r.handled40()
	r.fireWithin("receipt 30's deadline", before.Add(sessionPeriods.RoleAnswer), sent.Add(sessionPeriods.RoleAnswer))
	r.svc.answerLease(r.svc.lease(1), heldBy(1, 7))
	resent := r.wantReceipt(30, 2, 1, 7)

	// Another session takes the role at (1, 8): the stand-in's own decision refuses the old pair.
	r.svc.set(func(svc *roleService) { svc.epoch = 8 })
	r.svc.commit(resent)
	r.countOf(nativeclient.CountRoleEnded, 1)
	if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 20 {
		t.Fatalf("role view %+v, want the pair ended with no receipt and the position at 20", v)
	}
	r.svc.wantWrites()
	r.svc.send(r.svc.roleFrameAt(roleCopy(50, 40), r.svc.stream, 1, 7))
	r.countOf(nativeclient.CountWrongPair, 1)

	r.svc.set(func(svc *roleService) { svc.epoch = 9 })
	claim, err := json.Marshal(liveHeldRole(1, 9, 20).Claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.holdRole(r.s, r.ctx, roleName, claim); err != nil {
		t.Fatalf("HoldRole at the newer pair: %v", err)
	}
	new30 := r.wantReceipt(30, 3, 1, 9)
	r.wantRepeats("copy 30", "copy 40")
	if v := r.awaitRole("receipt 40 queued at the newer pair", func(v nativeclient.RoleView) bool { return len(v.Queued) > 0 }); v.HolderEpoch != 9 || v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) || v.Committed != 20 {
		t.Fatalf("role view %+v, want the newer pair's receipt 30 pending with 40 queued at 20", v)
	}

	r.svc.answer(old30, success(30, 30))
	// A frame at the old pair sent after the late success, which the session takes in the order the
	// stand-in sent them: once it is counted, the late success has been taken or dropped, whatever the
	// session did with it.
	r.svc.send(r.svc.roleFrameAt(roleCopy(50, 40), r.svc.stream, 1, 7))
	r.countOf(nativeclient.CountWrongPair, 2)
	if v := r.roleView(); v.HolderEpoch != 9 || v.Pending != 30 || !slices.Equal(v.Queued, []uint64{40}) || v.Committed != 20 {
		t.Fatalf("role view %+v after the old pair's late success, want it to change nothing", v)
	}
	_, _, prefix := r.subjects()
	var unmatched []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountReplyUnmatched {
			unmatched = append(unmatched, c.Detail)
		}
	}
	if len(unmatched) != 1 || !strings.HasPrefix(unmatched[0], prefix+".") {
		t.Fatalf("the session counted the replies %q as naming no request, want the old pair's late success under %s alone", unmatched, prefix)
	}
	if n := r.svc.receiptsOf(40); n != 0 {
		t.Fatalf("the session sent %d receipts of 40 before the newer pair's answer to 30", n)
	}
	r.commit30Then40(new30)
	r.svc.wantWrites(30, 40)
	r.wantShown("copy 30", "copy 40")
}

// libs-v-role-retention-go case 6 on real NATS: while the connection is down a claim at the same
// pair moves the authoritative position to 20, as an expiry decision does, with the gap for copy 20
// still owed; the role read after the reconnect, from 20, answers that expired gap at its cursor,
// which the host is shown before copy 30, and nothing names 20 as handled. Catches: a session that
// filters gap evidence by the committed position and drops the gap.
func TestLibsVRoleRetentionCase6GapEvidenceAtOrBelowAMovedPositionIsReported(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"read answer", "live frame"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			r := newRoleLive(t, 10)
			r.proxy.Cut()
			r.view(r.s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
			claim, err := json.Marshal(liveHeldRole(1, 7, 20).Claim)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.holdRole(r.s, r.ctx, roleName, claim); err != nil {
				t.Fatalf("HoldRole at position 20: %v", err)
			}
			if v := r.roleView(); v.Committed != 20 || v.Passed != 20 {
				t.Fatalf("role view %+v, want the lease's position 20", v)
			}
			r.svc.set(func(svc *roleService) {
				svc.position = 20
				if form == "read answer" {
					svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
				}
			})
			r.proxy.Restore()
			r.clock.Advance(liveReconnect)
			if read := r.svc.read(2); read.req.Position != 20 {
				t.Fatalf("role read %+v, want the mailbox from 20", read.req)
			}
			r.awaitRole("the reconnect's read ended", func(v nativeclient.RoleView) bool { return !v.Reading })
			if form == "live frame" {
				r.svc.push(roleGap(20, 10, native.GapKindExpired, 20))
			}
			r.wantShown("gap expired 20")
			r.svc.set(func(svc *roleService) {
				svc.gaps = nil
				svc.items = []stored{roleCopy(30, 20)}
			})
			r.svc.push(roleCopy(30, 20))
			r.wantShown("gap expired 20", "copy 30")
			// Before receipt 30: a receipt of 20 would go first and hold receipt 30 behind it.
			r.noRecordNames(20)
			r.svc.commit(r.wantReceipt(30, 1, 1, 7))
			r.awaitRole("receipt 30 committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
			r.svc.wantWrites(30)
			r.noRecordNames(20)
		})
	}
}

// libs-v-role-retention-go, the outcome of cases 1 and 6 for a read whose copy's predecessor is
// passed, on real NATS: at committed position 20, the ordered role read the session starts as it
// connects returns copy 30, whose predecessor 20 is passed, and its answer names an expired gap
// for 20, the message just below that copy. The host is shown the gap for 20, under the scalar gap
// digest of 20, before copy 30, nothing names 20 as handled, and receipt 30 commits. Catches: a
// session that gives a read's copy to the host as its frame arrives, once its predecessor is
// passed, so the answer's gap evidence below it reaches the host after it.
func TestLibsVRoleRetentionARoleReadGivesTheHostNoCopyBeforeItsAnswerPlacesTheGapBelowIt(t *testing.T) {
	t.Parallel()
	r := startRoleLive(t, liveHeldRole(1, 7, 20), func(svc *roleService) {
		svc.items = []stored{roleCopy(30, 20)}
		svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 20)}
	})
	r.wantShown("gap expired 20", "copy 30")
	gap := r.gapOf("gap expired 20")
	if want, _ := native.GapDigest(r.svc.subject, r.svc.stream, 20); gap.RoleGap.Digest != want || gap.MailboxSubject != r.svc.subject {
		t.Fatalf("gap %+v %+v, want the scalar gap digest of 20 under %s", gap, gap.RoleGap, r.svc.stream)
	}
	r.noRecordNames(20)
	r.svc.commit(r.wantReceipt(30, 1, 1, 7))
	r.awaitRole("receipt 30 committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
	r.svc.wantWrites(30)
	r.noRecordNames(20)
}

// libs-v-role-retention-go case 7 on real NATS: at position 20 the mailbox stores gap marker 25
// for copy 20 and copy 30 whose predecessor is 25. Once the host records the marker's gap, under
// the gap digest of 20, the marker counts as passed and releases 30, and receipt 30 commits; no
// handled record and no receipt names 20 or 25. Catches: a session that waits for a handled
// receipt of the marker and never releases 30.
func TestLibsVRoleRetentionCase7ARecordedGapMarkerReleasesTheCopyWhosePredecessorItIs(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 20)
	marker := roleGap(25, 20, native.GapKindExpired, 20)
	r.svc.set(func(svc *roleService) { svc.items = []stored{marker, roleCopy(30, 25)} })
	r.svc.push(marker, roleCopy(30, 25))
	r.wantShown("gap expired 20", "copy 30")
	gap := r.gapOf("gap expired 20")
	if want, _ := native.GapDigest(r.svc.subject, r.svc.stream, 20); gap.MailboxSeq != 25 || gap.RoleGap.Digest != want {
		t.Fatalf("gap %+v %+v, want marker 25 under the gap digest of 20", gap, gap.RoleGap)
	}
	r.noRecordNames(20, 25)
	r.svc.commit(r.wantReceipt(30, 1, 1, 7))
	r.awaitRole("receipt 30 committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
	r.noRecordNames(20, 25)
}

// libs-v-role-retention-go case 8 on real NATS: the stand-in has compacted decided copies 20 and 30
// under a retention descriptor (10, 30] before the holder claims, and sends the descriptor and
// copy 40, whose predecessor 30 is deleted; in a second run it sends (10, 30], the connection drops,
// and after the reconnect it sends (10, 30] again and then the wider (10, 35] and copy 40, whose
// predecessor is 35. The host is shown one retention gap per descriptor digest before 40, the
// replay answers already_applied, and no receipt or position names a descriptor; receipt 40
// commits. Catches: a session that keys a descriptor by its from alone, waits for a stored or
// handled copy 30 or 35, or counts a descriptor as handled progress.
func TestLibsVRoleRetentionCase8ARecordedRetentionDescriptorPassesItsInterval(t *testing.T) {
	t.Parallel()
	commit40 := func(r *roleLive) {
		r.t.Helper()
		r.svc.commit(r.wantReceipt(40, 1, 1, 7))
		r.awaitRole("receipt 40 committed", func(v nativeclient.RoleView) bool { return v.Committed == 40 && v.Pending == 0 })
	}
	t.Run("one descriptor", func(t *testing.T) {
		t.Parallel()
		d := roleDescriptor(30, 10, 10, 30)
		r := startRoleLive(t, liveHeldRole(1, 7, 10), func(svc *roleService) { svc.items = []stored{d} })
		r.wantShown("gap retention (10,30]")
		gap := r.gapOf("gap retention (10,30]")
		if want, _ := native.GapRangeDigest(r.svc.subject, r.svc.stream, 10, 30); gap.RoleGap.Digest != want {
			t.Fatalf("gap %+v %+v, want the range digest of (10, 30]", gap, gap.RoleGap)
		}
		if v := r.awaitRole("(10, 30] passed", func(v nativeclient.RoleView) bool { return v.Passed == 30 }); v.Committed != 10 {
			t.Fatalf("role view %+v, want (10, 30] passed and the position at 10", v)
		}
		r.svc.push(roleCopy(40, 30))
		r.wantShown("gap retention (10,30]", "copy 40")
		commit40(r)
		r.noRecordNames(20, 30)
	})
	t.Run("a replayed and a wider descriptor", func(t *testing.T) {
		t.Parallel()
		d30, d35 := roleDescriptor(30, 10, 10, 30), roleDescriptor(35, 10, 10, 35)
		r := startRoleLive(t, liveHeldRole(1, 7, 10), func(svc *roleService) { svc.items = []stored{d30} })
		r.wantShown("gap retention (10,30]")
		r.reconnect()
		// The start read took two pages: d30's, then one from 30 that brought no frame.
		r.svc.read(3)
		r.awaitRole("the reconnect's role read ended", func(v nativeclient.RoleView) bool { return !v.Reading })
		r.svc.push(d30)
		r.wantRepeats("gap retention (10,30]")
		r.svc.push(d35)
		if v := r.awaitRole("(10, 35] passed", func(v nativeclient.RoleView) bool { return v.Passed == 35 }); v.Committed != 10 {
			t.Fatalf("role view %+v, want (10, 35] passed and the position at 10", v)
		}
		r.svc.push(roleCopy(40, 35))
		r.wantShown("gap retention (10,30]", "gap retention (10,35]", "copy 40")
		commit40(r)
		r.noRecordNames(30, 35)
	})
}

// libs-v-role-retention-go case 9 on real NATS: the host has recorded (10, 35], and ENVOY_MAILBOXES
// comes back under a new mailbox_stream_id, as a restore brings it back to tail 30; the stand-in's
// next frames carry the new identity, with lost marker 31 for the coverage above 30 and new copy 32
// whose predecessor is 31. The new identity's frame starts a tail read, the real service names the
// new identity, and the role mailbox takes the stream_replaced path first; its read under the new
// identity reports the descriptor's coverage to the recovered tail, then the lost gap under the
// scalar digest of marker 31 under the new identity, then copy 32 as a new message, and receipt 32
// commits. Catches: a session that keeps a recorded descriptor's interval across the identity
// change and drops copy 32, or goes on from the old traversal's point and never releases 32.
func TestLibsVRoleRetentionCase9AfterARestoreTheRoleMailboxTakesTheStreamReplacedPathFirst(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.storeRoleAt(roleDescriptor(30, 10, 10, 30))
	snap := r.snapshot(native.MailboxStream)
	r.storeRoleAt(roleDescriptor(35, 30, 10, 35))
	r.svc.push(roleDescriptor(35, 10, 10, 35))
	r.wantShown("gap retention (10,35]")

	r.restore(native.MailboxStream, snap)
	if tail := r.writer.MailboxTail(); tail != 30 {
		t.Fatalf("the restored mailbox stream's tail is %d, want 30", tail)
	}
	identity := id.New()
	r.writer.SetMailboxIdentity(identity)
	lost, copy32 := roleGap(31, 30, native.GapKindLost, 0), roleCopy(32, 31)
	r.svc.set(func(svc *roleService) {
		svc.stream = identity
		svc.items = []stored{roleDescriptor(30, 10, 10, 30), lost, copy32}
	})
	r.storeRoleAt(lost)
	r.storeRoleAt(copy32)
	r.svc.push(lost, copy32)
	r.wantShown("gap retention (10,35]", "gap stream_replaced", "gap retention (10,30]", "gap lost 31", "copy 32")
	gap := r.gapOf("gap lost 31")
	if want, _ := native.GapDigest(r.svc.subject, identity, 31); gap.RoleGap.Digest != want || gap.MailboxStreamID != identity {
		t.Fatalf("lost gap %+v %+v, want the scalar digest of marker 31 under %s", gap, gap.RoleGap, identity)
	}
	if v := r.roleView(); v.MailboxStreamID != identity {
		t.Fatalf("role view %+v, want the traversal under %s", v, identity)
	}
	r.svc.commit(r.wantReceipt(32, 1, 1, 7))
	r.awaitRole("receipt 32 committed", func(v nativeclient.RoleView) bool { return v.Committed == 32 && v.Pending == 0 })
}

// startPaidHold starts a session that holds the role at 10 with a page's frame bound at 100, with
// configure's changes, when it is not nil, to its config, and returns it once its hold's read is
// paid, its context reads nothing and no answer is due.
func startPaidHold(t *testing.T, configure func(*nativeclient.SessionConfig), prepare ...func(*roleService)) *roleLive {
	t.Helper()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		cfg.RoleBuffer = nativeclient.RoleBuffer{PageFrames: 100}
		if configure != nil {
			configure(cfg)
		}
	}, prepare...)
	r.idle("the start's read ended", r.svc.stream)
	return r
}

// idle waits until the context holds identity stream with its own read ended and no answer due.
func (r *roleLive) idle(what, stream string) {
	r.t.Helper()
	r.awaitView(r.s, what, func(v nativeclient.ContextView) bool { return v.Subscribed && v.Held == stream && !v.Reading })
	r.settled()
}

// storedWhileDown stores items while the session's connection is down, and has the session dial
// again.
func (r *roleLive) storedWhileDown(items ...stored) {
	r.t.Helper()
	r.proxy.Cut()
	r.view(r.s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	r.svc.set(func(svc *roleService) { svc.items = append(svc.items, items...) })
	r.proxy.Restore()
	r.clock.Advance(liveReconnect)
}

func (svc *roleService) refuse(read roleCall[native.RoleCatchupRequest], ms uint64) {
	svc.t.Helper()
	data, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: read.req.Request, Outcome: "unavailable", RetryAfterMs: ms}, read.req)
	if err != nil {
		svc.t.Fatal(err)
	}
	if err := read.msg.Respond(data); err != nil {
		svc.t.Fatalf("answer role read %+v unavailable: %v", read.req, err)
	}
}

// wantReads waits until the role read whose first request is the first the stand-in took (from 1)
// has ended, moving the session's clock to each retry it arms meanwhile, and requires its requests
// to ask from want, none to follow them, and each request to name an id of its own.
func (r *roleLive) wantReads(first int, want ...uint64) {
	r.t.Helper()
	r.until("the role read's end", func() bool {
		took := len(r.svc.reads.all())
		return took >= first && (took >= first+len(want) || !r.roleView().Reading)
	})
	r.flushed(r.s)
	reqs := r.svc.requests()
	if got := positionsOf(reqs[first-1:]); !slices.Equal(got, want) {
		r.t.Fatalf("the role reads asked from %v, want %v", got, want)
	}
	ids := map[string]bool{}
	for _, req := range reqs {
		if ids[req.Request] {
			r.t.Fatalf("two role reads name request %s, want an id of its own for each", req.Request)
		}
		ids[req.Request] = true
	}
}

// wantOwedRead is wantReads for a read the mailbox owes: its last request is answered with no frame
// and a last_seq at the position it names. It then requires the host to have been shown exactly
// shown, once each, in order.
func (r *roleLive) wantOwedRead(first int, shown []string, want ...uint64) {
	r.t.Helper()
	r.wantReads(first, want...)
	reqs := r.svc.requests()
	last := awaitRecorded(r.t, "the last role read's answer", r.svc.pages, func(all []servedPage) (servedPage, bool) {
		i := slices.IndexFunc(all, func(p servedPage) bool { return p.req == reqs[len(reqs)-1] })
		if i < 0 {
			return servedPage{}, false
		}
		return all[i], true
	})
	if len(last.seqs) != 0 || last.lastSeq != last.req.Position {
		r.t.Fatalf("the last role read, from %d, was answered with frames %v and last_seq %d, want no frame and last_seq %d", last.req.Position, last.seqs, last.lastSeq, last.req.Position)
	}
	r.wantShown(shown...)
	r.wantRepeats()
	if n := len(r.svc.reads.all()); n != len(reqs) {
		r.t.Fatalf("the stand-in took %d role reads after the last answer, want none", n-len(reqs))
	}
}

func TestLibsVRoleRetentionCase10AReconnectsReadGoesOnPastAnUnavailableAnswerToTheTail(t *testing.T) {
	t.Parallel()
	t.Run("250 copies on real NATS", func(t *testing.T) {
		t.Parallel()
		inputs, effects := &recorded[nativeclient.Input]{}, &recorded[nativeclient.Effect]{}
		r := startPaidHold(t, observeRoleCase10(inputs, effects))
		inject := roleCase10ReplyInjector(r)
		older := r.svc.read(1)
		r.svc.set(func(svc *roleService) { svc.holdReads = true })
		r.storedWhileDown(copyChain(11, 260, 10)...)
		r.idle("the reconnect's own read ended", r.svc.stream)
		first := r.svc.read(2)
		originalDeadline := roleCase10AnswerDeadline(t, effects.all(), first.req.Request)
		sent := len(effects.all())
		for i, body := range []string{
			fmt.Sprintf(`{"v":1,"request":%q,"outcome":"unknown","retry_after_ms":1}`, first.req.Request),
			fmt.Sprintf(`{"v":1,"request":%q,"outcome":"unavailable","retry_after_ms":0}`, first.req.Request),
		} {
			inject(first.req.Request, []byte(body))
			r.countOf(nativeclient.CountReplyRefused, i+1)
		}
		inject(first.req.Request, roleCase10Unavailable(t, older.req, 1))
		r.countOf(nativeclient.CountReplyRefused, 3)
		r.flushed(r.s)
		if n := len(r.svc.reads.all()); n != 2 {
			t.Fatalf("stale unavailable caused %d role reads, want the pending second read alone", n)
		}
		r.nothingShown("after stale unavailable")
		for _, e := range all[nativeclient.Arm](effects.all()[sent:]) {
			if e.Timer.Kind == nativeclient.TimerRoleRead {
				t.Fatalf("a refused wire answer replaced the original answer timer with %+v", e)
			}
		}
		r.svc.refuse(first, 3500)
		answerAt := awaitRoleUnavailable(t, inputs, first.req.Request)
		at := answerAt.Add(3500 * time.Millisecond)
		r.clock.AwaitArmedWhere(t, "the full unavailable retry interval", func(armed []time.Time) bool {
			return len(armedBetween(armed, at, at.Add(time.Second))) == 1
		})
		r.advanceTo(at.Add(-500 * time.Millisecond))
		r.flushed(r.s)
		assertRoleCase10Held(t, r, effects.all()[sent:], 2)
		r.svc.set(func(svc *roleService) { svc.holdReads = false })
		r.fireWithin("the unavailable retry", at, at.Add(time.Second))
		retry := r.svc.read(3)
		if retry.req.Position != 10 || retry.req.Request == first.req.Request || !r.clock.Now().Before(originalDeadline) {
			t.Fatalf("retry %+v at %s, want a new request from 10 before the original answer timeout %s", retry.req, r.clock.Now(), originalDeadline)
		}
		r.wantOwedRead(2, copyLines(11, 260), 10, 10, 110, 210, 260)
		r.advanceTo(originalDeadline.Add(time.Second))
		r.flushed(r.s)
		if n := len(r.svc.reads.all()); n != 6 {
			t.Fatalf("ended answer timer left %d role reads, want exactly 6 including the start's paid read", n)
		}
	})
	t.Run("the full integer interval on a controlled clock", func(t *testing.T) {
		t.Parallel()
		const ceiling = uint64(math.MaxInt64 / int64(time.Millisecond))
		r := newRoleRig(t, 10)
		r.items, r.holdReads = copyChain(11, 260, 10), true
		read := one[nativeclient.SendRoleCatchup](t, r.connect())
		effects := r.unavailable(read, ceiling+3500)
		at := r.armedAt(effects, nativeclient.TimerRoleRead)
		if !at.Equal(r.now.Add(time.Duration(ceiling) * time.Millisecond)) {
			t.Fatalf("first arm %s, want the largest whole-millisecond runtime interval", at)
		}
		effects = r.fireRole(nativeclient.TimerRoleRead, at)
		none[nativeclient.SendRoleCatchup](t, effects)
		none[nativeclient.SendTail](t, effects)
		r.wantShown()
		at = r.armedAt(effects, nativeclient.TimerRoleRead)
		if !at.Equal(r.now.Add(3500 * time.Millisecond)) {
			t.Fatalf("remaining arm %s, want another 3500 ms", at)
		}
		none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
		again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
		if again.Request.Position != 10 || again.Request.Request == read.Request.Request {
			t.Fatalf("retry %+v, want a new request from 10 after both arms", again.Request)
		}
		r.holdReads = false
		r.run(r.serve(again))
		r.wantShown(copyLines(11, 260)...)
		none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, r.now.Add(nativeclient.DefaultCatchupAnswer)))
	})
	t.Run("a failed second page on real NATS", func(t *testing.T) {
		t.Parallel()
		inputs, effects := &recorded[nativeclient.Input]{}, &recorded[nativeclient.Effect]{}
		r := startPaidHold(t, observeRoleCase10(inputs, effects))
		inject := roleCase10ReplyInjector(r)
		r.svc.set(func(svc *roleService) { svc.holdReads = true })
		r.storedWhileDown()
		r.idle("the reconnect's own read ended", r.svc.stream)
		first := r.svc.read(2)
		answerRoleCase10(t, first, native.RoleCatchupAnswer{Request: first.req.Request, MailboxStreamID: r.svc.stream, LastSeq: 20, Gaps: []native.FrameGap{scalarGap(native.GapKindExpired, 20)}})
		second := r.svc.read(3)
		originalDeadline := roleCase10AnswerDeadline(t, effects.all(), second.req.Request)
		r.wantShown("gap expired 20")
		if v := r.roleView(); v.Committed != 10 || v.Passed != 20 || second.req.Position != 20 {
			t.Fatalf("role view %+v and second page %+v, want committed 10 and released 20", v, second.req)
		}
		items := []stored{roleGap(21, 20, native.GapKindExpired, 19), roleCopy(22, 21)}
		for i, item := range items {
			msg, err := r.svc.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: second.req.Request, LastSequence: uint64(20 + i)}, item, r.svc.stream)
			if err != nil {
				t.Fatal(err)
			}
			r.svc.send(msg)
		}
		sent := len(effects.all())
		r.svc.refuse(second, 3500)
		answerAt := awaitRoleUnavailable(t, inputs, second.req.Request)
		at := answerAt.Add(3500 * time.Millisecond)
		r.clock.AwaitArmedWhere(t, "the failed second page's full retry interval", func(armed []time.Time) bool {
			return len(armedBetween(armed, at, at.Add(time.Second))) == 1
		})
		if v := r.roleView(); v.Committed != 10 || v.Passed != 20 || !v.Reading {
			t.Fatalf("role view %+v after unavailable, want the read still owed from released 20", v)
		}
		r.advanceTo(at.Add(-500 * time.Millisecond))
		r.flushed(r.s)
		assertRoleCase10Held(t, r, effects.all()[sent:], 3, "gap expired 20")
		r.fireWithin("the failed second page's retry", at, at.Add(time.Second))
		retry := r.svc.read(4)
		if retry.req.Position != 20 || retry.req.Request == second.req.Request {
			t.Fatalf("retry %+v, want a new request from released 20, not committed 10", retry.req)
		}
		inject(second.req.Request, roleCase10Unavailable(t, second.req, 1))
		r.countOf(nativeclient.CountReplyUnmatched, 1)
		inject(retry.req.Request, roleCase10Unavailable(t, second.req, 1))
		r.countOf(nativeclient.CountReplyRefused, 1)
		msg, err := r.svc.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: second.req.Request, LastSequence: 20}, items[0], r.svc.stream)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.send(msg)
		r.countOf(nativeclient.CountStaleFrame, 1)
		r.flushed(r.s)
		assertRoleCase10Held(t, r, nil, 4, "gap expired 20")
		r.svc.set(func(svc *roleService) {
			svc.items = items
			svc.holdReads = false
		})
		r.svc.serve(retry)
		r.wantOwedRead(2, []string{"gap expired 20", "gap expired 19", "copy 22"}, 10, 20, 20, 22)
		r.noRecordNames(19, 20, 21)
		if v := r.roleView(); v.Committed != 10 || v.Passed != 22 {
			t.Fatalf("role view %+v, want released 22 with no committed move before a receipt", v)
		}
		r.advanceTo(originalDeadline.Add(time.Second))
		r.flushed(r.s)
		if n := len(r.svc.reads.all()); n != 5 {
			t.Fatalf("ended second-page answer timer left %d role reads, want exactly 5", n)
		}
	})
}

func roleCase10ReplyInjector(r *roleLive) func(string, []byte) {
	t := r.t
	t.Helper()
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleCatchupSubject(peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.conn.Subscribe(subject, func(msg *nats.Msg) {
		if err := msg.Respond(msg.Data); err != nil {
			t.Errorf("inject the role answer through a fresh service route: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	roleSubject, err := native.RoleCatchupSubject(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return func(request string, body []byte) {
		t.Helper()
		sent := awaitRecorded(t, "the role request's original client reply token", r.rules.tap.carried, func(all []carried) (wireMessage, bool) {
			for _, msg := range sentOn(all, roleSubject) {
				req, err := native.DecodeRoleCatchupRequest(msg.body)
				if err == nil && req.Request == request {
					return msg, true
				}
			}
			return wireMessage{}, false
		})
		if err := peer.PublishMsg(&nats.Msg{Subject: subject, Reply: sent.reply, Data: body}); err != nil {
			t.Fatal(err)
		}
	}
}

func roleCase10Unavailable(t *testing.T, req native.RoleCatchupRequest, ms uint64) []byte {
	t.Helper()
	body, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: req.Request, Outcome: "unavailable", RetryAfterMs: ms}, req)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func observeRoleCase10(inputs *recorded[nativeclient.Input], effects *recorded[nativeclient.Effect]) func(*nativeclient.SessionConfig) {
	return func(cfg *nativeclient.SessionConfig) {
		cfg.Periods.RoleAnswer = time.Hour
		nativeclient.StepWith(cfg, func(m *nativeclient.Machine, in nativeclient.Input) []nativeclient.Effect {
			out := m.Step(in)
			for _, e := range out {
				effects.add(e)
			}
			inputs.add(in)
			return out
		})
	}
}

func awaitRoleUnavailable(t *testing.T, inputs *recorded[nativeclient.Input], request string) time.Time {
	t.Helper()
	return awaitRecorded(t, "the matching unavailable answer on the session loop", inputs, func(all []nativeclient.Input) (time.Time, bool) {
		for _, in := range all {
			if in, ok := in.(nativeclient.RoleCatchupAnswer); ok && in.Answer.Request == request && in.Answer.Outcome == "unavailable" {
				return in.Now, true
			}
		}
		return time.Time{}, false
	})
}

func assertRoleCase10Held(t *testing.T, r *roleLive, effects []nativeclient.Effect, reads int, shown ...string) {
	t.Helper()
	none[nativeclient.SendTail](t, effects)
	none[nativeclient.SendRoleCatchup](t, effects)
	if n := len(r.svc.reads.all()); n != reads {
		t.Fatalf("role service took %d reads before the retry deadline, want %d", n, reads)
	}
	if got := r.lines(false); !slices.Equal(got, shown) {
		t.Fatalf("host saw %q before a successful whole page, want %q", got, shown)
	}
	r.wantRepeats()
}

func answerRoleCase10(t *testing.T, read roleCall[native.RoleCatchupRequest], answer native.RoleCatchupAnswer) {
	t.Helper()
	data, err := native.EncodeRoleCatchupAnswer(answer, read.req)
	if err != nil {
		t.Fatal(err)
	}
	if err := read.msg.Respond(data); err != nil {
		t.Fatal(err)
	}
}

func roleCase10AnswerDeadline(t *testing.T, effects []nativeclient.Effect, request string) time.Time {
	t.Helper()
	sent := false
	for _, e := range effects {
		switch e := e.(type) {
		case nativeclient.SendRoleCatchup:
			sent = e.Request.Request == request
		case nativeclient.Arm:
			if sent && e.Timer.Kind == nativeclient.TimerRoleRead {
				return e.At
			}
		}
	}
	t.Fatalf("request %s has no original answer deadline", request)
	return time.Time{}
}

// libs-v-role-retention-go case 11 on real NATS: case 10's 250 copies are stored before the
// heartbeat's tail check names a new mailbox identity, with no reconnect and no message after. The
// library asks from 10, 110, 210 and 260 under the new identity, and the host gets every copy once
// in stored order. Catches: a library that sends no role read for a new identity, and one that ends
// the read after its first page, which shows 100 copies.
func TestLibsVRoleRetentionCase11ANewIdentitysReadGoesOnToTheTail(t *testing.T) {
	t.Parallel()
	r := startPaidHold(t, nil)
	identity := id.New()
	r.writer.SetMailboxIdentity(identity)
	r.svc.set(func(svc *roleService) { svc.stream, svc.items = identity, copyChain(11, 260, 10) })
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.wantOwedRead(2, append([]string{"gap stream_replaced"}, copyLines(11, 260)...), 10, 110, 210, 260)
}

// heldReport is a host that holds back its answer for the stream_replaced gap of role mailbox
// subject until release closes.
type heldReport struct {
	nativeclient.Host
	subject string
	once    sync.Once
	held    chan struct{}
	release chan struct{}
}

func (h *heldReport) ReportGap(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	if g.Kind == native.GapKindStreamReplaced && g.MailboxSubject == h.subject {
		h.once.Do(func() { close(h.held) })
		select {
		case <-h.release:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	return h.Host.ReportGap(ctx, g)
}

// libs-v-role-retention-go case 12 on real NATS: case 10's 250 copies and reconnect, and the
// reconnect's second page, from 110, is pending when a heartbeat's tail check names another mailbox
// identity, whose stream_replaced report the host holds. The next heartbeat's names the first
// identity again, and the host then answers. The library asks from 110 again, then from 210 and
// 260, with no reconnect, and the host gets every copy once in stored order. The heartbeats come
// before the page's own deadline, which does not pass. Catches: a library that drops the owed read
// when the identity changes, and one that drops the page in progress alone, which nothing then asks
// for again.
func TestLibsVRoleRetentionCase12AnOwedReadOutlivesAnIdentityThatDoesNotLast(t *testing.T) {
	t.Parallel()
	const heartbeat = 30 * time.Second
	host := &heldReport{held: make(chan struct{}), release: make(chan struct{})}
	r := startPaidHold(t, func(cfg *nativeclient.SessionConfig) {
		host.Host = cfg.Host
		cfg.Host = host
		cfg.Periods.Heartbeat, cfg.Periods.RoleAnswer = heartbeat, time.Hour
	}, func(svc *roleService) { host.subject = svc.subject })
	r.svc.set(func(svc *roleService) {
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			if n == 2 {
				svc.set(func(svc *roleService) { svc.holdReads = true })
			}
		}
	})
	r.storedWhileDown(copyChain(11, 260, 10)...)
	first := r.svc.stream
	r.idle("the reconnect's own read ended", first)
	if pending := r.svc.read(3); pending.req.Position != 110 {
		t.Fatalf("the reconnect's second page asks from %d, want 110", pending.req.Position)
	}

	other := id.New()
	r.writer.SetMailboxIdentity(other)
	r.clock.Advance(heartbeat)
	testwait.Receive(t, "the other identity's report with the host", host.held)
	r.idle("the context's own read under the other identity ended", other)
	r.writer.SetMailboxIdentity(first)
	r.clock.Advance(heartbeat)
	r.idle("the context's own read under the first identity ended", first)
	r.svc.set(func(svc *roleService) { svc.holdReads = false })
	close(host.release)
	r.wantOwedRead(2, slices.Concat(copyLines(11, 110), []string{"gap stream_replaced"}, copyLines(111, 260)), 10, 110, 110, 210, 260)
	if v := r.roleView(); v.MailboxStreamID != first {
		t.Fatalf("role view %+v after the late answer, want the traversal under %s", v, first)
	}
}

// libs-v-role-retention-go case 13 on real NATS: the mailbox holds copies 11 to 110 at or below
// their project's expiry floor, expired marker 111 for copy 5, and copies 112 to 161 above the
// floor. The stand-in answers the page from 10 with the 100 expired gaps, frames 0 and last_seq
// 110, and the page from 110 with 51 frames, the marker's among them. The host gets the 100 gaps
// and the marker's, and then the 50 copies. The read is the one a reconnect owes, which asks once
// more, from 161, or the one live copy 161 starts, which ends once 161 is passed. Catches: a library
// that ends an owed read at a page with no frame, whatever its last_seq, one that takes such a
// page's frames for lost and asks from 10 for ever, and one that leaves the marker's frame out of
// its count, which never releases the second page.
func TestLibsVRoleRetentionCase13CopiesBehindAPageOfGapEvidenceAloneReachTheHost(t *testing.T) {
	t.Parallel()
	items := slices.Concat(copyChain(11, 110, 10), []stored{roleGap(111, 110, native.GapKindExpired, 5)}, copyChain(112, 161, 111))
	var shown []string
	for seq := uint64(11); seq <= 110; seq++ {
		shown = append(shown, fmt.Sprintf("gap expired %d", seq))
	}
	shown = slices.Concat(shown, []string{"gap expired 5"}, copyLines(112, 161))
	floor := func(svc *roleService) { svc.floor = 110 }
	t.Run("a reconnect", func(t *testing.T) {
		t.Parallel()
		r := startPaidHold(t, nil, floor)
		r.storedWhileDown(items...)
		r.wantOwedRead(2, shown, 10, 110, 161)
		if second := r.svc.servedPages(3)[2]; len(second.seqs) != 51 {
			t.Fatalf("the page from 110 had %d frames, want the marker's and the 50 copies'", len(second.seqs))
		}
	})
	t.Run("a live frame", func(t *testing.T) {
		t.Parallel()
		r := startPaidHold(t, nil, floor)
		r.svc.set(func(svc *roleService) { svc.items = items })
		r.svc.push(items[len(items)-1])
		r.wantReads(2, 10, 110)
		r.wantShown(shown...)
		r.wantRepeats()
	})
}

// nothingShown fails the test where the host was shown anything of the role mailbox by now. It can
// run on a goroutine of the stand-in's.
func (r *roleLive) nothingShown(when string) {
	if lines := r.lines(false); len(lines) != 0 {
		r.t.Errorf("%s the host had been shown %q, want nothing of a page before every frame of one attempt arrived", when, lines)
	}
}

// libs-v-role-retention-go case 14 on real NATS: copy 11 is at its project's expiry floor, and
// copies 12 to 51 are above it. The 40 frames of the reconnect's first page are lost on their way,
// and its answer arrives, with the expired gap of 11, frames 40 and last_seq 51. The library asks
// from 10 again after its retry period, and then from 51, and the host gets nothing before the
// second attempt's page, then the gap of 11 and the 40 copies, once each. Catches: a library that
// takes a page none of whose frames arrived as a page of gaps alone, which skips the 40 copies.
func TestLibsVRoleRetentionCase14APageWhoseFramesWereAllLostIsAskedForAgain(t *testing.T) {
	t.Parallel()
	r := startPaidHold(t, nil, func(svc *roleService) { svc.floor = 11 })
	r.svc.set(func(svc *roleService) {
		svc.lose = func(n int, seq uint64, _ *nats.Msg) bool { return n == 2 && seq != 0 }
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			if n == 3 {
				r.nothingShown("before the second attempt's answer")
			}
		}
	})
	r.storedWhileDown(copyChain(11, 51, 10)...)
	r.wantOwedRead(2, append([]string{"gap expired 11"}, copyLines(12, 51)...), 10, 10, 51)
	if first := r.svc.servedPages(2)[1]; len(first.seqs) != 40 || first.lastSeq != 51 {
		t.Fatalf("precondition: the first attempt's answer named %d frames and last_seq %d, want 40 and 51", len(first.seqs), first.lastSeq)
	}
}

// libs-v-role-retention-go case 15 on real NATS: case 10's 250 copies and reconnect. Of the first
// attempt at the page from 10, the answer and the hundredth frame, of copy 110, are lost, and the
// ninety-ninth, of copy 109, arrives only while the second attempt is pending, whose own hundredth
// frame is lost too; its answer names 100 frames, and 99 of its own arrived. The library asks from
// 10 a third time, then from 110, 210 and 260, and the host gets nothing before the third attempt's
// page, then every copy once in stored order. Catches: a library that counts a frame of an earlier
// attempt, and one that asks again only where no frame of a page arrived, each of which skips copy
// 110.
func TestLibsVRoleRetentionCase15AnEarlierAttemptsFrameFillsNoPlaceOfALostOne(t *testing.T) {
	t.Parallel()
	r := startPaidHold(t, nil)
	r.svc.set(func(svc *roleService) {
		var late *nats.Msg
		svc.lose = func(n int, seq uint64, msg *nats.Msg) bool {
			if n == 2 && seq == 109 {
				late = msg
				return true
			}
			return seq == 110 && (n == 2 || n == 3) || seq == 0 && n == 2
		}
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			if n == 3 {
				if err := svc.conn.PublishMsg(late); err != nil {
					t.Errorf("send the first attempt's late frame: %v", err)
				}
			}
			if n == 4 {
				r.nothingShown("before the third attempt's answer")
			}
		}
	})
	r.storedWhileDown(copyChain(11, 260, 10)...)
	r.idle("the reconnect's own read ended", r.svc.stream)
	r.svc.read(2)
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	r.wantOwedRead(2, copyLines(11, 260), 10, 10, 10, 110, 210, 260)
	r.countOf(nativeclient.CountStaleFrame, 1)
}

// storeRoleAt stores item at its declared global sequence; padding belongs to another mailbox.
// A snapshot then contains the role history at the same sequences the stand-in sends on the wire.
func (r *roleLive) storeRoleAt(item stored) {
	r.t.Helper()
	for seq := r.writer.MailboxTail() + 1; seq <= item.seq; seq++ {
		msg := &nats.Msg{Subject: native.RoleMailboxPrefix + "OPS.padding"}
		if seq == item.seq {
			h, err := r.svc.storedHeader(item, r.svc.stream)
			if err != nil {
				r.t.Fatal(err)
			}
			msg.Subject, msg.Header = r.svc.subject, nats.Header(h)
			if item.gapKind == "" {
				msg.Data = envelopeBody(r.t, item.seq)
			}
		}
		ack, err := r.operator.PublishMsg(testwait.Context(r.t), msg)
		if err != nil {
			r.t.Fatalf("store role history at %d: %v", seq, err)
		}
		if ack.Sequence != seq {
			r.t.Fatalf("role history stored at %d, want %d", ack.Sequence, seq)
		}
	}
}

// libs-v-frame-identity-go case 6 on real NATS: role copies 20 and 30 are stored on one role
// mailbox and their live role frames arrive 30 first, then 20, each with its stored predecessor.
// Frame 30's predecessor is not passed, so the mailbox reads from its cursor, 10, and gives the host
// nothing until that read is done: the host gets 20 before 30, and receipt 30 goes only once 20's
// completes. Catches: a session that chains role frames by sending order and gives 30 to the host
// first.
func TestLibsVFrameIdentityCase6RoleFramesReachTheHostInStoredOrder(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.svc.set(func(svc *roleService) {
		svc.items = []stored{roleCopy(20, 10), roleCopy(30, 20)}
		svc.holdReads = true
	})
	r.svc.push(roleCopy(30, 20))
	read := r.svc.read(2)
	if read.req.Position != 10 {
		t.Fatalf("role read %+v, want the mailbox from 10", read.req)
	}
	r.svc.push(roleCopy(20, 10))
	if shown := r.lines(false); len(shown) != 0 {
		t.Fatalf("the host was shown %q before the role read's frames", shown)
	}
	r.svc.serve(read)
	r.wantShown("copy 20", "copy 30")
	c20 := r.wantReceipt(20, 1, 1, 7)
	if v := r.awaitRole("receipt 30 queued", func(v nativeclient.RoleView) bool { return len(v.Queued) > 0 }); v.Pending != 20 || !slices.Equal(v.Queued, []uint64{30}) {
		t.Fatalf("role view %+v, want receipt 20 pending and 30 queued behind it", v)
	}
	r.svc.commit(c20)
	r.wantReceipt(30, 1, 1, 7)
}

// requiredRoleHeaders are the headers of a live role frame of a role copy that the frame's decoder
// requires, each with the reason it refuses the frame without it: a frame with no Envoy-Frame
// reads as republished, which may not name a request.
var requiredRoleHeaders = []struct{ name, refusal string }{
	{native.HeaderNatsStream, native.RefusalMissingHeader},
	{native.HeaderNatsSubject, native.RefusalMissingHeader},
	{native.HeaderNatsSequence, native.RefusalMissingHeader},
	{native.HeaderNatsTimeStamp, native.RefusalMissingHeader},
	{native.HeaderNatsLastSequence, native.RefusalMissingHeader},
	{native.HeaderMailboxStreamID, native.RefusalMissingHeader},
	{native.HeaderFrame, native.RefusalForbiddenHeader},
	{native.HeaderFrameRequest, native.RefusalMissingHeader},
	{native.HeaderRolePredecessor, native.RefusalMissingHeader},
	{native.HeaderPublicationDigest, native.RefusalMissingHeader},
	{native.HeaderOriginSubject, native.RefusalMissingHeader},
	{native.HeaderOriginProject, native.RefusalMissingHeader},
}

// libs-v-frame-identity-go case 4 on real NATS, a role frame missing a header: the stand-in sends
// the live role frame of copy 20 once without each header the contract requires, in turn, then a
// marker frame naming the source stream, and then the whole frame. The session drops and counts
// each refused frame for its reason and shows the host nothing; the whole frame brings copy 20 to
// the host and its receipt to the stand-in. The session holds the role through its context's own
// subjects alone, with no subscription of a role's. Catches: a session that takes a role frame
// without a header the contract requires, which hands the host a copy whose order or origin it
// cannot know, or that subscribes a role subject.
func TestLibsVFrameIdentityCase4ARoleFrameMissingARequiredHeaderIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	live, control, prefix := r.subjects()
	for _, sub := range r.subscriptions("nativeclient-" + t.Name()) {
		if sub != live && sub != control && !strings.HasPrefix(sub, prefix+".") {
			t.Fatalf("the role holder's connection subscribes %s, outside its context's three subjects", sub)
		}
	}
	whole := r.svc.roleFrame(roleCopy(20, 10))
	var want []string
	for _, h := range requiredRoleHeaders {
		msg := &nats.Msg{Subject: whole.Subject, Header: maps.Clone(whole.Header), Data: whole.Data}
		msg.Header.Del(h.name)
		r.svc.send(msg)
		want = append(want, h.refusal)
	}
	// The session takes the stand-in's messages in the order it sent them, so once the marker is
	// counted every frame before it has been judged.
	marker := &nats.Msg{Subject: whole.Subject, Header: maps.Clone(whole.Header), Data: whole.Data}
	marker.Header.Set(native.HeaderNatsStream, "ENVOY_NOTIFICATIONS")
	r.svc.send(marker)
	want = append(want, native.RefusalInvalidHeader)
	got := awaitRecorded(t, "the marker frame counted", r.counts, func(all []nativeclient.Count) ([]string, bool) {
		var reasons []string
		for _, c := range all {
			if c.Reason == nativeclient.CountFrameRefused {
				reasons = append(reasons, c.Detail)
			}
		}
		return reasons, slices.Contains(reasons, native.RefusalInvalidHeader)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("the session refused the frames as %q, want %q: one for each missing header, in turn, then the marker", got, want)
	}
	if shown := r.lines(false); len(shown) != 0 {
		t.Fatalf("the host was shown %q of refused frames", shown)
	}
	r.svc.send(whole)
	r.wantShown("copy 20")
	r.wantReceipt(20, 1, 1, 7)
}

// libs-v-protocol-go, agent input in a role mailbox on real NATS: a copy of the daemon's
// agent-input family planted in the held role mailbox, between handled copies 11 and 13, never
// reaches the host and never goes to catch-up's dead-letter intake: it goes to the stand-in as a
// refusal receipt with the reason agent_input_refused and the case role_mailbox, after receipt 11
// completes, and copy 13 reaches the host only once that refusal receipt succeeds. Catches: a
// session that shows the host the copy, dead-letters it through catch-up, where the role mailbox
// stops at it, sends the refusal receipt before receipt 11 completes, or gives the host copy 13
// before its success.
func TestLibsVProtocolARefusedRoleCopyGoesToTheRoleServiceAsARefusalReceipt(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.svc.push(roleCopy(11, 10))
	c11 := r.wantReceipt(11, 1, 1, 7)
	family, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   familySubject(t, liveSession, native.AgentInputInstruction),
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID("role-family-12"),
		OriginProject:   roleProject,
		MailboxSubject:  r.svc.subject,
		MailboxStreamID: r.svc.stream,
		Predecessor:     11,
	})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:             native.FrameKindRole,
		Stored:           native.StoredCopy{Subject: r.svc.subject, Sequence: 12, StoredAt: storedAt(12), Headers: family.Map()},
		ReadStreamID:     r.svc.stream,
		Holder:           liveSession,
		HolderGeneration: 1,
		HolderEpoch:      7,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.svc.send(&nats.Msg{Subject: r.svc.live, Header: nats.Header(frame.Map()), Data: envelopeBody(t, 12)})
	if c := r.countOf(native.AgentInputRefused, 1); c.Detail != native.AgentInputRefusalRoleMailbox {
		t.Fatalf("count %+v, want %s with %s", c, native.AgentInputRefused, native.AgentInputRefusalRoleMailbox)
	}
	r.svc.push(roleCopy(13, 12))
	if v := r.awaitRole("the refusal receipt of 12 queued", func(v nativeclient.RoleView) bool { return len(v.Queued) > 0 }); v.Pending != 11 || !slices.Equal(v.Queued, []uint64{12}) || v.Passed != 11 {
		t.Fatalf("role view %+v, want receipt 11 pending and the refusal receipt of 12 queued behind it", v)
	}

	r.svc.commit(c11)
	c12 := r.svc.receipt(12, 1)
	want := request(12, 1, 7)
	want.Refusal = &native.RoleReceiptRefusal{Reason: native.AgentInputRefused, Detail: native.AgentInputRefusalRoleMailbox}
	if !c12.req.Equal(want) {
		t.Fatalf("receipt %+v (refusal %+v), want the refusal receipt %+v", c12.req, c12.req.Refusal, want)
	}
	if shown := r.lines(false); !slices.Equal(shown, []string{"copy 11"}) {
		t.Fatalf("the host was shown %q before the refusal receipt of 12 succeeded, want copy 11 alone", shown)
	}
	before := r.clock.Now()
	r.svc.answer(c12, retry(12, 1500))
	at := r.fireWithin("the refusal receipt's retry", before.Add(1500*time.Millisecond), before.Add(5*time.Second))
	resent := r.svc.receipt(12, 2)
	sent := r.clock.Now()
	if !resent.req.Equal(c12.req) {
		t.Fatalf("the refusal resend %+v, want %+v", resent.req, c12.req)
	}
	r.fireWithin("the refusal receipt's lost answer", at.Add(sessionPeriods.RoleAnswer), sent.Add(sessionPeriods.RoleAnswer))
	r.svc.answerLease(r.svc.lease(1), heldBy(1, 7))
	recovered := r.svc.receipt(12, 3)
	if !recovered.req.Equal(c12.req) {
		t.Fatalf("the recovered refusal %+v, want %+v", recovered.req, c12.req)
	}
	if got := r.lines(false); !slices.Equal(got, []string{"copy 11"}) || r.svc.receiptsOf(13) != 0 {
		t.Fatalf("before the refusal's success: host %q, receipt 13 sends %d", got, r.svc.receiptsOf(13))
	}
	r.svc.commit(recovered)
	r.wantShown("copy 11", "copy 13")
	r.svc.commit(r.wantReceipt(13, 1, 1, 7))
	r.awaitRole("receipt 13 committed after the recovered refusal", func(v nativeclient.RoleView) bool { return v.Committed == 13 && v.Pending == 0 })
	r.svc.wantWrites(11, 12, 13)
	r.svc.mu.Lock()
	letters := slices.Clone(r.svc.deadLetters)
	r.svc.mu.Unlock()
	if len(letters) != 1 || !letters[0].Equal(want) {
		t.Fatalf("the role service stored dead letters %+v, want the refusal receipt %+v", letters, want)
	}
	deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	if n := publishedOf(r.proxy.TakeSubjects(t), deadLetter); n != 0 {
		t.Fatalf("the session sent %d dead letters to catch-up, want the refusal receipt alone", n)
	}
}

// An expiry floor is neither handled progress nor gap evidence: a claim whose handled position is
// 10 and expiry floor 20 reads from 10, and data above 10 at or below 20 waits for the ordered read
// to supply the expired gap the host records before any copy above it. No floor or gap is handled
// or receipted. Catches: a dropped floor, a floor used as the handled position, or a data copy below
// the floor given to the host before canonical gap evidence.
func TestAHeldRoleExpiryFloorWaitsForGapEvidenceWithoutBecomingHandledProgress(t *testing.T) {
	t.Parallel()
	held := liveHeldRole(1, 7, 10)
	held.Claim.Projects[roleProject] = listenerwire.RoleClaimProject{HandledPosition: 10, ExpiryFloor: 20}
	r := startRoleLive(t, held)
	if v := r.roleView(); v.Committed != 10 || v.Passed != 10 || v.ExpiryFloor != 20 {
		t.Fatalf("role view %+v, want handled and passed 10, with expiry floor 20", v)
	}
	r.svc.set(func(svc *roleService) {
		svc.holdReads = true
		svc.items = []stored{roleCopy(30, 15)}
		svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 15)}
	})
	r.svc.push(roleCopy(15, 10))
	v := r.awaitRole("a copy below the floor to start an ordered read", func(v nativeclient.RoleView) bool {
		return v.Reading || v.Pending != 0
	})
	if v.Committed != 10 || v.Passed != 10 || v.Pending != 0 || len(r.lines(false)) != 0 {
		t.Fatalf("role view %+v, host %q: a copy below the expiry floor must await gap evidence", v, r.lines(false))
	}
	read := r.svc.read(2)
	if read.req.Position != 10 {
		t.Fatalf("role read %+v, want handled position 10, not expiry floor 20", read.req)
	}
	r.svc.serve(read)
	r.wantShown("gap expired 15", "copy 30")
	if v := r.roleView(); v.Committed != 10 {
		t.Fatalf("the gap moved handled position: %+v", v)
	}
	r.svc.commit(r.wantReceipt(30, 1, 1, 7))
	r.awaitRole("receipt 30 committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
	r.noRecordNames(15, 20)
}

// An ordered read keeps every scalar and range gap, including evidence below its requested
// position, before the data above the gap's coverage boundary. The range is traversal only after
// the host records it, never a handled position or receipt.
func TestAnOrderedRoleReadKeepsEveryScalarAndRangeGapInStoredOrder(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	r.svc.set(func(svc *roleService) {
		svc.items = []stored{roleCopy(40, 35)}
		svc.gaps = []native.FrameGap{
			scalarGap(native.GapKindLost, 5),
			scalarGap(native.GapKindExpired, 10),
			rangeGap(10, 35),
		}
	})
	r.svc.push(roleCopy(40, 35))
	if read := r.svc.read(2); read.req.Position != 10 {
		t.Fatalf("role read %+v, want the mailbox from 10", read.req)
	}
	r.wantShown("gap lost 5", "gap expired 10", "gap retention (10,35]", "copy 40")
	gap := r.gapOf("gap retention (10,35]")
	if digest, _ := native.GapRangeDigest(r.svc.subject, r.svc.stream, 10, 35); gap.RoleGap.Digest != digest {
		t.Fatalf("range gap %+v, want canonical digest %s", gap.RoleGap, digest)
	}
	if v := r.roleView(); v.Committed != 10 {
		t.Fatalf("range evidence moved handled position: %+v", v)
	}
	r.svc.commit(r.wantReceipt(40, 1, 1, 7))
	r.awaitRole("receipt 40 committed", func(v nativeclient.RoleView) bool { return v.Committed == 40 && v.Pending == 0 })
	r.svc.wantWrites(40)
	r.noRecordNames(5, 10, 35)
}

// A valid live role frame waits for the tail answer requested after the subscription, while frames
// at another pair or for another holder are counted and dropped. After the authenticated identity,
// the valid copy reaches the host and its receipt commits. Catches: host work before the tail,
// another holder's or pair's frame taken, or a role subscription used in place of the context's.
func TestALiveRoleFrameWaitsForTheAuthenticatedTailAndMatchesTheHeldPair(t *testing.T) {
	t.Parallel()
	lr := newLiveRig(t, false)
	lr.position()
	svc := newRoleService(lr)
	svc.items = []stored{roleCopy(20, 10)}
	tails := &recorded[roleCall[listenerwire.CatchupTailRequest]]{}
	subject := serviceSubject(t, listenerwire.CatchupVerbTail, lr.ctx)
	standInSubscribe(t, svc.conn, subject, listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest], tails.add)
	lr.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	r := &roleLive{liveRig: lr, svc: svc, host: lr.durableHost()}
	r.s = lr.startWith([]string{lr.cluster.Servers[0].URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = r.host.run(nil)
		cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
	})
	tail := nth(t, "the authenticated tail request", tails, 1, func(listenerwire.CatchupTailRequest) bool { return true })
	lr.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, svc.live)
	svc.push(roleCopy(20, 10))
	svc.send(svc.roleFrameAt(roleCopy(20, 10), svc.stream, 1, 6))
	wrongHolder, err := svc.frame(native.ServiceFrame{Kind: native.FrameKindRole, Holder: peerSession, HolderGeneration: 1, HolderEpoch: 7}, roleCopy(20, 10), svc.stream)
	if err != nil {
		t.Fatal(err)
	}
	svc.send(wrongHolder)
	r.countOf(nativeclient.CountWrongPair, 2)
	if v, err := r.s.View(testwait.Context(t)); err != nil || v.Held != "" || len(r.host.answers.all()) != 0 || len(svc.receipts.all()) != 0 {
		t.Fatalf("before the tail answer: context %+v (%v), host %+v, receipts %+v", v, err, r.host.answers.all(), svc.receipts.all())
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{
		RequestID: tail.req.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: svc.stream, TailSeq: 0, TailAt: r.clock.Now(), Registration: tailRegistrationOf(pairOfRig(lr), svc.stream, r.clock.Now())},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tail.msg.Respond(data); err != nil {
		t.Fatal(err)
	}
	r.wantShown("copy 20")
	svc.commit(r.wantReceipt(20, 1, 1, 7))
	r.awaitRole("receipt 20 committed", func(v nativeclient.RoleView) bool { return v.Committed == 20 && v.Pending == 0 })
}
