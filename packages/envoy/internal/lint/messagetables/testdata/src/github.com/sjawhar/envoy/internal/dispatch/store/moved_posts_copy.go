// Package store copies the moved posts.
package store

// movedPostsCopySteps is the exempt copy's statements.
var movedPostsCopySteps = []string{
	"select m.id from messages m order by m.id", // allowed: an exemption of this file
}
