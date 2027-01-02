// Package messagedrop takes the message tables out of a database that holds each message as a comment.
package messagedrop

import _ "embed"

// RefusalsSQL answers one row for each state in which the migration that takes the messages out of the rules refuses a database:
// the state, and what has to end first. A database without a message gives none.
//
// The receipt of the pass over the facts counts from whatever build. A server gets ready without one, so the build that served
// last can have left none, and asking for its receipt would then stop every release. If that build left a fact behind, the
// comparison names it.
//
//go:embed refusals.sql
var RefusalsSQL string
