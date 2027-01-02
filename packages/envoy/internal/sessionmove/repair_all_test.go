package sessionmove_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	givesPaths = "10:02:11Z found    the sign-in service lets nobody in, as after a restore. This run gives the sessions their paths, and no record is repaired yet\n"
	noneLeft   = "Now let sessions sign in, and then run the same command again: it repairs the records.\n"
)

type stack struct {
	t     testing.TB
	clock *ownTime
	each  map[string]*nativeSide
	log   *nativeSide
	logMu sync.Mutex

	mu          sync.Mutex
	restoring   bool
	progress    strings.Builder
	silent      map[string]error
	refuses     string
	operatorErr error
	restores    []string
	onRestore   func(count int)
	onRead      func()
	onList      func()
	busy, most  atomic.Int64
	answersTake time.Duration
	ids         int
}

func newStack(t testing.TB, each map[string]*nativeSide) *stack {
	s := &stack{t: t, clock: newWorld(t).clock, each: each, log: onNative(t), silent: map[string]error{}}
	for _, n := range each {
		n.world.clock = s.clock
		if n.raw != nil && n.record().State == native.TransferOpen {
			s.log = n
		}
	}
	s.log.world.clock = s.clock
	return s
}

func (s *stack) restored() {
	s.restoring = true
	for _, n := range s.each {
		n.Path, n.Link, n.Changes, n.OldLogins = sessionmove.PathNone, "", nil, 0
	}
}

func (s *stack) of(id string) *nativeSide {
	n := s.each[id]
	if n == nil {
		s.t.Errorf("nobody knows the session %s", id)
	}
	return n
}

func (s *stack) names(has func(n *nativeSide) bool) []string {
	var names []string
	for name, n := range s.each {
		if has(n) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

type stackRecords struct {
	*stack
	sessionmove.Records
}

func (r stackRecords) Sessions(context.Context) ([]string, error) {
	return r.names(func(n *nativeSide) bool { return n.raw != nil || n.unreadable != nil }), nil
}

func (r stackRecords) Read(ctx context.Context, id string) (sessionmove.Entry, error) {
	n := r.of(id)
	entry, err := records{world: n.world}.Read(ctx, session)
	if entry.Record.SessionID != "" {
		entry.Record.SessionID = id
	}
	return entry, err
}

func (r stackRecords) Write(ctx context.Context, record native.Transfer, revision uint64) (uint64, error) {
	n := r.of(record.SessionID)
	record.SessionID = session
	return records{world: n.world}.Write(ctx, record, revision)
}

func (r stackRecords) Writable(ctx context.Context, id string) error {
	return records{world: r.of(id).world}.Writable(ctx, session)
}

type stackOldSide struct{ *stack }

func (o stackOldSide) Look(ctx context.Context, id string) (sessionmove.OldState, error) {
	return oldSide{o.of(id).world}.Look(ctx, session)
}

func (o stackOldSide) Gone(ctx context.Context, id string) (bool, error) {
	return oldSide{o.of(id).world}.Gone(ctx, session)
}

func (o stackOldSide) CanName(id string) bool { return oldSide{o.of(id).world}.CanName(session) }

func (o stackOldSide) Brings(id, topic string) bool {
	return oldSide{o.of(id).world}.Brings(session, topic)
}

type stackNewSide struct {
	*stack
	*nativeSide
}

func (n stackNewSide) Sessions(context.Context) ([]string, error) {
	if n.onList != nil {
		n.onList()
	}
	return n.names(func(n *nativeSide) bool { return len(n.entries) > 0 }), nil
}

func (n stackNewSide) Log(ctx context.Context) (sessionmove.LogState, error) {
	n.logMu.Lock()
	defer n.logMu.Unlock()
	return n.nativeSide.Log(ctx)
}

func (n stackNewSide) NextMessage(ctx context.Context, after uint64) (*sessionmove.LogMessage, error) {
	n.logMu.Lock()
	defer n.logMu.Unlock()
	return n.nativeSide.NextMessage(ctx, after)
}

func (n stackNewSide) LastEntry(_ context.Context, id string) (*sessionmove.ListEntry, error) {
	side := n.of(id)
	return side.last(), side.logErr
}

func (n stackNewSide) Entries(ctx context.Context, id string) (sessionmove.ListEntries, error) {
	return n.of(id).Entries(ctx, session)
}

func (n stackNewSide) Places(ctx context.Context, id string) (sessionmove.Places, error) {
	return n.of(id).Places(ctx, session)
}

func (n stackNewSide) Mark(ctx context.Context, id string) (*sessionmove.Mark, error) {
	return n.of(id).Mark(ctx, session)
}

func (n stackNewSide) Newest(ctx context.Context, id string) (*sessionmove.NewestCopy, error) {
	return n.of(id).Newest(ctx, session)
}

func (n stackNewSide) Session(ctx context.Context, id string) (*sessionmove.SessionRecord, error) {
	return n.of(id).Session(ctx, session)
}

func (n stackNewSide) Subagents(ctx context.Context, id string, after uint64) ([]string, error) {
	return n.of(id).Subagents(ctx, session, after)
}

func (n stackNewSide) MoveEnd(ctx context.Context, id string, request native.MoveEndRequest) (native.MoveEndResult, error) {
	return n.of(id).MoveEnd(ctx, session, request)
}

type stackSignIn struct{ *stack }

func (s *stack) isAsked() func() {
	now := s.busy.Add(1)
	for most := s.most.Load(); now > most && !s.most.CompareAndSwap(most, now); most = s.most.Load() {
	}
	time.Sleep(s.answersTake)
	return func() { s.busy.Add(-1) }
}

func (s stackSignIn) Read(ctx context.Context, id string) (sessionmove.Path, error) {
	defer s.isAsked()()
	if s.onRead != nil {
		s.onRead()
	}
	s.mu.Lock()
	restoring := s.restoring
	s.mu.Unlock()
	if restoring {
		return sessionmove.Path{}, &sessionmove.Unanswered{Code: sessionmove.TryAgain, Closed: true, Err: errors.New("it answered try_again")}
	}
	if n := s.each[id]; n != nil {
		return n.Read(ctx, session)
	}
	return sessionmove.Path{Path: sessionmove.PathNone}, nil
}

func (s stackSignIn) Change(ctx context.Context, id string, request sessionmove.Request) (sessionmove.Answer, error) {
	defer s.isAsked()()
	return s.of(id).Change(ctx, session, request)
}

type stackOperator struct{ *stack }

func (o stackOperator) Read(_ context.Context, id string) (sessionmove.Path, error) {
	defer o.isAsked()()
	o.mu.Lock()
	defer o.mu.Unlock()
	if n := o.each[id]; n != nil && o.operatorErr == nil {
		return n.State()
	}
	return sessionmove.Path{Path: sessionmove.PathNone}, o.operatorErr
}

func (o stackOperator) NewLink(ctx context.Context, id string, path native.Side, after string) (string, error) {
	defer o.isAsked()()
	return operator{world: o.of(id).world}.NewLink(ctx, session, path, after)
}

func (o stackOperator) Restore(_ context.Context, id string, request sessionmove.Restore) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.restores = append(o.restores, fmt.Sprintf("%s %s %d", id, request.To, request.Place))
	if o.onRestore != nil {
		o.onRestore(len(o.restores))
	}
	switch {
	case o.refuses != "":
		return &sessionmove.Refused{Code: o.refuses}
	case !o.restoring:
		return &sessionmove.Refused{Code: "invalid"}
	case o.silent[id] != nil:
		return o.silent[id]
	}
	return o.of(id).Restore(request)
}

func (o stackOperator) Changed(_ context.Context, after string) (page []sessionmove.ChangedPath, next string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	const size = 2
	for _, name := range o.names(func(n *nativeSide) bool { return len(n.Changes) > 0 }) {
		if name <= after {
			continue
		}
		if len(page) == size {
			return page, page[size-1].Session, nil
		}
		path, err := o.each[name].State()
		if err != nil {
			return nil, "", err
		}
		page = append(page, sessionmove.ChangedPath{Session: name, Path: sessionmove.Path{Path: path.Path, Changes: path.Changes[len(path.Changes)-1:]}})
	}
	return page, "", nil
}

func (s *stack) newID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids++
	return fmt.Sprintf("%032x", s.ids)
}

