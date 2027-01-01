// Package followrows holds the select of the rows of asks' followers. It imports nothing of the
// server, so that asks/rows and package events, which asks/rows reaches through access, read one
// text of it.
package followrows

// Unchecked selects the sessions that follow each ask, with no test of who may read them.
const Unchecked = `(select ask_id, session_id, since from ask_followers)`
