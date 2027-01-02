package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolelease"
)

const publishedKey = "publish."

type ender struct {
	*Engine
	role     rolelease.Role
	side     Side
	identity string
	epoch    uint64
	session  string
}

func (e *Engine) ender(role rolelease.Role, side Side) rolemailbox.Ender {
	return &ender{Engine: e, role: role, side: side}
}

// confirmer is the ender of a receipt by this reader, whose session and holder epoch MayAct checked against
// the lease. Decide writes both into the outcome of the copy that the receipt confirms.
func (e *Engine) confirmer(role rolelease.Role, side Side, r *reader) rolemailbox.Ender {
	return &ender{Engine: e, role: role, side: side, epoch: r.epoch, session: r.by.Session}
}

func (e *ender) mailbox(ctx context.Context) (string, error) {
	if e.identity == "" {
		identity, err := e.mail.Identity(ctx, rolemailbox.Name(e.role.Mailbox()))
		if err != nil {
			return "", err
		}
		e.identity = identity
	}
	return e.identity, nil
}

// Decide writes the end into the copy's outcome, unless an end for this mailbox stands there already, and
// returns the end that stands. The outcome is written under the revision that was read, and only while the
// copy is stored at its sequence. So of a receipt, a refusal and the pass that end one copy at once, the first
// write decides and the others finish its end, and a call that holds a copy that is gone decides nothing
// for the message that is stored under its id now. A receipt's end names the session and epoch of its reader.
func (e *ender) Decide(ctx context.Context, c rolemailbox.Copy, how rolemailbox.End) (rolemailbox.End, error) {
	if _, err := copyRecord(c); err != nil {
		return rolemailbox.End{}, err
	}
	identity, err := e.mailbox(ctx)
	if err != nil {
		return rolemailbox.End{}, err
	}
	item, _ := storedText(c.Body)
	for range writeTries {
		before, revision, err := e.outcomeOf(ctx, c.ID)
		if err != nil {
			return rolemailbox.End{}, err
		}
		switch before.EndFor(identity, c.Sequence) {
		case rolelease.CopyGone:
			return rolemailbox.End{}, fmt.Errorf("%w: copy %s at %d was stored again and ended at %d", rolemailbox.ErrGone, c.ID, c.Sequence, before.Sequence)
		case rolelease.CopyDecided, rolelease.CopyAgain:
			return endIn(before), nil
		}
		stored, err := e.mail.Find(ctx, rolemailbox.Name(e.role.Mailbox()), c.ID)
		if err != nil {
			return rolemailbox.End{}, err
		}
		if stored.Sequence != c.Sequence {
			return rolemailbox.End{}, fmt.Errorf("%w: copy %s at %d is stored again at %d", rolemailbox.ErrGone, c.ID, c.Sequence, stored.Sequence)
		}
		how.Sequence, how.At = c.Sequence, time.UnixMilli(e.now().UnixMilli()).UTC()
		ends := rolelease.EndOutcome(before, rolelease.Outcome{
			Answer: rolelease.SendAnswer{EventID: item.EventID}, Mailbox: identity, Ended: reasonOf(how), Sequence: how.Sequence, EndedAt: how.At,
			Words: wordsOf(e.role, c.Body),
		})
		if how.Confirmed {
			ends.ConfirmedEpoch, ends.ConfirmedBy = e.epoch, e.session
		}
		landed, err := e.writeOutcome(ctx, string(c.ID), ends, revision)
		if err != nil {
			return rolemailbox.End{}, err
		}
		if landed {
			return how, nil
		}
	}
	return rolemailbox.End{}, errContended
}

// Stands reads the end that stands for a copy, and writes nothing. An end of a copy with a higher sequence
// does not stand for it: that copy was stored after this one had gone.
func (e *ender) Stands(ctx context.Context, c rolemailbox.Ref) (rolemailbox.End, bool, error) {
	identity, err := e.mailbox(ctx)
	if err != nil {
		return rolemailbox.End{}, false, err
	}
	recorded, _, err := e.outcomeOf(ctx, c.ID)
	if err != nil {
		return rolemailbox.End{}, false, err
	}
	switch recorded.EndFor(identity, c.Sequence) {
	case rolelease.CopyDecided, rolelease.CopyAgain:
		return endIn(recorded), true, nil
	}
	return rolemailbox.End{}, false, nil
}

func (e *ender) outcomeOf(ctx context.Context, id rolemailbox.ID) (*rolelease.Outcome, uint64, error) {
	recorded, revision, err := e.outcome(ctx, string(id))
	if errors.Is(err, rolelease.ErrUnreadable) {
		err = fmt.Errorf("%w: the outcome of copy %s: %w", rolemailbox.ErrUnreadable, id, err)
	}
	return recorded, revision, err
}

