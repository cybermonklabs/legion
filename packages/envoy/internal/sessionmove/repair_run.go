package sessionmove

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repair is one call of the operator that makes the record of Session say again what the sign-in service, the log and
// the two sides show. It takes no side. Served counts as in a Command. OldPathEnded says that the stack has ended its
// old path, which a restored sign-in service does not know. Check writes nothing. AtPath and AtLinkSHA256, both or
// neither, are the path of Session and the SHA-256 of its link, in lower-case hexadecimal characters, when somebody
// decided on the repair: the run replaces no other link, and writes nothing where one of them is another one by now.
type Repair struct {
	Session      string
	Served       Roles
	OldPathEnded bool
	Check        bool
	AtPath       native.Side
	AtLinkSHA256 string
}

const (
	firstReadsLast   = 3 * time.Minute
	triesOfARepair   = 10
	setAsideWords    = "Set the session aside with --all and --without, end its agent, and give the agent a new session"
	otherPathWords   = "another request has changed its path meanwhile. The same command goes by the path that stands then"
	repairTheSession = "envoy-admin session repair gives it a new one"
)

var notAsListed = Reason{"not_as_listed", "its path or the link of its path is no longer the one that --at-path and --at-link-sha256 name. Read both again, and decide again"}

type repairing struct {
	oldPathEnded bool
	stands       bool
	letter       bool
	leavesMail   bool
	newLink      string
	untold       []native.TransferLoss
	atPath       native.Side
	atLinkSHA256 string
}

func (p *repairing) isListed(path Path) bool {
	sum := sha256.Sum256([]byte(path.Link))
	return p.atLinkSHA256 == "" || path.Link != "" && path.Path == string(p.atPath) && hex.EncodeToString(sum[:]) == p.atLinkSHA256
}

func (p *repairing) pathHasChanged() *Reason {
	if p.atLinkSHA256 != "" {
		return &notAsListed
	}
	return &Reason{"other_path", otherPathWords}
}

// Repair does one call for one session. It ends when one side serves the session again, when only a person can go on,
// or when ctx ends. The next call goes on from the record.
func (m Mover) Repair(ctx context.Context, c Repair) Result {
	return m.repairer(c).repairs(ctx)
}

func (m Mover) repairer(c Repair) *run {
	return &run{
		Mover: m, Command: Command{Session: c.Session, Served: c.Served, Check: c.Check}, id: m.NewID(),
		repair: &repairing{oldPathEnded: c.OldPathEnded, atPath: c.AtPath, atLinkSHA256: c.AtLinkSHA256},
	}
}

func (r *run) repairs(ctx context.Context) Result {
	for tries := 0; ; {
		end, waited := r.repairOnce(ctx)
		if end != nil {
			return *end
		}
		if tries++; waited {
			tries = 0
		}
		if tries == triesOfARepair {
			return r.refuse(ctx, Reason{"other_runs", "its path, its record or the log changes again and again. End each other run for it first"})
		}
	}
}

