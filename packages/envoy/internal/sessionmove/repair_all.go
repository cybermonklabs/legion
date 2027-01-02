package sessionmove

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RepairAll is one call of the operator for every session that has a record of a move, a list in the log or a changed
// path. While the sign-in service is in the mode after a restore it gives each of them its path again, and else it
// repairs each record that needs it. Served and OldPathEnded count as in a Repair, and Check writes nothing. Without
// names the sessions that the operator has set aside.
type RepairAll struct {
	Served       Roles
	OldPathEnded bool
	Check        bool
	Without      []string
}

const (
	readsAtOnce    = 64
	repairsAtOnce  = 256
	signInsAtOnce  = 2
	requestsLast   = 10 * time.Second
	idsOfAPath     = 4
	nobodysSession = "ses_envoy_admin_repair_all"
)

type everyone struct {
	Mover
	RepairAll
	id       string
	progress sync.Mutex
	answered atomic.Int64
	silent   atomic.Bool
	sessions []*oneOfAll
}

type oneOfAll struct {
	session string
	entry   Entry
	last    *ListEntry
	unread  *Reason
	path    Path
	choice  pathChoice
	left    string
	repair  *run
	result  Result
}

type stopped struct{ Reason }

func (s stopped) Error() string { return s.words() }

// RepairAll does one call for every session. It ends with ExitOpen where the same command has to run again, which it
// has to after each run that gave the paths.
func (m Mover) RepairAll(ctx context.Context, c RepairAll) Result {
	a := &everyone{Mover: m, RepairAll: c, id: m.NewID()}
	isRestoring, why := m.readsTheMode(ctx)
	if why != nil {
		return a.stops(ctx, *why)
	}
	if isRestoring {
		a.say("found", "the sign-in service lets nobody in, as after a restore. This run gives the sessions their paths, and no record is repaired yet")
		return a.givePaths(ctx)
	}
	a.say("found", "sessions may sign in. This run sets no path, and repairs the records")
	return a.repairRecords(ctx)
}

func (a *everyone) say(label, text string) { (&run{Mover: a.Mover}).say(label, text) }

func (m Mover) readsTheMode(ctx context.Context) (isRestoring bool, why *Reason) {
	_, operators := m.Operator.Read(ctx, nobodysSession)
	_, own := m.SignIn.Read(ctx, nobodysSession)
	switch {
	case operators == nil && own == nil:
		return false, nil
	case operators == nil && isTryAgain(own):
		return true, nil
	}
	return false, &Reason{"sign_in_unclear", fmt.Sprintf("the operator's read of a path got %s, and this command's own %s. Sessions may sign in where both get an answer, and nobody may where the operator alone gets one", answerWords(operators), answerWords(own))}
}

func isTryAgain(err error) bool {
	var unanswered *Unanswered
	return errors.As(err, &unanswered) && unanswered.Code == TryAgain
}

func answerWords(err error) string {
	if err == nil {
		return "an answer"
	}
	return fmt.Sprintf("none (%v)", err)
}

func (a *everyone) runOf(session string) *run {
	m := a.Mover
	m.Progress = &linesOf{a: a, session: session, to: a.Progress}
	return &run{Mover: m, Command: Command{Session: session}, id: a.id}
}

type linesOf struct {
	a       *everyone
	session string
	to      io.Writer
}

func (l *linesOf) Write(line []byte) (int, error) {
	l.a.progress.Lock()
	defer l.a.progress.Unlock()
	if _, err := fmt.Fprintf(l.to, "%s %s", printable(l.session), line); err != nil {
		return 0, err
	}
	return len(line), nil
}

func sideBySide(ctx context.Context, atOnce int, each []*oneOfAll, do func(ctx context.Context, s *oneOfAll) error) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(atOnce)
	for _, s := range each {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error { return do(ctx, s) })
	}
	return group.Wait()
}

