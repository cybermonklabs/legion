package roleservice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const publishedKey = "publish."

type ender struct {
	*Engine
	role rolelease.Role
	side Side
}

func (e *Engine) ender(role rolelease.Role, side Side) rolemailbox.Ender { return ender{e, role, side} }

// Tell stores the notice for the sender, then notes the end in the outcome. An older release can have
// stored a text that this one does not take, and its sender is told all the same.
func (e ender) Tell(ctx context.Context, c rolemailbox.Copy, how rolemailbox.End) error {
	record, err := copyRecord(c)
	if err != nil {
		return err
	}
	reason := rolelease.EndExpired
	if !how.Expired {
		reason = rolelease.EndRefused
		e.logger.InfoContext(ctx, "a holder refuses a message for good", "role", e.role.Key(), "copy", c.ID, "reason", how.Reason)
	}
	if notice, reads := rolelease.NoticeOf(record, reason); reads {
		body, err := e.notice(c, record, notice)
		if err != nil {
			return err
		}
		if err := e.stores.Notices.Store(ctx, notice.Subject, notice.ID, body); err != nil {
			return err
		}
	}
	return e.noteEnd(ctx, c, reason)
}

func (e ender) noteEnd(ctx context.Context, c rolemailbox.Copy, reason string) error {
	copyID, words := string(c.ID), wordsOf(e.role, c.Body)
	identity, err := e.mail.Identity(ctx, rolemailbox.Name(e.role.Mailbox()))
	if err != nil {
		return err
	}
	for range writeTries {
		before, revision, err := e.outcome(ctx, copyID)
		if err != nil {
			return err
		}
		landed, err := e.writeOutcome(ctx, copyID, rolelease.EndOutcome(before, words, identity, reason), revision)
		if err != nil || landed {
			return err
		}
	}
	return errContended
}

// NoteGap puts the time into the lease, where the next page shows it. For a role that a listener serves it
// writes nothing: the listener keeps the holders of its roles itself.
func (e ender) NoteGap(ctx context.Context, _ rolemailbox.Copy) error {
	if e.side == SideListener {
		return nil
	}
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

func (e ender) notice(c rolemailbox.Copy, record rolelease.CopyRecord, n rolelease.Notice) ([]byte, error) {
	text := native.StatedEnvelope(c.Body)
	if text == nil {
		text = c.Body
	}
	var item contracts.Envelope
	if err := json.Unmarshal(text, &item); err != nil {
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

func (e ender) letter(c rolemailbox.Copy, record rolelease.CopyRecord, item contracts.Envelope, n rolelease.Notice, now time.Time) ([]byte, error) {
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
