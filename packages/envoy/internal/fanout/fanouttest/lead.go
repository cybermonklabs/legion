//go:build unix

package fanouttest

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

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
// validation record or a pass record, the sequence it names, and when the stream stored it.
type PassLink struct {
	Seq        uint64
	StoredAt   time.Time
	Validation bool
	Names      uint64
	Record     listenerwire.CatchupPassRecord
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
// lead of more than one pass, and Restored where ENVOY_NOTIFICATIONS was restored and its owner has
// stored no pass since.
type LeadOptions struct {
	AheadAllowed bool
	Restored     bool
}

// CheckLead reads both pass subjects at their streams' leaders as the operators ops and fails the
// test unless they hold the lead copy's invariants: every message of each subject decodes as a link
// of that stream's chain (listenerwire.DecodeCatchupChained) and names the message stored before it
// there, or a sequence below the stream's first; each pass names both identities and its covered
// pair, which the decoder requires; each copy but a leading newest one has a pass of the same
// decided fields in ENVOY_NOTIFICATIONS; each pass stored after ENVOY_CONTROL's first record there
// under its current identity has a copy of the same decided fields stored before it; and
// ENVOY_CONTROL leads by at most one pass, read from its newest copy as a takeover reads it, unless
// options excuse it. It reads ENVOY_NOTIFICATIONS first, so a pass stored between the reads has its
// copy in the later read of ENVOY_CONTROL. It answers what it read.
func CheckLead(t testing.TB, ops Operators, options LeadOptions) Lead {
	t.Helper()
	var lead Lead
	lead.Notifications = readPassChain(t, ops, bus.Stream, native.AuthorityPassSubject)
	lead.Control = readPassChain(t, ops, topology.ControlStream, ControlPassSubject)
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
// oldest first, each decoded as a link of the stream's pass chain, and fails the test unless each
// names the message stored before it there, or a sequence below the stream's first.
func readPassChain(t testing.TB, ops Operators, stream, subject string) PassChain {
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
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			t.Fatalf("the message at %d on %s in %s does not decode as a link of its chain: %v", msg.Sequence, subject, stream, err)
		}
		before := uint64(0)
		if n := len(chain.Links); n > 0 {
			before = chain.Links[n-1].Seq
		}
		if link.Names != before && (before != 0 || link.Names >= chain.First) {
			t.Errorf("the message at %d on %s in %s names %d, want the message stored before it there, %s", msg.Sequence, subject, stream, link.Names, describeBefore(before, chain.First))
		}
		chain.Links = append(chain.Links, PassLink{Seq: msg.Sequence, StoredAt: msg.Time, Validation: link.Validation, Names: link.Names, Record: link.Record})
	}
}

// describeBefore names the message a link must name: before, or, where the stream holds none
// before it on the subject, 0 or a sequence below first.
func describeBefore(before, first uint64) string {
	if before != 0 {
		return strconv.FormatUint(before, 10)
	}
	return "0 or a sequence below the stream's first, " + strconv.FormatUint(first, 10)
}