func (a *everyone) those(is func(s *oneOfAll) bool) []*oneOfAll {
	var those []*oneOfAll
	for _, s := range a.sessions {
		if is(s) {
			those = append(those, s)
		}
	}
	return those
}

func (a *everyone) readStores(ctx context.Context, more map[string]Path) error {
	r := &run{Mover: a.Mover}
	names := slices.Collect(keysOf(more))
	for _, source := range []struct {
		whom, code string
		list       func(ctx context.Context) ([]string, error)
	}{{"the records", "record_unread", a.Records.Sessions}, {"the log", "log_unread", a.NewSide.Sessions}} {
		var listed []string
		if err := r.firstRead(ctx, source.whom, func() (err error) {
			listed, err = source.list(ctx)
			return err
		}, isRecordFault); err != nil {
			return stopped{unreadReason(source.code, source.whom+" cannot be listed: ", "", err)}
		}
		names = append(names, listed...)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if !slices.Contains(a.Without, name) {
			a.sessions = append(a.sessions, &oneOfAll{session: name, path: more[name]})
		}
	}
	return cmp.Or(sideBySide(ctx, readsAtOnce, a.sessions, a.readOne), ctx.Err())
}

func keysOf(paths map[string]Path) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for name := range paths {
			if !yield(name) {
				return
			}
		}
	}
}

func (a *everyone) readOne(ctx context.Context, s *oneOfAll) error {
	r := a.runOf(s.session)
	err := r.firstRead(ctx, "the records", func() (err error) {
		s.entry, err = a.Records.Read(ctx, s.session)
		return err
	}, isRecordFault)
	switch {
	case errors.Is(err, ErrNotReturned):
		why := recordFault(err)
		s.unread = &why
		return nil
	case err != nil:
		return stopped{recordFault(err)}
	case s.entry.later:
		s.unread = &laterRecord
		return nil
	}
	err = r.firstRead(ctx, "the log", func() (err error) {
		s.last, err = a.NewSide.LastEntry(ctx, s.session)
		return err
	}, isListFault)
	switch {
	case errors.Is(err, ErrBadList):
		s.unread = &badList
	case err != nil:
		return stopped{unreadReason("log_unread", "the log does not answer: ", "", err)}
	}
	return nil
}

func (a *everyone) changedPaths(ctx context.Context) (map[string]Path, error) {
	paths := map[string]Path{}
	for after := ""; ; {
		var page []ChangedPath
		var next string
		err := a.asks(ctx, firstReadsLast, func() (err error) {
			page, next, err = a.Operator.Changed(ctx, after)
			return err
		})
		if err != nil {
			return nil, a.stopsAt(err, "the sign-in service does not list the changed paths: ")
		}
		for _, changed := range page {
			paths[changed.Session] = changed.Path
		}
		if next == "" {
			return paths, nil
		}
		after = next
	}
}

func (a *everyone) stopsAt(err error, what string) error {
	var refused *Refused
	if errors.As(err, &refused) {
		return stopped{operatorsRefusal(refused.Code)}
	}
	return stopped{Reason{"sign_in_unread", what + err.Error()}}
}

func (a *everyone) asks(ctx context.Context, patience time.Duration, request func() error) error {
	for began := a.Clock.Now(); ; {
		err := request()
		var refused *Refused
		if err == nil || errors.As(err, &refused) {
			a.answered.Store(a.Clock.Now().UnixNano())
			return err
		}
		pause := time.Second
		var unanswered *Unanswered
		isLimit := false
		if errors.As(err, &unanswered) {
			pause = min(max(unanswered.Again, time.Second), longestRetry)
			isLimit = unanswered.Code == rateLimited
		}
		switch now := a.Clock.Now(); {
		case isLimit && now.Sub(began) < firstReadsLast:
			a.answered.Store(now.UnixNano())
		case now.Sub(began) >= patience:
			if a.answered.Load() < began.UnixNano() {
				a.silent.Store(true)
			}
			return err
		}
		if slept := a.Clock.Sleep(ctx, pause); slept != nil {
			return slept
		}
	}
}

