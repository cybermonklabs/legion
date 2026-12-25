package holdrecord

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"
)

// Limits are one store's limits that a lower value cuts or refuses by, and its copies. A value of 0
// or less is no limit, above every finite one, so the zero Limits are of a store whose limits are
// not known.
type Limits struct {
	MaxBytes          int64         `json:"max_bytes"`
	MaxMsgs           int64         `json:"max_msgs"`
	MaxMsgsPerSubject int64         `json:"max_msgs_per_subject"`
	MaxAge            time.Duration `json:"max_age"`
	MaxMsgSize        int64         `json:"max_msg_size"`
	Replicas          int64         `json:"num_replicas"`
}

// StoreLimits are what the hold journals record of one store's limits: Applied, the limits a held
// command last confirmed on it, nil until one has; and Intended, for each limit the largest a held
// command recorded that it was about to set since, nil when none has. An intent whose write was cut
// may have landed, so Intended stays until the next confirmed apply.
//
// MaxMsgSizeSince is the broker's time once the first `streams lower` that left the store under a
// MaxMsgSize had completed, nil until one has: every message the store took with no such limit was
// stored before it. It is set once, and each later hold copies it with the limits.
type StoreLimits struct {
	Applied         *Limits    `json:"applied,omitempty"`
	Intended        *Limits    `json:"intended,omitempty"`
	MaxMsgSizeSince *time.Time `json:"max_msg_size_since,omitempty"`
}

// Last is, limit by limit, the larger of the applied limits and any intended after them: what the
// store can hold as far as the journals say. With no applied limits it is the zero Limits, no limit
// at all.
func (s StoreLimits) Last() Limits {
	if s.Applied == nil {
		return Limits{}
	}
	if s.Intended == nil {
		return *s.Applied
	}
	return s.Applied.larger(*s.Intended)
}

func (l Limits) larger(other Limits) Limits {
	return Limits{
		MaxBytes:          largerLimit(l.MaxBytes, other.MaxBytes),
		MaxMsgs:           largerLimit(l.MaxMsgs, other.MaxMsgs),
		MaxMsgsPerSubject: largerLimit(l.MaxMsgsPerSubject, other.MaxMsgsPerSubject),
		MaxAge:            largerLimit(l.MaxAge, other.MaxAge),
		MaxMsgSize:        largerLimit(l.MaxMsgSize, other.MaxMsgSize),
		Replicas:          largerLimit(l.Replicas, other.Replicas),
	}
}

func largerLimit[N ~int64](a, b N) N {
	if a <= 0 || b <= 0 {
		return 0
	}
	return max(a, b)
}

// PreviousLimits is the limit ledger of the hold that released names, the hold before the one about
// to start, which StartJournal copies into the new hold's journal. A first hold has none. Where that
// hold's journal is missing, or reads as unknown, the chain of ledgers is broken: the answer is no
// ledger, by which every store's limits are unknown and every lowering is refused until a held
// command confirms them again. An error is a read the broker did not answer.
func (c *Client) PreviousLimits(ctx context.Context, released Row) (map[string]StoreLimits, error) {
	if released.HoldID == "" {
		return nil, nil
	}
	records, err := c.Records(ctx, released.HoldID, JournalKind)
	if errors.Is(err, ErrUnknown) || err == nil && len(records) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("holdrecord: read the limits hold %s recorded: %w", released.HoldID, err)
	}
	d, _, err := journalOf(released.HoldID, records)
	if err != nil {
		return nil, nil
	}
	return d.Limits, nil
}

// IntendLimits records, under command's pending intent, the limits it is about to set on each store
// of limits. A command records them before it sends the first update that sets one.
func (c *Client) IntendLimits(ctx context.Context, holdID, command string, limits map[string]Limits) error {
	return c.recordLimits(ctx, holdID, command, func(store string, was StoreLimits) (StoreLimits, error) {
		intended := limits[store]
		if was.Intended != nil {
			intended = intended.larger(*was.Intended)
		}
		was.Intended = &intended
		return was, nil
	}, limits)
}

// AppliedLimits records, under command's pending intent, the limits it confirmed on each store of
// limits, which replace every earlier one of that store. `streams lower` calls it once the hub has
// taken its updates, so the time it records for a first MaxMsgSize is after that limit stood.
func (c *Client) AppliedLimits(ctx context.Context, holdID, command string, limits map[string]Limits) error {
	var now *time.Time
	return c.recordLimits(ctx, holdID, command, func(store string, was StoreLimits) (StoreLimits, error) {
		applied := limits[store]
		next := StoreLimits{Applied: &applied, MaxMsgSizeSince: was.MaxMsgSizeSince}
		if command != commandStreamsLower {
			next.MaxMsgSizeSince = nil
		}
		if command != commandStreamsLower || applied.MaxMsgSize <= 0 || next.MaxMsgSizeSince != nil {
			return next, nil
		}
		if now == nil {
			read, err := c.brokerNow(ctx)
			if err != nil {
				return StoreLimits{}, fmt.Errorf("holdrecord: the broker's time of %s's first message size limit: %w", store, err)
			}
			now = &read
		}
		next.MaxMsgSizeSince = now
		return next, nil
	}, limits)
}

// brokerNow is the broker's clock as its answer to a read of the hold row dates itself. An HTTP date
// drops the fraction of its second, so it is the second after, never a time before the read.
func (c *Client) brokerNow(ctx context.Context) (time.Time, error) {
	status, header, data, err := c.exchange(ctx, http.MethodGet, holdPath, nil, nil)
	if err != nil {
		return time.Time{}, err
	}
	if status/100 != 2 {
		return time.Time{}, c.refusal(http.MethodGet, holdPath, status, header, data)
	}
	at, err := http.ParseTime(header.Get("Date"))
	if err != nil {
		return time.Time{}, errors.New("the broker's answer has no Date that is an HTTP date")
	}
	return at.UTC().Add(time.Second), nil
}

func (c *Client) recordLimits(ctx context.Context, holdID, command string, next func(store string, was StoreLimits) (StoreLimits, error), limits map[string]Limits) error {
	if len(limits) == 0 {
		return nil
	}
	return c.appendEntry(ctx, holdID, command, func(d *Done, _ Row) error {
		ledger := maps.Clone(d.Limits)
		if ledger == nil {
			ledger = make(map[string]StoreLimits, len(limits))
		}
		for store := range limits {
			recorded, err := next(store, ledger[store])
			if err != nil {
				return err
			}
			ledger[store] = recorded
		}
		d.Limits = ledger
		return nil
	})
}
