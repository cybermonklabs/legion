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

// AnswerInput is a suspend mark with what the stores say about the roles and the role mail of its session.
// Given is the answer that stands. Waits says whether a message waits that the session may see, and Since when
// the first one was stored. Served is false while a group is not with the service, or may be about to leave it.
// Kept says that a loss of the leases would leave each role of the session with it, and that each names the
// owner of the mark. The two times are the last ones of both groups.
type AnswerInput struct {
	Mark         Mark
	Given        *native.Answer
	Waits        Answer
	Since        time.Time
	Served       bool
	Kept         bool
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Now          time.Time
}

// AnswerMark says what to do with the answer to a mark, and gives the answer to write. The owner freezes the
// agent on "nothing waits" and starts it on "waits since", so a doubt gives neither. "Waits since" stays as
// long as its mark, since the owner may have been away when the message came and when it ended.
//
// A mark that nobody can read may still have its agent frozen. Mail then goes into the answer that stands,
// under the id that it names. A spoiled mark starts the agent also without mail, since it would else sleep on
// beside an old answer.
func AnswerMark(in AnswerInput) (native.Answer, Tidy) {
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
	var since time.Time
	switch {
	case given && in.Given.State == native.AnswerStateWaits:
		return *in.Given, Keep
	case in.Waits == Yes:
		since = in.Since
	case !in.Served, in.Mark.Spoiled:
		since = in.Now
	case in.Mark.Stands == Yes && in.Mark.SetAt.Before(in.RestoredAt.Add(clocksApart)):
		since = in.RestoredAt
	case !given && in.Waits == No && in.Kept && in.Now.Sub(in.LeasesLostAt) >= sessiontiming.LiveWindow:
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
