package sessionmove

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	loginsLast      = 12 * time.Minute
	askForEnd       = time.Minute
	pollSettle      = 15 * time.Second
	comparesAtMost  = 20_000
	triesOfCompare  = 2
	placeIsOld      = 24 * time.Hour
	newMailLasts    = 15 * time.Minute
	nativeStores    = "the stores of the native side"
	theReadService  = "the read service"
	withoutTheFlag  = ". To go back all the same, use --without-stores"
	noEndWithoutLog = "the log cannot be read, and it alone says where legacy starts: "
)

type back struct {
	*run

	stay      uint64
	stayKnown bool
	named     *ListEntry
	waiting   time.Time
	counting  time.Time
	rereading time.Time
	refusedIt bool
	isEnded   bool
	unseen    bool
}

func (r *run) goBack(ctx context.Context, path Path, entry Entry) Result {
	b := &back{run: r}
	if r.record.State == native.TransferOpen {
		return b.takeOver(ctx)
	}
	return b.begin(ctx, path, entry)
}

func isSame(newest *Change, change *native.TransferChange) bool {
	if newest == nil || change == nil {
		return newest == nil && change == nil
	}
	return newest.TransferID == change.TransferID && newest.Place == change.Place && newest.Side == change.Side
}

func isNextToLegacy(path Path, change *native.TransferChange) bool {
	newest := path.newest()
	before, _ := stayOf(change)
	return path.Path == string(native.SideLegacy) && newest != nil && newest.Side == native.SideLegacy && newest.Place == before+1
}

func (b *back) begin(ctx context.Context, path Path, entry Entry) Result {
	newest, change := path.newest(), dated(entry.Record)
	isBack := change != nil && change.Side == native.SideLegacy
	isSet := change != nil && isNextToLegacy(path, change)
	switch {
	case isSet:
	case !isSame(newest, change):
		return b.disagree(ctx, path, change)
	case isOldPath(path.Path) && isBack:
		b.hold(entry.Record, entry.Revision)
		if b.Check {
			return b.done()
		}
		return b.settle(ctx)
	case path.Path == string(native.SideLegacy), path.Path == string(native.SideNative) && isBack:
		return b.refuse(ctx, Reason{"no_recorded_move", fmt.Sprintf("it is on %s, and no recorded move brought it there", path.Path)})
	}
	var against []Reason
	if len(b.Session) > native.LegacySessionIDMaxBytes {
		against = append(against, Reason{"id_too_long", fmt.Sprintf("its id has %d bytes, and the old path carries at most %d", len(b.Session), native.LegacySessionIDMaxBytes)})
	}
	if !b.OldSide.CanName(b.Session) {
		against = append(against, Reason{"id_has_slash", "its id has a slash, and the old path can make no consumer for such an id"})
	}
	if path.Path == PathNone {
		against = append(against, refusalReason("no_path", native.SideLegacy))
	}
	if !slices.Contains(path.Programs, native.SideLegacy) {
		against = append(against, refusalReason("program_too_old", native.SideLegacy))
	}
	log, start, unread, fatal := b.before(ctx, change, !isSet)
	if ctx.Err() != nil {
		return *b.end(ctx, nil)
	}
	against = append(against, fatal...)
	if !b.WithoutStores {
		against = append(against, unread...)
	}
	if len(against) > 0 {
		return b.refuse(ctx, against...)
	}
	if end := b.checkTheRight(ctx); end != nil {
		return *end
	}
	serves, link := fmt.Sprintf("%s serves %s", path.Path, b.Session), path.Link
	if isSet {
		serves, link = "another request has set the path of "+b.Session+" to legacy", change.Link
	}
	if b.Check {
		return Result{ExitDone, fmt.Sprintf("could go back: %s. Nothing was written.\n%s", serves, leftWords(start, b.notBrought(&start))+lines(unread))}
	}
	b.revision = entry.Revision
	for _, line := range slices.Concat(leftLines(start, b.notBrought(&start)), unread) {
		b.say("", line.words())
	}
	if end := b.write(ctx, openedBack(change, b.Session, b.NewID(), log.stream(), link, b.Clock.Now())); end != nil {
		return *end
	}
	b.say("opened", fmt.Sprintf("move %s. %s Its mail is kept.", b.record.TransferID, servedWords(b.record)))
	return b.goOn(ctx)
}

