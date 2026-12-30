package rolescenarios

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// movingClock runs with the wall clock, and a scenario moves it on. What a store stamped before a move
// is then older by that much, as it would be after a real wait.
type movingClock struct {
	mu    sync.Mutex
	moves []move
}

type move struct {
	at time.Time
	by time.Duration
}

func (c *movingClock) Now() time.Time { return c.of(time.Now()) }

// of is what this clock showed at that moment of the wall clock.
func (c *movingClock) of(wall time.Time) time.Time {
	if wall.IsZero() {
		return wall
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	shown := wall
	for _, m := range c.moves {
		if !wall.Before(m.at) {
			shown = shown.Add(m.by)
		}
	}
	return shown
}

func (c *movingClock) Pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moves = append(c.moves, move{time.Now(), d})
}

// on shows every time that these stores stamp on this clock.
func (c *movingClock) on(stores roleservice.Stores) roleservice.Stores {
	stores.Groups = movedGroups{stores.Groups, c}
	stores.Presence = movedPresence{stores.Presence, c}
	stores.Mail = movedMail{stores.Mail, c}
	return stores
}

type movedGroups struct {
	roleservice.GroupRecords
	clock *movingClock
}

func (g movedGroups) Read(ctx context.Context) (roleservice.Groups, error) {
	groups, err := g.GroupRecords.Read(ctx)
	groups.StoreTime = g.clock.of(groups.StoreTime)
	return groups, err
}

type movedPresence struct {
	roleservice.Presence
	clock *movingClock
}

func (p movedPresence) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	presence, err := p.Presence.Read(ctx, session, process)
	presence.Seen, presence.Since = p.clock.of(presence.Seen), p.clock.of(presence.Since)
	return presence, err
}

type movedMail struct {
	rolemailbox.Store
	clock *movingClock
}

func (m movedMail) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	c, err := m.Store.Read(ctx, subject)
	c.First = m.clock.of(c.First)
	return c, err
}
