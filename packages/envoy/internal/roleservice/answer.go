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
	role                 rolelease.Role
	holder               rolelease.Holder
	read, standing, kept bool
}

type answering struct {
	call    bool
	noMarks bool
	over    uint64
}

var errMarkUnread = errors.New("the suspend mark cannot be read again")

type lookForMail = func(ctx context.Context) ([]rolelease.MarkedRole, error)

func (e *Engine) answerMark(ctx context.Context, name rolelease.MarkName, mark rolelease.Mark, by answering, look lookForMail) (mayFreeze bool, err error) {
	groups, asked, clockOK, err := e.groups.read(ctx)
	if err != nil {
		return true, err
	}
	if !clockOK {
		return true, errClock
	}
	ctx, end := context.WithTimeout(ctx, actLimit-e.now().Sub(asked))
	defer end()
	key, err := native.RolesKey(name.Owner, name.Session)
	if err != nil {
		return true, err
	}
	in := rolelease.AnswerInput{
		Owner: name.Owner, Mark: mark, Fresh: by.call, Served: groups.stay(),
		LeasesLostAt: rolelease.Latest(groups.Small.LeasesLostAt, groups.Rest.LeasesLostAt), RestoredAt: rolelease.Latest(groups.Small.RestoredAt, groups.Rest.RestoredAt),
	}
	for range writeTries {
		var revision uint64
		var unread error
		if in.Given, revision, err = e.answer(ctx, key); err != nil {
			return true, err
		}
		if !by.noMarks && (in.Given == nil || in.Mark.Stands != rolelease.Yes || in.Given.ID != in.Mark.ID) {
			in.Mark = e.mark(ctx, name)
			in.Whole = by.over != 0 && by.over == revision && in.Mark.ID == mark.ID
		}
		if in.Mark.Stands != rolelease.No {
			in.Roles, unread = look(ctx)
		}
		if mark.Stands == rolelease.Yes && in.Mark.Stands == rolelease.Unknown {
			unread = errors.Join(unread, errMarkUnread)
		}
		in.Now = e.now()
		landed, stands := true, in.Given
		switch next, do := rolelease.AnswerMark(in); do {
		case rolelease.Write:
			stands = &next
			landed, err = e.writeAnswer(ctx, key, next, revision)
		case rolelease.Delete:
			stands = nil
			landed, err = e.stores.Links.Delete(ctx, key, revision)
		}
		if err != nil {
			return true, errors.Join(err, unread)
		}
		if landed {
			return stands != nil && stands.State == native.AnswerStateNone, unread
		}
	}
	return true, errContended
}

func (g Groups) stay() bool {
	return g.Small.Side == SideService && g.Small.StartedAt.IsZero() && g.Rest.Side == SideService && g.Rest.StartedAt.IsZero()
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

type marksAnswered = func(ctx context.Context, marks map[rolelease.MarkName]rolelease.Mark) (map[rolelease.MarkName]uint64, error)

// answersNoted is answersOver for marks of which none is missing, and notes afterwards that each of them has its
// answer. What the note names is read before the answers are written, so it never names a store that was made
// while they were. groups was read earlier still. A mark whose answer has no revision has no answer, whatever the
// error was, and holds back the note; an error at the mail or at a lease does not.
func (e *Engine) answersNoted(groups Groups) marksAnswered {
	return func(ctx context.Context, marks map[rolelease.MarkName]rolelease.Mark) (map[rolelease.MarkName]uint64, error) {
		store, storeErr := e.stores.Links.Identity(ctx)
		noted, revision, notedErr := e.answered(ctx)
		over, err := e.answersOver(ctx, marks)
		err = errors.Join(err, storeErr, notedErr)
		now, known := groups.answeredIn(store)
		if storeErr != nil || notedErr != nil || !known || noted != nil && noted.Is(now) || slices.Contains(slices.Collect(maps.Values(over)), 0) {
			return over, err
		}
		value, noteErr := rolelease.EncodeAnswered(now)
		if noteErr == nil {
			_, noteErr = e.stores.Links.Write(ctx, rolelease.AnsweredKey, value, revision)
		}
		if noteErr != nil {
			err = errors.Join(err, fmt.Errorf("note that each suspend mark has its answer: %w", noteErr))
		}
		return over, err
	}
}

// answeredIn is the note that counts for the store of the links with this identity. Without both records nobody
// knows of the last restore.
func (g Groups) answeredIn(store string) (note rolelease.Answered, known bool) {
	return rolelease.Answered{Store: store, RestoredAt: rolelease.Latest(g.Small.RestoredAt, g.Rest.RestoredAt)},
		g.Small.Side != SideMissing && g.Rest.Side != SideMissing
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
	keys, listErr := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.AnswerKeys) })
	if listErr != nil {
		listErr = fmt.Errorf("list the answers to the suspend marks: %w", listErr)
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
	of, known := map[string][]markedRole{}, map[rolelease.Role]bool{}
	for _, r := range roles {
		r.kept = r.standing
		of[r.holder.Session] = append(of[r.holder.Session], r)
		known[r.role] = r.read || r.holder.Session != ""
		whole = whole && known[r.role]
	}
	for _, lease := range held {
		if h := lease.Holder; h != nil && !known[lease.Role] {
			of[h.Session] = append(of[h.Session], markedRole{role: lease.Role, holder: *h})
		}
	}
	return errors.Join(listErr, errors.Join(foreign...), e.each(ctx, len(all), func(i int) error {
		name, by := all[i], answering{noMarks: marks == nil}
		if whole {
			by.over = over[name]
		}
		if _, err := e.answerMark(ctx, name, marks[name], by, e.lookInto(of[name.Session]...)); err != nil {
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
				seen[i] = rolelease.MarkedRole{Owner: r.holder.Owner, Kept: r.kept}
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
	mayFreeze, err := e.answerMark(ctx, name, mark, answering{call: true}, e.lookInto(marked))
	if !marked.kept && (mayFreeze || mark.Stands == rolelease.Yes) {
		return errors.Join(errMarkUnread, err)
	}
	if err != nil {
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
	_, err := e.answerMark(ctx, markOf(*holder), f.Mark, answering{call: true}, func(context.Context) ([]rolelease.MarkedRole, error) {
		return []rolelease.MarkedRole{{Owner: holder.Owner, Kept: true, Waits: rolelease.Yes, Since: stored.First}}, nil
	})
	return err
}
