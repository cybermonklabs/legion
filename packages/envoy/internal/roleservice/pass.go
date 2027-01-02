package roleservice

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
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

// Run does a pass at once and then one each PassEvery, and follows the groups' records, until its context ends.
func (e *Engine) Run(ctx context.Context) {
	var follows sync.WaitGroup
	follows.Go(func() { e.follow(ctx) })
	defer follows.Wait()
	due := time.NewTicker(e.passEvery)
	defer due.Stop()
	for {
		if err := e.Pass(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, ErrAway) {
			e.logger.ErrorContext(ctx, "the minute pass was not whole", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-due.C:
		}
	}
}

// Pass does the work of one minute for the roles that this service serves. It ends the messages that
// are 72 hours old, tells whoever can take the others, tells a holder of messages that ended unread, and
// cleans up if no engine of the process did so within the hour. An error at one role stops nothing at another,
// and is returned at the end: the pass was not whole then. An engine runs one pass at a time.
//
// It ends the old messages of a role that a listener serves too: they stay here when the group of the role goes
// back, and no holder reads them here. Until a move is finished no message ends by its age, since its copy can
// lie on the other side too, and be read there. An end that was recorded already is finished meanwhile, in a stop too.
//
// It makes the groups' records whole first, whoever serves the roles. While the servers of the leases are away it does
// no more than that.
func (e *Engine) Pass(ctx context.Context) error {
	wholeErr := e.stores.Groups.MakeWhole(ctx)
	if wholeErr != nil {
		wholeErr = fmt.Errorf("make the groups' records whole: %w", wholeErr)
	}
	groups, err := e.passGroups(ctx)
	switch {
	case errors.Is(err, ErrAway):
		return cmp.Or(wholeErr, err)
	case err != nil:
		return errors.Join(wholeErr, err)
	}
	mailErr := e.passMail(ctx)
	held, _, heldErr := e.heldLeases(ctx)
	err = errors.Join(wholeErr, mailErr, heldErr, e.passGaps(ctx, groups, held))
	if ctx.Err() == nil && e.signals.tidyIsDue(e.now()) {
		err = errors.Join(err, e.tidy(ctx, held))
	}
	if err == nil {
		e.signals.wholePass.Set(unixSeconds(e.now()))
	}
	return err
}

func (e *Engine) passGroups(ctx context.Context) (Groups, error) {
	var before time.Time
	answer, err := twice(func() (Groups, error) {
		before = e.now()
		return e.stores.Groups.Read(ctx)
	})
	if err != nil {
		return Groups{}, fmt.Errorf("read who serves the roles: %w", err)
	}
	apart := max(before.Sub(answer.StoreTime), answer.StoreTime.Sub(e.now()), 0)
	e.signals.sideOf("small", answer.Small.Side)
	e.signals.sideOf("rest", answer.Rest.Side)
	if ask := e.stores.LeasesTime; ask != nil {
		var leases time.Time
		leases, err = twice(func() (time.Time, error) {
			before = e.now()
			return ask(ctx)
		})
		if err == nil {
			apart = max(apart, before.Sub(leases), leases.Sub(e.now()))
		}
	}
	e.signals.clock.Set(apart.Seconds())
	if apart > ClockLimit {
		return Groups{}, errClock
	}
	return answer, err
}

type mailSight struct {
	unreadable int
	first      time.Time
	seen       time.Time
}

func (e *Engine) passMail(ctx context.Context) error {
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
			sights[i], err = e.passMailbox(ctx, group, role, boxes[i])
			return err
		}, SideService, SideListener, SideMoving)
	})
	now := e.now()
	var oldest, live time.Duration
	for _, sight := range sights {
		unreadable += sight.unreadable
		if !sight.seen.IsZero() {
			live = max(live, now.Sub(sight.seen))
		}
		if !sight.first.IsZero() {
			oldest = max(oldest, now.Sub(sight.first))
		}
	}
	set := (*metrics.FloatGauge).Set
	if listErr != nil {
		listErr = fmt.Errorf("list the waiting mail: %w", listErr)
		set = (*metrics.FloatGauge).Raise
	}
	set(e.signals.unreadable, float64(unreadable))
	set(e.signals.oldest, oldest.Seconds())
	set(e.signals.live, live.Seconds())
	return errors.Join(listErr, err)
}

