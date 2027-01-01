package sessionmove

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
)

// NewSide reads what the native path holds of a session, each call at the leader of one store, and asks the
// read service to end the session's list. Any error is a store that gave nothing to act on, and the run asks
// again. Entries, NextMessage and Subagents read the log, and Log reads it with the value that fan-out's store adds to
// its identity. Places, Mark and Newest read fan-out's store, and Session the session records.
type NewSide interface {
	Log(ctx context.Context) (LogState, error)
	Entries(ctx context.Context, sessionID string) (ListEntries, error)
	Places(ctx context.Context, sessionID string) (Places, error)
	Mark(ctx context.Context, sessionID string) (*Mark, error)
	Newest(ctx context.Context, sessionID string) (*NewestCopy, error)
	Session(ctx context.Context, sessionID string) (*SessionRecord, error)
	NextMessage(ctx context.Context, after uint64) (*LogMessage, error)
	Subagents(ctx context.Context, sessionID string, after uint64) ([]string, error)
	NewLookSum() LookSum
	MoveEnd(ctx context.Context, sessionID string, request MoveEndRequest) (MoveEndResult, error)
}

// LogState is the log as the numbers of the native path count in it. ID is the identity of the stream and, after
// the last dot, the value that fan-out drew when the log last lost its end. Before is the ID until that loss,
// Through the last number that is right in both, and Since the time at which fan-out drew the value, zero where its
// store names none. First is the log's first message. Unread says why fan-out's store did not give its value: then ID,
// and LogID of the entries, are the identity of the stream alone, and nobody knows whether the log has lost its end.
type LogState struct {
	ID      string
	Before  string
	Through uint64
	Since   time.Time
	First   uint64
	Unread  error
}

const clocksDifferBy = time.Minute

func (l LogState) nameAt(at time.Time) string {
	if l.Before == "" || !l.Since.IsZero() && !l.Since.After(at.Add(-clocksDifferBy)) {
		return l.ID
	}
	return l.Before
}

func (l LogState) stream() string {
	if l.Unread != nil {
		return l.ID
	}
	return streamOf(l.ID)
}

func streamOf(logID string) string {
	if at := strings.LastIndexByte(logID, '.'); at >= 0 {
		return logID[:at]
	}
	return logID
}

func (l LogState) number(logID string, seq uint64) (uint64, bool) {
	switch {
	case logID == "":
		return 0, false
	case l.Unread != nil:
		return seq, streamOf(logID) == l.ID
	case logID == l.ID:
		return seq, true
	case logID == l.Before:
		return min(seq, l.Through), true
	}
	return 0, false
}

func (l LogState) beforeOldest() uint64 { return max(l.First, 1) - 1 }

// LogMessage is a message of the log and the time at which the log stored it.
type LogMessage struct {
	Seq      uint64
	StoredAt time.Time
}

// ListEntries is what the log holds on the session's list subject, in the log's order, under its identity LogID.
type ListEntries struct {
	LogID string
	Each  []ListEntry
}

// ListEntry is one entry of a session's list as the log stored it.
type ListEntry struct {
	LogMessage
	listentry.Entry
}

func (e ListEntry) stay() uint64 {
	if e.List.CameBy == nil {
		return 0
	}
	return *e.List.CameBy
}

func (l ListEntries) last() *ListEntry {
	if len(l.Each) == 0 {
		return nil
	}
	return &l.Each[len(l.Each)-1]
}

func (l ListEntries) handover() *ListEntry {
	if last := l.last(); last != nil && last.Kind() == listentry.Handover {
		return last
	}
	return nil
}

func (l ListEntries) endOf(move uint64) *ListEntry {
	if last := l.last(); last != nil && last.Kind() == listentry.MoveEnd && *last.List.LeftBy == move {
		return last
	}
	return nil
}

func (l ListEntries) listOf(stay uint64) *ListEntry {
	var handover *ListEntry
	for i := range slices.Backward(l.Each) {
		switch e := &l.Each[i]; {
		case e.stay() != stay:
		case e.Kind() != listentry.Handover:
			return e
		case handover == nil:
			handover = e
		}
	}
	return handover
}

func (l ListEntries) firstOf(stay uint64) *ListEntry {
	for i := range l.Each {
		if e := &l.Each[i]; e.stay() == stay {
			return e
		}
	}
	return nil
}

func (l ListEntries) signedInOver() uint64 {
	var over uint64
	for i, e := range l.Each {
		if i > 0 && e.Kind() != listentry.Handover && l.Each[i-1].Kind() == listentry.Handover {
			over = e.Seq
		}
	}
	return over
}

// Places is how far fan-out's slices have read the log. Own is the slice that copies for the session.
type Places struct {
	Own  int
	Each []SlicePlace
}

