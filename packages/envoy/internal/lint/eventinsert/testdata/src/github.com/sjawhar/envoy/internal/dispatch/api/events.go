// Package api holds inserts of a row of events outside the broker, each reported, and the
// statements beside them that are no such insert.
package api

import (
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// rawEventInsert is the plant: a constant's name and its value are each a statement the fold
// reads, so the line is reported twice.
const rawEventInsert = "insert into events (issue_key, seq) values ($1, $2)" // want `^eventinsert: an insert of a row of events outside eventinsert\.Writers:` `^eventinsert: an insert of a row of events outside`

// table is the events table's name, which a statement below is built around.
const table = "events"

func appendEvent(exec func(string, ...any)) {
	exec("INSERT  INTO\n\tevents (seq) values ($1)")                           // want `^eventinsert: an insert of a row of events outside .*: "insert into events \(seq\) values \(\$1\)"\. Append the event through events\.Broker\.Append`
	exec("insert into " + table + " (seq) values ($1)")                        // want `^eventinsert: an insert of a row of events outside`
	exec("insert into " + model.EventColumns + " values ($1, $2)")             // want `^eventinsert: an insert of a row of events outside`
	exec("insert into" + strings.TrimSpace(" events ") + " (seq) values ($1)") // want `^eventinsert: an insert of a row of events outside`
	exec("insert into " + table)                                               // want `^eventinsert: an insert of a row of events outside`
	exec("insert into events_archive (seq) values ($1)")                       // allowed: another table
	exec("select id, seq from events where id > $1")                           // allowed: a read of events
	exec("insert into event_reads (event_id) values ($1)")                     // allowed: another table
	exec("INSERT INTO events.project_visibility (project_key) values ($1)")    // allowed: a table of the database events, the event store's, not the event log
}

// eventInsertPattern is a pattern of the rule's words, apart by \s+ as program.EventInsertStatement
// writes them, so its source folds to no insert.
var eventInsertPattern = regexp.MustCompile(`\binsert\s+into\s+events\b`) // allowed: the pattern folds to no insert