func (a *everyone) stops(ctx context.Context, why Reason) Result {
	if ctx.Err() != nil {
		return Result{ExitOpen, "stopped. Run the same command again.\n"}
	}
	return Result{ExitOpen, "still open. Run the same command again.\n" + why.line()}
}

func (a *everyone) endsAt(ctx context.Context, err error) Result {
	var why stopped
	if errors.As(err, &why) {
		return a.stops(ctx, why.Reason)
	}
	return a.stops(ctx, Reason{"stopped", err.Error()})
}

func (a *everyone) givePaths(ctx context.Context) Result {
	if err := a.readStores(ctx, nil); err != nil {
		return a.endsAt(ctx, err)
	}
	if unread := a.those(func(s *oneOfAll) bool { return s.unread != nil }); len(unread) > 0 {
		return cannotBeRead(unread)
	}
	paths, err := a.changedPaths(ctx)
	if err != nil {
		return a.endsAt(ctx, err)
	}
	for _, s := range a.sessions {
		s.path = paths[s.session]
		s.choice = choosePath(s.session, s.path, s.entry, s.last, a.OldPathEnded)
	}
	a.say("read", fmt.Sprintf("%d sessions with a record of a move or a list", len(a.sessions)))
	if a.Check {
		return a.wouldGive()
	}
	if err := sideBySide(ctx, readsAtOnce, a.those(func(s *oneOfAll) bool { return s.choice.ask != nil }), a.give); err != nil {
		return a.endsAt(ctx, err)
	}
	if paths, err = a.changedPaths(ctx); err != nil {
		return a.endsAt(ctx, err)
	}
	looksAt := a.those(func(s *oneOfAll) bool { return s.choice.by != byNobody || hasChangedNothing(s.entry) })
	if err := sideBySide(ctx, readsAtOnce, looksAt, func(ctx context.Context, s *oneOfAll) error { return a.readBack(ctx, s, paths) }); err != nil {
		return a.endsAt(ctx, err)
	}
	aside := a.setAside(ctx)
	if ctx.Err() != nil {
		return a.stops(ctx, Reason{})
	}
	return gavePaths(looksAt, aside)
}

func hasChangedNothing(entry Entry) bool {
	record := entry.Record
	return entry.Damage == nil && record.State == native.TransferOpen && record.Step == native.TransferStepAsk && !isOwn(record.Change, record)
}

func (a *everyone) give(ctx context.Context, s *oneOfAll) error {
	ask := *s.choice.ask
	for ids := 1; ; ids++ {
		if a.silent.Load() {
			s.left = "not asked, since the sign-in service gave no answer"
			return nil
		}
		err := a.asks(ctx, requestsLast, func() error { return a.Operator.Restore(ctx, s.session, ask) })
		var refused *Refused
		switch {
		case err == nil:
			return nil
		case !errors.As(err, &refused):
			s.left = fmt.Sprintf("no answer (%v)", err)
			return ctx.Err()
		case refused.Code == "transfer_used" && ids < idsOfAPath:
			ask.TransferID = changeOfLog(fmt.Sprintf("%s\n%d", s.session, ids), ask.Place, ask.To)
		case refused.Code == "old_path_ended":
			s.choice = pathChoice{by: byOperator}
			return nil
		case refused.Code == "invalid", refused.Code == "not_operator", refused.Code == "service_ended":
			return stopped{operatorsRefusal(refused.Code)}
		default:
			s.left = refusalReason(refused.Code, ask.To).words()
			return nil
		}
	}
}

