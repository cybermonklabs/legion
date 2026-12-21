//go:build unix

package fanouttest

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ControlPassSubject is ENVOY_CONTROL's pass subject, where partition 0's owner stores the leading
// copy of each pass record before the record itself in ENVOY_NOTIFICATIONS.
const ControlPassSubject = topology.ControlFanoutPrefix + "pass"

// PassLink is one message of a pass subject as the lead checker reads it at its stream's leader: a
// validation record or a pass record, the sequence it names, when the stream stored it, and the
// contender CheckLead attributed it to (LeadOptions.Writers), empty where it names none.
type PassLink struct {
	Seq        uint64
	StoredAt   time.Time
	Validation bool
	Names      uint64
	Record     listenerwire.CatchupPassRecord
	Writer     string
}

// PassChain is every message one stream holds on its pass subject, oldest first, with the stream's
// identity and first sequence in the reading that began the walk.
type PassChain struct {
	Stream, Identity string
	First            uint64
	Links            []PassLink
}

// Passes are the chain's pass records, oldest first, with no validation record.
func (c PassChain) Passes() []PassLink {
	var out []PassLink
	for _, link := range c.Links {
		if !link.Validation {
			out = append(out, link)
		}
	}
	return out
}

// Copies is how many of the chain's pass records carry rec's decided fields (SameDecided): one
// where the pass is stored once, more where a repair or a resend stored it again.
func (c PassChain) Copies(rec listenerwire.CatchupPassRecord) int {
	n := 0
	for _, link := range c.Passes() {
		if SameDecided(link.Record, rec) {
			n++
		}
	}
	return n
}

// Lead is what CheckLead read: both pass chains, and how many passes ENVOY_CONTROL's newest copy
// leads ENVOY_NOTIFICATIONS by, as a takeover reads it.
type Lead struct {
	Control, Notifications PassChain
	Ahead                  int
}

// NamedPass is rec with the names a pass computed now carries, as partition 0's authority writer
// reads them before its reads of Cipher: ENVOY_CONTROL's and ENVOY_NOTIFICATIONS' identities and
// the sequence and stored time of ENVOY_NOTIFICATIONS' newest message, each read at its stream's
// leader as the operators ops. A test that writes a pass record itself builds it so, and its pass
// then decides as the writer's would.
func NamedPass(t testing.TB, ops Operators, rec listenerwire.CatchupPassRecord) listenerwire.CatchupPassRecord {
	t.Helper()
	ctx := testnats.Context(t)
	control, err := ops.Leader(topology.ControlStream).StreamStatus(ctx, topology.ControlStream, "")
	if err != nil {
		t.Fatalf("read %s's identity at its leader: %v", topology.ControlStream, err)
	}
	notifications, err := ops.Leader(bus.Stream).StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", bus.Stream, err)
	}
	newest, err := ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, notifications.LastSequence)
	if err != nil {
		t.Fatalf("read %s's newest message at %d: %v", bus.Stream, notifications.LastSequence, err)
	}
	rec.ControlStreamID, rec.NotificationsStreamID = control.ID, notifications.ID
	rec.CoveredSeq, rec.CoveredAt = newest.Sequence, newest.Time
	return rec
}

// LeadOptions are what a row of CheckLead's caller excuses: AheadAllowed where the row plants a
// lead of more than one pass, which also leaves out the subscription read (WatchLead), and Restored
// where ENVOY_NOTIFICATIONS was restored and its owner has stored no pass since. Writers are the
// contenders of a row in which a deposed contender's late writes race the current owner's, by which
// CheckLead attributes each record of ENVOY_NOTIFICATIONS' pass subject to its writer.
type LeadOptions struct {
	AheadAllowed bool
	Restored     bool
	Writers      []LeadWriter
}

// LeadWriter is one contender of partition 0 that CheckLead attributes records of
// ENVOY_NOTIFICATIONS' pass subject to: a fenced record by the copy fence's version it expects,
// CopyFence, and a validation record or a repair, which carry no fence, by Answers, RecordAnswers
// on the contender's proxy on the pass subject, armed at its connect before any Withhold there,
// whose answers name each sequence it stored.
type LeadWriter struct {
	Name      string
	CopyFence uint64
	Answers   *testnats.RecordedAnswers
}