func (s *stack) repairs(ctx context.Context, command sessionmove.RepairAll) output {
	s.progress.Reset()
	return output{Result: sessionmove.Mover{
		Records: stackRecords{stack: s}, OldSide: stackOldSide{s}, NewSide: stackNewSide{s, s.log}, SignIn: stackSignIn{s}, Operator: stackOperator{s},
		Clock: s.clock, NewID: s.newID, Progress: &s.progress,
	}.RepairAll(ctx, command), progress: s.progress.String()}
}

func (s *stack) requireServed(want map[string]string) {
	s.t.Helper()
	for id, wanted := range want {
		n := s.each[id]
		record, place := n.record(), uint64(0)
		if record.Change != nil {
			place = record.Change.Place
		}
		if got := fmt.Sprintf("%s %s %d", n.Path, record.State, place); got != wanted {
			s.t.Errorf("%s has %q, want %q: %s", id, got, wanted, n.raw)
		}
	}
}

func openBack(t testing.TB) *nativeSide {
	whole := onNative(t)
	whole.run(context.Background(), toLegacy)
	n := onNative(t)
	n.cutAt, n.mode = slices.Index(whole.trace, "write the record at logins")+1, diesAfter
	if out := n.run(context.Background(), toLegacy); !out.died || n.Path != "legacy" {
		t.Fatalf("the way back was not stopped after its request: %s%s", out.progress, out.Text)
	}
	n.cutAt = 0
	return n
}

func tableOfSessions(t testing.TB) map[string]*nativeSide {
	return map[string]*nativeSide{
		"ses_by_record": onNative(t), "ses_back_by_record": closedBack(t), "ses_by_log": damaged(wentBackBefore, endedList)(t),
		"ses_by_list": damaged(begunOnNative)(t), "ses_never": closedNever(t), "ses_open_back": openBack(t),
	}
}

func closedNever(t testing.TB) *nativeSide {
	n := neverMoved(t)
	n.store(native.Transfer{State: native.TransferClosed, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: morning.Add(-time.Hour), Run: otherMove, Log: n.world.log, Kept: true})
	return n
}

