package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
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

// told is what the owner of a mark can go by after an act: answered says that an answer to a mark stands, and mayFreeze
// that it can be "nothing waits".
type told struct{ answered, mayFreeze bool }

var errMarkUnread = errors.New("the suspend mark cannot be read again")

type lookForMail = func(ctx context.Context) ([]rolelease.MarkedRole, error)

func (e *Engine) answerMark(ctx context.Context, name rolelease.MarkName, mark rolelease.Mark, by answering, look lookForMail) (told, error) {
	groups, asked, clockOK, err := e.groups.read(ctx)
	if err != nil {
		return told{mayFreeze: true}, err
	}
	if !clockOK {
		return told{mayFreeze: true}, errClock
	}
	ctx, end := context.WithTimeout(ctx, actLimit-e.now().Sub(asked))
	defer end()
	key, err := native.RolesKey(name.Owner, name.Session)
	if err != nil {
		return told{mayFreeze: true}, err
	}
	in := rolelease.AnswerInput{
		Owner: name.Owner, Mark: mark, Fresh: by.call, Served: groups.stay(),
		LeasesLostAt: rolelease.Latest(groups.Small.LeasesLostAt, groups.Rest.LeasesLostAt), RestoredAt: rolelease.Latest(groups.Small.RestoredAt, groups.Rest.RestoredAt),
	}
	for range writeTries {
		var unread error
		given, revision, bad := e.answer(ctx, key)
		in.Given, in.Undecodable = given, errors.As(bad, new(undecodable))
		if bad != nil && !in.Undecodable {
			return told{mayFreeze: true}, bad
		}
		if !by.noMarks && (in.Given == nil || in.Mark.Stands != rolelease.Yes || in.Given.ID != in.Mark.ID) {
			in.Mark = e.mark(ctx, name)
			in.Whole = by.over != 0 && by.over == revision && in.Mark.ID == mark.ID
		}
		if in.Mark.Stands != rolelease.No || in.Given != nil && !in.Mark.Ends(in.Given.ID) {
			in.Roles, unread = look(ctx)
		}
		if mark.Stands != rolelease.Unknown && in.Mark.Stands == rolelease.Unknown {
			unread = errors.Join(unread, errMarkUnread)
		}
		in.Now = e.now()
		landed, stands := true, in.Given
		next, do := rolelease.AnswerMark(in)
		if in.Undecodable && do == rolelease.Keep {
			return told{answered: given != nil, mayFreeze: true}, errors.Join(bad, unread)
		}
		switch do {
		case rolelease.Write:
			stands = &next
			landed, err = e.writeAnswer(ctx, key, next, revision)
		case rolelease.Delete:
			stands = nil
			landed, err = e.stores.Links.Delete(ctx, key, revision)
		}
		if err != nil {
			return told{mayFreeze: true}, errors.Join(err, unread)
		}
		if landed {
			if in.Undecodable && given == nil {
				e.logger.ErrorContext(ctx, "an answer to a suspend mark named no mark, and the key goes by the mark", "owner", name.Owner, "session", name.Session, "error", bad)
				e.signals.Foreign()
			}
			return told{
				answered:  stands != nil && stands.ID != rolelease.NoMark,
				mayFreeze: stands != nil && stands.State == native.AnswerStateNone,
			}, unread
		}
	}
	return told{mayFreeze: true}, errContended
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

// noteAnswers notes that each suspend mark has its answer in the store of the links that is called links. That name and
// groups were read before the marks. A store that was made since then lacks the answer to a mark that came after them
// and that another replica answered in the lost one.
func (e *Engine) noteAnswers(ctx context.Context, groups Groups, links string) error {
	now, known := groups.answeredIn(links)
	if !known {
		return nil
	}
	noted, revision, err := e.answered(ctx)
	if err != nil || noted != nil && noted.Is(now) {
		return err
	}
	value, err := rolelease.EncodeAnswered(now)
	if err == nil {
		_, err = e.stores.Links.Write(ctx, rolelease.AnsweredKey, value, revision)
	}
	if err != nil {
		return fmt.Errorf("note that each suspend mark has its answer: %w", err)
	}
	return nil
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
		if _, revisions[i], err = e.answer(ctx, key); err == nil && revisions[i] == 0 {
			err = fmt.Errorf("the suspend mark of session %s has no answer", names[i].Session)
		}
		return err
	})
	over := map[rolelease.MarkName]uint64{}
	for i, name := range names {
		over[name] = revisions[i]
	}
	return over, err
}

func (e *Engine) passAnswers(ctx context.Context, answers answerNames, marks map[rolelease.MarkName]rolelease.Mark, over map[rolelease.MarkName]uint64, held []rolelease.Lease, roles []markedRole, whole bool) (unmarked int, err error) {
	names := maps.Clone(answers.of)
	for name, mark := range marks {
		if mark.Stands == rolelease.Yes {
			names[name] = true
		}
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
	var missing atomic.Int64
	err = e.each(ctx, len(all), func(i int) error {
		name, by := all[i], answering{noMarks: marks == nil}
		if whole {
			by.over = over[name]
		}
		heard, err := e.answerMark(ctx, name, marks[name], by, e.lookInto(of[name.Session]...))
		if mark, listed := marks[name]; heard.answered && (!listed || mark.Stands == rolelease.No) {
			missing.Add(1)
		}
		if err != nil {
			return fmt.Errorf("answer the mark of session %s: %w", name.Session, err)
		}
		return nil
	})
	return int(missing.Load()), err
}

// answerNames is the marks that have an answer, as far as the list says. all is false if some can be missing.
type answerNames struct {
	of  map[rolelease.MarkName]bool
	all bool
}

func (e *Engine) answerNames(ctx context.Context) (answerNames, error) {
	keys, err := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.AnswerKeys) })
	if err != nil {
		err = fmt.Errorf("list the answers to the suspend marks: %w", err)
	}
	names := map[rolelease.MarkName]bool{}
	for _, key := range keys {
		if name, ok := native.ParseMarkKey(key); ok {
			names[rolelease.MarkName{Owner: name.Owner, Session: name.Session}] = true
		} else {
			err = errors.Join(err, fmt.Errorf("%q is no key of an answer", key))
		}
	}
	return answerNames{names, err == nil}, err
}

// answerBeside is the answer to a mark of the session that lasts beside mark, none if mark ends it.
func (e *Engine) answerBeside(ctx context.Context, name rolelease.MarkName, mark rolelease.Mark) (*native.Answer, error) {
	key, err := native.RolesKey(name.Owner, name.Session)
	if err != nil {
		return nil, err
	}
	answer, _, err := e.answer(ctx, key)
	if answer != nil && mark.Ends(answer.ID) {
		return nil, nil
	}
	return answer, err
}

// mayStillSleep says whether an answer stands whose mark this one does not end, and yes beside an error: nobody knows
// then.
func (e *Engine) mayStillSleep(ctx context.Context, h rolelease.Holder, mark rolelease.Mark) (bool, error) {
	answer, err := e.answerBeside(ctx, markOf(h), mark)
	return err != nil || answer != nil && answer.ID != rolelease.NoMark, err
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
	heard, err := e.answerMark(ctx, name, mark, answering{call: true}, e.lookInto(marked))
	if !marked.kept && (heard.mayFreeze || mark.Stands == rolelease.Yes) {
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
