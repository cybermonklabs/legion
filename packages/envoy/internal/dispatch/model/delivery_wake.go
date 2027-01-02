package model

// DeliveryWake is the wake flag that Dispatch's delivery of event carries
// (listenerwire.MessageBody.Wake): true for a person's own comment, message, mention, reply or
// answer to an ask, and false for every other event, such as an edit, a resolution, a receipt, an
// issue update, a notice that Dispatch itself writes, or anything an agent wrote. A person's
// credential acting for a session writes as that session (Actor.ActingSession), so what it writes
// wakes nobody either. The relay judges a comment's edit by the event it frames: an edit that names
// someone new is framed as a comment.created of the editor's, so a person's edit that mentions a
// session wakes it, and an agent's own edit does not. The relay's sends and the outbox's copies of
// an event both carry it.
func DeliveryWake(event Event) bool {
	if event.Actor.Kind != "user" || event.Actor.ActingSession() != "" {
		return false
	}
	switch event.Type {
	case CommentCreated.Type(), CommentAnswered.Type(),
		MessageCreated.Type(), MessageAnswered.Type(),
		AskAnswered.Type():
		return true
	}
	return false
}
