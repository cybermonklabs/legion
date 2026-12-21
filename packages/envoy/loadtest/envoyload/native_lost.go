package envoyload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The states of a lost delivery's copy as the guard read it (LostCopy).
const (
	LostCopyStored     = "stored"
	LostCopyAbsent     = "absent"
	LostCopyUnreadable = "unreadable"
)

// LostCopy is what the guard read, at a native step's end, of a lost delivery's recipient
// mailbox at ENVOY_MAILBOXES' leader (readLostMailboxes): whether it holds fan-out's copy of the
// delivery's source (stored, with the copy's sequence and its storage time), holds none (absent),
// or could not be read (unreadable); the sequence of fan-out's repository_withheld marker of the
// source there, 0 for none; and the error of a read that failed: the mailbox's, where the state is
// unreadable, or that of the pass records that decide whether a marked GitHub delivery counts
// withheld, which then counts lost.
type LostCopy struct {
	State             string     `json:"state"`
	MailboxSeq        uint64     `json:"mailbox_seq,omitempty"`
	StoredAt          *time.Time `json:"stored_at,omitempty"`
	WithheldMarkerSeq uint64     `json:"withheld_marker_seq,omitempty"`
	Error             string     `json:"error,omitempty"`
}

// LostCopies counts a native step's lost deliveries by the state of each one's copy.
type LostCopies struct {
	Stored     int `json:"stored"`
	Absent     int `json:"absent"`
	Unreadable int `json:"unreadable"`
}

// nativeLostReadBound bounds the guard's reads of a native step's lost deliveries
// (countNativeDeliveries).
const nativeLostReadBound = 5 * time.Minute

// lostKey is one delivery: its recipient and its source's stream sequence.
type lostKey struct {
	recipient string
	seq       uint64
}

func lostKeyOf(l LostDelivery) lostKey { return lostKey{l.SessionID, l.StreamSeq} }

// countNativeDeliveries is a native step's count of stored against frames by a, at the step's end:
// it reads each lost delivery's recipient mailbox (guardLost), counts withheld rather than
// lost each GitHub delivery the guard finds fan-out withheld as its rule allows, and answers the
// count, the lost deliveries, each with its reading, and how many of those hold each state.
func (w *loadWorkload) countNativeDeliveries(ctx context.Context, a DeliveryAccounting, stored []StoredMessage, frames []FrameTranscript, absent map[string]bool) (StorageToReceiptSummary, []LostDelivery, LostCopies) {
	withheld := map[lostKey]bool{}
	a.Withheld, a.MailboxCopies = func(l LostDelivery) bool { return withheld[lostKeyOf(l)] }, true
	lost := []LostDelivery{}
	a.OnLost = func(l LostDelivery) { lost = append(lost, l) }
	counts := a.CountStorageToReceipt(stored, w.native.ledger, frames, absent)
	if len(lost) == 0 {
		return counts, lost, LostCopies{}
	}
	readings, marked := w.guardLost(ctx, lost)
	if len(marked) > 0 {
		maps.Copy(withheld, marked)
		lost = []LostDelivery{}
		counts = a.CountStorageToReceipt(stored, w.native.ledger, frames, absent)
	}
	var copies LostCopies
	for i := range lost {
		reading := readings[lostKeyOf(lost[i])]
		lost[i].Copy = &reading
		switch reading.State {
		case LostCopyStored:
			copies.Stored++
		case LostCopyAbsent:
			copies.Absent++
		default:
			copies.Unreadable++
		}
	}
	return counts, lost, copies
}

