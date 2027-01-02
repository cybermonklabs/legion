package rolemove

import "github.com/sjawhar/envoy/rolelease"

// outcomeEnds says whether the role service noted an end of this message in the mailbox where the copy lies. It counts
// whichever copy it was noted for: nobody gets a message of which one copy has ended.
func outcomeEnds(e Message) bool { return e.Outcome.EndedIn(e.Mailbox) }

// untold is the reason that the sender of a message that has ended may still have to hear, and empty if there is none.
//
// A mark at the listener is always of an end that the sender hears of. The role service notes an end before it tells, and
// a receipt is one too. It tells of the copy that the end was noted for, and deletes that one only afterwards. So where
// another copy lies there, the sender has heard.
func untold(e Message) string {
	switch {
	case e.End != nil:
		return e.End.Reason
	case e.Outcome.EndFor(e.Mailbox, e.Sequence) == rolelease.CopyDecided && e.Outcome.Ended != rolelease.EndConfirmed:
		return e.Outcome.Ended
	}
	return ""
}