func (r *run) notBrought(start *native.TransferStart) []string {
	if start == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(start.Topics), func(topic string) bool { return r.OldSide.Brings(r.Session, topic) })
}

func (b *back) subagents(ctx context.Context, after uint64) (names []string, more uint64, err error) {
	all, err := b.NewSide.Subagents(ctx, b.Session, after)
	names, more = named(all)
	return names, more, err
}

func (b *back) before(ctx context.Context, change *native.TransferChange, canWait bool) (log LogState, start native.TransferStart, unread, fatal []Reason) {
	advice := withoutTheFlag
	if b.WithoutStores {
		advice = ""
	}
	stay, earlier := stayOf(change)
	found, err := b.look(ctx, stay)
	if err != nil {
		return log, start, nil, []Reason{unreadReason("log_unread", noEndWithoutLog, "", err)}
	}
	if found.unread != nil {
		unread = append(unread, unreadReason("stores_unread", nativeStores+" cannot be read: ", advice, found.unread))
	}
	if mark := found.markOf(stay); canWait && mark != nil {
		until, now := mark.NewSessionAt.Add(newMailLasts+time.Second-1).Truncate(time.Second), b.Clock.Now()
		if now.Before(until) {
			next := ". Run the command again at "
			if b.WithoutStores {
				next = " until "
			}
			unread = append(unread, Reason{"mail_on_the_way", "fan-out can still bring the mail that waited for this new session" + next + timeText(until, now) + advice})
		}
	}
	start, waited := found.start(stay, earlier, found.log.stream())
	since, err := b.firstUnread(ctx, start, waited)
	subagents, more, unnamed := b.subagents(ctx, start.Seq)
	if err = cmp.Or(err, unnamed); err != nil {
		return log, start, nil, []Reason{unreadReason("log_unread", noEndWithoutLog, "", err)}
	}
	start.Back = &native.TransferBack{UnreadSince: since, Left: leftOf(nil, subagents, more)}
	if found.log.Unread != nil {
		return found.log, start, unread, nil
	}
	request := native.MoveEndRequest{RequestID: b.NewID(), Entry: entryOf(found.owed(stay)), OldSideFrom: fromOf(start, found.log), CountOnly: true}
	result, err := b.NewSide.MoveEnd(ctx, b.Session, request)
	if err == nil && result.Status == native.MoveEndStatusChanged {
		err = errStillAnother
	}
	if err != nil {
		unread = append(unread, unreadReason("count_unread", theReadService+" does not say what stays behind: ", advice, err))
	}
	start.Back.Left = leftOf(result.Left, subagents, more)
	return found.log, start, unread, nil
}

func unreadReason(code, what, next string, err error) Reason {
	if errors.Is(err, ErrDenied) {
		code = "no_right"
	}
	return Reason{code, what + err.Error() + next}
}

func (b *back) look(ctx context.Context, stay uint64) (reading, error) {
	var found reading
	var err error
	if found.log, err = b.NewSide.Log(ctx); err != nil {
		return reading{}, err
	}
	if found.unread = found.log.Unread; found.unread == nil {
		found.unread = b.lookAtStores(ctx, &found)
	}
	if found.entries, err = b.NewSide.Entries(ctx, b.Session); err != nil {
		return reading{}, err
	}
	if found.entries.LogID != found.log.ID {
		return reading{}, errLogReplaced
	}
	if found.unread == nil {
		_, _, found.unread = found.settled(stay)
	}
	if stay == 0 {
		if found.direct, err = b.NewSide.NextDirect(ctx, b.Session, found.finished()); err != nil {
			return reading{}, err
		}
	}
	b.stay, b.stayKnown, b.named = stay, true, found.entries.last()
	return found, nil
}

func (b *back) lookAtStores(ctx context.Context, found *reading) error {
	places, err := b.NewSide.Places(ctx, b.Session)
	if err != nil {
		return err
	}
	found.places = &places
	if found.mark, err = b.NewSide.Mark(ctx, b.Session); err != nil {
		return err
	}
	if found.newest, err = b.NewSide.Newest(ctx, b.Session); err != nil {
		return err
	}
	found.session, err = b.NewSide.Session(ctx, b.Session)
	return err
}