// CheckLead reads both pass subjects at their streams' leaders as the operators ops and fails the
// test unless they hold the lead copy's invariants: every message of each subject decodes as a link
// of that stream's chain (listenerwire.DecodeCatchupChained) and names the message stored before it
// there, or a sequence below the stream's first, or, past race writes, its writer's own previous
// record there, where every record between is another contender's, each attributed by
// options.Writers; each pass names both identities and its covered pair, which the decoder
// requires; each copy but a leading newest one has a pass of the same decided fields in
// ENVOY_NOTIFICATIONS; each pass stored after ENVOY_CONTROL's first record there under its current
// identity has a copy of the same decided fields stored before it; ENVOY_CONTROL leads by at most
// one pass, read from its newest copy as a takeover reads it, unless options excuse it; and, where
// WatchLead watches ops, each pass carries the decided fields of ENVOY_CONTROL's newest copy when
// it was first sent. It reads ENVOY_NOTIFICATIONS first, so a pass stored between the reads has
// its copy in the later read of ENVOY_CONTROL. It answers what it read.
func CheckLead(t testing.TB, ops Operators, options LeadOptions) Lead {
	t.Helper()
	var lead Lead
	lead.Notifications = readPassChain(t, ops, bus.Stream, native.AuthorityPassSubject, options.Writers)
	lead.Control = readPassChain(t, ops, topology.ControlStream, ControlPassSubject, nil)
	copies, passes := lead.Control.Passes(), lead.Notifications.Passes()
	lead.Ahead = ahead(copies, passes, lead.Control.First, lead.Control.Identity)
	if lead.Ahead > 1 && !options.AheadAllowed && !options.Restored {
		t.Errorf("ENVOY_CONTROL's newest copy leads ENVOY_NOTIFICATIONS by %d passes, want at most one: copies %+v, passes %+v", lead.Ahead, copies, passes)
	}
	for i, c := range copies {
		if i == len(copies)-1 && lead.Ahead > 0 {
			break
		}
		if !slices.ContainsFunc(passes, func(p PassLink) bool { return SameDecided(c.Record, p.Record) }) && !options.Restored {
			t.Errorf("the copy at %d in ENVOY_CONTROL has no pass of its decided fields in ENVOY_NOTIFICATIONS: %+v", c.Seq, c.Record)
		}
	}
	if len(lead.Control.Links) > 0 {
		front := lead.Control.Links[0].StoredAt
		for _, p := range passes {
			if p.Record.ControlStreamID != lead.Control.Identity || !p.StoredAt.After(front) {
				continue
			}
			if !slices.ContainsFunc(copies, func(c PassLink) bool { return SameDecided(c.Record, p.Record) && c.StoredAt.Before(p.StoredAt) }) {
				t.Errorf("the pass at %d in ENVOY_NOTIFICATIONS has no copy of its decided fields stored before it in ENVOY_CONTROL: %+v", p.Seq, p.Record)
			}
		}
	}
	if watch, ok := leadWatches.Load(ops.Conn(bus.Stream)); ok && !options.AheadAllowed {
		watch.(*leadWatch).check(t, lead)
	}
	return lead
}

// ahead is how many passes copies, ENVOY_CONTROL's, lead passes, ENVOY_NOTIFICATIONS', by, as a
// takeover reads it: 0 where the newest copy is the newest pass or there is no copy; 1 where the
// copy before it is the newest pass, or names an earlier identity of ENVOY_CONTROL than identity,
// the stream's now, or it is the first copy the stream holds, its walk back ending below first, and
// ENVOY_NOTIFICATIONS lacks it; and otherwise the copies after the newest pass's.
func ahead(copies, passes []PassLink, first uint64, identity string) int {
	if len(copies) == 0 {
		return 0
	}
	newest := copies[len(copies)-1]
	var n *PassLink
	if len(passes) > 0 {
		n = &passes[len(passes)-1]
	}
	if n != nil && SameDecided(newest.Record, n.Record) {
		return 0
	}
	if len(copies) == 1 || copies[len(copies)-2].Record.ControlStreamID != identity {
		return 1
	}
	if n != nil {
		for i := len(copies) - 2; i >= 0; i-- {
			if SameDecided(copies[i].Record, n.Record) {
				return len(copies) - 1 - i
			}
		}
	}
	if copies[0].Names < first || copies[0].Names == 0 {
		return len(copies)
	}
	return len(copies) + 1
}