func closedBack(t testing.TB) *nativeSide {
	n := wentBackBefore(t)
	endedList(n)
	change := n.Changes[1]
	n.store(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: wayBack, To: native.SideLegacy, OpenedAt: change.At, Run: wayBack, Log: n.world.log,
		Change: &native.TransferChange{
			TransferID: wayBack, Place: 2, Link: change.Link, At: change.At, Side: native.SideLegacy,
			Start: &native.TransferStart{Seq: stayStart, Source: native.StartSourceNewSide, Log: n.world.log, Topics: []string{taken}},
		},
	})
	n.consumer, n.stay, n.comesAfter = true, 2, 0
	return n
}

func TestEverySessionGetsItsPathAndNumberBack(t *testing.T) {
	t.Parallel()
	s := newStack(t, tableOfSessions(t))
	s.restored()
	raw := map[string]string{}
	for id, n := range s.each {
		raw[id] = string(n.raw)
	}
	out := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
	requireText(t, "the dry run", out.Text, `would set 5 sessions while nobody may sign in. Nothing was written.
     1 to native, by the record
     2 to legacy, by the record
     1 to legacy, by the log
     1 to native, by a list that has not ended by a move
  every other session gets the old path when it comes back
`)
	if out.Code != sessionmove.ExitDone || len(s.restores) != 0 {
		t.Errorf("the dry run ended with %d after %d requests", out.Code, len(s.restores))
	}
	link := s.each["ses_open_back"].record().PathLink
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run while nobody may sign in", out.Text, "set and read back: 5 of 5. None left.\n"+noneLeft)
	if out.Code != sessionmove.ExitOpen || !strings.HasPrefix(out.progress, givesPaths) {
		t.Errorf("it ended with %d and\n%s", out.Code, out.progress)
	}
	for id, n := range s.each {
		if string(n.raw) != raw[id] != (id == "ses_open_back") {
			t.Errorf("the record of %s is %s, and was %s", id, n.raw, raw[id])
		}
	}
	if open := s.each["ses_open_back"]; open.record().PathLink != open.Link || open.Link == link || open.record().Change.Link != open.Link {
		t.Errorf("the open record has the link %s, and the path %s", open.record().PathLink, open.Link)
	}
	slices.Sort(s.restores)
	if want := []string{"ses_back_by_record legacy 2", "ses_by_list native 0", "ses_by_log legacy 2", "ses_by_record native 1", "ses_open_back legacy 2"}; !slices.Equal(s.restores, want) {
		t.Errorf("the requests were %q, want %q", s.restores, want)
	}
	s.restores = nil
	if out = s.repairs(context.Background(), sessionmove.RepairAll{}); out.Code != sessionmove.ExitOpen || len(s.restores) != 1 || s.restores[0] != "ses_by_list native 0" {
		t.Errorf("the same command again ended with %d after the requests %q", out.Code, s.restores)
	}

	s.restoring = false
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run once sessions may sign in", out.Text, "repaired: 3 records, and 1 agent is told of a gap. Nothing is left.\n")
	if out.Code != sessionmove.ExitDone {
		t.Errorf("it ended with %d:\n%s", out.Code, out.progress)
	}
	s.requireServed(map[string]string{
		"ses_by_record": "native closed 1", "ses_back_by_record": "legacy closed 2", "ses_by_log": "legacy closed 2",
		"ses_by_list": "native closed 0", "ses_never": "none closed 0", "ses_open_back": "legacy closed 2",
	})
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the last run again", out.Text, "repaired: 0 records. Nothing is left.\n")
}

func TestAnOlderDatabaseKeepsWhatIsAsNew(t *testing.T) {
	t.Parallel()
	s := newStack(t, map[string]*nativeSide{"ses_as_new": onNative(t), "ses_behind": closedBack(t)})
	s.restored()
	s.each["ses_as_new"].Move(otherMove, native.SideNative)
	s.each["ses_behind"].Move(otherMove, native.SideNative)
	link := s.each["ses_as_new"].Link
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "set and read back: 2 of 2. None left.\n"+noneLeft)
	if want := []string{"ses_behind legacy 2"}; !slices.Equal(s.restores, want) || s.each["ses_as_new"].Link != link {
		t.Errorf("the requests were %q, want %q", s.restores, want)
	}
}