func (a *everyone) readBack(ctx context.Context, s *oneOfAll, paths map[string]Path) error {
	if s.choice.by == byOperator {
		s.left = "old_path_ended: its newest change goes to the old path, which has ended, so nobody knows what came after. Set it aside with --without"
		return nil
	}
	if s.left != "" {
		return nil
	}
	changed, isChanged := paths[s.session]
	record := s.entry.Record
	hasChanged := !hasChangedNothing(s.entry)
	isOpen := s.entry.Damage == nil && record.State == native.TransferOpen && hasChanged
	if s.path = changed; isOpen || !isChanged {
		err := a.asks(ctx, requestsLast, func() (err error) {
			s.path, err = a.Operator.Read(ctx, s.session)
			return err
		})
		if err != nil {
			s.left = fmt.Sprintf("its path was not read back (%v)", err)
			return ctx.Err()
		}
	}
	newest := s.path.newest()
	switch ask := s.choice.ask; {
	case s.choice.by == byNobody:
	case ask != nil && ask.TransferID == "":
		if s.path.Path != string(ask.To) {
			s.left = fmt.Sprintf("the sign-in service says %s, and not %s", s.path.Path, ask.To)
		}
	case newest == nil || s.path.Path == PathUnknown || isOldPath(s.path.Path) != (newest.Side == native.SideLegacy) || ask != nil && newest.Place < ask.Place:
		s.left = fmt.Sprintf("the sign-in service says %s and names %s", s.path.Path, changeWords(newest))
	}
	switch {
	case s.left != "":
	case isOpen:
		s.left = a.renew(ctx, record, s)
	case !hasChanged && isOldPath(s.path.Path) != (record.To == native.SideLegacy):
		s.left = a.giveUp(ctx, record, s)
	}
	return ctx.Err()
}

func (a *everyone) giveUp(ctx context.Context, record native.Transfer, s *oneOfAll) (left string) {
	record.Run = a.id
	if record.To == native.SideLegacy {
		record = closed(record)
	} else {
		record.Request = nil
		record = atStep(record, native.TransferStepOldSide, a.Clock.Now())
	}
	if err := a.writes(ctx, record, s.entry.Revision); err != nil {
		return fmt.Sprintf("its open move, which had changed nothing, is not given up (%v)", err)
	}
	a.runOf(s.session).say("given up", "move "+record.TransferID+", which had changed nothing")
	return ""
}

func (a *everyone) renew(ctx context.Context, record native.Transfer, s *oneOfAll) (left string) {
	newest := s.path.newest()
	isNamed := newest != nil && isOwn(record.Change, record) && newest.TransferID == record.TransferID
	if record.PathLink == s.path.Link && (!isNamed || record.Change.Link == newest.Link) {
		return ""
	}
	record.PathLink, record.Run = s.path.Link, a.id
	if record.Request != nil {
		request := *record.Request
		request.After, record.Request = s.path.Link, &request
	}
	if isNamed {
		change := *record.Change
		change.Link, change.At, record.Change = newest.Link, newest.At, &change
	}
	if err := a.writes(ctx, record, s.entry.Revision); err != nil {
		return fmt.Sprintf("the new link of its path is not in its open record (%v)", err)
	}
	return ""
}

func (a *everyone) writes(ctx context.Context, record native.Transfer, revision uint64) error {
	limited, cancel := a.Clock.WithTimeout(ctx, recordTimeout)
	defer cancel()
	stored, err := a.Records.Write(limited, record, revision)
	if err == nil && stored == 0 {
		return errors.New("another run has written the record. End it first")
	}
	return err
}

type asideOne struct {
	session  string
	unmarked error
}

func (a *everyone) setAside(ctx context.Context) []asideOne {
	aside := make([]asideOne, len(a.Without))
	for i, session := range a.Without {
		aside[i].session = session
		if a.Check {
			continue
		}
		aside[i].unmarked = a.runOf(session).firstRead(ctx, "the records", func() error {
			entry, err := a.Records.Read(ctx, session)
			if err != nil || entry.Damage == nil && entry.Record.State == native.TransferUnknown {
				return err
			}
			return a.writes(ctx, native.Transfer{State: native.TransferUnknown, SessionID: session}, entry.Revision)
		}, isRecordFault)
	}
	return aside
}

