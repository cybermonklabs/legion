package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type markedRole struct {
	role        rolelease.Role
	holder      rolelease.Holder
	mark        rolelease.Answer
	read, keyed bool
}

var errMarkUnread = errors.New("the suspend mark cannot be read again")

type lookForMail = func(ctx context.Context) ([]rolelease.MarkedRole, error)

func (e *Engine) answerMark(ctx context.Context, name rolelease.MarkName, mark rolelease.Mark, over uint64, look lookForMail) error {
	groups, asked, clockOK, err := e.groups.read(ctx)
	if err != nil {
		return err
	}
	if !clockOK {
		return errClock
	}
	ctx, end := context.WithTimeout(ctx, actLimit-e.now().Sub(asked))
	defer end()
	key, err := native.RolesKey(name.Owner, name.Session)
	if err != nil {
		return err
	}
	in := rolelease.AnswerInput{
		Owner: name.Owner, Mark: mark, Served: groups.stay(),
		LeasesLostAt: latest(groups.Small.LeasesLostAt, groups.Rest.LeasesLostAt), RestoredAt: latest(groups.Small.RestoredAt, groups.Rest.RestoredAt),
	}
	for range writeTries {
		var revision uint64
		var unread error
		if in.Given, revision, err = e.answer(ctx, key); err != nil {
			return err
		}
		if in.Given == nil || in.Mark.Stands != rolelease.Yes || in.Given.ID != in.Mark.ID {
			in.Mark = e.mark(ctx, name)
			in.Whole = over != 0 && over == revision && in.Mark.ID == mark.ID
		}
		if mark.Stands == rolelease.Yes && in.Mark.Stands == rolelease.Unknown {
			return errMarkUnread
		}
		if in.Mark.Stands != rolelease.No {
			in.Roles, unread = look(ctx)
		}
		in.Now = e.now()
		landed := true
		switch next, do := rolelease.AnswerMark(in); do {
		case rolelease.Write:
			landed, err = e.writeAnswer(ctx, key, next, revision)
		case rolelease.Delete:
			landed, err = e.stores.Links.Delete(ctx, key, revision)
		}
		if err != nil || landed {
			return errors.Join(err, unread)
		}
	}
	return errContended
}

func (g Groups) stay() bool {
	return g.Small.Side == SideService && g.Small.StartedAt.IsZero() && g.Rest.Side == SideService && g.Rest.StartedAt.IsZero()
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (e *Engine) mark(ctx context.Context, name rolelease.MarkName) rolelease.Mark {
	mark, err := e.stores.Marks.Read(ctx, name)
	if err != nil {
		e.logger.WarnContext(ctx, "a suspend mark cannot be read", "owner", name.Owner, "session", name.Session, "error", err)
		return rolelease.Mark{}
	}
	return mark
}

func markOf(h rolelease.Holder) rolelease.MarkName {
	return rolelease.MarkName{Owner: h.Owner, Session: h.Session}
}

func (e *Engine) answersOver(ctx context.Context, marks map[rolelease.MarkName]rolelease.Mark) (map[rolelease.MarkName]uint64, error) {
	var names []rolelease.MarkName
	for name, mark := range marks {
		if mark.Stands == rolelease.Yes {
			names = append(names, name)
		}
	}
	revisions := make([]uint64, len(names))
	err := e.each(ctx, len(names), func(i int) error {
		key, err := native.RolesKey(names[i].Owner, names[i].Session)
		if err != nil {
			return err
		}
		if _, revisions[i], err = e.answer(ctx, key); err != nil || revisions[i] != 0 {
			return err
		}
		if _, err = e.writeAnswer(ctx, key, native.Answer{ID: rolelease.NoMark, State: native.AnswerStateWaits, Since: e.now()}, 0); err != nil {
			return err
		}
		_, revisions[i], err = e.answer(ctx, key)
		return err
	})
	over := map[rolelease.MarkName]uint64{}
	for i, name := range names {
		over[name] = revisions[i]
	}
	return over, err
}

func (e *Engine) passAnswers(ctx context.Context, marks map[rolelease.MarkName]rolelease.Mark, over map[rolelease.MarkName]uint64, held []rolelease.Lease, roles []markedRole, whole bool) error {
	keys, err := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.AnswerKeys) })
	if err != nil {
		return fmt.Errorf("list the answers to the suspend marks: %w", err)
	}
	names := map[rolelease.MarkName]bool{}
	for name, mark := range marks {
		if mark.Stands == rolelease.Yes {
			names[name] = true
		}
	}
	var foreign []error
	for _, key := range keys {
		parsed, ok := native.ParseMarkKey(key)
		if !ok {
			foreign = append(foreign, fmt.Errorf("%q is no key of an answer", key))
			continue
		}
		names[rolelease.MarkName{Owner: parsed.Owner, Session: parsed.Session}] = true
	}
	all := slices.SortedFunc(maps.Keys(names), func(a, b rolelease.MarkName) int {
		return strings.Compare(a.Owner+"."+a.Session, b.Owner+"."+b.Session)
	})
	of := map[string][]markedRole{}
	for _, r := range roles {
		of[r.holder.Session] = append(of[r.holder.Session], r)
		whole = whole && (r.read || r.holder.Session != "")
	}
	for _, lease := range held {
		if h := lease.Holder; h != nil && names[markOf(*h)] && marks[markOf(*h)].Stands == rolelease.Unknown {
			of[h.Session] = append(of[h.Session], markedRole{role: lease.Role, holder: *h})
		}
	}
	return errors.Join(errors.Join(foreign...), e.each(ctx, len(all), func(i int) error {
		name, over := all[i], over[all[i]]
		if !whole {
			over = 0
		}
		if err := e.answerMark(ctx, name, marks[name], over, e.lookInto(of[name.Session]...)); err != nil {
			return fmt.Errorf("answer the mark of session %s: %w", name.Session, err)
		}
		return nil
	}))
}