func TestOneSessionThatCannotBeReadSetsNoPath(t *testing.T) {
	t.Parallel()
	each := tableOfSessions(t)
	later, listed, lost := onNative(t), onNative(t), onNative(t)
	later.damage(`{"v": 9}`)
	listed.logErr = fmt.Errorf("%w: entry 7", sessionmove.ErrBadList)
	lost.unreadable = sessionmove.ErrNotReturned
	each["ses_later"], each["ses_listed"], each["ses_lost"] = later, listed, lost
	s := newStack(t, each)
	s.restored()
	for _, check := range []bool{true, false} {
		out := s.repairs(context.Background(), sessionmove.RepairAll{Check: check})
		requireText(t, "the run", out.Text, `refused: 3 sessions cannot be read, and a wrong path could lose mail. No path was set.
  ses_later `+laterVersion+`
  ses_listed list_damaged: an entry of the session's list in the log cannot be read. Use the newest version of this command, or recover the log
  ses_lost record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first
Use the newest version of this command, recover the store or the log, or set a session aside with --without.
`)
		if out.Code != sessionmove.ExitRefused || len(s.restores) != 0 {
			t.Errorf("it ended with %d after the requests %q", out.Code, s.restores)
		}
	}
	aside := sessionmove.RepairAll{Without: []string{"ses_later", "ses_listed", "ses_lost"}}
	const ends = ". End its agent, and give the agent a new session\n"
	lines := "  set aside ses_later" + ends + "  set aside ses_listed" + ends
	out := s.repairs(context.Background(), aside)
	requireText(t, "the run without them", out.Text, "set and read back: 5 of 5. None left.\n"+lines+
		"  set aside ses_lost (its record could not be written: the store lists the record and does not return it)"+ends+noneLeft)
	if out.Code != sessionmove.ExitOpen || later.record().State != native.TransferUnknown || listed.record().State != native.TransferUnknown || later.Path != sessionmove.PathNone {
		t.Errorf("it ended with %d, and the records set aside are %s and %s", out.Code, later.raw, listed.raw)
	}
	s.restoring = false
	out = s.repairs(context.Background(), aside)
	requireText(t, "the last run", out.Text, "repaired: 3 records, and 1 agent is told of a gap. Nothing is left.\n"+lines+
		"  set aside ses_lost (its record could not be written: the store lists the record and does not return it)"+ends)
	if out.Code != sessionmove.ExitDone {
		t.Errorf("the last run ended with %d", out.Code)
	}
}

func TestARequestWithoutAnAnswerLeavesTheSessionForTheSameCommand(t *testing.T) {
	t.Parallel()
	s := newStack(t, tableOfSessions(t))
	s.restored()
	s.silent["ses_by_record"] = &sessionmove.Unanswered{Code: "unavailable", Closed: true, Err: errors.New("it answered unavailable")}
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "set and read back: 4 of 5. Left: 1. Run the same command again.\n  left ses_by_record: no answer (it answered unavailable)\n")
	if out.Code != sessionmove.ExitOpen {
		t.Errorf("it ended with %d", out.Code)
	}
	delete(s.silent, "ses_by_record")
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the same command again", out.Text, "set and read back: 5 of 5. None left.\n"+noneLeft)
}

func TestAnIdOfAnotherChangeGivesWayToANewOneWithTheSameNumber(t *testing.T) {
	t.Parallel()
	s := newStack(t, map[string]*nativeSide{"ses_by_record": onNative(t)})
	s.restored()
	n := s.each["ses_by_record"]
	n.UseUp(otherMove)
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "set and read back: 1 of 1. None left.\n"+noneLeft)
	if len(n.Changes) != 1 || n.Changes[0].TransferID == otherMove || n.Changes[0].Place != 1 {
		t.Errorf("the sign-in service has the changes %+v", n.Changes)
	}
	s.restoring = false
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the last run", out.Text, "repaired: 1 record. Nothing is left.\n")
	if change := n.record().Change; change.TransferID != n.Changes[0].TransferID || change.Place != 1 {
		t.Errorf("the record has the change %+v", change)
	}
}

func TestARunForAllStopsWhereItsAnswersDoNotFit(t *testing.T) {
	t.Parallel()
	const open = "still open. Run the same command again.\n"
	for name, tc := range map[string]struct {
		set  func(s *stack)
		text string
	}{
		"another account asks":     {func(s *stack) { s.refuses = "not_operator" }, open + "  not_operator: the sign-in service does not take the token of --operator-token-file as the operator's. Give the operator's token\n"},
		"one pod has no such mode": {func(s *stack) { s.refuses = "invalid" }, open + "  invalid: the sign-in service takes no such request now, so at least one of its pods is not in the mode after a restore. Give each pod the setting first\n"},
		"its pod has ended":        {func(s *stack) { s.refuses = "service_ended" }, open + "  service_ended: an operator has ended this pod, or the tokens of its account up to this one. Start the same command in another pod, or with a token made since\n"},
		"the operator gets no answer": {func(s *stack) { s.operatorErr = &sessionmove.Unanswered{Err: errDown} },
			open + "  sign_in_unclear: the operator's read of a path got none (no answer), and this command's own none (it answered try_again). Sessions may sign in where both get an answer, and nobody may where the operator alone gets one\n"},
	} {
		s := newStack(t, map[string]*nativeSide{"ses_by_record": onNative(t)})
		s.restored()
		tc.set(s)
		out := s.repairs(context.Background(), sessionmove.RepairAll{})
		requireText(t, name, out.Text, tc.text)
		if out.Code != sessionmove.ExitOpen || s.each["ses_by_record"].Path != sessionmove.PathNone {
			t.Errorf("%s: it ended with %d", name, out.Code)
		}
	}
}

func TestAnEndedOldPathNeedsItsSessionsSetAside(t *testing.T) {
	t.Parallel()
	s := newStack(t, map[string]*nativeSide{"ses_by_record": onNative(t), "ses_back": closedBack(t), "ses_never": closedNever(t)})
	s.restored()
	ended := sessionmove.RepairAll{OldPathEnded: true}
	out := s.repairs(context.Background(), sessionmove.RepairAll{OldPathEnded: true, Check: true})
	requireText(t, "the dry run", out.Text, `would set 1 session while nobody may sign in. Nothing was written.
     1 to native, by the record
  every other session gets the new path when it comes back, since the old one has ended
  ses_back needs --without: its newest change goes to the old path, which has ended, so nobody knows what came after
`)
	if out.Code != sessionmove.ExitRefused {
		t.Errorf("the dry run ended with %d", out.Code)
	}
	out = s.repairs(context.Background(), ended)
	requireText(t, "the run", out.Text, "set and read back: 1 of 2. Left: 1. Run the same command again.\n  left ses_back: old_path_ended: its newest change goes to the old path, which has ended, so nobody knows what came after. Set it aside with --without\n")
	ended.Without = []string{"ses_back"}
	out = s.repairs(context.Background(), ended)
	requireText(t, "the run without it", out.Text, "set and read back: 1 of 1. None left.\n  set aside ses_back. End its agent, and give the agent a new session\n"+noneLeft)
}