func (r *run) repairOnce(ctx context.Context) (end *Result, waited bool) {
	refuse := func(why Reason) (*Result, bool) {
		if ctx.Err() != nil {
			return r.end(ctx, nil), false
		}
		result := r.refuse(ctx, why)
		return &result, false
	}
	entry, entries, path, unread := r.firstReads(ctx)
	if unread != nil {
		return refuse(*unread)
	}
	found, against := judge(r.Session, path, entry, entries.last())
	newest := path.newest()
	switch {
	case against != nil:
		return refuse(*against)
	case found == isInOrder:
		result := r.inOrder(ctx, path, entry, entries.last())
		return &result, false
	case r.repair.newLink != "":
		return refuse(Reason{"other_runs", "its path, its record or the log has changed since this run gave the path a new link, and a run gives only one. End each other run for it first"})
	case !r.repair.isListed(path):
		return refuse(notAsListed)
	case r.repair.oldPathEnded && newest != nil && newest.Side == native.SideLegacy:
		return refuse(Reason{"old_path_ended", fmt.Sprintf("the sign-in service names %s, and the old path has ended, so nobody knows what came after. %s", changeWords(newest), setAsideWords)})
	case found == goesOn:
		result := r.goOnWith(ctx, entry)
		return &result, false
	}
	seen, unread := r.gather(ctx, path, entry, entries)
	switch {
	case unread != nil:
		return refuse(*unread)
	case seen.found.log.ID != entries.LogID:
		r.waits(ctx, "the log", errLogReplaced, retry)
		return nil, false
	}
	r.repair.letter, r.repair.leavesMail = seen.letterMayBeOwed(), seen.leavesMailOnLegacy()
	r.say("found", fmt.Sprintf("the record %s. The sign-in service: %s", r.foundWords(entry), signInWords(path)))
	r.repair.sayToTell(r.say)
	if end := r.mayWrite(ctx); end != nil {
		return end, false
	}
	record := seen.newRecord(r.NewID(), path.Link, r.Clock.Now())
	r.repair.untold = seen.untold(record)
	if r.Check {
		result := r.wouldRepair(record, seen.old)
		return &result, false
	}
	if (record.State == native.TransferClosed || r.repair.untold != nil) && newest != nil && newest.Side == native.SideLegacy && !newest.Ended {
		r.tell("for the native logins to end, which takes up to 12 minutes")
		r.pause(ctx, pollLogins)
		return nil, true
	}
	link, refusal := r.fence(ctx, path)
	if refusal != nil {
		return refuse(*refusal)
	}
	if record.State == native.TransferOpen {
		record.PathLink = cmp.Or(link, newest.Link)
	}
	r.revision = entry.Revision
	if r.repair.untold != nil {
		r.hold(atStep(record, native.TransferStepRead, r.Clock.Now()), entry.Revision)
	} else if end := r.write(ctx, record); end != nil {
		return end, false
	}
	if record.State == native.TransferClosed {
		r.repair.stands = true
		return nil, false
	}
	r.say("opened", fmt.Sprintf("%s goes on as a move. Nobody serves %s now. Its mail is kept.", changeWords(newest), r.Session))
	result := r.goOnToEnd(ctx)
	return &result, false
}

func (r *run) goOnWith(ctx context.Context, entry Entry) Result {
	r.hold(entry.Record, entry.Revision)
	if r.To = entry.Record.To; r.To == native.SideLegacy {
		return (&back{run: r}).takeOver(ctx)
	}
	result := r.takeOver(ctx)
	if !r.Check || result.Code != ExitDone || !goesForward(entry.Record) {
		return result
	}
	var old OldState
	err := r.firstRead(ctx, "the old side", func() (err error) {
		if old, err = r.lookFor(ctx, entry.Record); err == nil && !errors.Is(old.ListErr, ErrBadRow) {
			err = old.ListErr
		}
		return err
	}, func(err error) bool { return errors.Is(err, ErrDenied) })
	if err != nil {
		return Result{ExitRefused, result.Text + "Nobody can tell whether a role would hold it open:\n" + unreadReason("old_side_unread", "", "", err).line()}
	}
	return r.wouldGoOn(result.Text, old)
}

func goesForward(record native.Transfer) bool {
	return !record.Delete && record.Step != native.TransferStepOldSide && (record.Request == nil || record.Request.To == native.SideNative)
}

func (r *run) goOnToEnd(ctx context.Context) Result {
	r.moved = true
	if r.To = r.record.To; r.To == native.SideLegacy {
		return (&back{run: r}).goOn(ctx)
	}
	return r.goOn(ctx)
}

