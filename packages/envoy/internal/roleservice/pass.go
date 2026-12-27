package roleservice

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
	"golang.org/x/sync/errgroup"
)

const (
	passEvery = time.Minute
	tidyEvery = time.Hour
	// passAtOnce is how many roles a pass works on at one time, so that a slow one holds up no other.
	passAtOnce = 16
)

type passMemory struct {
	tidied time.Time
	told   map[string]toldMark
}

// Run does a pass at once and then each minute, until its context ends.
func (e *Engine) Run(ctx context.Context) {
	minute := time.NewTicker(passEvery)
	defer minute.Stop()
	for {
		if err := e.Pass(ctx); err != nil && ctx.Err() == nil {
			e.logger.ErrorContext(ctx, "the minute pass was not whole", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-minute.C:
		}
	}
}

// Pass does the work of one minute for the roles that this service serves. It ends the messages that
// are 72 hours old, tells whoever can take the others, keeps the keys of suspended roles in step with
// the leases, answers their owners, and cleans up once an hour. An error at one role stops nothing at
// another, and is returned at the end: the pass was not whole then. An engine runs one pass at a time.
func (e *Engine) Pass(ctx context.Context) error {
	servesAll, err := e.passGroups(ctx)
	if err != nil {
		return err
	}
	err = e.passMail(ctx)
	// The marks are read first, so the leases have each role that a session claimed before its mark.
	standing, marksErr := e.standingMarks(ctx)
	held, heldErr := e.heldLeases(ctx)
	err = errors.Join(err, e.passSuspended(ctx, standing, held, errors.Join(marksErr, heldErr), servesAll))
	if now := e.now(); now.Sub(e.pass.tidied) >= tidyEvery {
		e.pass.tidied = now
		err = errors.Join(err, e.tidy(ctx, held))
	}
	if err == nil {
		e.signals.wholePass.Set(unixSeconds(e.now()))
	}
	return err
}

// passGroups says whether this service serves both groups.
func (e *Engine) passGroups(ctx context.Context) (bool, error) {
	var before time.Time
	answer, err := twice(func() (Groups, error) {
		before = e.now()
		return e.stores.Groups.Read(ctx)
	})
	if err != nil {
		return false, fmt.Errorf("read who serves the roles: %w", err)
	}
	apart := max(before.Sub(answer.StoreTime), answer.StoreTime.Sub(e.now()), 0)
	e.signals.clock.Set(apart.Seconds())
	e.signals.sideOf("small", answer.Small.Side)
	e.signals.sideOf("rest", answer.Rest.Side)
	if apart > clockLimit {
		return false, errClock
	}
	return answer.Small.Side == SideService && answer.Rest.Side == SideService, nil
}

type mailSight struct {
	unreadable int
	first      time.Time
	suspended  bool
}

func (e *Engine) passMail(ctx context.Context) error {
	boxes, err := twice(func() ([]rolemailbox.Mailbox, error) { return e.mail.Waiting(ctx, "") })
	if err != nil {
		return fmt.Errorf("list the waiting mail: %w", err)
	}
	sights := make([]mailSight, len(boxes))
	err = e.each(ctx, len(boxes), func(i int) error {
		role, err := rolelease.RoleOfMailbox(string(boxes[i].Name))
		if err != nil {
			e.logger.ErrorContext(ctx, "a mailbox belongs to no role", "mailbox", boxes[i].Name, "error", err)
			sights[i].unreadable = 1
			return nil
		}
		return e.serve(ctx, role, func(ctx context.Context, group Group) (err error) {
			sights[i], err = e.passMailbox(ctx, group, role, boxes[i])
			return err
		})
	})
	unreadable, now := 0, e.now()
	var oldest, suspended time.Duration
	for _, sight := range sights {
		unreadable += sight.unreadable
		if sight.first.IsZero() {
			continue
		}
		oldest = max(oldest, now.Sub(sight.first))
		if sight.suspended {
			suspended = max(suspended, now.Sub(sight.first))
		}
	}
	e.signals.unreadable.Set(float64(unreadable))
	e.signals.oldest.Set(oldest.Seconds())
	e.signals.suspended.Set(suspended.Seconds())
	return err
}

func (e *Engine) passMailbox(ctx context.Context, group Group, role rolelease.Role, box rolemailbox.Mailbox) (mailSight, error) {
	var expired error
	var untold int
	if box.Due {
		var ended int
		ended, untold, expired = e.mail.Expire(ctx, box.Name, e.ender(role))
		e.signals.ended.Add(int64(ended), endedByAge)
		var err error
		if box, err = e.mailboxOf(ctx, role); err != nil {
			return mailSight{unreadable: untold}, errors.Join(expired, err)
		}
	}
	mail, unreadable := e.unread(ctx, role, box)
	sight := mailSight{unreadable: max(unreadable, untold)}
	if len(mail) == 0 {
		return sight, expired
	}
	sight.first = mail[0].First
	for _, u := range mail {
		if u.First.Before(sight.first) {
			sight.first = u.First
		}
	}
	f, err := e.read(ctx, group, role, false)
	if err != nil {
		return sight, errors.Join(expired, err)
	}
	sight.suspended = f.Held().Suspended == rolelease.Yes
	return sight, errors.Join(expired, e.nudge(ctx, f.Facts, mail))
}

// mailboxOf lists what waits for one role now.
func (e *Engine) mailboxOf(ctx context.Context, role rolelease.Role) (rolemailbox.Mailbox, error) {
	boxes, err := e.mail.Waiting(ctx, rolemailbox.Name(role.Mailbox()))
	if err != nil || len(boxes) == 0 {
		return rolemailbox.Mailbox{}, err
	}
	return boxes[0], nil
}

// unread gives the mail of a role in stored order, on which the id of a wake rests.
func (e *Engine) unread(ctx context.Context, role rolelease.Role, box rolemailbox.Mailbox) (mail []rolelease.Unread, unreadable int) {
	if unreadable = box.Unreadable; unreadable > 0 {
		e.logger.ErrorContext(ctx, "the store cannot read some copies", "role", role.Key(), "copies", unreadable)
	}
	for _, c := range box.Copies {
		record, err := copyRecord(c)
		if err != nil {
			e.logger.ErrorContext(ctx, "a copy cannot be read", "role", role.Key(), "error", err)
			unreadable++
			continue
		}
		mail = append(mail, rolelease.Unread{ID: string(c.ID), First: c.First, Mentions: record.Mentions})
	}
	return mail, unreadable
}

func (e *Engine) serve(ctx context.Context, role rolelease.Role, do func(ctx context.Context, group Group) error) error {
	ctx, end, group, err := e.begin(ctx, role, true)
	switch {
	case errors.Is(err, ErrListenerServes), errors.Is(err, errMoving):
		return nil
	case err == nil:
		defer end()
		err = do(ctx, group)
	}
	if err != nil {
		return fmt.Errorf("role %s: %w", role.Key(), err)
	}
	return nil
}

// each does the n parts of some work. An error of one part stops no other, so each is logged here and
// the first one is returned.
func (e *Engine) each(ctx context.Context, n int, do func(i int) error) error {
	var group errgroup.Group
	group.SetLimit(passAtOnce)
	var failed atomic.Int64
	for i := range n {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error {
			err := do(i)
			if err != nil {
				failed.Add(1)
				e.logger.ErrorContext(ctx, "a part of the minute pass failed", "error", err)
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return fmt.Errorf("%d of %d failed, one with: %w", failed.Load(), n, err)
	}
	return context.Cause(ctx)
}

// twice asks once more after an error, for a question about all roles: its answer that gets lost would
// cost each of them a minute.
func twice[T any](ask func() (T, error)) (T, error) {
	answer, err := ask()
	if err != nil {
		return ask()
	}
	return answer, nil
}
