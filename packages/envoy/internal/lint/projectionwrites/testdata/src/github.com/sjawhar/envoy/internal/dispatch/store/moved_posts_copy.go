// Package store stands in for the store's copy of the moved posts, whose statements sit in a
// package-level list its batch function sends: a writer of comments rows that need no store write,
// which projectionwrites.UnstatedWriters names.
package store

type copyStep struct {
	name, sql string
}

// movedRootless is a step's statement held in a constant, as the copy's rootless step holds it.
const movedRootless = "insert into comments (id, moved) select id, true from messages where in_reply_to is null"

var movedPostsCopySteps = []copyStep{
	{name: "comments", sql: "insert into comments (id, moved) select id, true from messages"},
	{name: "comments_without_root", sql: movedRootless},
}

type tx interface{ Exec(sql string) }

// tryCopyMovedPostsBatch sends one step's statement, so it holds every step's.
func tryCopyMovedPostsBatch(t tx, index int) {
	t.Exec(movedPostsCopySteps[index].sql)
}

// stepNames reads the steps' names alone, and so holds no statement of theirs.
func stepNames() []string {
	names := make([]string, len(movedPostsCopySteps))
	for index, step := range movedPostsCopySteps {
		names[index] = step.name
	}
	return names
}

// copyByHand holds the copy's insert itself, a function of store UnstatedWriters does not name.
func copyByHand(t tx) {
	t.Exec("insert into comments (id, moved) select id, true from messages")
}
