package sessionmove

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Mover moves sessions. NewID gives a new id of 32 lower-case hexadecimal characters, and Progress
// takes what the run does while it goes on.
type Mover struct {
	Records  Records
	OldSide  OldSide
	SignIn   SignIn
	Clock    clock.Clock
	NewID    func() string
	Progress io.Writer
}

// Command is one call of the operator. Check writes nothing. Rewrite writes the damaged record of a
// session that has never moved anew, and moves nothing.
type Command struct {
	Session string
	Served  Roles
	Check   bool
	Rewrite bool
}

const (
	pollLogins    = 15 * time.Second
	pollOldSide   = 5 * time.Second
	consumerBack  = 15 * time.Second
	retry         = 5 * time.Second
	longestRetry  = time.Minute
	recordTimeout = 5 * time.Second
	triesOfStop   = 3
)

type run struct {
	Mover
	Command
	id string

	path     string
	record   native.Transfer
	revision uint64
	unsure   bool
	why      []Reason
	behind   []behind
	moved    bool
	deleted  bool
	excused  time.Duration
	told     string
	unread   string
}

// Run does one call of the operator. It ends when the session is on one side, when only a person can
// go on, or when ctx ends. The next call goes on from the record.
func (m Mover) Run(ctx context.Context, c Command) Result {
	r := &run{Mover: m, Command: c, id: m.NewID()}
	path, refusal, ok := r.awaitPath(ctx)
	if !ok {
		return *r.end(ctx, nil)
	}
	entry, err := r.awaitEntry(ctx)
	unread := err != nil || entry.Damage != nil
	if !unread && entry.Record.State == native.TransferOpen {
		r.hold(entry.Record, entry.Revision)
	}
	switch {
	case ctx.Err() != nil:
		return *r.end(ctx, nil)
	case refusal != nil && unread:
		return r.refuse(ctx, unreadRecord, refusalReason(refusal.Code, native.SideNative))
	case refusal != nil:
		return r.refuse(ctx, "", refusalReason(refusal.Code, native.SideNative))
	case err != nil:
		return r.refuse(ctx, unreadRecord, recordFault(err))
	case path.Link == "" && path.Path != PathNone:
		return r.refuse(ctx, "", Reason{"sign_in_too_old", "the sign-in service does not name the link of its path. Update the service first"})
	case c.Rewrite:
		return r.rewrite(ctx, path, entry)
	case entry.Damage != nil:
		return r.refuse(ctx, unreadRecord, r.damage(path, entry))
	case r.record.State == native.TransferOpen:
		return r.takeOver(ctx)
	case entry.Record.State == native.TransferUnknown:
		return r.refuse(ctx, saysUnknown, unknownRecord)
	}
	return r.begin(ctx, path, entry)
}

var unknownRecord = Reason{"unknown_record", "a recovery wrote that nobody can tell the side. The record waits for the command after a restore"}