func (r *run) inOrder(ctx context.Context, path Path, entry Entry, last *ListEntry) Result {
	r.To, r.record, r.revision = entry.Record.To, entry.Record, entry.Revision
	if r.Check && isOwing(entry.Record, last, r.Clock.Now()) {
		if lacksEnd(last, entry.Record.Change) {
			r.record = withStart(r.record, func(_ *native.TransferStart, back *native.TransferBack) {
				back.EndOwed = &native.TransferEndOwed{Stay: last.stay()}
			})
		}
		return r.wouldBe()
	}
	settled := Result{Code: ExitDone}
	if change := entry.Record.Change; change != nil && change.Side == native.SideLegacy && change.Start != nil && !r.Check {
		settled = (&back{run: r}).settle(ctx)
	}
	if r.repair.stands || r.revision != entry.Revision || settled.Code != ExitDone {
		return cmp.Or(settled, r.done())
	}
	return Result{ExitDone, fmt.Sprintf("in order: %s. Nothing was written.\n", servesWords(r.Session, sideOf(entry.Record, path.Path), entry.Record.Change))}
}

func (r *run) firstRead(ctx context.Context, whom string, read func() error, isFinal func(error) bool) error {
	for began := r.Clock.Now(); ; {
		err := read()
		if err == nil || isFinal(err) || ctx.Err() != nil || r.Clock.Now().Sub(began) >= firstReadsLast {
			return err
		}
		r.waits(ctx, whom, err, retry)
	}
}

func isListFault(err error) bool { return errors.Is(err, ErrBadList) || errors.Is(err, ErrDenied) }

var badList = Reason{"list_damaged", fmt.Sprintf("%v. Use the newest version of this command, or recover the log", ErrBadList)}

func (r *run) firstReads(ctx context.Context) (entry Entry, entries ListEntries, path Path, unread *Reason) {
	err := r.firstRead(ctx, "the records", func() (err error) {
		entry, err = r.Records.Read(ctx, r.Session)
		return err
	}, isRecordFault)
	if r.stored, r.storedErr = entry, err; err != nil {
		why := recordFault(err)
		return entry, entries, path, &why
	}
	err = r.firstRead(ctx, "the log", func() (err error) {
		entries, err = r.NewSide.Entries(ctx, r.Session)
		return err
	}, isListFault)
	switch {
	case errors.Is(err, ErrBadList):
		return entry, entries, path, &badList
	case err != nil:
		why := unreadReason("log_unread", "the log does not answer: ", "", err)
		return entry, entries, path, &why
	}
	path, unread = r.firstPath(ctx)
	return entry, entries, path, unread
}

func (r *run) firstPath(ctx context.Context) (path Path, unread *Reason) {
	var refused *Refused
	err := r.firstRead(ctx, "the sign-in service", func() (err error) {
		if path, err = r.SignIn.Read(ctx, r.Session); err == nil && path.Path == PathUnknown {
			err = errUnknownPath
		}
		return err
	}, func(err error) bool { return errors.As(err, &refused) })
	var silent *Unanswered
	switch {
	case refused != nil:
		why := refusalReason(refused.Code, native.SideNative)
		return path, &why
	case errors.Is(err, errUnknownPath):
		return path, &Reason{"path_unknown", "the sign-in service does not know the word that it stores for the path. Use the release that wrote it"}
	case errors.As(err, &silent) && silent.Code == TryAgain:
		return path, &Reason{"sign_in_unread", "the sign-in service names no path now. If it was restored, run the command with --all first"}
	case err != nil:
		return path, &Reason{"sign_in_unread", "the sign-in service does not answer: " + err.Error()}
	case path.Link == "" && path.Path != PathNone:
		return path, &Reason{"sign_in_too_old", "the sign-in service does not name the link of its path. Update the service first"}
	}
	r.path, r.newest = path.Path, path.newest()
	return path, nil
}