func TestARestoreOfTheRecordsRepairsEachAndSetsNoPath(t *testing.T) {
	t.Parallel()
	each := map[string]*nativeSide{"ses_on_native": onNative(t), "ses_back": closedBack(t), "ses_never": closedNever(t), "ses_later": onNative(t), "ses_contradicts": onNative(t)}
	for id, n := range each {
		switch id {
		case "ses_later":
			n.damage(`{"v": 9}`)
		default:
			n.store(unknown())
		}
	}
	each["ses_contradicts"].Path = "legacy"
	s := newStack(t, each)
	const left = `. Left: 2.
  left ses_contradicts: refused: the sign-in service says legacy, the record of ses_contradicts does not say who serves it. Nothing was written.
    path_disagrees: the sign-in service says legacy and names change 1 to native. Set the path to native and then to legacy with the operator's own entry, and run the same command again
  left ses_later: refused: ` + laterVersion + "\n"
	out := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
	if !strings.HasPrefix(out.Text, "would repair: 3 records. Nothing was written. Left: 2.\n  ses_back would repair: legacy serves ses_back, change 2. It goes on where it was. Nothing was written.\n") || !strings.HasSuffix(out.Text, left[len(". Left: 2.\n"):]) || out.Code != sessionmove.ExitRefused {
		t.Errorf("the dry run ended with %d and\n%s", out.Code, out.Text)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "repaired: 3 records, and 1 agent is told of a gap"+left)
	if out.Code != sessionmove.ExitRefused || len(s.restores) != 0 {
		t.Errorf("it ended with %d after the requests %q", out.Code, s.restores)
	}
	s.requireServed(map[string]string{"ses_on_native": "native closed 1", "ses_back": "legacy closed 2", "ses_never": "legacy closed 0"})
}

func TestARunForAllHasTwoRequestsToTheSignInServiceAtATime(t *testing.T) {
	t.Parallel()
	each := map[string]*nativeSide{}
	for i := range 6 {
		each[fmt.Sprintf("ses_%d", i)] = damaged(onNative)(t)
	}
	s := newStack(t, each)
	s.answersTake = 2 * time.Millisecond
	if out := s.repairs(context.Background(), sessionmove.RepairAll{}); out.Code != sessionmove.ExitDone || s.most.Load() != 2 {
		t.Errorf("it ended with %d, and had %d requests under way at a time:\n%s", out.Code, s.most.Load(), out.Text)
	}
}

func TestAnOpenMoveThatChangedNothingIsGivenUpForThePathThatStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		side     func(testing.TB) *nativeSide
		path     native.Side
		oldEnded bool
		mostly   string
	}{
		"to native, and the old path has ended":  {openMove, native.SideNative, true, "  ses_open: its mail on legacy does not come along. Tell its agent that messages may be missing\n"},
		"to native, and the old path still runs": {openMove, native.SideLegacy, false, ""},
		"to legacy":                              {openWayBack, native.SideLegacy, false, ""},
	} {
		for _, restored := range []bool{true, false} {
			n := tc.side(t)
			n.entries = nil
			s := newStack(t, map[string]*nativeSide{"ses_open": n})
			all := sessionmove.RepairAll{OldPathEnded: tc.oldEnded}
			if restored {
				s.restored()
				out := s.repairs(context.Background(), all)
				requireText(t, name, out.Text, "set and read back: 0 of 0. None left.\n"+noneLeft)
				s.restoring = false
			}
			n.Path, n.Link = string(tc.path), n.NewLink()
			out := s.repairs(context.Background(), all)
			requireText(t, name, out.Text, "repaired: 1 record. Nothing is left.\n"+tc.mostly)
			if out.Code != sessionmove.ExitDone {
				t.Errorf("%s: it ended with %d", name, out.Code)
			}
			s.requireServed(map[string]string{"ses_open": string(tc.path) + " closed 0"})
			out = s.repairs(context.Background(), all)
			requireText(t, name+", again", out.Text, "repaired: 0 records. Nothing is left.\n")
		}
	}
}

func TestARunForAllNamesTheAgentWhoseLetterMayNeverHaveBeenSent(t *testing.T) {
	t.Parallel()
	each := map[string]*nativeSide{}
	for id, told := range map[string]uint64{"ses_told": 2, "ses_untold": 0} {
		each[id] = damaged(neverMoved, func(n *nativeSide) { n.stay, n.told = 2, sessionmove.Told{Stay: told} })(t)
	}
	out := newStack(t, each).repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "repaired: 2 records. Nothing is left.\n  ses_untold: a letter about its way back may never have been sent. Tell its agent that messages may be missing\n")
}