func (r *run) begin(ctx context.Context, path Path, entry Entry) Result {
	newest, change := path.newest(), entry.Record.Change
	agree := newest == nil && change == nil ||
		newest != nil && change != nil && newest.TransferID == change.TransferID && newest.Place == change.Place && newest.Side == change.Side
	switch says := fmt.Sprintf("says %s", entry.side()); {
	case path.Path == string(native.SideNative) && (change == nil || agree && change.Side == native.SideLegacy):
		if entry.Revision == 0 {
			says = ""
		}
		return r.refuse(ctx, says, Reason{"no_recorded_move", "it is on native, and no recorded move brought it there"})
	case path.Path == string(native.SideNative) && agree:
		return handedOver(entry.Record, nil)
	case !agree || change != nil && change.Side == native.SideNative:
		if entry.Revision == 0 {
			says = "is missing"
		}
		return r.refuse(ctx, says, Reason{"record_disagrees", fmt.Sprintf("the sign-in service names %s, and the record %s", changeWords(newest), changeWords(recorded(change)))})
	}
	var against []Reason
	if path.Path == PathNone {
		against = append(against, refusalReason("no_path", native.SideNative))
	}
	if !path.Offered {
		against = append(against, refusalReason("not_offered", native.SideNative))
	}
	if !slices.Contains(path.Programs, native.SideNative) {
		against = append(against, refusalReason("program_too_old", native.SideNative))
	}
	old, err := r.OldSide.Look(ctx, r.Session)
	if ctx.Err() != nil {
		return *r.end(ctx, nil)
	}
	var list topicList
	switch err := cmp.Or(err, old.ListErr, old.PlaceErr); {
	case errors.Is(err, ErrDenied):
		against = append(against, recordFault(err))
	case err != nil:
		against = append(against, Reason{"old_side_unread", err.Error()})
	case old.Changing:
		against = append(against, Reason{"consumer_changes", "the listener is changing its consumer at this moment. Run the command again"})
	default:
		list = r.Served.sort(r.Session, old)
		against = append(against, list.against...)
	}
	if len(against) > 0 {
		return r.refuse(ctx, "", against...)
	}
	if r.Check {
		return Result{ExitDone, fmt.Sprintf("could start: %s serves %s. Nothing was written.\n  topics: %s\n", path.Path, r.Session, topicWords(list))}
	}
	now := r.Clock.Now()
	r.revision = entry.Revision
	opened := native.Transfer{
		State: native.TransferOpen, SessionID: r.Session, TransferID: r.NewID(), To: native.SideNative, OpenedAt: now,
		Log: old.Log, Step: native.TransferStepAsk, StepSince: now, PathLink: path.Link,
		Request: &native.TransferRequest{To: native.SideNative, After: path.Link},
		Change:  change, Kept: entry.Record.Kept,
	}
	if end := r.write(ctx, opened); end != nil {
		return *end
	}
	r.say("opened", fmt.Sprintf("move %s. Nobody serves %s now. Its mail is kept.", r.record.TransferID, r.Session))
	return r.goOn(ctx)
}

func (r *run) takeOver(ctx context.Context) Result {
	now := r.Clock.Now()
	since := timeText(r.record.StepSince, now)
	if r.Check {
		return Result{ExitDone, fmt.Sprintf("open: move %s waits for %s, since %s. Nothing was written.\n  %s Nobody serves %s now. The same command without --check goes on with it.\n",
			r.record.TransferID, waitsFor(r.record), since, sideWords(r.path), r.Session)}
	}
	r.excused = min(r.excused, now.Sub(r.record.StepSince))
	r.moved = isOwn(r.record.Change, r.record)
	if end := r.write(ctx, r.record); end != nil {
		return *end
	}
	r.say("goes on", fmt.Sprintf("move %s waits for %s, since %s. Nobody serves %s now.", r.record.TransferID, waitsFor(r.record), since, r.Session))
	return r.goOn(ctx)
}

func (r *run) goOn(ctx context.Context) Result {
	for {
		if ctx.Err() != nil && r.record.State == native.TransferOpen {
			return *r.end(ctx, nil)
		}
		var end *Result
		switch Next(r.record, r.now()) {
		case ActSend:
			end = r.send(ctx)
		case ActLogins:
			end = r.awaitLogins(ctx)
		case ActRead:
			end = r.readOldSide(ctx)
		case ActTurnBack:
			end = r.back(ctx, r.timeWasOver())
		case ActDelete:
			end = r.awaitDelete(ctx)
		case ActOldSide:
			end = r.endOnOldSide(ctx)
		case ActNone:
			return r.done()
		}
		if end != nil {
			return *end
		}
	}
}

func (r *run) done() Result {
	switch change := r.record.Change; {
	case r.Rewrite:
		return Result{ExitDone, fmt.Sprintf("written anew: legacy serves %s, and its record says so and names no change.\n", r.Session)}
	case change != nil && change.Side == native.SideNative:
		return handedOver(r.record, r.behind)
	}
	return endedOnOldSide(r.record, r.moved, r.why)
}