func (r *run) gather(ctx context.Context, path Path, entry Entry, entries ListEntries) (evidence, *Reason) {
	e := evidence{session: r.Session, path: path, entry: entry, oldPathEnded: r.repair.oldPathEnded}
	isDenied := func(err error) bool { return errors.Is(err, ErrDenied) }
	b := &back{run: r}
	err := r.firstRead(ctx, nativeStores, func() (err error) {
		e.found = reading{entries: entries}
		if e.found.log, err = r.NewSide.Log(ctx); err != nil || path.newest() == nil {
			return err
		}
		err = e.found.log.Unread
		if err == nil {
			err = b.lookAtStores(ctx, &e.found)
		}
		return err
	}, isDenied)
	if err != nil {
		why := unreadReason("stores_unread", nativeStores+" cannot be read: ", "", err)
		return e, &why
	}
	if !r.OldSide.CanName(r.Session) {
		return e, nil
	}
	err = r.firstRead(ctx, "the old side", func() (err error) {
		if e.old, err = r.OldSide.Look(ctx, r.Session); err == nil && !errors.Is(e.old.ListErr, ErrBadRow) {
			err = e.old.ListErr
		}
		return cmp.Or(err, e.old.PlaceErr)
	}, isDenied)
	if err != nil && !errors.Is(err, ErrChanging) && !errors.Is(err, ErrOldEnd) {
		why := unreadReason("old_side_unread", "", "", err)
		return e, &why
	}
	return e, nil
}

func (r *run) fence(ctx context.Context, path Path) (link string, refusal *Reason) {
	if path.Link == "" {
		return "", nil
	}
	r.repair.newLink = "may have"
	link, err := r.Operator.NewLink(ctx, r.Session, native.Side(path.Path), path.Link)
	var refused *Refused
	switch {
	case err == nil:
		r.repair.newLink = "has"
		r.say("fenced", "requests from before are void")
		return link, nil
	case !errors.As(err, &refused):
		return "", &Reason{"link_unanswered", "the sign-in service gave no clear answer to the request for a new link, and a run sends it only once: " + err.Error()}
	}
	r.repair.newLink = ""
	switch refused.Code {
	case "other_path", "no_path":
		return "", r.repair.pathHasChanged()
	case "not_operator":
		return "", &Reason{"not_operator", "the sign-in service does not take the token of --operator-token-file as the operator's, and only the operator gives a path a new link"}
	}
	why := refusalReason(refused.Code, native.Side(path.Path))
	return "", &why
}

func (r *run) writtenWords() string {
	did := cmp.Or(r.repair, &repairing{})
	switch {
	case did.newLink == "" && !did.stands:
		return "Nothing was written."
	case did.newLink == "":
		return "Its record was written."
	case did.stands:
		return fmt.Sprintf("The path %s a new link, and its record was written.", did.newLink)
	}
	return fmt.Sprintf("The path %s a new link, and no record was written.", did.newLink)
}

func (r *run) readForward(ctx context.Context) *Result {
	if r.excused >= time.Minute {
		return r.write(ctx, atStep(r.record, r.record.Step, r.record.StepSince.Add(r.excused)))
	}
	old, err := r.lookFor(ctx, r.record)
	noRow := errors.Is(old.ListErr, ErrBadRow)
	switch {
	case err != nil:
	case old.ListErr != nil && !noRow:
		err = old.ListErr
	case !timeIsOver(r.record, r.now()):
		err = old.PlaceErr
	}
	if err != nil {
		r.waits(ctx, "the old side", err, retry)
		return nil
	}
	var lost []native.TransferLoss
	if noRow {
		old.Topics, old.ListErr = nil, nil
		lost = []native.TransferLoss{{Since: r.record.Change.At.Add(-logKeeps), OpenStart: true}}
		r.say("topics", "nobody knows any longer which it followed, so it goes on without them, and the agent is told")
	}
	if old.Log != r.record.Log {
		old.Place, old.Lost = nil, native.FloorUnknownStreamReplaced
	}
	list := r.Served.sort(r.Session, old)
	if len(list.against) > 0 && !r.repair.oldPathEnded {
		return r.end(ctx, oneReason(list.against))
	}
	list = list.fitted()
	r.behind = list.behind
	outcome, ok := r.ask(ctx, native.SideNative)
	if !ok {
		return nil
	}
	taken := Take(r.record, outcome, r.Clock.Now())
	if taken.Again || taken.Person != nil || taken.Record.Step != native.TransferStepRead {
		return r.apply(ctx, taken, retry)
	}
	return r.permit(ctx, taken.Record, old, list, lost...)
}
