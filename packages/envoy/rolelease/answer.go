package rolelease

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/sessiontiming"
)

const clocksApart = 10 * time.Second

// AnswerKeys is the filter of the answers to all suspend marks, which stand under native.RolesKey.
const AnswerKeys = native.MarkKindRoles + ".>"

// MarkName names a suspend mark: the session, and the owner that writes the mark.
type MarkName struct{ Owner, Session string }

// NoMark is the id of no mark. An answer with it says nothing to an owner, as an answer to an older mark does.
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
// Given is the answer that stands. Served is false while a group is not with the service, or may be about to leave
// it. Whole says that Roles has every role of the session, and that nothing was told since they were read. The two
// times are the last ones of both groups.
type AnswerInput struct {
	Owner        string
	Mark         Mark
	Given        *native.Answer
	Roles        []MarkedRole
	Whole        bool
	Served       bool
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Now          time.Time
}

func (in AnswerInput) mail() (waits Answer, since time.Time, kept bool) {
	waits, kept = No, in.Whole
	for _, r := range in.Roles {
		if r.Owner != in.Owner {
			kept = false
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
	return waits, since, kept
}

// AnswerMark says what to do with the answer to a mark, and gives the answer to write. The owner freezes the
// agent on "nothing waits" and starts it on "waits since", so a doubt gives neither. "Waits since" stays as
// long as its mark, since the owner may have been away when the message came and when it ended.
//
// A role that names another owner, or none, is a doubt: its owner alone may learn that mail waits there, and the
// agent must not sleep beside it.
//
// A mark that nobody can read may still have its agent frozen. Mail then goes into the answer that stands,
// under the id that it names. If that is the answer to no mark, it is written once more, so that a pass that read
// it before the mail cannot write "nothing waits" over it. A spoiled mark starts the agent also without mail, since
// it would else sleep on beside an old answer.
func AnswerMark(in AnswerInput) (native.Answer, Tidy) {
	waits, since, kept := in.mail()
	id := in.Mark.ID
	switch {
	case in.Mark.Stands == No && in.Given != nil:
		return *in.Given, Delete
	case in.Mark.Stands != Yes && in.Given == nil:
		return native.Answer{}, Keep
	case in.Mark.Stands == Unknown:
		id = in.Given.ID
	}
	given := in.Given != nil && in.Given.ID == id
	switch {
	case given && id == NoMark && waits == Yes:
		return *in.Given, Write
	case given && in.Given.State == native.AnswerStateWaits:
		return *in.Given, Keep
	case waits == Yes:
	case !in.Served, in.Mark.Spoiled:
		since = in.Now
	case in.Mark.Stands == Yes && in.Mark.SetAt.Before(in.RestoredAt.Add(clocksApart)):
		since = in.RestoredAt
	case !given && waits == No && kept && in.Now.Sub(in.LeasesLostAt) >= sessiontiming.LiveWindow:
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
