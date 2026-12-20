// Package api builds the lines of a pull-request body.
package api

const (
	// lineCut is how long a line may run.
	lineCut = 200

	// plainPunctuation is in a group, whose doc comment is the group's.
)

// plainPunctuation is the punctuation a word of a pull-request body line may hold.
// Runes: an earlier line, which the last line opening Runes: replaces
// Runes: . , ; : ! ? ' " - ( ) /
const plainPunctuation = `.,;:!?'"-()/` // allowed: the doc comment's last Runes: line lists exactly the set
