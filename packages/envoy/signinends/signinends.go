// Package signinends reads the signed list of what has ended at a sign-in service: tokens, credentials,
// sign-ins, registrations, bindings, persons and services. A program that lets agents in by that service's
// word reads it, refuses what has ended and ends the connections that stand.
//
// The package imports nothing of such a program, keeps no state and reads no clock. Its caller gives each Read
// what it has stored and the time just before, and applies each Reply that Read hands over.
package signinends

import (
	"context"
	"errors"
	"time"
)

// ErrRewound is the error of a Read that found the list behind the position of its caller, or with another
// entry at that place, in one and the same history. The service can have been restored from a backup without
// a new history, so somebody has to look at it before the list counts again.
var ErrRewound = errors.New("the list of the sign-in service has lost entries that were applied from it")

// Start is where a Read begins: what its caller has stored, and the time of its own clock just before the
// Read. The zero Position is that of a caller that has stored none. Broken says that the stop of a Broken is
// stored and that no CaughtUp came after it.
type Start struct {
	Position Position
	Broken   bool
	Asked    time.Time
}

// Step is what a Reply is for its caller.
type Step string

// A caller stores what each Step brings in one transaction, and only while its stored position is still
// Reply.From: another copy of it can have been faster, and the reply is then void.
//
// Current follows on From: its Ends, Position and Signed are stored with Asked, and from then on the list
// counts as read at Asked. It ends the stop of a CaughtUp, and is void after a Broken.
//
// Broken says that the list does not go on from From. Nobody may be let in by the list from then on, also
// after a restart of the caller, so the stop is stored.
//
// Whole brings each end of the list from its start. Only these are stored, and no position: nothing in the
// Reply proves one.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Only Ends is stored, so the time and the position of the last Current go on counting.
const (
	Current  Step = "current"
	Broken   Step = "broken"
	Whole    Step = "whole"
	CaughtUp Step = "caught_up"
	Unknown  Step = "unknown"
)

// Reply is one checked reply of the service, whole. From and Asked are those of the Start. Position and
// Signed are set for Current and CaughtUp alone, Unknown for Unknown alone, and Why for Broken alone.
type Reply struct {
	Step     Step
	From     Position
	Asked    time.Time
	Ends     []Entry
	Position Position
	Signed   []byte
	Unknown  int
	Why      string
}

// Reader reads the list that Client asks for.
type Reader struct{ Client Client }

// Read asks the service once for what follows on start, or for the whole list where that is no place to go on
// from. It hands each reply to apply and answers how long the service asks its caller to wait before the next
// Read.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	return 0, nil
}
