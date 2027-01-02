package rolelease

import "time"

// Act is a kind of act for a role, or of a call that asks for one. None of these rules lets an act of another kind
// go on.
type Act string

const (
	// ActMessage stores a message for a role, as a send does.
	ActMessage Act = "message"
	ActClaim   Act = "claim"
	ActRenewal Act = "renewal"
	ActRelease Act = "release"
	// ActGiveOut gives waiting messages to the holder of a role.
	ActGiveOut Act = "give_out"
	// ActReceipt and ActRefusal end a copy for its holder, in the store where it lies. Each side takes them, also while
	// the other one serves: a holder can confirm a copy after its group has moved. Whether the caller holds the role is
	// then for the side that serves to say. Where the copy is gone the answer is done.
	ActReceipt Act = "receipt"
	ActRefusal Act = "refusal"
	// ActHeartbeat names the roles that a session holds.
	ActHeartbeat Act = "heartbeat"
	// ActReadHolder says who holds a role.
	ActReadHolder Act = "read_holder"
	// ActAnswer is any other answer that writes nothing, such as that of a claim that is refused, or of a release that
	// finds nothing.
	ActAnswer Act = "answer"
)

// GoOn says whether a side may go on with an act.
type GoOn uint8

const (
	// GoOnUnknown is for what nobody can tell. A caller hears "try again", an act without a caller holds still, and
	// both raise the alarm.
	GoOnUnknown GoOn = iota
	GoOnNow
	// GoOnReadLeader asks for the note at the leader, and for the same question once more.
	GoOnReadLeader
	// GoOnWait waits for the end of a stop, which gives the note another number.
	GoOnWait
	// GoOnElsewhere leaves the act to the other side. In a stop it is said of a heartbeat alone: the side that the
	// group leaves knows its holders.
	GoOnElsewhere
)

func (s GroupSight) cutOff(own Side) bool {
	serves := s.Note.Side == own && !s.Note.Stopped
	return s.Cutoff.Known && (s.Cutoff.Number > s.Note.Number || serves && s.Cutoff.Number > 0 && s.Cutoff.Number == s.Note.Number)
}

// MayGoOn says whether the side own may go on with an act. The cutoff counts only for the side that would do the act:
// where the other side serves, or the act waits, it need not be read.
func MayGoOn(act Act, own Side, sight GroupSight) GoOn {
	note, cutoff := sight.Note, sight.Cutoff
	goesInStop, needsLeader := false, false
	switch act {
	case ActMessage, ActClaim, ActRenewal, ActRelease:
	case ActReceipt, ActRefusal:
		goesInStop = true
	case ActHeartbeat:
		goesInStop, needsLeader = true, note.Stopped || cutoff.Number == 0
	case ActGiveOut, ActReadHolder, ActAnswer:
		needsLeader = cutoff.Number == 0
	default:
		return GoOnUnknown
	}
	switch {
	case !own.known() || !note.Side.known():
		return GoOnUnknown
	case sight.cutOff(own) && note.AtLeader:
		return GoOnUnknown
	case sight.cutOff(own):
		return GoOnReadLeader
	case note.Side != own && (!note.Stopped || act == ActHeartbeat):
		return GoOnElsewhere
	case note.Stopped && (note.Side != own || !goesInStop):
		return GoOnWait
	case !cutoff.Known:
		return GoOnUnknown
	case needsLeader && !note.AtLeader:
		return GoOnReadLeader
	}
	return GoOnNow
}

// Written is what the record of the holder says, read at the leader after a claim, a renewal or a release.
type Written uint8

const (
	// WrittenUnknown is a record that was not read.
	WrittenUnknown Written = iota
	// WrittenStands says what the act wrote. It is also for a claim that wrote nothing, since the record named its
	// session already and still does.
	WrittenStands
	// WrittenRenewed names the holder of the act, by a later claim or renewal of its own. After a release that is
	// another holder like each other one.
	WrittenRenewed
	// WrittenReplaced says something else.
	WrittenReplaced
)

// LookInput is what a process knows after a claim, a renewal or a release. Before is what it went on by. After is what
// it read since, the record first, then the cutoff and then the note. Confirmed says that the store confirmed the
// write. An act that wrote nothing is not Confirmed.
type LookInput struct {
	Act       Act
	Before    GroupSight
	After     GroupSight
	Record    Written
	Confirmed bool
}

// Looked is what the look after a claim, a renewal or a release says.
type Looked uint8

