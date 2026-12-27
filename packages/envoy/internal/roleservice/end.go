package roleservice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/mailbox"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// publishedKey begins the dedupe key that a publish makes of its caller's idempotency key.
const publishedKey = "publish."

type ender struct {
	*Engine
	role rolelease.Role
	why  native.DeadLetterReason
}

// ender does what has to happen before a copy of role ends without a receipt.
func (e *Engine) ender(role rolelease.Role) mailbox.Ender { return ender{Engine: e, role: role} }

// Tell stores the notice for the sender, then notes the end in the outcome.
func (e ender) Tell(ctx context.Context, c mailbox.Copy, how mailbox.End) error {
	record, err := copyRecord(c)
	if err != nil {
		return err
	}
	end := rolelease.End{Reason: rolelease.EndRefused, Why: e.why}
	if how.Expired {
		end = rolelease.End{Reason: rolelease.EndExpired}
	}
	if notice, reads := rolelease.NoticeOf(e.role, record, end); reads {
		body, err := e.notice(c, record, notice)
		if err != nil {
			return err
		}
		if err := e.stores.Notices.Store(ctx, notice.Subject, notice.ID, body); err != nil {
			return err
		}
	}
	return e.noteEnd(ctx, string(c.ID), end)
}

func (e ender) noteEnd(ctx context.Context, copyID string, end rolelease.End) error {
	identity, err := e.mail.Identity(ctx)
	if err != nil {
		return err
	}
	for range writeTries {
		before, revision, err := e.outcome(ctx, copyID)
		if err != nil {
			return err
		}
		landed, err := e.writeOutcome(ctx, copyID, rolelease.EndOutcome(before, identity, end), revision)
		if err != nil || landed {
			return err
		}
	}
	return errContended
}

// NoteGap puts the time into the lease, where the next page shows it.
func (e ender) NoteGap(ctx context.Context, _ mailbox.Copy) error {
	for range writeTries {
		lease, revision, err := e.lease(ctx, e.role)
		if err != nil {
			return err
		}
		landed, err := e.writeLease(ctx, lease.WithGap(e.now()), revision)
		if err != nil || landed {
			return err
		}
	}
	return errContended
}

// dispatchNotice is bus.KeptCopyExpiry with the reason that makes the end final. That package needs a
// NATS client, which this one must not.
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

func (e ender) notice(c mailbox.Copy, record rolelease.CopyRecord, n rolelease.Notice) ([]byte, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(c.Body, &item); err != nil {
		return nil, fmt.Errorf("%w: the text of copy %s: %w", mailbox.ErrUnreadable, c.ID, err)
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

// letter is what a session is told. It does not name the holder, since nobody asks here whether the
// sender may see that session.
func (e ender) letter(c mailbox.Copy, record rolelease.CopyRecord, item contracts.Envelope, n rolelease.Notice, now time.Time) ([]byte, error) {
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