func TestARunForAllComparesWhatAWayBackHasNotCompared(t *testing.T) {
	t.Parallel()
	n := closedBack(t)
	s := newStack(t, map[string]*nativeSide{"ses_owes": n})
	now := s.clock.Now()
	record := n.record()
	record.Change.Start.Back = &native.TransferBack{Places: &native.TransferPlaces{Since: now.Add(-time.Minute), Until: now.Add(time.Hour)}}
	n.store(record)
	raw := string(n.raw)
	out := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
	if !strings.HasPrefix(out.Text, "would repair: 1 record. ") || !strings.Contains(out.Text, "  owed: whether fan-out had read all. ") || string(n.raw) != raw {
		t.Errorf("the dry run said\n%s and the record is %s", out.Text, n.raw)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "repaired: 1 record. Nothing is left.\n")
	if back := n.record().Change.Start.Back; back != nil && back.Places != nil {
		t.Errorf("the record still owes the comparison: %s", n.raw)
	}
}

func TestTheEndThatTheLogHasLostIsOwed(t *testing.T) {
	t.Parallel()
	n := closedBack(t)
	n.entries = n.entries[:len(n.entries)-1]
	s := newStack(t, map[string]*nativeSide{session: n})
	raw := string(n.raw)
	const would = "would repair: legacy serves ses_moved after 480, change 2. Nothing was written.\n"
	const owed = "  owed: the end of its list on native. Run the same command again.\n"
	one := n.repairs(context.Background(), sessionmove.Repair{Check: true})
	requireText(t, "the dry run of the session", one.Text, would+owed)
	out := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
	requireText(t, "the dry run for all", out.Text, "would repair: 1 record. Nothing was written.\n  ses_moved "+would+"  "+owed)
	if one.Code != sessionmove.ExitDone || out.Code != sessionmove.ExitDone || string(n.raw) != raw {
		t.Errorf("the dry runs ended with %d and %d, and the record is %s", one.Code, out.Code, n.raw)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run for all", out.Text, "repaired: 1 record. Nothing is left.\n")
	if last := n.last(); last == nil || last.List.Ended != "move" {
		t.Errorf("the last entry of its list is %+v", last)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run again", out.Text, "repaired: 0 records. Nothing is left.\n")
}

func TestARunForAllSettlesWhatAWayBackStillOwes(t *testing.T) {
	t.Parallel()
	owing := func() (*nativeSide, *stack) {
		n := closedBack(t)
		record := n.record()
		record.Change.Start.Back = &native.TransferBack{EndOwed: &native.TransferEndOwed{Stay: 1, LogID: logID, LogSeq: n.last().Seq}}
		n.store(record)
		return n, newStack(t, map[string]*nativeSide{"ses_owes": n})
	}
	const owed = "  owed: the end of its list on native. Run the same command again.\n"
	n, s := owing()
	raw := string(n.raw)
	out := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
	requireText(t, "the dry run", out.Text, "would repair: 1 record. Nothing was written.\n  ses_owes would repair: legacy serves ses_owes after 480, change 2. Nothing was written.\n  "+owed)
	if out.Code != sessionmove.ExitDone || string(n.raw) != raw {
		t.Errorf("the dry run ended with %d, and the record is %s", out.Code, n.raw)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "repaired: 1 record. Nothing is left.\n")
	if out.Code != sessionmove.ExitDone || n.record().Change.Start.Back != nil {
		t.Errorf("the run ended with %d, and the record is %s", out.Code, n.raw)
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run again", out.Text, "repaired: 0 records. Nothing is left.\n")

	n, s = owing()
	n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
		return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalBadRequest}
	}
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "a run that the read service refuses", out.Text, "repaired: 0 records. Left: 1. Run the same command again.\n  left ses_owes: repaired: legacy serves ses_owes after 480, change 2\n  "+owed)
	if out.Code != sessionmove.ExitOpen {
		t.Errorf("it ended with %d", out.Code)
	}
}

func TestARunForAllLeavesASessionWhoseNewLinkHasNoAnswer(t *testing.T) {
	t.Parallel()
	n, other := damaged(onNative)(t), damaged(onNative)(t)
	s := newStack(t, map[string]*nativeSide{"ses_silent": n, "ses_other": other})
	n.FenceAnswer = &sessionmove.Unanswered{Code: "unavailable", Closed: true, Err: errors.New("it answered unavailable")}
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "repaired: 1 record. Left: 1.\n  left ses_silent: refused: the sign-in service says native, the record of ses_silent cannot be read. The path may have a new link, and no record was written.\n"+
		"    link_unanswered: the sign-in service gave no clear answer to the request for a new link, and a run sends it only once: it answered unavailable\n")
	if out.Code != sessionmove.ExitRefused || n.Fences != 1 || other.Fences != 1 {
		t.Errorf("the run ended with %d after %d and %d requests", out.Code, n.Fences, other.Fences)
	}
	n.FenceAnswer = nil
	out = s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run again", out.Text, "repaired: 1 record. Nothing is left.\n")
}

