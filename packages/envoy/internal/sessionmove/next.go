package sessionmove

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Act is what a run does next about an open record.
type Act int

const (
	// ActNone is a closed record.
	ActNone Act = iota
	// ActSend sends the request that the record holds.
	ActSend
	// ActLogins repeats the request of the change until no login from before it can live.
	ActLogins
	// ActRead reads the place and the topics, and permits the delete of the old consumer.
	ActRead
	// ActTurnBack gives up the read, since its time is over.
	ActTurnBack
	// ActDelete waits until the old consumer is gone, and closes the record with the native side.
	ActDelete
	// ActOldSide closes the record with the old side.
	ActOldSide
)

// TimeToRead is how long a run tries to read the place and the topics before it turns back.
const TimeToRead = 15 * time.Minute

const logKeeps = 72 * time.Hour

// Next names the next act from the record and the time alone. A request that has no answer comes
// before every time limit, since it can still take effect.
func Next(record native.Transfer, now time.Time) Act {
	switch {
	case record.State != native.TransferOpen:
		return ActNone
	case record.Request != nil:
		return ActSend
	}
	switch record.Step {
	case native.TransferStepLogins:
		return ActLogins
	case native.TransferStepRead:
		if timeIsOver(record, now) {
			return ActTurnBack
		}
		return ActRead
	case native.TransferStepDelete:
		return ActDelete
	}
	return ActOldSide
}

func timeIsOver(record native.Transfer, now time.Time) bool {
	return !now.Before(record.StepSince.Add(TimeToRead))
}

// Outcome is the sign-in service's answer to a request for the path To: Answer, or Refused.
type Outcome struct {
	To      native.Side
	Answer  Answer
	Refused *Refused
}

// Taken is the record after an answer, and what follows for the run. Again says that the same request
// has to be sent once more, Waits what it waits for where that is not the end of the old logins, Person
// why the record stays open until a person has acted, Forward that the old path has ended, so there is
// no way back any more, and Why why the session ends on the old side.
type Taken struct {
	Record  native.Transfer
	Again   bool
	Waits   error
	Person  *Reason
	Forward bool
	Why     *Reason
}

// Take gives the record after an answer of the sign-in service. The link of the path changes only
// with a change that the record does not hold yet: a repeated answer names the link of a change that
// can be older than the present one, and the way back must not name it.
func Take(record native.Transfer, outcome Outcome, now time.Time) Taken {
	if outcome.Refused != nil {
		return takeRefusal(record, outcome, now)
	}
	answer := outcome.Answer
	if answer.Path == PathUnknown {
		return Taken{Record: record, Again: true, Waits: errUnknownPath}
	}
	if held := record.Change; held == nil || held.TransferID != answer.Change.TransferID || held.Link != answer.Change.Link {
		record = withChange(record, answer.Change)
		record.PathLink = answer.Change.Link
	}
	record.Request = nil
	switch onOld := isOldPath(answer.Path); {
	case answer.Change.Side == native.SideLegacy:
		return Taken{Record: atStep(record, native.TransferStepOldSide, now)}
	case onOld && record.Delete:
		return Taken{Record: record, Person: wrongPath(answer.Path, native.SideNative)}
	case onOld:
		return Taken{Record: atStep(record, native.TransferStepOldSide, now), Why: &Reason{"other_path", "another request has set its path to legacy"}}
	case record.Step == native.TransferStepAsk:
		return Taken{Record: atStep(record, native.TransferStepLogins, now)}
	case record.Step != native.TransferStepLogins:
		return Taken{Record: record}
	case answer.Change.Ended:
		return Taken{Record: atStep(record, native.TransferStepRead, now)}
	}
	return Taken{Record: record, Again: true}
}

func takeRefusal(record native.Transfer, outcome Outcome, now time.Time) Taken {
	refused, moved := outcome.Refused, isOwn(record.Change, record)
	why := refusalReason(refused.Code, outcome.To)
	ended := func() Taken {
		record.Request = nil
		return Taken{Record: atStep(record, native.TransferStepOldSide, now), Why: &why}
	}
	path := refused.Path
	switch refused.Code {
	case "change_open":
		return Taken{Record: record, Again: true, Waits: errChangeOpen}
	case "not_offered", "program_too_old", "transfer_used":
		if !moved {
			return ended()
		}
	case "no_path":
		if path == "" {
			path = PathNone
		}
	case "other_path":
	case "old_path_ended":
		if path == "" {
			path = string(native.SideNative)
		}
		if path == string(native.SideNative) && outcome.To == native.SideLegacy {
			return Taken{Record: record, Forward: true}
		}
	default:
		return Taken{Record: record, Person: &why}
	}
	switch {
	case path == "" || path == PathUnknown:
		return Taken{Record: record, Again: true, Waits: errUnknownPath}
	case isOldPath(path) && !record.Delete:
		return ended()
	case isOldPath(path):
		return Taken{Record: record, Person: wrongPath(path, native.SideNative)}
	case refused.Code == "other_path" && record.Delete:
		record.Request = nil
		return Taken{Record: record}
	case refused.Code == "other_path":
		return Taken{Record: record, Person: wrongPath(path, native.SideLegacy)}
	}
	return Taken{Record: record, Person: &why}
}