func (a *everyone) repairRecords(ctx context.Context) Result {
	paths, err := a.changedPaths(ctx)
	if err == nil {
		err = a.readStores(ctx, paths)
	}
	if err != nil {
		return a.endsAt(ctx, err)
	}
	aside := a.setAside(ctx)
	broken := a.those(func(s *oneOfAll) bool {
		verdict, against := judge(s.session, s.path, s.entry, s.last)
		return s.unread != nil || against != nil || verdict != isInOrder || isOwing(s.entry.Record, s.last, a.Clock.Now())
	})
	a.say("read", fmt.Sprintf("%d sessions, and the records of %d are not in order", len(a.sessions), len(broken)))
	running, stop := context.WithCancel(ctx)
	defer stop()
	slots := make(chan struct{}, signInsAtOnce)
	a.Operator = &limitedOperator{a.Operator, slots}
	asks := a.Mover
	asks.SignIn = &limitedSignIn{a.SignIn, slots, func() {}}
	a.SignIn = &limitedSignIn{a.SignIn, slots, func() {
		if isRestoring, _ := asks.readsTheMode(running); isRestoring {
			stop()
		}
	}}
	_ = sideBySide(running, repairsAtOnce, broken, a.repairOne)
	return a.repairedAll(broken, aside)
}

func (a *everyone) repairOne(ctx context.Context, s *oneOfAll) error {
	if s.unread != nil {
		s.result = Result{ExitRefused, "refused: " + s.unread.words() + "\n"}
		return nil
	}
	s.repair = a.runOf(s.session).repairer(Repair{Session: s.session, Served: a.Served, OldPathEnded: a.OldPathEnded, Check: a.Check})
	s.result = s.repair.repairs(ctx)
	if !a.Check {
		fmt.Fprint(s.repair.Progress, s.result.Text)
	}
	return nil
}

type limitedSignIn struct {
	SignIn
	slots    chan struct{}
	tryAgain func()
}

func (l *limitedSignIn) Read(ctx context.Context, session string) (Path, error) {
	path, err := within(ctx, l.slots, func() (Path, error) { return l.SignIn.Read(ctx, session) })
	return path, l.hears(err)
}

func (l *limitedSignIn) Change(ctx context.Context, session string, request Request) (Answer, error) {
	answer, err := within(ctx, l.slots, func() (Answer, error) { return l.SignIn.Change(ctx, session, request) })
	return answer, l.hears(err)
}

func (l *limitedSignIn) hears(err error) error {
	if isTryAgain(err) {
		l.tryAgain()
	}
	return err
}

type limitedOperator struct {
	Operator
	slots chan struct{}
}

func (l *limitedOperator) NewLink(ctx context.Context, session string, path native.Side, after string) (string, error) {
	return within(ctx, l.slots, func() (string, error) { return l.Operator.NewLink(ctx, session, path, after) })
}

func (l *limitedOperator) Read(ctx context.Context, session string) (Path, error) {
	return within(ctx, l.slots, func() (Path, error) { return l.Operator.Read(ctx, session) })
}

func within[T any](ctx context.Context, slots chan struct{}, ask func() (T, error)) (answer T, err error) {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return answer, &Unanswered{Err: ctx.Err()}
	}
	defer func() { <-slots }()
	return ask()
}

func tellsOfAGap(record native.Transfer) bool {
	if record.Change == nil || record.Change.Start == nil {
		return false
	}
	start := record.Change.Start
	return start.Reason != "" || start.TellsMore(time.Time{}, time.Time{})
}

func operatorsRefusal(code string) Reason {
	return Reason{code, cmp.Or(map[string]string{
		"not_operator": "the sign-in service does not take the token of --operator-token-file as the operator's. Give the operator's token",
		"invalid":      "the sign-in service takes no such request now, so at least one of its pods is not in the mode after a restore. Give each pod the setting first",
	}[code], refusalReason(code, native.SideNative).Text)}
}
