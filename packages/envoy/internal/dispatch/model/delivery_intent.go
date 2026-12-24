package model

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type DeliveryIntent struct {
	ID            string
	PostKind      string
	PostID        string
	Target        string
	Attempt       int
	EventID       *int64
	EventOwner    string
	EventSeq      int64
	Addressee     string
	Reason        string
	Delivery      string
	ConnectedOnly bool
	DedupeID      string
	State         string
	AttemptCount  int
	NextAttemptAt *time.Time
	ClaimedAt     *time.Time
	FirstTriedAt  *time.Time
	LastError     *string
	CreatedAt     time.Time
	SettledAt     *time.Time
	PastBound     bool
}

func (intent DeliveryIntent) GivesUp() bool {
	return intent.PastBound
}

const IntentMaxRetryAge = 24 * time.Hour

const (
	IntentPostComment   = "comment"
	IntentPostMessage   = "message"
	IntentPostBroadcast = "broadcast"
)

const (
	IntentReasonMention   = "mention"
	IntentReasonDirect    = "direct"
	IntentReasonBroadcast = "broadcast"
)

const (
	IntentPending = "pending"
	IntentSent    = "sent"
	IntentQueued  = "queued"
	IntentKept    = "kept"
	IntentFailed  = "failed"
	IntentRefused = "refused"
)

var (
	IntentPostKinds = []string{IntentPostComment, IntentPostMessage, IntentPostBroadcast}
	IntentReasons   = []string{IntentReasonMention, IntentReasonDirect, IntentReasonBroadcast}
	IntentStates    = []string{IntentPending, IntentSent, IntentQueued, IntentKept, IntentFailed, IntentRefused}
)

const DeliveryIntentInsertColumns = `post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at`

const DeliverySettledChannel = "dispatch_delivery_settled"

type IntentOutcome struct {
	Settled bool
	State   string
	Retry   bool
	Error   string
}

type RelayFunc func(ctx context.Context, intent DeliveryIntent, turn *SendTurn, fence Fence) (IntentOutcome, error)

type Fence struct {
	Hold       func(ctx context.Context, tx pgx.Tx) error
	OnAnswered func()
}

func (f Fence) Lock(ctx context.Context, tx pgx.Tx) error {
	if f.Hold == nil {
		return nil
	}
	return f.Hold(ctx, tx)
}

func (f Fence) Answered() {
	if f.OnAnswered != nil {
		f.OnAnswered()
	}
}

type SendTurn struct {
	after    *SendTurn
	released chan struct{}
	once     sync.Once
	sent     bool
}

var ErrSendTurnStopped = errors.New("delivery intent relay: an earlier intent on its chain did not send, so this one did not either")

func NewSendTurn(after *SendTurn) *SendTurn {
	return &SendTurn{after: after, released: make(chan struct{})}
}

func (t *SendTurn) Await(ctx context.Context) error {
	if t == nil {
		return nil
	}
	for before := t.after; before != nil; before = before.after {
		select {
		case <-before.released:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !before.sent {
			return ErrSendTurnStopped
		}
	}
	return nil
}

func (t *SendTurn) Release(sent bool) {
	if t == nil {
		return
	}
	t.once.Do(func() {
		t.sent = sent
		close(t.released)
	})
}