const (
	// LookedUnknown is for what nobody can tell. The caller does not hear that its act is done.
	LookedUnknown Looked = iota
	// LookedDone is an act that counts. A caller that holds the role holds it with the epoch of the record.
	LookedDone
	// LookedReplaced is an act that counted, and that another one has replaced since. Its caller does not hold the role.
	LookedReplaced
	// LookedAgain is an act that does not count. The process does it again on the side that serves, as long as its
	// caller waits.
	LookedAgain
)

// Look judges a claim, a renewal or a release before its caller hears of it.
func Look(in LookInput) Looked {
	switch in.Act {
	case ActClaim, ActRenewal, ActRelease:
	default:
		return LookedUnknown
	}
	before, after := in.Before, in.After
	own := in.Record == WrittenStands || in.Record == WrittenRenewed && in.Act != ActRelease
	replaced := in.Record == WrittenReplaced || in.Record == WrittenRenewed && in.Act == ActRelease
	switch asksNote := in.Act != ActRenewal || after.Cutoff.Number == 0; {
	case !before.Cutoff.Known || !after.Cutoff.Known:
		return LookedUnknown
	case before.Cutoff != after.Cutoff:
		return LookedAgain
	case asksNote && (!before.Note.Side.known() || !after.Note.Side.known() || !after.Note.AtLeader):
		return LookedUnknown
	case asksNote && !before.Note.servedAs(after.Note), replaced && !in.Confirmed:
		return LookedAgain
	case replaced:
		return LookedReplaced
	case own:
		return LookedDone
	}
	return LookedUnknown
}

// Route is what a side does with a call.
type Route uint8

const (
	// RouteUnknown is for what nobody can tell: the caller hears "try again", with the alarm.
	RouteUnknown Route = iota
	RouteServe
	// RouteReadLeader asks for the note at the leader, and for the same question once more.
	RouteReadLeader
	// RouteKeep keeps the call until the note has another number, and asks again then. The caller hears "try again"
	// once its time is over.
	RouteKeep
	// RoutePassOn hands the call to the other side.
	RoutePassOn
	// RouteSideChanged gives the call back to the side that passed it on (native.RoleSideChangedHeader). That side reads
	// the note at the leader and asks again.
	RouteSideChanged
	RouteTryAgain
)

// RouteCall says what the side own does with a call. passedOn says that the other side passed the call on to it.
//
// A heartbeat is no such call: it names the roles of both groups, and its side asks MayGoOn for each. Neither is the
// question for all holders, which is about both groups too.
func RouteCall(call Act, own Side, passedOn bool, sight GroupSight) Route {
	switch MayGoOn(call, own, sight) {
	case GoOnNow:
		return RouteServe
	case GoOnReadLeader:
		return RouteReadLeader
	case GoOnWait:
		return RouteKeep
	case GoOnElsewhere:
		switch {
		case call == ActReceipt, call == ActRefusal:
			return RouteServe
		case passedOn && sight.Note.AtLeader:
			return RouteSideChanged
		case passedOn:
			return RouteReadLeader
		case call == ActMessage, call == ActReadHolder, own == SideListener && (call == ActClaim || call == ActRelease):
			return RoutePassOn
		}
		return RouteTryAgain
	}
	return RouteUnknown
}

// MayEndForAge says whether the side own may end a message that is old enough. byMover says that a mover wrote the
// copy (CopyRecord.Move and native.RoleMoveHeader).
func MayEndForAge(own Side, byMover bool, sight GroupSight) bool {
	note := sight.Note
	if !own.known() || !note.Side.known() || note.Stopped || note.Unfinished || !sight.Cutoff.Known || sight.cutOff(note.Side) {
		return false
	}
	return !byMover || note.Side == own
}

const stopLimit = time.Second

// GiveUpStop is the note that ends a stop which has lasted too long, and false while nobody may write it. The caller
// writes its Side, its Number and its Place, and leaves out the start time, the goal and how far the mover has read.
//
// firstStore says that the first store of the note answered in the read that gave note. A store that does not exist
// has not answered. known is how long this process has known the number of note.
func GiveUpStop(note GroupNote, firstStore bool, known time.Duration) (GroupNote, bool) {
	if !note.Side.known() || !note.Stopped || !firstStore || known < stopLimit {
		return GroupNote{}, false
	}
	return GroupNote{Side: note.Side, Number: note.Number + 1, Place: note.Place}, true
}