func (r *run) timeWasOver() Reason {
	if r.unread == "" {
		return Reason{Text: "the 15 minutes to read the old side's place and topics were over before this run began"}
	}
	return Reason{Text: r.unread + " for 15 minutes"}
}

func (r *run) send(ctx context.Context) *Result {
	outcome, ok := r.ask(ctx, r.record.Request.To)
	if !ok {
		return nil
	}
	taken := Take(r.record, outcome, r.Clock.Now())
	if taken.Forward {
		return r.goForward(ctx)
	}
	return r.apply(ctx, taken, retry)
}

func (r *run) awaitLogins(ctx context.Context) *Result {
	outcome, ok := r.ask(ctx, native.SideNative)
	if !ok {
		return nil
	}
	return r.apply(ctx, Take(r.record, outcome, r.Clock.Now()), pollLogins)
}

func (r *run) apply(ctx context.Context, taken Taken, poll time.Duration) *Result {
	before := r.record.Change
	if taken.Why != nil {
		r.why = []Reason{*taken.Why}
	}
	if end := r.write(ctx, taken.Record); end != nil {
		return end
	}
	if now := r.record.Change; isOwn(now, r.record) && (before == nil || before.Link != now.Link) {
		r.moved = true
		r.say("path", fmt.Sprintf("%s, change %d. Up to 12 minutes until the old logins end.", now.Side, now.Place))
	}
	switch {
	case taken.Person != nil:
		return r.end(ctx, taken.Person)
	case taken.Waits != nil:
		r.waits(ctx, "the sign-in service", taken.Waits, poll)
	case taken.Again:
		r.pause(ctx, poll)
	}
	return nil
}

func (r *run) readOldSide(ctx context.Context) *Result {
	if r.excused >= time.Minute {
		return r.write(ctx, atStep(r.record, r.record.Step, r.record.StepSince.Add(r.excused)))
	}
	old, err := r.OldSide.Look(ctx, r.Session)
	switch {
	case err != nil:
		r.unread = "the log could not be read"
	case old.PlaceErr != nil:
		r.unread, err = "the old consumer's place could not be read", old.PlaceErr
	case old.ListErr != nil:
		r.unread, err = "its stored topics could not be read", old.ListErr
	case old.Changing:
		r.unread, err = "the listener had not finished a change of its consumer", errChanging
	}
	if err != nil {
		r.waits(ctx, "the old side", err, retry)
		return nil
	}
	if old.Log != r.record.Log {
		return r.back(ctx, Reason{"log_replaced", "the log is another one than when the move was opened"})
	}
	list := r.Served.sort(r.Session, old)
	if len(list.against) > 0 {
		return r.back(ctx, list.against...)
	}
	outcome, ok := r.ask(ctx, native.SideNative)
	if !ok {
		r.unread = "the sign-in service did not confirm the path"
		return nil
	}
	taken := Take(r.record, outcome, r.Clock.Now())
	if taken.Again || taken.Person != nil || taken.Record.Step != native.TransferStepRead {
		return r.apply(ctx, taken, retry)
	}
	return r.permit(ctx, taken.Record, old, list)
}

var errChanging = errors.New("the listener is changing the session's consumer")

func (r *run) permit(ctx context.Context, record native.Transfer, old OldState, list topicList) *Result {
	record = permitDelete(record, old, list.taken, r.Clock.Now())
	r.say("place", placeWords(*record.Change.Start))
	r.say("topics", topicWords(list))
	r.say("", "From here the move goes only forward.")
	return r.write(ctx, record)
}

func (r *run) back(ctx context.Context, why ...Reason) *Result {
	r.why = why
	for i, reason := range why {
		r.say([]string{"back", ""}[min(i, 1)], reason.words()+".")
	}
	r.say("", "The sign-in service is asked for legacy.")
	return r.write(ctx, turnBack(r.record))
}