func TestARunForAllThatIsStoppedBeforeItsFirstReadSaysSo(t *testing.T) {
	t.Parallel()
	for _, check := range []bool{true, false} {
		s := newStack(t, map[string]*nativeSide{"ses_damaged": damaged(neverMoved)(t)})
		ctx, stop := context.WithCancel(context.Background())
		s.onList = stop
		out := s.repairs(ctx, sessionmove.RepairAll{Check: check})
		requireText(t, fmt.Sprintf("the stopped run, a dry run: %t", check), out.Text, "stopped. Run the same command again.\n")
		if out.Code != sessionmove.ExitOpen {
			t.Errorf("it ended with %d", out.Code)
		}
		stop()
	}
}

func TestARunForAllThatIsStoppedNamesEachSessionThatItDidNotBegin(t *testing.T) {
	t.Parallel()
	const many = 300
	for _, check := range []bool{true, false} {
		each := map[string]*nativeSide{}
		for i := range many {
			each[fmt.Sprintf("ses_%03d", i)] = damaged(begunOnNative)(t)
		}
		s := newStack(t, each)
		ctx, stop := context.WithCancel(context.Background())
		var reads atomic.Int64
		s.onRead = func() {
			if reads.Add(1) == 2 {
				stop()
			}
		}
		out := s.repairs(ctx, sessionmove.RepairAll{Check: check})
		stop()
		left, begins := strings.Count(out.Text, "  left ses_"), "repaired: %d records. Left: %d. Run the same command again.\n"
		if check {
			begins = "would repair: %d records. Nothing was written. Left: %d. Run the same command again.\n"
		}
		if out.Code != sessionmove.ExitOpen || !strings.HasPrefix(out.Text, fmt.Sprintf(begins, many-left, left)) || !strings.Contains(out.Text, ": not begun\n") {
			t.Errorf("with the dry run %t it ended with %d, names %d sessions as left, and begins\n%.300s", check, out.Code, left, out.Text)
		}
	}
}

func TestASessionSetAsideIsLeftUntilItsRecordSaysSo(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	s := newStack(t, map[string]*nativeSide{"ses_aside": n})
	s.restored()
	aside := sessionmove.RepairAll{Without: []string{"ses_aside"}}
	const ends = ". End its agent, and give the agent a new session\n"
	const would = "  would set aside ses_aside: its record then says unknown, also where it is in order, and neither side serves it\n"
	out := s.repairs(context.Background(), sessionmove.RepairAll{Without: aside.Without, Check: true})
	requireText(t, "the dry run while nobody may sign in", out.Text, "would set 0 sessions while nobody may sign in. Nothing was written.\n  every other session gets the old path when it comes back\n"+would)
	n.unreadable = errDown
	out = s.repairs(context.Background(), aside)
	requireText(t, "a run whose store is silent", out.Text, "set and read back: 0 of 0. Left: 1. Run the same command again.\n  left ses_aside: its record does not say unknown yet (no answer)\n")
	if waited := s.clock.Now().Sub(morning); waited < 3*time.Minute {
		t.Errorf("it gave up after %s", waited)
	}
	s.clock.asleep = func() { n.unreadable = nil }
	out = s.repairs(context.Background(), aside)
	requireText(t, "a run whose store answers again", out.Text, "set and read back: 0 of 0. None left.\n  set aside ses_aside"+ends+noneLeft)
	if n.record().State != native.TransferUnknown {
		t.Errorf("the record is %s", n.raw)
	}

	s.restoring = false
	n.store(native.Transfer{State: native.TransferClosed, SessionID: session, TransferID: otherMove, To: native.SideLegacy, OpenedAt: morning, Run: otherMove, Log: n.world.log})
	raw := string(n.raw)
	out = s.repairs(context.Background(), sessionmove.RepairAll{Without: aside.Without, Check: true})
	requireText(t, "the dry run", out.Text, "would repair: 0 records. Nothing was written.\n"+would)
	if string(n.raw) != raw || out.Code != sessionmove.ExitDone {
		t.Errorf("the dry run ended with %d and wrote %s", out.Code, n.raw)
	}
	n.unreadable = errDown
	out = s.repairs(context.Background(), aside)
	requireText(t, "the last run, whose store is silent", out.Text, "repaired: 0 records. Left: 1. Run the same command again.\n  left ses_aside: its record does not say unknown yet (no answer)\n")
	n.unreadable = nil
	out = s.repairs(context.Background(), aside)
	requireText(t, "the last run", out.Text, "repaired: 0 records. Nothing is left.\n  set aside ses_aside"+ends)
	if n.record().State != native.TransferUnknown {
		t.Errorf("the record is %s", n.raw)
	}
}

func TestARunThatRepairsStopsOnceNobodyMaySignIn(t *testing.T) {
	t.Parallel()
	each := map[string]*nativeSide{}
	for i := range 6 {
		each[fmt.Sprintf("ses_%d", i)] = damaged(onNative)(t)
	}
	s := newStack(t, each)
	s.answersTake = 2 * time.Millisecond
	var reads atomic.Int64
	s.onRead = func() {
		if reads.Add(1) == 2 {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.restoring = true
		}
	}
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	if out.Code != sessionmove.ExitOpen || s.most.Load() > 2 || !strings.HasPrefix(out.Text, "repaired: 0 records. Left: 6. Run the same command again.\n") {
		t.Errorf("it ended with %d, had %d requests under way at a time, and said\n%s%s", out.Code, s.most.Load(), out.progress, out.Text)
	}
	for id, n := range each {
		if string(n.raw) != "{" {
			t.Errorf("the record of %s is %s", id, n.raw)
		}
	}
}