func (b *back) takeOver(ctx context.Context) Result {
	if end := b.checkTheRight(ctx); end != nil {
		return *end
	}
	since := timeText(b.record.StepSince, b.Clock.Now())
	if b.Check {
		return Result{ExitDone, fmt.Sprintf("open: move %s waits for %s, since %s. Nothing was written.\n  %s %s The same command without --check goes on with it.\n",
			b.record.TransferID, waitsFor(b.record), since, sideWords(b.path), servedWords(b.record))}
	}
	if end := b.write(ctx, b.record); end != nil {
		return *end
	}
	b.say("goes on", fmt.Sprintf("move %s waits for %s, since %s. %s", b.record.TransferID, waitsFor(b.record), since, servedWords(b.record)))
	return b.goOn(ctx)
}

func (b *back) goOn(ctx context.Context) Result {
	for {
		if b.record.State != native.TransferOpen {
			return b.settle(ctx)
		}
		if ctx.Err() != nil {
			return *b.end(ctx, nil)
		}
		var end *Result
		switch {
		case b.record.Request != nil:
			end = b.send(ctx)
		case b.record.Step == native.TransferStepLogins:
			end = b.awaitLogins(ctx)
		case b.record.Step == native.TransferStepRead:
			end = b.read(ctx)
		default:
			end = b.endList(ctx)
		}
		if end != nil {
			return *end
		}
	}
}

func (b *back) send(ctx context.Context) *Result {
	outcome, ok := b.ask(ctx, native.SideLegacy)
	if !ok {
		return nil
	}
	if outcome.Refused != nil {
		return b.refusedChange(ctx, outcome.Refused.Code)
	}
	return b.changed(ctx, outcome.Answer.Change)
}

func (b *back) changed(ctx context.Context, change Change) *Result {
	if end := b.write(ctx, changedBack(b.record, change, b.Clock.Now())); end != nil {
		return end
	}
	b.say("path", fmt.Sprintf("%s, change %d. Up to 12 minutes until the native logins end.", change.Side, change.Place))
	b.say("", "From here the move goes only forward.")
	return nil
}

func (b *back) refusedChange(ctx context.Context, code string) *Result {
	why := refusalReason(code, native.SideLegacy)
	switch code {
	case "change_open":
		b.waits(ctx, "the sign-in service", errChangeOpen, retry)
		return nil
	case "other_path", "no_path", "program_too_old", "transfer_used", "old_path_ended":
	default:
		return b.end(ctx, &why)
	}
	path, end := b.askPath(ctx)
	if path == nil {
		return end
	}
	newest, earlier := path.newest(), b.record.Change
	switch {
	case isNextToLegacy(*path, earlier):
		b.say("other", fmt.Sprintf("another request has set the path to legacy. This move goes on as that one, %s.", newest.TransferID))
		return b.changed(ctx, *newest)
	case path.Path != string(native.SideLegacy) && isSame(newest, earlier):
		b.why = []Reason{why}
		return b.write(ctx, closed(b.record))
	}
	return b.end(ctx, &Reason{"record_disagrees", fmt.Sprintf("the sign-in service refused the change to legacy and names %s, and the record %s", changeWords(newest), changeWords(recorded(earlier)))})
}

func (b *back) legacyPath(ctx context.Context) (*Path, *Result) {
	path, end := b.askPath(ctx)
	if path == nil {
		return nil, end
	}
	newest := path.newest()
	switch {
	case !isOldPath(path.Path):
		return nil, b.end(ctx, wrongPath(path.Path, native.SideLegacy))
	case path.Path == PathNone && newest == nil:
		if b.Clock.Now().Before(b.record.Change.At.Add(loginsLast)) {
			b.pause(ctx, pollLogins)
			return nil, nil
		}
		return path, nil
	case newest == nil || newest.Side != native.SideLegacy:
		return nil, b.end(ctx, contradiction(*path, native.SideLegacy))
	case !newest.Ended:
		b.pause(ctx, pollLogins)
		return nil, nil
	}
	return path, nil
}

func (b *back) awaitLogins(ctx context.Context) *Result {
	path, end := b.legacyPath(ctx)
	if path == nil {
		return end
	}
	return b.write(ctx, atStep(b.record, native.TransferStepRead, b.Clock.Now()))
}