func (r *run) goForward(ctx context.Context) *Result {
	old, err := r.OldSide.Look(ctx, r.Session)
	if err == nil {
		err = old.ListErr
	}
	if err == nil && old.PlaceErr == nil && old.Changing {
		old.PlaceErr = errChanging
	}
	if err == nil && !timeIsOver(r.record, r.now()) {
		err = old.PlaceErr
	}
	if err != nil {
		r.waits(ctx, "the old side", err, retry)
		return nil
	}
	if old.Log != r.record.Log {
		old.Lost = native.FloorUnknownStreamReplaced
	}
	r.why = nil
	r.say("forward", refusalReason("old_path_ended", native.SideLegacy).Text+", so there is no way back.")
	list := r.Served.sort(r.Session, old).fitted()
	r.behind = list.behind
	return r.permit(ctx, r.record, old, list)
}

func (r *run) awaitDelete(ctx context.Context) *Result {
	gone, err := r.OldSide.Gone(ctx, r.Session)
	if err != nil {
		r.waits(ctx, "the old side", err, retry)
		return nil
	}
	if !gone {
		r.tell("for the listener to delete the old consumer. This has no time limit.")
		r.pause(ctx, pollOldSide)
		return nil
	}
	if !r.deleted {
		r.deleted = true
		r.say("consumer", "deleted")
	}
	outcome, ok := r.ask(ctx, native.SideNative)
	if !ok {
		return nil
	}
	taken := Take(r.record, outcome, r.Clock.Now())
	if taken.Again || taken.Person != nil {
		return r.apply(ctx, taken, retry)
	}
	path, end := r.askPath(ctx)
	if path == nil {
		return end
	}
	newest := path.newest()
	switch {
	case isOldPath(path.Path):
		return r.end(ctx, wrongPath(path.Path, native.SideNative))
	case newest == nil || newest.Side != native.SideNative:
		return r.end(ctx, contradiction(*path, native.SideNative))
	}
	return r.write(ctx, closeNative(taken.Record, newest))
}

func contradiction(path Path, wanted native.Side) *Reason {
	other := native.SideLegacy
	if wanted == other {
		other = native.SideNative
	}
	return &Reason{"path_disagrees", fmt.Sprintf("the sign-in service says %s and names %s. Set the path to %s and then to %s with the operator's own entry, and run the same command again", path.Path, changeWords(path.newest()), other, wanted)}
}

func (r *run) endOnOldSide(ctx context.Context) *Result {
	before, end := r.oldPath(ctx)
	if before == nil {
		return end
	}
	kept, ok := r.standsOnOldSide(ctx)
	if !ok {
		return nil
	}
	now, end := r.oldPath(ctx)
	if now == nil {
		return end
	}
	newest := now.newest()
	if !reflect.DeepEqual(before.newest(), newest) {
		return nil
	}
	return r.write(ctx, closeOld(r.record, newest, kept))
}

func (r *run) oldPath(ctx context.Context) (*Path, *Result) {
	path, end := r.askPath(ctx)
	if path == nil {
		return nil, end
	}
	newest := path.newest()
	switch {
	case !isOldPath(path.Path):
		return nil, r.end(ctx, wrongPath(path.Path, native.SideLegacy))
	case newest == nil:
		return path, nil
	case newest.Side != native.SideLegacy:
		return nil, r.end(ctx, contradiction(*path, native.SideLegacy))
	case !newest.Ended:
		r.pause(ctx, pollLogins)
		return nil, nil
	}
	return path, nil
}

func (r *run) standsOnOldSide(ctx context.Context) (stands, ok bool) {
	for looks := 0; ; looks++ {
		old, err := r.OldSide.Look(ctx, r.Session)
		if err == nil {
			err = old.PlaceErr
		}
		if err == nil && old.Changing {
			err = errChanging
		}
		switch {
		case err != nil:
			r.waits(ctx, "the old side", err, retry)
			return false, false
		case old.Place != nil:
			return true, true
		case looks > 0:
			return false, true
		}
		if !r.pause(ctx, consumerBack) {
			return false, false
		}
	}
}