// guardLost reads each of lost's recipient mailbox through the harness's operator connections
// (readLostMailboxes), and answers each one's reading and those fan-out withheld as its rule
// allows: a GitHub delivery whose recipient holds fan-out's repository_withheld marker of its
// source, where ENVOY_NOTIFICATIONS' pass records show that no pass fresh enough covered any project
// through which the recipient takes the source (nativePassStale). The pass records are read only
// where a GitHub delivery is marked.
func (w *loadWorkload) guardLost(ctx context.Context, lost []LostDelivery) (map[lostKey]LostCopy, map[lostKey]bool) {
	withheld := map[lostKey]bool{}
	notifications := w.native.storeConnection(bus.Stream)
	identity, err := streamIdentity(ctx, notifications, bus.Stream)
	if err != nil {
		readings := make(map[lostKey]LostCopy, len(lost))
		for _, l := range lost {
			readings[lostKeyOf(l)] = LostCopy{State: LostCopyUnreadable, Error: err.Error()}
		}
		return readings, withheld
	}
	readings := readLostMailboxes(ctx, &bus.Client{Conn: w.native.storeConnection(native.MailboxStream)}, identity, lost)
	var passes []nativePass
	var passErr error
	read := false
	for _, l := range lost {
		key := lostKeyOf(l)
		reading := readings[key]
		if reading.WithheldMarkerSeq == 0 || bus.SubjectFamily(l.Subject) != nativeGitHubFamily {
			continue
		}
		if !read {
			passes, passErr = readPasses(ctx, &bus.Client{Conn: notifications})
			read = true
		}
		if passErr != nil {
			reading.Error = passErr.Error()
			readings[key] = reading
			continue
		}
		if nativePassStale(passes, l.StreamSeq, l.StoredAt, w.native.ledger.githubProjects(l.SessionID, l.Subject)) {
			withheld[key] = true
		}
	}
	return readings, withheld
}

// streamIdentity is stream's identity in its metadata (bus.StreamIDMetadataKey), read through conn.
func streamIdentity(ctx context.Context, conn *nats.Conn, stream string) (string, error) {
	if conn == nil {
		return "", fmt.Errorf("%s's identity: no connection of its account", stream)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return "", fmt.Errorf("%s's identity: %w", stream, err)
	}
	s, err := js.Stream(ctx, stream)
	if err != nil {
		return "", fmt.Errorf("%s's identity: %w", stream, err)
	}
	identity := s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(identity) {
		return "", fmt.Errorf("%s's metadata names no stream identity", stream)
	}
	return identity, nil
}

// readLostMailboxes reads, at ENVOY_MAILBOXES' leader through mailboxes, the mailbox subject of
// each of lost's recipient context, <sid>/<ctx>, once for all of its deliveries, and answers each
// delivery's reading. identity is ENVOY_NOTIFICATIONS', which fan-out's copy and marker of each
// source name. A recipient that names no mailbox is unreadable.
func readLostMailboxes(ctx context.Context, mailboxes *bus.Client, identity string, lost []LostDelivery) map[lostKey]LostCopy {
	readings := make(map[lostKey]LostCopy, len(lost))
	bySubject := map[string][]LostDelivery{}
	for _, l := range lost {
		sid, contextID, _ := strings.Cut(l.SessionID, "/")
		subject, err := native.SessionMailboxSubject(sid, contextID)
		if err != nil {
			readings[lostKeyOf(l)] = LostCopy{State: LostCopyUnreadable, Error: err.Error()}
			continue
		}
		bySubject[subject] = append(bySubject[subject], l)
	}
	for _, subject := range slices.Sorted(maps.Keys(bySubject)) {
		maps.Copy(readings, readMailbox(ctx, mailboxes, identity, subject, bySubject[subject]))
	}
	return readings
}