func endIn(o *rolelease.Outcome) rolemailbox.End {
	stands := endOf(o.Ended)
	stands.Sequence, stands.At = o.Sequence, o.EndedAt
	return stands
}

func reasonOf(how rolemailbox.End) string {
	switch {
	case how.Confirmed:
		return rolelease.EndConfirmed
	case how.Expired:
		return rolelease.EndExpired
	}
	return rolelease.EndRefused
}

func endOf(reason string) rolemailbox.End {
	switch reason {
	case rolelease.EndConfirmed:
		return rolemailbox.End{Confirmed: true}
	case rolelease.EndExpired:
		return rolemailbox.End{Expired: true}
	}
	return rolemailbox.End{Reason: reason}
}

// Tell stores the notice for the sender of a copy that ended without a receipt. An older release can have
// stored a text that this one does not take, and its sender is told all the same.
func (e *ender) Tell(ctx context.Context, c rolemailbox.Copy, how rolemailbox.End) error {
	record, err := copyRecord(c)
	if err != nil {
		return err
	}
	reason := rolelease.EndExpired
	if !how.Expired {
		reason = rolelease.EndRefused
		e.logger.InfoContext(ctx, "a holder refuses a message for good", "role", e.role.Key(), "copy", c.ID, "reason", how.Reason)
	}
	notice, reads := rolelease.NoticeOf(record, reason)
	if !reads {
		return nil
	}
	body, err := e.notice(c, record, notice)
	if err != nil {
		return err
	}
	return e.stores.Notices.Store(ctx, notice.Subject, notice.ID, body)
}

// NoteGap puts the time of the note into the lease, where the next page shows it. The holder is told of a gap
// for some minutes after that time, and an end can be finished long after it was decided. A gap that is not
// older than the end covers it, so a second call for one end writes nothing and the gap moves once. For a role
// that a listener serves it writes nothing: the listener keeps the holders of its roles itself.
func (e *ender) NoteGap(ctx context.Context, _ rolemailbox.Copy, how rolemailbox.End) error {
	if e.side == SideListener {
		return nil
	}
	for range writeTries {
		lease, record, err := e.lease(ctx, e.role)
		if err != nil {
			return err
		}
		if !how.At.After(lease.GapAt) {
			return nil
		}
		landed, err := e.writeLease(ctx, lease.WithGap(rolelease.Latest(how.At, e.now())), record.Revision)
		if err != nil || landed {
			return err
		}
	}
	return errContended
}

type dispatchNotice struct {
	EventID       string `json:"event_id"`
	SourceEventID string `json:"source_event_id"`
	Role          string `json:"role"`
	Attempt       int    `json:"attempt"`
	DedupeKey     string `json:"dedupe_key"`
	Sequence      uint64 `json:"sequence"`
	KeptAt        int64  `json:"kept_at"`
	DroppedAt     int64  `json:"dropped_at"`
	FinalReason   string `json:"final_reason"`
}

func (e *ender) notice(c rolemailbox.Copy, record rolelease.CopyRecord, n rolelease.Notice) ([]byte, error) {
	item, err := storedText(c.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: the text of copy %s: %w", rolemailbox.ErrUnreadable, c.ID, err)
	}
	now := e.now()
	switch n.Reader {
	case rolelease.CallerDispatch:
		return json.Marshal(dispatchNotice{
			EventID: item.EventID, SourceEventID: item.SourceEventID, Role: e.role.Key(), Attempt: 1, DedupeKey: item.DedupeKey,
			Sequence: c.Sequence, KeptAt: c.First.UnixMilli(), DroppedAt: now.UnixMilli(), FinalReason: n.Reason,
		})
	case rolelease.CallerDaemon:
		return json.Marshal(listenerwire.RoleLaneException{
			OriginalTopic: item.Topic, EventID: item.EventID, Reason: n.Reason, PayloadSummary: item.PayloadSummary, Payload: item.Payload,
			DedupeKey: item.DedupeKey, Source: item.Source, SourceSession: item.SourceSession,
		})
	}
	return e.letter(c, record, item, n, now)
}

func (e *ender) letter(c rolemailbox.Copy, record rolelease.CopyRecord, item contracts.Envelope, n rolelease.Notice, now time.Time) ([]byte, error) {
	item.SourceSession = record.From.Session
	reason := rolenotice.Expired
	if n.Reason == rolelease.EndRefused {
		reason = rolenotice.RecipientRefused
	}
	return json.Marshal(rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: e.role.Key(), Copy: item, Key: strings.TrimPrefix(item.DedupeKey, publishedKey), KeptAt: c.First, DroppedAt: now,
		Drop: rolenotice.Drop{Reason: reason},
	}, n.EventID, n.ID))
}