func (r *run) rewrite(ctx context.Context, path Path, entry Entry) Result {
	newest := path.newest()
	switch {
	case entry.Damage == nil && r.record.State == native.TransferOpen:
		return *r.end(ctx, &Reason{"record_readable", "the record is not damaged. The same command without --rewrite-record goes on with the move"})
	case entry.Damage == nil && entry.Record.State == native.TransferUnknown:
		return r.refuse(ctx, saysUnknown, unknownRecord)
	case entry.Damage == nil && entry.Revision == 0:
		return r.refuse(ctx, "", Reason{"no_record", "it has no record, so none is damaged"})
	case entry.Damage == nil:
		return r.refuse(ctx, "says "+string(entry.side()), Reason{"record_readable", "the record is not damaged"})
	case entry.later || entry.namesChange || newest != nil || !isOldPath(path.Path) || path.Offered:
		return r.refuse(ctx, unreadRecord, r.damage(path, entry))
	}
	old, err := r.OldSide.Look(ctx, r.Session)
	switch err := cmp.Or(err, old.PlaceErr); {
	case ctx.Err() != nil:
		return *r.end(ctx, nil)
	case errors.Is(err, ErrDenied):
		return r.refuse(ctx, unreadRecord, recordFault(err))
	case err != nil:
		return r.refuse(ctx, unreadRecord, Reason{"old_side_unread", err.Error()})
	}
	if r.Check {
		return Result{ExitDone, fmt.Sprintf("could write the record of %s anew: %s serves it. Nothing was written.\n", r.Session, native.SideLegacy)}
	}
	r.revision = entry.Revision
	if end := r.write(ctx, native.Transfer{
		State: native.TransferClosed, SessionID: r.Session, TransferID: r.NewID(), To: native.SideLegacy,
		OpenedAt: r.Clock.Now(), Log: old.Log, Kept: old.Place != nil,
	}); end != nil {
		return *end
	}
	return r.done()
}

func (r *run) damage(path Path, entry Entry) Reason {
	newest := path.newest()
	waits := "The record waits for the command after a restore"
	switch {
	case entry.later:
		return Reason{"later_version", "a later version of this command wrote the record. Use that version"}
	case newest != nil:
		return Reason{"damaged_record", fmt.Sprintf("%s has moved: the sign-in service names %s. %s", r.Session, changeWords(newest), waits)}
	case !isOldPath(path.Path):
		return Reason{"damaged_record", fmt.Sprintf("%s began on %s. %s", r.Session, path.Path, waits)}
	case entry.namesChange:
		return Reason{"damaged_record", fmt.Sprintf("the record names a change that the sign-in service does not know. %s", waits)}
	case path.Offered:
		return Reason{"damaged_record", fmt.Sprintf("%s has never moved. End each run for it, take it out of the offer, wait until no sign-in pod has the old offer, then use --rewrite-record", r.Session)}
	}
	return Reason{"damaged_record", fmt.Sprintf("%s has never moved. End each run for it, then use --rewrite-record", r.Session)}
}

func recordFault(err error) Reason {
	switch {
	case errors.Is(err, ErrNoRecords):
		return Reason{"no_records", "the hub has no bucket " + native.TransfersBucket}
	case errors.Is(err, ErrNotReturned):
		return Reason{"record_not_returned", "the store lists the record and does not return it. That is damage in the store: recover the store first"}
	case errors.Is(err, ErrDenied):
		return Reason{"no_right", err.Error()}
	}
	return Reason{"record_unread", "the hub did not answer the read of the record: " + err.Error()}
}

func recorded(change *native.TransferChange) *Change {
	if change == nil {
		return nil
	}
	return &Change{Place: change.Place, Side: change.Side}
}

func changeWords(change *Change) string {
	if change == nil {
		return "no change"
	}
	return fmt.Sprintf("change %d to %s", change.Place, change.Side)
}

func (r *run) refuse(ctx context.Context, record string, reasons ...Reason) Result {
	if r.record.State == native.TransferOpen || r.unsure {
		return *r.end(ctx, &reasons[0])
	}
	return refused(r.Session, r.path, record, reasons...)
}

