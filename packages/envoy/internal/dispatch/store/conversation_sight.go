package store

// AbsentSessionOrigin takes the place of UnseenSessionOrigin where Dispatch held no session by the id that the writer
// addressed. A session can take that id later. Its list then holds the row, and so does the list that a reader who may not
// see it gets: a row that left that list would tell them that the id now belongs to a hidden session.
const AbsentSessionOrigin = "absent-session"

const (
	RecipientSeen   = "seen"
	RecipientUnseen = "unseen"
	RecipientAbsent = "absent"
)
