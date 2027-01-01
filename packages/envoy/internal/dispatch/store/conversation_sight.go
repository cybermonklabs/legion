package store

// AbsentSessionOrigin takes the place of UnseenSessionOrigin where Dispatch held no session by the id that the writer
// addressed. A session can take that id later. Its list then holds the row, and so does the list that a reader who may not
// see it gets: a row that left that list would tell them that the id now belongs to a hidden session.
const AbsentSessionOrigin = "absent-session"

// What messages.recipient_decided says of the session that a message is addressed to, as its writer found it when they
// wrote the address. A message to no session, one of the server and one stored before the column existed count as seen.
// An empty recipient_project does not say it, because a session that the writer saw can have no project to give.
const (
	RecipientSeen   = "seen"
	RecipientUnseen = "unseen"
	RecipientAbsent = "absent"
)

// UnseenSessionOrigin is the writer_origin of a row that its writer addressed to the conversation of a session that the
// writer may not see, on a credential that gave the row no project. The row stays the writer's own, and the readers of
// that session do not get it as part of the conversation.
const UnseenSessionOrigin = "unseen-session"
