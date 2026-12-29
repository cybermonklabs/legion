package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/natsgrant"
)

const leaderChanged = "the message server that leads Envoy's list has changed, or had not answered before"

var errAnsweredLate = errors.New("the answer came too late to count")

type quiet struct {
	last   envoybus.PrivateProjectsCopies
	since  time.Time
	asked  time.Time
	broken string
	failed error
}

func (q *quiet) take(asked, now time.Time, copies envoybus.PrivateProjectsCopies) (begins bool) {
	before := q.last
	q.last, q.failed = copies, nil
	switch gap := now.Sub(q.asked); {
	case copies.Behind != "":
		q.since, q.broken = time.Time{}, "not every message server of Envoy is at work: "+copies.Behind
		return false
	case !copies.SameTerm(before):
		q.since, q.broken = time.Time{}, leaderChanged
		return false
	case !q.since.IsZero() && gap > natsgrant.PrivateProjectsCopiesSilence:
		q.since, q.broken = time.Time{}, fmt.Sprintf("Envoy's message servers gave no answer for %s", gap.Round(time.Second))
	}
	begins = q.since.IsZero()
	if begins {
		q.since = now
	}
	q.asked = asked
	return begins
}

func (q *quiet) stands(now time.Time) bool {
	return !q.since.IsZero() && now.Sub(q.asked) <= natsgrant.PrivateProjectsCopiesSilence
}

func (q *quiet) through(began time.Time, wait time.Duration, now time.Time) bool {
	return wait > 0 && q.stands(now) && q.asked.Sub(laterOf(began, q.since)) >= wait
}

func (q *quiet) trouble() string {
	if q.failed != nil {
		return "Envoy's message servers give no answer: " + q.failed.Error()
	}
	return cmp.Or(q.broken, "Envoy's message servers have given no answer yet")
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (c *Count) askServers(ctx context.Context) time.Time {
	if !c.anyGoing() {
		return time.Time{}
	}
	asked := c.config.Clock.Now()
	bounded, cancel := clock.WithShownTimeout(c.config.Clock, ctx, natsgrant.PrivateProjectsCopiesEvery)
	defer cancel()
	copies, err := c.copies(bounded)
	now := c.config.Clock.Now()
	if err == nil && now.Sub(asked) > natsgrant.PrivateProjectsCopiesEvery {
		err = errAnsweredLate
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case len(c.going) == 0:
	case err != nil:
		c.quiet.failed = err
	case c.quiet.take(asked, now, copies):
		for _, project := range c.going {
			if count := c.counts[project]; count != nil {
				c.logBeginning(project, count, c.quiet.broken)
			}
		}
	}
	return asked.Add(natsgrant.PrivateProjectsCopiesEvery)
}