// SameDecided reports whether a and b carry the same decided fields: every field but
// predecessor_seq, which each stream's chain sets at its own write.
func SameDecided(a, b listenerwire.CatchupPassRecord) bool {
	a.PredecessorSeq, b.PredecessorSeq = 0, 0
	return reflect.DeepEqual(a, b)
}

// readPassChain reads every message stream holds on subject at its leader as the operators ops,
// oldest first, each decoded as a link of the stream's pass chain and attributed to its writer of
// writers, and fails the test unless each names the message stored before it there, or a sequence
// below the stream's first, or its writer's own previous record past race writes alone
// (passesOverRaceWrites).
func readPassChain(t testing.TB, ops Operators, stream, subject string, writers []LeadWriter) PassChain {
	t.Helper()
	leader := ops.Leader(stream)
	status, err := leader.StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", stream, err)
	}
	chain := PassChain{Stream: stream, Identity: status.ID, First: status.FirstSequence}
	for next := uint64(0); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return chain
		}
		if err != nil {
			t.Fatalf("read %s's messages on %s from %d at its leader: %v", stream, subject, next, err)
		}
		next = msg.Sequence + 1
		decoded, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			t.Fatalf("the message at %d on %s in %s does not decode as a link of its chain: %v", msg.Sequence, subject, stream, err)
		}
		link := PassLink{Seq: msg.Sequence, StoredAt: msg.Time, Validation: decoded.Validation, Names: decoded.Names, Record: decoded.Record, Writer: writerOf(writers, stream, msg)}
		before := uint64(0)
		if n := len(chain.Links); n > 0 {
			before = chain.Links[n-1].Seq
		}
		if link.Names != before && (before != 0 || link.Names >= chain.First) && !passesOverRaceWrites(chain.Links, link) {
			t.Errorf("the message at %d on %s in %s names %d, want the message stored before it there, %s, or its writer's own previous record past race writes alone", msg.Sequence, subject, stream, link.Names, describeBefore(before, chain.First))
		}
		chain.Links = append(chain.Links, link)
	}
}

// writerOf is the name of the writer of writers that stored msg in stream: for a record
// conditional on a fence, the writer whose copy fence's version it expects; for one conditional on
// its own subject, a validation record or a repair, the writer whose recorded answers name its
// sequence there; empty for none.
func writerOf(writers []LeadWriter, stream string, msg bus.SubjectMessage) string {
	header := natsgo.Header(msg.Header)
	if header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "" {
		fence, err := strconv.ParseUint(header.Get(jetstream.ExpectedLastSubjSeqHeader), 10, 64)
		for _, w := range writers {
			if err == nil && w.CopyFence == fence {
				return w.Name
			}
		}
		return ""
	}
	for _, w := range writers {
		for _, answer := range w.Answers.Answers() {
			var ack struct {
				Stream string `json:"stream"`
				Seq    uint64 `json:"seq"`
			}
			if json.Unmarshal(answer.Data, &ack) == nil && ack.Stream == stream && ack.Seq == msg.Sequence {
				return w.Name
			}
		}
	}
	return ""
}

// passesOverRaceWrites reports whether link, which names a message before the one stored just
// before it, names its writer's own previous record there past race writes alone: every record
// between is another writer's, a deposed contender's validation record or repair, attributed as
// link is.
func passesOverRaceWrites(links []PassLink, link PassLink) bool {
	if link.Writer == "" {
		return false
	}
	at := slices.IndexFunc(links, func(l PassLink) bool { return l.Seq == link.Names })
	if at < 0 || links[at].Writer != link.Writer {
		return false
	}
	for _, between := range links[at+1:] {
		if between.Writer == "" || between.Writer == link.Writer {
			return false
		}
	}
	return true
}

// describeBefore names the message a link must name: before, or, where the stream holds none
// before it on the subject, 0 or a sequence below first.
func describeBefore(before, first uint64) string {
	if before != 0 {
		return strconv.FormatUint(before, 10)
	}
	return "0 or a sequence below the stream's first, " + strconv.FormatUint(first, 10)
}