func (b *back) read(ctx context.Context) *Result {
	stay, earlier := stayOf(b.record.Before)
	found, err := b.look(ctx, stay)
	if err != nil {
		b.waits(ctx, "the log", err, retry)
		return nil
	}
	if found.unread != nil && found.log.stream() == b.record.Log && !b.WithoutStores && !timeIsOver(b.record, b.Clock.Now()) {
		b.waits(ctx, nativeStores, found.unread, retry)
		return nil
	}
	start, waited := found.start(stay, earlier, b.record.Log)
	since, err := b.firstUnread(ctx, start, waited)
	if err != nil {
		b.waits(ctx, "the log", err, retry)
		return nil
	}
	if path, end := b.legacyPath(ctx); path == nil {
		return end
	}
	record := endingBack(b.record, found, since, b.Clock.Now())
	b.say("place", startWords(start))
	b.say("topics", fmt.Sprintf("%d taken along", len(start.Topics)-len(b.notBrought(&start))))
	return b.write(ctx, record)
}

func (b *back) firstUnread(ctx context.Context, start native.TransferStart, waited bool) (time.Time, error) {
	if !waited {
		return time.Time{}, nil
	}
	next, err := b.NewSide.NextMessage(ctx, start.Seq)
	if err != nil || next == nil {
		return time.Time{}, err
	}
	return next.StoredAt, nil
}

func entryOf(owed *native.TransferEndOwed) *native.LogPlace {
	if owed.LogID == "" {
		return nil
	}
	return &native.LogPlace{LogID: owed.LogID, LogSeq: owed.LogSeq}
}

func fromOf(start native.TransferStart, log LogState) *native.LogPlace {
	switch {
	case start.Source == native.StartSourceEnd:
		return nil
	case start.Log != log.stream():
		start.Seq = log.beforeOldest()
	}
	return &native.LogPlace{LogID: log.ID, LogSeq: max(start.Seq, 1)}
}

func (b *back) askEnd(ctx context.Context) (native.MoveEndResult, LogState, error) {
	log, err := b.NewSide.Log(ctx)
	if err = cmp.Or(err, log.Unread); err != nil {
		return native.MoveEndResult{}, log, err
	}
	start := *b.record.Change.Start
	b.stay, b.stayKnown = start.Back.EndOwed.Stay, true
	result, err := b.NewSide.MoveEnd(ctx, b.Session, native.MoveEndRequest{
		RequestID: b.NewID(), Entry: entryOf(start.Back.EndOwed), Move: b.record.Change.Place, OldSideFrom: fromOf(start, log),
	})
	return result, log, err
}

func (b *back) passed(since *time.Time) bool {
	if since.IsZero() {
		*since = b.Clock.Now()
	}
	return b.Clock.Now().Sub(*since) >= askForEnd
}

func againAfter(err error) time.Duration {
	var refused *MoveEndRefused
	if errors.As(err, &refused) && refused.Again > 0 {
		return min(max(refused.Again, time.Second), longestRetry)
	}
	return retry
}

func isForGood(err error) bool {
	var refused *MoveEndRefused
	return errors.As(err, &refused) && refused.Code != native.SessionCallRefusalUnavailable
}

var errBadRequest = Reason{"bad_request", "the read service does not take the request of this command for the end of the session's list. Use the version of the command that belongs to the service"}

func (b *back) endList(ctx context.Context) *Result {
	if path, end := b.legacyPath(ctx); path == nil {
		return end
	}
	held := b.record.Change.Start.Source == native.StartSourceEnd
	result, log, err := b.askEnd(ctx)
	var unread error
	if held && log.ID != "" && (err != nil || result.Status == native.MoveEndStatusChanged) {
		var entries ListEntries
		entries, unread = b.NewSide.Entries(ctx, b.Session)
		held = unread != nil || entries.endOf(b.record.Change.Place) == nil
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil && held && unread == nil && isForGood(err):
		return b.end(ctx, &errBadRequest)
	case err != nil && (held || !isForGood(err) && !b.passed(&b.waiting)):
		b.waits(ctx, theReadService, err, againAfter(err))
		return nil
	case err != nil:
		return b.closeOwing(ctx, log, err)
	case result.Status == native.MoveEndStatusChanged:
		whom, end, err := b.correct(ctx)
		switch {
		case err == nil:
			return end
		case held || !b.passed(&b.waiting):
			b.waits(ctx, whom, err, retry)
			return nil
		}
		return b.closeOwing(ctx, log, err)
	case result.Status == native.MoveEndStatusLaterStay:
		return b.close(ctx, answered(b.record, result, nil, log))
	}
	b.waiting = time.Time{}
	record := answered(b.record, result, nil, log)
	subagents, more, err := b.subagents(ctx, record.Change.Start.Seq)
	if err != nil {
		b.waits(ctx, "the log", err, retry)
		return nil
	}
	if b.countWaits(ctx, result.Left) {
		return nil
	}
	return b.close(ctx, answered(b.record, result, leftOf(result.Left, subagents, more), log))
}