// SlicePlace is the place of one slice, which it wrote at StoredAt: it has read the log up to Seq. Up to LookSeq it
// has read each message a second time, and LookSum is the sum over those between the two. At and LookAt are the times
// at which the log stored the messages Seq and LookSeq, and zero where no message stood.
type SlicePlace struct {
	LogID    string
	Seq      uint64
	At       time.Time
	LookSeq  uint64
	LookAt   time.Time
	LookSum  string
	StoredAt time.Time
}

func (p Places) oldestWrite() time.Time {
	return slices.MinFunc(p.Each, func(a, b SlicePlace) int { return a.StoredAt.Compare(b.StoredAt) }).StoredAt
}

// LookSum sums messages as fan-out does for LookSum of a SlicePlace, one after the other in the order of the log.
type LookSum interface {
	Add(message LogMessage)
	String() string
}

// Mark is fan-out's note that it has copied for the session only up to Seq. Stay is the number of the change by
// which the session came to the native path, as in each fact of this side, and 0 where it began there. OwesSince is
// the beginning of a gap that the session's mailbox had no room for, and zero where there is none.
type Mark struct {
	LogID     string
	Seq       uint64
	Stay      uint64
	OwesSince time.Time
}

// NewestCopy is the newest copy for the session: its number in the mailbox, and the identity of the log that holds its
// message. The message's own number proves nothing, since a stopped owner's late copy can pass over an earlier message.
type NewestCopy struct {
	MailboxID string
	Copy      uint64
	LogID     string
	Stay      uint64
}

// SessionRecord is how far the session has finished its mail: up to the copy Place, made from the message LogSeq.
// Where Place is 0 it has finished none, and LogID and LogSeq say nothing. LostOf is the number of a move to the
// native path whose lost mail the session has not been told of, and 0 where there is none. Alone says that the
// session has replaced none and was never replaced.
type SessionRecord struct {
	MailboxID string
	Place     uint64
	LogID     string
	LogSeq    uint64
	LostOf    uint64
	Alone     bool
}

// LogPosition is a number in the log of the identity LogID.
type LogPosition struct {
	LogID  string `json:"log_id"`
	LogSeq uint64 `json:"log_seq"`
}

// MoveEndRequest asks the read service to end the session's list with the change Move, or only to count what would
// stay behind. Entry is the session's last entry, and nil where the log has none. OldSideFrom is the number after
// which the old side serves, and nil where that is the end's own.
type MoveEndRequest struct {
	RequestID   string       `json:"request_id"`
	Entry       *LogPosition `json:"entry,omitempty"`
	Move        uint64       `json:"move,omitempty"`
	OldSideFrom *LogPosition `json:"old_side_from,omitempty"`
	CountOnly   bool         `json:"count_only,omitempty"`
}

// The words of a MoveEndResult's Status.
const (
	MoveEndEnded     = "ended"
	MoveEndCounted   = "counted"
	MoveEndChanged   = "changed"
	MoveEndLaterStay = "later_stay"
)

// MoveEndResult is the read service's answer. End is nil where the log holds no entry of the session. Each time is
// in milliseconds since 1970.
type MoveEndResult struct {
	Status string         `json:"status"`
	End    *LogPosition   `json:"end,omitempty"`
	Newer  *LogPosition   `json:"newer,omitempty"`
	Left   *MoveEndLeft   `json:"left,omitempty"`
	WentTo *MoveEndWentTo `json:"went_to,omitempty"`
	Lost   *MoveEndLost   `json:"lost,omitempty"`
}

// MoveEndLeft is the unread mail that does not go back with the session. Where Known is false nobody could count it
// yet.
type MoveEndLeft struct {
	Known        bool     `json:"known"`
	Messages     uint64   `json:"messages"`
	OldestAt     int64    `json:"oldest_at,omitempty"`
	Sessions     []string `json:"sessions"`
	MoreSessions uint64   `json:"more_sessions"`
	Senders      []string `json:"senders"`
	MoreSenders  bool     `json:"more_senders,omitempty"`
}

// MoveEndWentTo is the session to which this session's mail went, and since when.
type MoveEndWentTo struct {
	Session string `json:"session"`
	Since   int64  `json:"since"`
}

// MoveEndLost is mail that the session may have lost without being told.
type MoveEndLost struct {
	Since     int64 `json:"since"`
	OpenStart bool  `json:"open_start,omitempty"`
}

// MoveEndRefused is a refusal of the read service. The code CodeBadRequest is for good, and after each other one the
// same request may be sent again, after Again where the service gave a time.
type MoveEndRefused struct {
	Code  string
	Again time.Duration
}

// CodeBadRequest refuses a request whose form the service does not take.
const CodeBadRequest = "bad_request"

func (r *MoveEndRefused) Error() string {
	return fmt.Sprintf("the read service refused the request: %s", r.Code)
}