func isOldPath(path string) bool { return path == string(native.SideLegacy) || path == PathNone }

func isOwn(change *native.TransferChange, record native.Transfer) bool {
	return change != nil && change.TransferID == record.TransferID
}

func changeOf(c Change, record native.Transfer) *native.TransferChange {
	change := &native.TransferChange{TransferID: c.TransferID, Place: c.Place, Link: c.Link, At: c.At, Side: c.Side}
	if record.Delete && c.Side == native.SideNative {
		change.Start = record.Change.Start
	}
	if from := stayOnOldSide(record); from != nil && c.Side == native.SideLegacy && from.Stay() <= c.Place {
		change.Start = from.Start
		if from.Stay() != c.Place {
			change.Continues = from.Stay()
		}
	}
	return change
}

func stayOnOldSide(record native.Transfer) *native.TransferChange {
	for _, change := range []*native.TransferChange{record.Before, record.Change} {
		if change != nil && change.Side == native.SideLegacy && change.Start != nil {
			return change
		}
	}
	return nil
}

func withChange(record native.Transfer, c Change) native.Transfer {
	change := changeOf(c, record)
	switch held := record.Change; {
	case change.Side == native.SideLegacy, change.Start != nil:
		record.Before = nil
	case held != nil && held.Start != nil && !isOwn(held, record):
		record.Before = held
	}
	record.Change = change
	return record
}

func atStep(record native.Transfer, step native.TransferStep, now time.Time) native.Transfer {
	record.Step, record.StepSince = step, now
	return record
}

func turnBack(record native.Transfer) native.Transfer {
	record.Request = &native.TransferRequest{To: native.SideLegacy, After: record.PathLink}
	return record
}

func permitDelete(record native.Transfer, old OldState, topics []string, now time.Time) native.Transfer {
	start := &native.TransferStart{Log: old.Log, Topics: topics}
	from := stayOnOldSide(record)
	switch {
	case old.PlaceErr == nil && old.Place == nil && from != nil && from.Start.Log == old.Log:
		start.Seq, start.At, start.Source, start.Reason = from.Start.Seq, from.Start.At, from.Start.Source, from.Start.Reason
		if start.Source == native.StartSourceEnd {
			start.Source = native.StartSourceNewSide
		}
	case old.PlaceErr != nil:
		start.Reason = native.FloorUnknownUnreadable
	case old.Place == nil:
		start.Reason = old.Lost
	default:
		start.Seq, start.Source = old.Place.Seq, old.Place.Source
	}
	if start.Reason != "" && start.At.IsZero() {
		start.Source = native.StartSourceNone
		if old.First > 0 {
			start.Seq = old.First - 1
		}
	}
	start.Lost = untold(from, old.Told)
	if len(old.Regained) > 0 {
		start.Lost = joined(append(start.Lost, native.TransferLoss{Since: from.At})...)
	}
	change := *record.Change
	change.Start = start
	record.Change, record.Before, record.Request, record.Delete, record.Kept = &change, nil, nil, true, false
	return atStep(record, native.TransferStepDelete, now)
}

func closed(record native.Transfer) native.Transfer {
	record.State, record.Step, record.StepSince = native.TransferClosed, "", time.Time{}
	record.Request, record.PathLink, record.Delete = nil, "", false
	return record
}

func closeNative(record native.Transfer, newest *Change) native.Transfer {
	if newest.Link != record.Change.Link {
		record.Change = changeOf(*newest, record)
	}
	return closed(record)
}

func closeOld(record native.Transfer, newest *Change, kept bool) native.Transfer {
	switch {
	case newest != nil:
		record = withChange(record, *newest)
	case record.Before != nil:
		record.Change, record.Before = record.Before, nil
	case isOwn(record.Change, record) && record.Change.Start == nil:
		record.Change = nil
	}
	record.Kept = kept && stayOnOldSide(record) == nil
	return closed(record)
}

func untold(from *native.TransferChange, told Told) []native.TransferLoss {
	if from == nil {
		return nil
	}
	var lost, since native.TransferLoss
	var back native.TransferBack
	start := from.Start
	if len(start.Lost) > 0 {
		lost = start.Lost[0]
	}
	if start.Back != nil {
		back = *start.Back
	}
	if told.Stay == from.Stay() && !start.TellsMore(told.LostSince, told.WentToSince) {
		return nil
	}
	if start.Reason != "" || back.Left != nil && !back.Left.Known {
		since.Since = start.At.Add(-logKeeps)
	}
	all := []native.TransferLoss{lost, since, {Since: back.UnreadSince}}
	if back.WentTo != nil {
		all = append(all, native.TransferLoss{Since: back.WentTo.Since})
	}
	if back.Places != nil {
		all = append(all, native.TransferLoss{Since: back.Places.Since})
	}
	if back.Left != nil {
		all = append(all, native.TransferLoss{Since: back.Left.OldestAt})
	}
	return joined(all...)
}