func (r *run) end(ctx context.Context, why *Reason) *Result {
	entry, err := r.readOnce(ctx)
	record, held := entry.Record, r.record.State == native.TransferOpen
	var result Result
	switch {
	case err != nil:
		result = notKnown(r.Session, r.path, unreadRecord, why, recordFault(err))
	case entry.Damage != nil:
		result = notKnown(r.Session, r.path, unreadRecord, why, damagedRecord)
	case record.State == native.TransferUnknown:
		result = notKnown(r.Session, r.path, saysUnknown, why, unknownRecord)
	case record.State == native.TransferOpen && (record.Run == r.id || r.record.Run != r.id):
		result = stillOpen(record, r.path, why, r.Clock.Now())
	case record.Run == r.id:
		r.hold(record, entry.Revision)
		result = r.done()
	case record.State == native.TransferOpen, record.State == native.TransferClosed && (held || r.unsure && entry.Revision != r.revision):
		result = takenOver(record, r.path)
	case r.unsure && entry.Revision == r.revision:
		result = notKnown(r.Session, r.path, "does not show the last write of this run", why, unansweredWrite)
	case held:
		result = notKnown(r.Session, r.path, "is missing", why, recordGone)
	default:
		result = stoppedBeforeTheMove(r.Session, r.path)
	}
	return &result
}

var (
	damagedRecord   = Reason{"damaged_record", "the stored record does not decode"}
	recordGone      = Reason{"record_gone", "the record was there and is gone. That is damage in the store: recover the store first"}
	unansweredWrite = Reason{"write_unanswered", "the hub did not answer the write, so it can still go through"}
)

func (r *run) now() time.Time { return r.Clock.Now().Add(-r.excused) }

func (r *run) hold(record native.Transfer, revision uint64) {
	if !record.StepSince.Equal(r.record.StepSince) && r.record.State != "" {
		r.excused = 0
	}
	r.record, r.revision, r.unsure = record, revision, false
}

func (r *run) say(label, text string) {
	fmt.Fprintf(r.Progress, "%s %-8s %s\n", r.Clock.Now().UTC().Format("15:04:05Z"), label, text)
}

func (r *run) pause(ctx context.Context, d time.Duration) bool { return r.Clock.Sleep(ctx, d) == nil }

func (r *run) waits(ctx context.Context, whom string, err error, d time.Duration) {
	if ctx.Err() != nil {
		return
	}
	r.tell(fmt.Sprintf("for %s: %v", whom, err))
	r.pause(ctx, d)
}

func (r *run) tell(text string) {
	if text != r.told {
		r.told = text
		r.say("waits", text)
	}
}

func (r *run) signInWaits(ctx context.Context, asked time.Time, err error) {
	r.path = ""
	d, isClosed := retry, errors.Is(err, errUnknownPath)
	var unanswered *Unanswered
	if errors.As(err, &unanswered) {
		isClosed = unanswered.Closed
		if unanswered.Again > 0 {
			d = min(max(unanswered.Again, time.Second), longestRetry)
		}
	}
	r.waits(ctx, "the sign-in service", err, d)
	if isClosed {
		r.excused += r.Clock.Now().Sub(asked)
	}
}

var (
	errUnknownPath = errors.New("it cannot say the session's path now")
	errOtherAnswer = errors.New("its answer names another change than the request")
	errChangeOpen  = errors.New("the path's last change is not over, which takes up to 12 minutes")
)

func (r *run) ask(ctx context.Context, to native.Side) (Outcome, bool) {
	asked := r.Clock.Now()
	outcome := Outcome{To: to}
	answer, err := r.SignIn.Change(ctx, r.Session, Request{TransferID: r.record.TransferID, To: to, After: r.record.PathLink})
	if errors.As(err, &outcome.Refused) {
		if path := outcome.Refused.Path; path != "" && path != PathUnknown {
			r.path = path
		}
		return outcome, true
	}
	switch {
	case err != nil:
	case answer.Path == PathUnknown:
		err = errUnknownPath
	case answer.Change.TransferID != r.record.TransferID || answer.Change.Side != to:
		err = errOtherAnswer
	}
	if err != nil {
		r.signInWaits(ctx, asked, err)
		return Outcome{}, false
	}
	r.path, outcome.Answer = answer.Path, answer
	return outcome, true
}