func (b *back) countWaits(ctx context.Context, left *native.MoveEndLeft) bool {
	if left != nil && left.Known || b.passed(&b.counting) {
		return false
	}
	b.pause(ctx, retry)
	return true
}

func (b *back) closeOwing(ctx context.Context, log LogState, err error) *Result {
	entries, unread := b.NewSide.Entries(ctx, b.Session)
	if unread == nil && entries.LogID != log.ID {
		b.waits(ctx, "the log", errLogReplaced, retry)
		return nil
	}
	standing, held := entries.endOf(b.record.Change.Place), b.record.Change.Start.Source == native.StartSourceEnd
	if unread != nil || entries.handover() != nil || held && standing == nil {
		whom, end, err := b.correct(ctx)
		if err != nil {
			b.waits(ctx, whom, err, retry)
		}
		return end
	}
	readable := log.Unread == nil || held || b.startStands(ctx, log)
	record := withStart(b.record, func(start *native.TransferStart, _ *native.TransferBack) {
		if held {
			start.Source, start.Seq, start.Log = native.StartSourceNewSide, standing.Seq, log.stream()
			return
		}
		if *start = atPresent(b.record, *start, log); !readable {
			start.Source, start.Reason, start.Seq = native.StartSourceNone, cmp.Or(start.Reason, native.FloorUnknownUnreadable), log.beforeOldest()
		}
	})
	subagents, more, unread := b.subagents(ctx, record.Change.Start.Seq)
	if unread != nil {
		b.waits(ctx, "the log", unread, retry)
		return nil
	}
	b.refusedIt = isForGood(err)
	b.say("owed", fmt.Sprintf("the end of its list on native: %v", err))
	session, err := b.NewSide.Session(ctx, b.Session)
	counted := &native.MoveEndLeft{Known: err == nil && session != nil && session.ReplacedNone && entries.signedInOver() == 0 && b.record.Change.Start.Back.EndOwed.Stay > 0}
	return b.close(ctx, withStart(record, func(_ *native.TransferStart, back *native.TransferBack) {
		back.Left = leftOf(counted, subagents, more)
	}))
}

func (b *back) startStands(ctx context.Context, log LogState) bool {
	seq := b.record.Change.Start.Seq
	if seq < log.First {
		return true
	}
	stored, err := b.NewSide.NextMessage(ctx, seq-1)
	return err == nil && stored != nil && stored.Seq == seq && !stored.StoredAt.After(b.record.StepSince)
}

func (b *back) close(ctx context.Context, record native.Transfer) *Result {
	path, end := b.legacyPath(ctx)
	if path == nil {
		return end
	}
	record = b.owesComparison(ctx, record)
	if end := b.write(ctx, closedBack(record, path.newest(), b.Clock.Now())); end != nil {
		return end
	}
	b.say("closed", fmt.Sprintf("legacy serves %s from now on.", b.Session))
	return nil
}

func (b *back) owesComparison(ctx context.Context, record native.Transfer) native.Transfer {
	if back := record.Change.Start.Back; back != nil && back.Places != nil {
		return record
	}
	places, err := b.NewSide.Places(ctx, b.Session)
	if err != nil {
		return record
	}
	return withStart(record, func(_ *native.TransferStart, back *native.TransferBack) {
		back.Places = reading{places: &places}.comparison()
	})
}

var (
	errStillAnother = errors.New("it names another last entry than the log does")
	errLogReplaced  = errors.New("the log was replaced while it was read")
)

