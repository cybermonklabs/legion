package roleservice

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
)

var errEnded = fmt.Errorf("%w: a connection to a store has ended, and what the call read there no longer counts", rolemailbox.ErrTryAgain)

// Stands says whether each connection of the engine's stores still stands. Once one has ended, no act may be answered
// that began before, also where the rest of them still work: what it read there can have changed since.
// It asks the connections of the stores alone, and not those of the calls, since no act reads anything on these.
func (e *Engine) Stands() bool { return e.stores.Stands == nil || e.stores.Stands() }

type stillStanding func() bool

func (s stillStanding) orEnded() error {
	if !s() {
		return errEnded
	}
	return nil
}

func whileTheyStand(stores Stores) Stores {
	if stores.Stands == nil {
		return stores
	}
	stands := stillStanding(stores.Stands)
	stores.Leases = standingBucket{stores.Leases, stands}
	stores.Links = standingBucket{stores.Links, stands}
	stores.Outcomes = standingBucket{stores.Outcomes, stands}
	stores.Mail = standingMail{stores.Mail, stands}
	stores.Groups = standingGroups{stores.Groups, stands}
	stores.Notices = standingNotices{stores.Notices, stands}
	return stores
}

type standingBucket struct {
	Bucket
	stands stillStanding
}

func (b standingBucket) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	if err := b.stands.orEnded(); err != nil {
		return false, err
	}
	return b.Bucket.Write(ctx, key, value, read)
}

func (b standingBucket) Delete(ctx context.Context, key string, read uint64) (bool, error) {
	if err := b.stands.orEnded(); err != nil {
		return false, err
	}
	return b.Bucket.Delete(ctx, key, read)
}

type standingMail struct {
	rolemailbox.Store
	stands stillStanding
}

func (m standingMail) Put(ctx context.Context, subject string, meta map[string]string, body []byte, read rolemailbox.Cutoff) error {
	if err := m.stands.orEnded(); err != nil {
		return err
	}
	return m.Store.Put(ctx, subject, meta, body, read)
}

func (m standingMail) End(ctx context.Context, subject string, sequence uint64) error {
	if err := m.stands.orEnded(); err != nil {
		return err
	}
	return m.Store.End(ctx, subject, sequence)
}

func (m standingMail) EndStray(ctx context.Context, part int, subject string, keep func(c rolemailbox.Copy) bool) error {
	if err := m.stands.orEnded(); err != nil {
		return err
	}
	return m.Store.EndStray(ctx, part, subject, keep)
}

type standingGroups struct {
	GroupRecords
	stands stillStanding
}

func (g standingGroups) MakeWhole(ctx context.Context) error {
	if err := g.stands.orEnded(); err != nil {
		return err
	}
	return g.GroupRecords.MakeWhole(ctx)
}

type standingNotices struct {
	Notices
	stands stillStanding
}

func (n standingNotices) Store(ctx context.Context, subject, id string, body []byte) error {
	if err := n.stands.orEnded(); err != nil {
		return err
	}
	return n.Notices.Store(ctx, subject, id, body)
}

func (n standingNotices) Push(ctx context.Context, subject string, body []byte) error {
	if err := n.stands.orEnded(); err != nil {
		return err
	}
	return n.Notices.Push(ctx, subject, body)
}
