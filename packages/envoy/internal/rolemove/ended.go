package rolemove

// outcomeEnds says whether the role service noted an end of this copy.
func outcomeEnds(e Message) bool {
	return e.Outcome != nil && e.Outcome.Mailbox == e.Mailbox && e.Outcome.Ended != ""
}

// noticeReason is the reason that the sender hears, and empty if there is nothing to tell.
func noticeReason(e Message) string {
	if !outcomeEnds(e) {
		return ""
	}
	return e.Outcome.Ended
}