// readMailbox reads subject, one context's mailbox, from the first message stored at or after the
// earliest of lost's sources, until it has found each delivery's copy or repository_withheld marker
// or read the subject to its end. Fan-out names its copy of a source by the source's stream
// identity and sequence and the subject it was stored on (native.BuildFanoutCopyHeader), and its
// marker by the id native.FanoutMarkerID derives from the source's position and the mailbox, which
// its Nats-Msg-Id carries. A delivery the read found neither for is absent where the read reached
// the subject's end, and unreadable where it failed first.
func readMailbox(ctx context.Context, mailboxes *bus.Client, identity, subject string, lost []LostDelivery) map[lostKey]LostCopy {
	readings := make(map[lostKey]LostCopy, len(lost))
	copies, markers := map[uint64]LostDelivery{}, map[string]LostDelivery{}
	since := lost[0].StoredAt
	for _, l := range lost {
		if l.StoredAt.Before(since) {
			since = l.StoredAt
		}
		copies[l.StreamSeq] = l
		if id, err := native.FanoutMarkerID(native.FanoutMarker{Kind: native.GapKindRepositoryWithheld, MailboxSubject: subject,
			GapStreamID: identity, GapFirstSeq: l.StreamSeq}); err == nil {
			markers[id] = l
		}
	}
	msg, err := mailboxes.NextBySubjectSince(ctx, native.MailboxStream, subject, since)
	for ; err == nil && len(readings) < len(lost); msg, err = mailboxes.NextBySubject(ctx, native.MailboxStream, subject, msg.Sequence+1) {
		header := nats.Header(msg.Header)
		if header.Get(native.HeaderGapKind) == native.GapKindRepositoryWithheld {
			rest, _ := strings.CutPrefix(header.Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix)
			id, _, _ := strings.Cut(rest, ":")
			if l, ok := markers[id]; ok {
				reading := readings[lostKeyOf(l)]
				reading.State = cmp.Or(reading.State, LostCopyAbsent)
				reading.WithheldMarkerSeq = msg.Sequence
				readings[lostKeyOf(l)] = reading
			}
			continue
		}
		seq, ok := native.ParseSequence(header.Get(native.HeaderSourceSeq))
		if l, wanted := copies[seq]; ok && wanted && header.Get(native.HeaderMarker) == "" &&
			header.Get(native.HeaderSourceStreamID) == identity && header.Get(native.HeaderOriginSubject) == l.Subject {
			reading := readings[lostKeyOf(l)]
			reading.State, reading.MailboxSeq, reading.StoredAt = LostCopyStored, msg.Sequence, new(msg.Time.UTC())
			readings[lostKeyOf(l)] = reading
		}
	}
	for _, l := range lost {
		if _, found := readings[lostKeyOf(l)]; found {
			continue
		}
		if err == nil || errors.Is(err, bus.ErrNoMessage) {
			readings[lostKeyOf(l)] = LostCopy{State: LostCopyAbsent}
		} else {
			readings[lostKeyOf(l)] = LostCopy{State: LostCopyUnreadable, Error: err.Error()}
		}
	}
	return readings
}

// nativePass is a pass record of ENVOY_NOTIFICATIONS: its sequence, when the stream stored it, and
// each project whose read it records succeeded.
type nativePass struct {
	seq  uint64
	at   time.Time
	read map[string]bool
}

// readPasses reads every pass record ENVOY_NOTIFICATIONS holds on native.AuthorityPassSubject at its
// leader through notifications, in stored order, past each validation record of the subject, which
// is no pass.
func readPasses(ctx context.Context, notifications *bus.Client) ([]nativePass, error) {
	var passes []nativePass
	msg, err := notifications.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, 1)
	for ; err == nil; msg, err = notifications.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, msg.Sequence+1) {
		link, decodeErr := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if decodeErr != nil {
			return nil, fmt.Errorf("the pass record at %d: %w", msg.Sequence, decodeErr)
		}
		if link.Validation {
			continue
		}
		pass := nativePass{seq: msg.Sequence, at: msg.Time, read: map[string]bool{}}
		for _, line := range link.Record.Projects {
			if line.Outcome == listenerwire.CatchupPassSucceeded {
				pass.read[line.Project] = true
			}
		}
		passes = append(passes, pass)
	}
	if !errors.Is(err, bus.ErrNoMessage) {
		return nil, fmt.Errorf("the pass records: %w", err)
	}
	return passes, nil
}

// nativePassStale reports whether passes, every pass record in stored order, show that no pass
// fresh enough covered any of projects for a GitHub source stored at sequence seq at time at, by
// fan-out's rule (internal/fanout/protocol's github and resumePass). A record is within the
// source's freshness window where it was stored at most protocol.FreshnessWindow before the source,
// or after it. Where the newest record before the source is within it, a project is fresh where
// the newest record before the source that read it is within it too; where none is, the source
// waits for the first record after it, and a project is fresh where that record read it. A source
// no record follows yet still waits, so no pass shows it stale.
func nativePassStale(passes []nativePass, seq uint64, at time.Time, projects []string) bool {
	within := func(stored time.Time) bool { return at.Sub(stored) <= protocol.FreshnessWindow }
	var last *nativePass
	read := map[string]time.Time{}
	for i := range passes {
		pass := &passes[i]
		if pass.seq > seq {
			if last == nil || !within(last.at) {
				return !slices.ContainsFunc(projects, func(project string) bool { return pass.read[project] })
			}
			break
		}
		last = pass
		for project := range pass.read {
			read[project] = pass.at
		}
	}
	if last == nil || !within(last.at) {
		return false
	}
	return !slices.ContainsFunc(projects, func(project string) bool {
		stored, ok := read[project]
		return ok && within(stored)
	})
}