func (b *back) correct(ctx context.Context) (whom string, end *Result, err error) {
	owed, known := b.record.Change.Start.Back.EndOwed, b.named
	found, err := b.look(ctx, owed.Stay)
	b.named = known
	if err = cmp.Or(err, found.log.Unread); err != nil {
		return "the log", nil, err
	}
	var lostSince, unreadSince time.Time
	if last := found.entries.last(); last != nil && owed.LogID == found.entries.LogID && last.Seq < owed.LogSeq {
		lostSince = last.StoredAt
		if known != nil && known.Seq == owed.LogSeq {
			lostSince = known.StoredAt
		}
	}
	if b.record.State == native.TransferOpen {
		start, waited, anew := correctedStart(b.record, found)
		if anew && start.Reason == native.FloorUnknownUnreadable && !b.WithoutStores && !b.passed(&b.rereading) {
			return nativeStores, nil, found.unread
		}
		if unreadSince, err = b.firstUnread(ctx, start, waited); err != nil {
			return "the log", nil, err
		}
	}
	record := corrected(b.record, found, lostSince, unreadSince)
	if reflect.DeepEqual(record, b.record) {
		return theReadService, nil, errStillAnother
	}
	b.named, b.waiting = found.entries.last(), time.Time{}
	b.say("place", startWords(*record.Change.Start))
	return "", b.write(ctx, record), nil
}

func (b *back) settle(ctx context.Context) Result {
	last := b.Clock.Now().Add(placesWaitFor)
	for ctx.Err() == nil {
		change := b.record.Change
		if change == nil || change.Side != native.SideLegacy || change.Start == nil {
			break
		}
		var owed native.TransferBack
		if change.Start.Back != nil {
			owed = *change.Start.Back
		}
		places, now := owed.Places, b.Clock.Now()
		if places != nil && !now.Before(places.Until) {
			places = nil
		}
		owesEnd := owed.EndOwed != nil && !b.refusedIt
		if places == nil && (b.isEnded && !owesEnd || b.refusedIt || !now.Before(last)) {
			break
		}
		var end *Result
		switch {
		case owesEnd:
			end = b.settleEnd(ctx)
		case places == nil:
			end = b.seeEnd(ctx)
		}
		if end == nil && places != nil {
			end = b.settlePlaces(ctx, places.Since)
		}
		if end != nil {
			return *end
		}
	}
	result := b.done()
	if b.unseen {
		return Result{ExitOpen, result.Text + "  nobody could read whether its list on native has still ended. Run the same command again.\n"}
	}
	return result
}

func (b *back) seeEnd(ctx context.Context) *Result {
	log, err := b.NewSide.Log(ctx)
	var entries ListEntries
	if err == nil {
		entries, err = b.NewSide.Entries(ctx, b.Session)
	}
	if err != nil {
		b.unseen = true
		b.waits(ctx, "the log", err, pollSettle)
		return nil
	}
	b.isEnded, b.unseen = true, false
	last := entries.last()
	if last == nil || last.Kind() == listentry.MoveEnd || last.Kind() == listentry.OwnEnd || last.stay() >= b.record.Change.Place {
		return nil
	}
	b.say("end", "the log has lost the end of its list on native, so that list ends once more")
	return b.write(ctx, withStart(b.record, func(start *native.TransferStart, back *native.TransferBack) {
		back.EndOwed = reading{log: log, entries: entries}.owed(last.stay())
		if start.Source == native.StartSourceEnd {
			start.Source = native.StartSourceNewSide
		}
	}))
}

func (b *back) settleEnd(ctx context.Context) *Result {
	result, log, err := b.askEnd(ctx)
	switch {
	case ctx.Err() != nil:
		return nil
	case isForGood(err):
		b.refusedIt = true
		return nil
	case err != nil:
		b.waits(ctx, theReadService, err, max(againAfter(err), pollSettle))
		return nil
	case result.Status == native.MoveEndStatusChanged:
		whom, end, err := b.correct(ctx)
		if err != nil {
			b.waits(ctx, whom, err, retry)
		}
		return end
	}
	left := b.record.Change.Start.Back.Left
	if result.Status == native.MoveEndStatusEnded {
		if b.countWaits(ctx, result.Left) {
			return nil
		}
		var stored native.TransferLeft
		if left != nil {
			stored = *left
		}
		left = leftOf(result.Left, stored.Subagents, stored.MoreSubagents)
	}
	b.say("end", "its list on native has ended")
	return b.write(ctx, answered(b.record, result, left, log))
}