func TestAMoveThatHadChangedNothingIsGivenUpAfterARestore(t *testing.T) {
	t.Parallel()
	stoppedWayBack := func(t testing.TB) *nativeSide {
		n := onNative(t)
		n.on(n.step(native.TransferStepAsk), func() { panic(died{}) })
		n.goBack()
		return n
	}
	for name, tc := range map[string]struct {
		side    func(testing.TB) *nativeSide
		path    native.Side
		changes int
		named   int
		left    string
	}{
		"to native":                      {side: openMove, path: native.SideLegacy, left: "repaired: 1 record. Nothing is left.\n"},
		"to legacy":                      {side: stoppedWayBack, path: native.SideNative, changes: 1, named: 1, left: "repaired: 0 records. Nothing is left.\n"},
		"to legacy, and began on native": {side: openWayBack, path: native.SideNative, named: 1, left: "repaired: 0 records. Nothing is left.\n"},
	} {
		for _, empty := range []bool{true, false} {
			what := fmt.Sprintf("%s, an empty database %t", name, empty)
			n := tc.side(t)
			asked, id := n.Requests, n.record().TransferID
			s := newStack(t, map[string]*nativeSide{"ses_open": n})
			if empty {
				s.restored()
			}
			s.restoring = true
			check := s.repairs(context.Background(), sessionmove.RepairAll{Check: true})
			if !strings.Contains(check.Text, "\n     1 with an open move that had changed nothing, which is given up\n") {
				t.Errorf("%s: the dry run said\n%s", what, check.Text)
			}

			n.world.before("write the record at "+string(n.givenUpAt()), func() { n.revision++ })
			out := s.repairs(context.Background(), sessionmove.RepairAll{})
			if want := fmt.Sprintf("set and read back: 0 of %d. Left: 1. Run the same command again.\n  left ses_open: its open move, which had changed nothing, is not given up (", tc.named); !strings.HasPrefix(out.Text, want) {
				t.Errorf("%s: beside another writer the run said\n%s", what, out.Text)
			}
			out = s.repairs(context.Background(), sessionmove.RepairAll{})
			requireText(t, what, out.Text, fmt.Sprintf("set and read back: %d of %[1]d. None left.\n", tc.named)+noneLeft)
			if want := "ses_open TIME given up move " + id + ", which had changed nothing\n"; !strings.Contains(withoutTimes(out.progress), want) {
				t.Errorf("%s: the run said\n%s", what, out.progress)
			}

			s.restoring = false
			if n.Path == sessionmove.PathNone {
				n.Path, n.Link = string(tc.path), n.NewLink()
			}
			out = s.repairs(context.Background(), sessionmove.RepairAll{})
			requireText(t, what, out.Text, tc.left)
			if record := n.record(); record.State != native.TransferClosed || n.Path != string(tc.path) || len(n.Changes) != tc.changes || n.Requests != asked+len(s.restores) || record.Kept != (tc.path == native.SideLegacy) {
				t.Errorf("%s: the path is %s after %d changes and %d requests, %d of them restores, and the record\n%s", what, n.Path, len(n.Changes), n.Requests-asked, len(s.restores), n.raw)
			}
		}
	}
}

func (n *nativeSide) givenUpAt() native.TransferStep {
	if n.record().To == native.SideNative {
		return native.TransferStepOldSide
	}
	return ""
}

func TestALimitThatDoesNotEndLeavesTheSession(t *testing.T) {
	t.Parallel()
	s := newStack(t, map[string]*nativeSide{"ses_by_record": onNative(t)})
	s.restored()
	s.silent["ses_by_record"] = &sessionmove.Unanswered{Code: "RATE_LIMITED", Again: time.Second, Err: errors.New("it answered RATE_LIMITED")}
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	requireText(t, "the run", out.Text, "set and read back: 0 of 1. Left: 1. Run the same command again.\n  left ses_by_record: no answer (it answered RATE_LIMITED)\n")
	if waited := s.clock.Now().Sub(morning); waited < 3*time.Minute || waited > 4*time.Minute {
		t.Errorf("it gave up after %s", waited)
	}
}

func TestARunForAllThatIsStoppedIsFinishedByTheNextOne(t *testing.T) {
	t.Parallel()
	for at := 1; at <= 5; at++ {
		s := newStack(t, tableOfSessions(t))
		s.restored()
		ctx, stop := context.WithCancel(context.Background())
		s.onRestore = func(count int) {
			if count == at {
				stop()
			}
		}
		if out := s.repairs(ctx, sessionmove.RepairAll{}); out.Code != sessionmove.ExitOpen || strings.Contains(out.Text, "None left") {
			t.Errorf("stopped at request %d it ended with %d and\n%s", at, out.Code, out.Text)
		}
		stop()
		out := s.repairs(context.Background(), sessionmove.RepairAll{})
		requireText(t, fmt.Sprintf("the next run after request %d", at), out.Text, "set and read back: 5 of 5. None left.\n"+noneLeft)
		for id, want := range map[string]int{"ses_by_record": 1, "ses_back_by_record": 1, "ses_by_log": 1, "ses_by_list": 0, "ses_open_back": 1} {
			if got := len(s.each[id].Changes); got != want {
				t.Errorf("after request %d the sign-in service has %d changes of %s", at, got, id)
			}
		}
	}
}
