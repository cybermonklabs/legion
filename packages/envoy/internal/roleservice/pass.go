package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
	"golang.org/x/sync/errgroup"
)

const (
	passEvery  = time.Minute
	tidyEvery  = time.Hour
	passAtOnce = 16
)

// Run does a pass at once and then one each PassEvery, until its context ends.
func (e *Engine) Run(ctx context.Context) {
	due := time.NewTicker(e.passEvery)
	defer due.Stop()
	for {
		if err := e.Pass(ctx); err != nil && ctx.Err() == nil {
			e.logger.ErrorContext(ctx, "the minute pass was not whole", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-due.C:
		}
	}
}

// Pass does the work of one minute for the roles that this service serves. It first brings the two records of
// each group in line, whoever serves it, and notes that it began: a later part that fails says nothing of the
// sessions. It ends the messages that
// are 72 hours old, tells whoever can take the others, keeps the keys of suspended roles in step with
// the leases, answers the suspend marks, and cleans up if no engine of the process did so within the hour.
//
// It ends the old messages of a role that a listener serves too: a replica that went by an older record of
// the group can have stored one and said so. Until a move is finished no message ends, since its copy can
// lie on the other side too, and be read there.
//
// The marks are read before the leases: a claim that comes after that read finds the mark by itself. An
// error at one role stops nothing at another, and is returned at the end: the pass was not whole then. An
// engine runs one pass at a time.
func (e *Engine) Pass(ctx context.Context) error {
	groups, err := e.passGroups(ctx)
	if err != nil {
		return err
	}
	noteErr := e.notePass(ctx)
	answers, answersErr := e.answerNames(ctx)
	mailErr := e.passMail(ctx, answers)
	links, overErr := e.stores.Links.Identity(ctx)
	marks, marksErr := e.allMarks(ctx)
	over, err := e.answersOver(ctx, marks.Marks)
	if overErr = errors.Join(overErr, err); overErr == nil && marksErr == nil && len(marks.Incomplete) == 0 {
		overErr = e.noteAnswers(ctx, groups, links)
	}
	held, heldErr := e.heldLeases(ctx)
	roles, keysErr, rolesErr := e.passSuspended(ctx, marks.Marks, held)
	err = errors.Join(noteErr, mailErr, marksErr, overErr, heldErr, keysErr, rolesErr, e.passGaps(ctx, held))
	if marks.Marks != nil {
		e.signals.heldBack(marks, held, roles)
	}
	unmarked, unanswered := e.passAnswers(ctx, answers, marks.Marks, over, held, roles, heldErr == nil && keysErr == nil)
	if unanswered == nil && answersErr == nil && marksErr == nil {
		e.signals.unmarked.Set(float64(unmarked))
	}
	err = errors.Join(err, unanswered, answersErr)
	if ctx.Err() == nil && e.signals.tidyIsDue(e.now()) {
		err = errors.Join(err, e.tidy(ctx, held, answers))
	}
	if err == nil {
		e.signals.wholePass.Set(unixSeconds(e.now()))
	}
	return err
}

func (e *Engine) passGroups(ctx context.Context) (Groups, error) {
	e.signals.groupsWhole.Set(1)
	if err := e.stores.Groups.Heal(ctx); err != nil {
		e.signals.groupsWhole.Set(0)
		e.logger.ErrorContext(ctx, "the two stores do not hold the same records of the groups", "error", err)
	}
	var before time.Time
	answer, err := twice(func() (Groups, error) {
		before = e.now()
		return e.stores.Groups.Read(ctx)
	})
	if err != nil {
		return Groups{}, fmt.Errorf("read who serves the roles: %w", err)
	}
	apart := max(before.Sub(answer.StoreTime), answer.StoreTime.Sub(e.now()), 0)
	e.signals.clock.Set(apart.Seconds())
	e.signals.sideOf("small", answer.Small.Side)
	e.signals.sideOf("rest", answer.Rest.Side)
	if apart > clockLimit {
		return Groups{}, errClock
	}
	return answer, nil
}

type mailSight struct {
	unreadable             int
	first, suspended, live time.Time
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func (e *Engine) passMail(ctx context.Context, answers answerNames) error {
	var strays rolemailbox.Strays
	boxes, listErr := twice(func() (boxes []rolemailbox.Mailbox, err error) {
		boxes, strays, err = e.mail.All(ctx)
		if strays.Foreign > 0 {
			e.logger.ErrorContext(ctx, "messages that lie outside every mailbox are deleted", "messages", strays.Foreign)
		}
		for range strays.Foreign {
			e.signals.Foreign()
		}
		for _, box := range boxes {
			if box.Foreign > 0 {
				e.logger.ErrorContext(ctx, "messages that are no copies are deleted from a mailbox", "mailbox", box.Name, "messages", box.Foreign)
			}
			for range box.Foreign {
				e.signals.Foreign()
			}
		}
		return boxes, err
	})
	unreadable := strays.Unreadable
	if unreadable > 0 {
		e.logger.ErrorContext(ctx, "messages that lie outside every mailbox cannot be read, or are copies of another release", "messages", unreadable)
	}
	sights := make([]mailSight, len(boxes))
	err := e.each(ctx, len(boxes), func(i int) error {
		role, err := rolelease.RoleOfMailbox(string(boxes[i].Name))
		if err != nil {
			e.logger.ErrorContext(ctx, "a mailbox belongs to no role", "mailbox", boxes[i].Name, "error", err)
			sights[i].unreadable = 1
			return nil
		}
		return e.serveOn(ctx, role, func(ctx context.Context, group Group) (err error) {
			sights[i], err = e.passMailbox(ctx, group, role, boxes[i], answers.of)
			return err
		}, SideService, SideListener)
	})
	now := e.now()
	var oldest, suspended, live time.Duration
	age := func(first time.Time) time.Duration {
		if first.IsZero() {
			return 0
		}
		return now.Sub(first)
	}
	for _, sight := range sights {
		unreadable += sight.unreadable
		oldest, suspended, live = max(oldest, age(sight.first)), max(suspended, age(sight.suspended)), max(live, age(sight.live))
	}
	set := (*metrics.FloatGauge).Set
	if listErr != nil {
		listErr = fmt.Errorf("list the waiting mail: %w", listErr)
		set = (*metrics.FloatGauge).Raise
	}
	set(e.signals.unreadable, float64(unreadable))
	set(e.signals.oldest, oldest.Seconds())
	set(e.signals.live, live.Seconds())
	if !answers.all {
		set = (*metrics.FloatGauge).Raise
	}
	set(e.signals.suspended, suspended.Seconds())
	return errors.Join(listErr, err)
}

func (e *Engine) passMailbox(ctx context.Context, group Group, role rolelease.Role, box rolemailbox.Mailbox, answered map[rolelease.MarkName]bool) (mailSight, error) {
	var expired error
	var untold int
	ends := box.Due && group.StartedAt.IsZero()
	if ends {
		var ended int
		ended, untold, expired = e.mail.Expire(ctx, box.Name, e.ender(role, group.Side))
		e.signals.ended.Add(int64(ended), endedByAge)
	}
	switch {
	case group.Side == SideListener:
		box = rolemailbox.Mailbox{Unreadable: box.Unreadable}
	case ends:
		var err error
		if box, err = e.mailboxOf(ctx, role); err != nil {
			return mailSight{unreadable: untold}, errors.Join(expired, err)
		}
	}
	sight := mailSight{unreadable: max(box.Unreadable, untold)}
	if sight.unreadable > 0 {
		e.logger.ErrorContext(ctx, "copies of a role cannot be read", "role", role.Key(), "copies", sight.unreadable)
	}
	mail, err := unread(box)
	if err != nil || len(mail) == 0 {
		return sight, errors.Join(expired, err)
	}
	for _, c := range box.Copies {
		sight.first = earliest(sight.first, c.First)
	}
	f, err := e.read(ctx, group, role, keyIfWanted)
	if err != nil {
		return sight, errors.Join(expired, err)
	}
	held, public := f.Held(), e.public(ctx)
	asleep := held.Suspended == rolelease.Yes
	if h := held.Holder; !asleep && h != nil && answered[markOf(*h)] {
		asleep, err = e.mayStillSleep(ctx, *h, f.Mark)
	}
	for i, c := range box.Copies {
		if asleep && held.Wakes(mail[i].Mentions, public) {
			sight.suspended = earliest(sight.suspended, c.First)
		}
		if held.LiveSees(mail[i].Mentions, public) == rolelease.Yes {
			sight.live = earliest(sight.live, c.First)
		}
	}
	return sight, errors.Join(expired, err, e.nudge(ctx, f.Facts, mail))
}

func (e *Engine) passGaps(ctx context.Context, held []rolelease.Lease) error {
	now := e.now()
	held = slices.DeleteFunc(slices.Clone(held), func(l rolelease.Lease) bool {
		return l.Holder == nil || !rolelease.Facts{Lease: l, Now: now}.HasNewGap()
	})
	return e.each(ctx, len(held), func(i int) error {
		role := held[i].Role
		return e.serve(ctx, role, func(ctx context.Context, group Group) error {
			f, err := e.read(ctx, group, role, keyIfWanted)
			if err != nil {
				return err
			}
			return e.nudge(ctx, f.Facts, nil)
		})
	})
}

func (e *Engine) mailboxOf(ctx context.Context, role rolelease.Role) (rolemailbox.Mailbox, error) {
	boxes, err := e.mail.Waiting(ctx, rolemailbox.Name(role.Mailbox()))
	if err != nil || len(boxes) == 0 {
		return rolemailbox.Mailbox{}, err
	}
	return boxes[0], nil
}

func unread(box rolemailbox.Mailbox) ([]rolelease.Unread, error) {
	mail := make([]rolelease.Unread, len(box.Copies))
	for i, c := range box.Copies {
		mail[i] = rolelease.Unread{ID: string(c.ID), First: c.First}
		if err := json.Unmarshal([]byte(c.Note), &mail[i].Mentions); err != nil {
			return nil, fmt.Errorf("the note of copy %s: %w", c.ID, err)
		}
	}
	return mail, nil
}

func (e *Engine) serve(ctx context.Context, role rolelease.Role, do func(ctx context.Context, group Group) error) error {
	return e.serveOn(ctx, role, do, SideService)
}

func (e *Engine) serveOn(ctx context.Context, role rolelease.Role, do func(ctx context.Context, group Group) error, sides ...Side) error {
	ctx, end, group, err := e.beginOn(ctx, role, true, sides...)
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

func twice[T any](ask func() (T, error)) (T, error) {
	answer, err := ask()
	if err != nil {
		return ask()
	}
	return answer, nil
}
