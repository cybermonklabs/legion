package rolelease

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/sessiontiming"
)

const clocksApart = 10 * time.Second

// AnswerKeys is the filter of the answers to all suspend marks, which stand under native.RolesKey.
const AnswerKeys = native.MarkKindRoles + ".>"

// MarkName names a suspend mark: the session, and the owner that writes the mark.
type MarkName struct{ Owner, Session string }

// NoMark is the id of no mark. An answer with it says nothing to an owner.
const NoMark = "00000000000000000000000000000000"

// MarkedRole is a role of a session that has a suspend mark. Owner is the one that its holder names. Kept says
// that a loss of the leases would leave the role with the session. Waits says whether a message waits that the
// session may see, and Since when the first one was stored.
type MarkedRole struct {
	Owner string
	Kept  bool
	Waits Answer
	Since time.Time
}

// AnswerInput is the suspend mark that an owner set, with what the stores say about the roles of its session.
// Given is the answer that stands. Undecodable says that nobody can decode it; Given then has its id alone, and is nil if
// it names none. Served is false while a group is not with the service, or may be about to leave
// it. Whole says that Roles has every role of the session, and that nothing was told since they were read. Fresh says
// that a call has just written what Roles says, so a pass may be about to answer without it. The two times are the
// last ones of both groups.
type AnswerInput struct {
	Owner        string
	Mark         Mark
	Given        *native.Answer
	Undecodable  bool
	Roles        []MarkedRole
	Whole        bool
	Fresh        bool
	Served       bool
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Now          time.Time
}

func (in AnswerInput) mail() (waits Answer, since time.Time, kept, foreign bool) {
	waits, kept = No, in.Whole
	for _, r := range in.Roles {
		if r.Owner != in.Owner {
			kept, foreign = false, true
			continue
		}
		kept = kept && r.Kept
		switch {
		case r.Waits == Yes && (waits != Yes || r.Since.Before(since)):
			waits, since = Yes, r.Since
		case r.Waits == Unknown && waits == No:
			waits = Unknown
		}
	}
	return waits, since, kept, foreign
}

func (in AnswerInput) doubtful(r MarkedRole) bool {
	return !r.Kept || r.Waits == Unknown || r.Waits == Yes && in.Mark.Stands == Unknown
}

// AnswerMark says what to do with the answer to a mark, and gives the answer to write. The owner freezes the
// agent on "nothing waits" and starts it on "waits since", so a doubt gives neither. "Waits since" stays
// until the end of its mark is known, since the owner may have been away when the message came and when it ended.
//
// A role that names another owner, or none, is a doubt: its owner alone may learn that mail waits there, and the
// agent must not sleep beside it. So it ends "nothing waits", whether mail waits there or not.
//
// The answer that stands is the proof that its mark once stood, so it stays until that mark is known to be over
// (Mark.Ends), and its agent counts as asleep: mail goes into it under the id that it names, also beside another
// mark. That one gets its answer once this one is gone. A spoiled mark starts the agent also without mail, since it
// would else sleep on beside an old answer. So does a restore beside an answer whose mark is missing: nobody knows
// whether that mark was set before it.
//
// Under an owner that is said to be gone nobody hears that nothing waits. It can be back, and its agent would freeze
// on an answer that goes as soon as the mark is lost.
//
// A call writes the answer that stands once more if it leaves a doubt: a role that a loss of the leases would take
// from the session, a role that it could not look into, or mail beside a mark that nobody can read. A pass that looked
// before then loses its write, and cannot say "nothing waits".
//
// An answer that nobody can decode is one like the others if it names its mark, since a later release can have written
// it: it may say "nothing waits", so what ends that ends it too. One that names none matches no end. It goes once no
// mark stands, and starts the agent beside one that does, since it may have said that mail waits.
func AnswerMark(in AnswerInput) (native.Answer, Tidy) {
	if in.Undecodable && in.Given == nil {
		return in.nameless()
	}
	next, do := in.answer()
	if do == Keep && in.Fresh && in.Given != nil && slices.ContainsFunc(in.Roles, in.doubtful) {
		if in.Undecodable {
			return native.Answer{ID: in.Given.ID, State: native.AnswerStateWaits, Since: in.Now}, Write
		}
		return *in.Given, Write
	}
	return next, do
}

func (in AnswerInput) nameless() (native.Answer, Tidy) {
	switch in.Mark.Stands {
	case No:
		return native.Answer{}, Delete
	case Yes:
		return native.Answer{ID: in.Mark.ID, State: native.AnswerStateWaits, Since: in.Now}, Write
	}
	return native.Answer{}, Keep
}

func (in AnswerInput) answer() (native.Answer, Tidy) {
	waits, since, kept, foreign := in.mail()
	id := in.Mark.ID
	switch {
	case in.Given != nil && in.Mark.Ends(in.Given.ID):
		return *in.Given, Delete
	case in.Given != nil && (in.Given.ID != NoMark || in.Mark.Stands != Yes):
		id = in.Given.ID
	case in.Mark.Stands != Yes:
		return native.Answer{}, Keep
	}
	given := in.Given != nil && in.Given.ID == id
	switch {
	case given && in.Given.State == native.AnswerStateWaits:
		return *in.Given, Keep
	case waits == Yes:
	case !in.Served, in.Mark.Spoiled, given && foreign:
		since = in.Now
	case in.Mark.Stands == Yes && in.Mark.SetAt.Before(in.RestoredAt.Add(clocksApart)):
		since = in.RestoredAt
	case in.Mark.Stands == No && !in.RestoredAt.IsZero():
		since = in.Now
	case !given && !in.Mark.OwnerGone && waits == No && kept && in.Now.Sub(in.LeasesLostAt) >= sessiontiming.LiveWindow:
		return native.Answer{ID: id, State: native.AnswerStateNone}, Write
	default:
		return native.Answer{}, Keep
	}
	return native.Answer{ID: id, State: native.AnswerStateWaits, Since: since}, Write
}

// Waiting says whether mail waits that a holder may see, and since when.
func Waiting(h Holder, mail []Unread, public Public) (waits Answer, since time.Time) {
	waits = No
	for _, u := range mail {
		switch holderSees(u.Mentions, h, public) {
		case Yes:
			if waits != Yes || u.First.Before(since) {
				waits, since = Yes, u.First
			}
		case Unknown:
			if waits == No {
				waits = Unknown
			}
		}
	}
	return waits, since
}