func (e *Engine) lookInto(roles ...markedRole) lookForMail {
	return func(ctx context.Context) ([]rolelease.MarkedRole, error) {
		seen, failed := make([]rolelease.MarkedRole, len(roles)), make([]error, len(roles))
		var group errgroup.Group
		group.SetLimit(passAtOnce)
		for i, r := range roles {
			group.Go(func() error {
				seen[i] = rolelease.MarkedRole{Owner: r.holder.Owner, Kept: r.mark == rolelease.Yes}
				seen[i].Waits, seen[i].Since, failed[i] = e.waitsAt(ctx, r)
				return nil
			})
		}
		_ = group.Wait()
		return seen, errors.Join(failed...)
	}
}

func (e *Engine) waitsAt(ctx context.Context, r markedRole) (rolelease.Answer, time.Time, error) {
	box, err := e.mailboxOf(ctx, r.role)
	if err != nil {
		return rolelease.Unknown, time.Time{}, err
	}
	mail, err := unread(box)
	if err != nil {
		return rolelease.Unknown, time.Time{}, err
	}
	waits, since := rolelease.Waiting(r.holder, mail, e.public(ctx))
	if waits == rolelease.No && box.Unreadable > 0 {
		waits = rolelease.Unknown
	}
	return waits, since, nil
}

func (e *Engine) answerClaim(ctx context.Context, group Group, role rolelease.Role, by rolelease.Caller) error {
	if by.Owner == "" {
		return nil
	}
	name := rolelease.MarkName{Owner: by.Owner, Session: by.Session}
	mark := e.mark(ctx, name)
	if mark.Stands == rolelease.No {
		return nil
	}
	marked, err := e.tidyKey(ctx, group, role)
	if err != nil {
		return fmt.Errorf("the key of a suspended role: %w", err)
	}
	if markOf(marked.holder) != name {
		return nil
	}
	if mark.Stands == rolelease.Yes && marked.mark != rolelease.Yes {
		return errMarkUnread
	}
	if marked.mark == rolelease.Unknown && !marked.keyed {
		if err := e.mayBeFrozen(ctx, name); err != nil {
			return err
		}
	}
	if err := e.answerMark(ctx, name, mark, 0, e.lookInto(marked)); err != nil {
		e.logger.WarnContext(ctx, "the answer to a suspend mark waits for the next pass", "role", role.Key(), "session", by.Session, "error", err)
	}
	return nil
}

func (e *Engine) answerSend(ctx context.Context, f rolelease.Facts, stored rolelease.Unread) error {
	holder := f.Named()
	if holder == nil || f.Mark.Stands == rolelease.No {
		return nil
	}
	if waits, _ := rolelease.Waiting(*holder, []rolelease.Unread{stored}, e.public(ctx)); waits != rolelease.Yes {
		return nil
	}
	if c, err := e.mail.Find(ctx, rolemailbox.Name(f.Lease.Role.Mailbox()), rolemailbox.ID(stored.ID)); err == nil {
		stored.First = c.First
	}
	return e.answerMark(ctx, markOf(*holder), f.Mark, 0, func(context.Context) ([]rolelease.MarkedRole, error) {
		return []rolelease.MarkedRole{{Owner: holder.Owner, Waits: rolelease.Yes, Since: stored.First}}, nil
	})
}

func (e *Engine) mayBeFrozen(ctx context.Context, name rolelease.MarkName) error {
	key, err := native.RolesKey(name.Owner, name.Session)
	if err != nil {
		return err
	}
	given, _, err := e.answer(ctx, key)
	if err == nil && given != nil && given.State == native.AnswerStateNone {
		err = errMarkUnread
	}
	return err
}
