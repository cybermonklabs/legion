package rolescenarios

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

type movingClock struct {
	mu    sync.Mutex
	moves []move
}

type move struct {
	at time.Time
	by time.Duration
}

func (c *movingClock) Now() time.Time { return c.of(time.Now()) }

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

func (c *movingClock) on(stores roleservice.Stores) roleservice.Stores {
	stores.Groups = movedGroups{stores.Groups, c}
	stores.Presence = movedPresence{stores.Presence, c}
	stores.Mail = movedMail{stores.Mail, c}
	stores.Marks = movedMarks{stores.Marks, c}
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

type movedMarks struct {
	roleservice.Marks
	clock *movingClock
}

func (m movedMarks) Read(ctx context.Context, name rolelease.MarkName) (rolelease.Mark, error) {
	mark, err := m.Marks.Read(ctx, name)
	mark.StoredAt = m.clock.of(mark.StoredAt)
	return mark, err
}

func (m movedMarks) All(ctx context.Context) (roleservice.AllMarks, error) {
	all, err := m.Marks.All(ctx)
	for name, mark := range all.Marks {
		mark.StoredAt = m.clock.of(mark.StoredAt)
		all.Marks[name] = mark
	}
	return all, err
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