func (b *back) settlePlaces(ctx context.Context, since time.Time) *Result {
	old, err := b.OldSide.Look(ctx, b.Session)
	stands := err == nil && old.PlaceErr == nil && old.Place != nil && old.Place.Source != native.StartSourceNote
	if !stands {
		b.tell("for the listener to make the session's consumer, which it does once the program is connected")
		b.pause(ctx, pollSettle)
		return nil
	}
	same, mark := b.compare(ctx)
	if ctx.Err() != nil {
		return nil
	}
	var lost []native.TransferLoss
	if !same {
		lost = append(lost, native.TransferLoss{Since: since})
	}
	if mark != nil && (mark.Stay == b.stay || !b.stayKnown && mark.Stay < b.record.Change.Place) {
		lost = append(lost, owing(mark))
	}
	if !same {
		b.say("compared", "fan-out may have missed mail, and the agent is told")
	} else {
		b.say("compared", "fan-out had read all that the log holds")
	}
	return b.write(ctx, compared(b.record, lost))
}

func (b *back) compare(ctx context.Context) (same bool, mark *Mark) {
	for tries := 1; ; tries++ {
		same, mark, err := b.compareOnce(ctx)
		if err == nil || tries == triesOfCompare || ctx.Err() != nil {
			return same && err == nil, mark
		}
		b.waits(ctx, nativeStores, err, retry)
	}
}

var (
	errCannotCompare = errors.New("the log no longer holds all that fan-out read last")
	errTooMany       = fmt.Errorf("fan-out's second look is more than %d messages behind", comparesAtMost)
)

func (b *back) stands(ctx context.Context, log LogState, read LogMessage) (bool, error) {
	if read.StoredAt.IsZero() || read.Seq < log.First {
		return true, nil
	}
	now, err := b.NewSide.NextMessage(ctx, read.Seq-1)
	return err == nil && now != nil && now.Seq == read.Seq && now.StoredAt.Equal(read.StoredAt), err
}

func (b *back) compareOnce(ctx context.Context) (same bool, mark *Mark, err error) {
	mark, err = b.NewSide.Mark(ctx, b.Session)
	if err != nil {
		return false, nil, err
	}
	places, err := b.NewSide.Places(ctx, b.Session)
	if err != nil {
		return false, mark, err
	}
	log, err := b.NewSide.Log(ctx)
	if err = cmp.Or(err, log.Unread); err != nil {
		return false, mark, err
	}
	first, last := uint64(math.MaxUint64), uint64(0)
	sums := make([]LookSum, len(places.Each))
	start := b.record.Change.Start
	closedAt := start.Back.Places.Until.Add(-placesWaitFor)
	if start.Log == log.stream() && !log.keptSince(closedAt) {
		return false, mark, nil
	}
	for i, place := range places.Each {
		if sums[i] = b.NewSide.NewLookSum(); place.LogID != log.ID {
			return false, mark, errOtherStore
		}
		if b.Clock.Now().Sub(place.StoredAt) >= placeIsOld {
			return false, mark, nil
		}
		for _, read := range []LogMessage{{place.LookSeq, place.LookAt}, {place.Seq, place.At}} {
			if stands, err := b.stands(ctx, log, read); err != nil || !stands {
				return false, mark, err
			}
		}
		if place.Seq > place.LookSeq {
			first, last = min(first, place.LookSeq), max(last, place.Seq)
		}
	}
	if first < last && last-first > comparesAtMost {
		return false, mark, errTooMany
	}
	for at := first; at < last; {
		message, err := b.NewSide.NextMessage(ctx, at)
		if err != nil {
			return false, mark, err
		}
		if message == nil {
			break
		}
		for i, place := range places.Each {
			if message.Seq > place.LookSeq && message.Seq <= place.Seq {
				sums[i].Add(*message)
			}
		}
		at = message.Seq
	}
	now, err := b.NewSide.Log(ctx)
	if err != nil {
		return false, mark, err
	}
	if now.ID != log.ID || last > 0 && now.First > first+1 {
		return false, mark, errCannotCompare
	}
	for i, place := range places.Each {
		if sums[i].String() != place.LookSum {
			return false, mark, nil
		}
	}
	return true, mark, nil
}
