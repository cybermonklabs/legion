package model

// Event is an event of the log: Type is its type.
type Event struct {
	Type     string
	IssueKey *string
}

// Note is no event: its Type is no event's type.
type Note struct {
	Type string
}

// GroupChanged is a type the list holds.
const GroupChanged = "group.changed"

// Unlisted is a type the list lacks.
const Unlisted = "model.unlisted"