func (e *Engine) passMailbox(ctx context.Context, group Group, role rolelease.Role, box rolemailbox.Mailbox) (mailSight, error) {
	var expired error
	var untold int
	if box.Due {
		untold, expired = e.endDue(ctx, group, role, box.Name)
	}
	if box.Due && group.Side == SideService {
		var err error
		if box, err = e.mailboxOf(ctx, role); err != nil {
			return mailSight{unreadable: untold}, errors.Join(expired, err)
		}
	}
	sight := mailSight{unreadable: max(box.Unreadable, untold)}
	if sight.unreadable > 0 {
		e.logger.ErrorContext(ctx, "copies of a role cannot be read", "role", role.Key(), "copies", sight.unreadable)
	}
	if group.Side != SideService {
		return sight, expired
	}
	mail, err := unread(box)
	if err != nil || len(mail) == 0 {
		return sight, errors.Join(expired, err)
	}
	sight.first = box.Copies[0].First
	for _, c := range box.Copies {
		if c.First.Before(sight.first) {
			sight.first = c.First
		}
	}
	f, _, err := e.facts(ctx, group, role)
	if err != nil {
		return sight, errors.Join(expired, err)
	}
	held, public := f.Held(), e.public(ctx)
	for i, c := range box.Copies {
		if (sight.seen.IsZero() || c.First.Before(sight.seen)) && held.LiveSees(mail[i].Mentions, public) == rolelease.Yes {
			sight.seen = c.First
		}
	}
	return sight, errors.Join(expired, e.nudge(ctx, f, mail))
}

func (e *Engine) endDue(ctx context.Context, group Group, role rolelease.Role, of rolemailbox.Name) (unreadable int, err error) {
	cutoff, unread := e.stores.LeasesCutoff(ctx, group.name)
	seen := sight{role: role, group: group, cutoff: cutoff}
	may := func(byMover bool) bool { return rolelease.MayEndForAge(rolelease.SideService, byMover, seen.rules()) }
	if unread == nil && may(false) {
		var now sight
		if now, unread = e.noteAtLeader(ctx, seen); unread == nil {
			seen = now
		}
	}
	ends := e.ender(role, seen.group.note().Side)
	switch {
	case unread != nil || !may(false):
		unreadable, err = e.mail.FinishEnds(ctx, of, ends)
	case !may(true):
		unreadable, err = e.mail.ExpireBut(ctx, of, ends, func(c rolemailbox.Copy) bool {
			record, err := copyRecord(c)
			return err == nil && record.Move > 0
		})
	default:
		unreadable, err = e.mail.Expire(ctx, of, ends)
	}
	return unreadable, errors.Join(err, unread)
}

func (e *Engine) passGaps(ctx context.Context, groups Groups, held []rolelease.Lease) error {
	now := e.now()
	held = slices.DeleteFunc(slices.Clone(held), func(l rolelease.Lease) bool {
		return l.Holder == nil || !rolelease.Facts{Lease: l, RestoredAt: groups.Of(l.Role).RestoredAt, Now: now}.HasNewGap()
	})
	return e.each(ctx, len(held), func(i int) error {
		role := held[i].Role
		return e.serve(ctx, role, func(ctx context.Context, group Group) error {
			f, _, err := e.facts(ctx, group, role)
			if err != nil {
				return err
			}
			return e.nudge(ctx, f, nil)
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
		mail[i] = rolelease.Unread{ID: string(c.ID)}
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