// leadWatches are the watches WatchLead started, by the operators' connection to the store account
// that holds both streams, which CheckLead reads beside the streams.
var leadWatches sync.Map

// leadWatch is the lead checker's own core subscription, as the operator of the store account
// that holds both streams, on both pass subjects: it receives every publish there, body included,
// in the order the server reads them, stored or refused. Beside it, it keeps the decided fields of
// each copy a read of CheckLead's has shown stored in ENVOY_CONTROL, so ENVOY_CONTROL's newest copy
// at a pass's first send is known even where that copy aged out since.
type leadWatch struct {
	mu     sync.Mutex
	sent   []leadSend
	stored []listenerwire.CatchupPassRecord
}

// leadSend is one publish the watch received on a pass subject: a copy where control is set, a pass
// record or a repair otherwise, and a validation record where validation is set.
type leadSend struct {
	control, validation bool
	record              listenerwire.CatchupPassRecord
}

// WatchLead starts the lead checker's subscription on both pass subjects as the operators ops,
// which CheckLead reads for the rest of t: from then on each pass ENVOY_NOTIFICATIONS stores must
// carry the decided fields of ENVOY_CONTROL's newest copy when the pass was first sent.
func WatchLead(t testing.TB, ops Operators) {
	t.Helper()
	conn := ops.Conn(bus.Stream)
	if conn != ops.Conn(topology.ControlStream) {
		t.Fatalf("%s and %s sit in different accounts, so no one subscription sees both pass subjects", bus.Stream, topology.ControlStream)
	}
	w := &leadWatch{}
	sub, err := conn.Subscribe("notifications.envoy.>", w.receive)
	if err != nil {
		t.Fatalf("subscribe to both pass subjects as the operator: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the lead checker's subscription: %v", err)
	}
	leadWatches.Store(conn, w)
	t.Cleanup(func() {
		leadWatches.Delete(conn)
		_ = sub.Unsubscribe()
	})
}

// receive keeps msg where it is a publish on a pass subject that decodes as a link of its chain; a
// test's stand-in body that decodes as none is no pass.
func (w *leadWatch) receive(msg *natsgo.Msg) {
	control := msg.Subject == ControlPassSubject
	if !control && msg.Subject != native.AuthorityPassSubject {
		return
	}
	send := leadSend{control: control, validation: msg.Header.Get(listenerwire.CatchupAuthorityValidationHeader) != ""}
	if !send.validation {
		rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](msg.Data)
		if err != nil {
			return
		}
		send.record = rec
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, send)
}

// check fails t unless each pass of lead's ENVOY_NOTIFICATIONS chain that the watch saw sent
// carries the decided fields of ENVOY_CONTROL's newest copy when it was first sent: the last copy
// received before that send whose storing a read of CheckLead's showed. A pass sent before the
// watch began, or before any copy the watch saw stored, and one under an earlier identity of
// ENVOY_CONTROL than the stream's now, from before its newest restore, whose copies a read of the
// restored stream cannot show, is outside the read.
func (w *leadWatch) check(t testing.TB, lead Lead) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range lead.Control.Passes() {
		if !slices.ContainsFunc(w.stored, func(r listenerwire.CatchupPassRecord) bool { return SameDecided(r, c.Record) }) {
			w.stored = append(w.stored, c.Record)
		}
	}
	for _, p := range lead.Notifications.Passes() {
		first := slices.IndexFunc(w.sent, func(s leadSend) bool { return !s.control && !s.validation && SameDecided(s.record, p.Record) })
		if first < 0 || p.Record.ControlStreamID != lead.Control.Identity {
			continue
		}
		var newest *listenerwire.CatchupPassRecord
		for _, s := range w.sent[:first] {
			if s.control && !s.validation && slices.ContainsFunc(w.stored, func(r listenerwire.CatchupPassRecord) bool { return SameDecided(r, s.record) }) {
				newest = &s.record
			}
		}
		if newest == nil || newest.ControlStreamID != p.Record.ControlStreamID {
			continue
		}
		if !SameDecided(*newest, p.Record) {
			t.Errorf("the pass at %d in ENVOY_NOTIFICATIONS carries %+v, want the decided fields of ENVOY_CONTROL's newest copy when it was first sent, %+v", p.Seq, p.Record, *newest)
		}
	}
}