func (r *run) askPath(ctx context.Context) (*Path, *Result) {
	path, refusal, ok := r.readPath(ctx)
	switch {
	case !ok:
		return nil, nil
	case refusal != nil:
		why := refusalReason(refusal.Code, native.SideNative)
		return nil, r.end(ctx, &why)
	}
	return &path, nil
}

func (r *run) readPath(ctx context.Context) (Path, *Refused, bool) {
	asked := r.Clock.Now()
	path, err := r.SignIn.Read(ctx, r.Session)
	var refusal *Refused
	if errors.As(err, &refusal) {
		return Path{}, refusal, true
	}
	if err == nil && path.Path == PathUnknown {
		err = errUnknownPath
	}
	if err != nil {
		r.signInWaits(ctx, asked, err)
		return Path{}, nil, false
	}
	r.path = path.Path
	return path, nil, true
}

func (r *run) awaitPath(ctx context.Context) (Path, *Refused, bool) {
	for ctx.Err() == nil {
		if path, refusal, ok := r.readPath(ctx); ok {
			return path, refusal, true
		}
	}
	return Path{}, nil, false
}

func isRecordFault(err error) bool {
	return errors.Is(err, ErrNoRecords) || errors.Is(err, ErrNotReturned) || errors.Is(err, ErrDenied)
}

func (r *run) awaitEntry(ctx context.Context) (Entry, error) {
	for {
		entry, err := r.Records.Read(ctx, r.Session)
		if err == nil || isRecordFault(err) || ctx.Err() != nil {
			return entry, err
		}
		r.waits(ctx, "the records", err, retry)
	}
}

func (r *run) write(ctx context.Context, record native.Transfer) *Result {
	if record.Run == r.id && reflect.DeepEqual(record, r.record) {
		return nil
	}
	record.Run = r.id
	if _, err := native.EncodeTransfer(record); err != nil {
		result := r.refuse(ctx, "", Reason{"record_invalid", err.Error()})
		return &result
	}
	for tries := 1; ; tries++ {
		revision, entry, err := r.writeOnce(ctx, record)
		switch {
		case err == nil && revision > 0:
			r.hold(record, revision)
			return nil
		case isRecordFault(err):
			result := r.refuse(ctx, unreadRecord, recordFault(err))
			return &result
		case err != nil:
		case entry.Damage != nil:
			result := r.refuse(ctx, unreadRecord, damagedRecord)
			return &result
		case entry.Revision == 0:
			result := r.refuse(ctx, "is missing", recordGone)
			return &result
		case entry.Record.State == native.TransferUnknown:
			result := r.refuse(ctx, saysUnknown, unknownRecord)
			return &result
		case entry.Record.Run != r.id:
			result := takenOver(entry.Record, r.path)
			return &result
		default:
			r.hold(entry.Record, entry.Revision)
			return nil
		}
		if ctx.Err() != nil && tries >= triesOfStop {
			return r.end(ctx, nil)
		}
		r.waits(context.WithoutCancel(ctx), "the records", err, retry)
	}
}

func (r *run) writeOnce(ctx context.Context, record native.Transfer) (uint64, Entry, error) {
	limited, cancel := r.Clock.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	revision, wrote := r.Records.Write(limited, record, r.revision)
	if wrote == nil || isRecordFault(wrote) {
		return revision, Entry{}, wrote
	}
	entry, err := r.Records.Read(limited, r.Session)
	if err == nil && entry.Revision == r.revision {
		err = wrote
	}
	r.unsure = err != nil
	return 0, entry, err
}

func (r *run) readOnce(ctx context.Context) (Entry, error) {
	ctx, cancel := r.Clock.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return r.Records.Read(ctx, r.Session)
}

func (r Reason) words() string { return strings.TrimPrefix(r.Code+": "+r.Text, ": ") }
