package slice

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Position is a number of the log under its complete identity.
type Position struct {
	LogID  string
	LogSeq uint64
}

// Replaced is what the session records say of a session whose mail another one can inherit. A number is 0
// where the records have none.
type Replaced struct {
	// HandedOver is false for a session that has a list again: its mail is its own.
	HandedOver bool
	// Handover and SignIn are the numbers of its handover and of its last sign-in, under LogID.
	LogID            string
	Handover, SignIn uint64
	// Change is the session's present stay.
	Change uint64
	// Place and OthersPlace are how far the session and its successors have handled its mailbox.
	Place, OthersPlace uint64
}

// ReplacedReader reads what the session records say of a replaced session.
type ReplacedReader interface {
	Replaced(ctx context.Context, session string) (Replaced, error)
}

// Served reads a session's keys at their leader; *state.State is one.
type Served interface {
	ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error)
	ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error)
	ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error)
}

// Handovers answers how far fan-out has served a replaced session, of any slice. Its answers hold for as
// long as nobody asks again: it keeps nothing.
type Handovers struct {
	Served    Served
	Records   ReplacedReader
	Mailboxes copywrite.Mailboxes
	// Owed is the number from which a mark's session is owed its mail under the log's present identity.
	Owed func(mark native.FanoutBehind) uint64
}

// Frontier is the log number through which a session has its mail, in its stay change. The place is read
// before the mark, since a slice stores a mark before its place passes the first message that the mark owes.
func (h Handovers) Frontier(ctx context.Context, session string, change uint64) (Position, error) {
	slice := topology.FanoutSliceOf(session)
	place, _, err := h.Served.ReadPlace(ctx, slice)
	if err != nil {
		return Position{}, err
	}
	at := Position{LogID: place.LogID, LogSeq: place.LogSeq}
	mark, _, err := h.Served.ReadBehind(ctx, slice, session)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return at, nil
	case err != nil:
		return Position{}, err
	case mark.Change != change:
		return at, nil
	}
	at.LogSeq = min(at.LogSeq, max(h.Owed(mark), 1)-1)
	return at, nil
}

// Passed says whether a session has its mail through a log number. A number of another log identity than the
// session's slice has is not passed.
func (h Handovers) Passed(ctx context.Context, session string, change uint64, at Position) (bool, error) {
	frontier, err := h.Frontier(ctx, session, change)
	return err == nil && frontier.LogID == at.LogID && frontier.LogSeq >= at.LogSeq, err
}

// IsUnfinished says whether mail may still wait for the successor whose record gives names as unfinished.
// It is true beside every error, since nobody then knows that none waits.
func (h Handovers) IsUnfinished(ctx context.Context, names []string) (bool, error) {
	for _, name := range names {
		if waits, err := h.waits(ctx, name); waits || err != nil {
			return true, err
		}
	}
	return false, nil
}

func (h Handovers) waits(ctx context.Context, name string) (bool, error) {
	record, err := h.Records.Replaced(ctx, name)
	if err != nil {
		return true, err
	}
	if !record.HandedOver {
		return false, nil
	}
	passed, err := h.Passed(ctx, name, record.Change, Position{LogID: record.LogID, LogSeq: max(record.Handover, record.SignIn)})
	if err != nil || !passed {
		return true, err
	}
	row, _, err := h.Served.ReadRow(ctx, topology.FanoutSliceOf(name), name)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return h.inherits(ctx, row.Copy, max(record.OthersPlace, record.Place))
}

func (h Handovers) inherits(ctx context.Context, newest, handled uint64) (bool, error) {
	for seq := newest; seq > handled; {
		raw, err := h.Mailboxes.At(ctx, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return true, err
		}
		var body struct {
			OriginSubject string `json:"origin_subject"`
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err == nil {
			err = json.Unmarshal(raw.Data, &body)
		}
		if err != nil || native.ParseAgentInputSubject(body.OriginSubject).Class != native.AgentInputInFamily {
			return true, err
		}
		seq = header.MailboxBefore
	}
	return false, nil
}
