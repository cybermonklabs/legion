package store

import (
	"cmp"
	"slices"
	"strings"
)

const insertPassHead = `-- 20261231090000_insert_pass.up.sql: an insert of an event, a document, a comment or a message passes no keys on.
-- A row that names one of them is written after it, and its own trigger reads the keys. An update passes them on as before.
-- One row is written before the item whose keys it takes: a broadcast, before its messages. So a message with a broadcast_id
-- still passes its keys on to it at its insert, by a trigger of its own that PostgreSQL calls for no other message.
-- The four tables are locked at once or not at all, against writes alone. No row is read or written.
`

const insertPassDownHead = `-- Lets each insert of an event, a document, a comment or a message look for rows that name it, as before.
`

const insertPassTrigger = "zz_row_security_propagate_insert"

var insertPassTables = []string{"artifacts", "comments", "events", "messages"}

// writtenAfterItems are the tables whose rows the server writes after the document, comment or message that they name.
// A table outside the list keeps the Late of its edges, and an item's insert then looks for its rows: a node or a link of
// the relationships is written before its item.
var writtenAfterItems = []string{
	"check_state_sets", "check_states", "comment_fallback_copies", "document_search", "embedding_window_states", "embeddings",
	"going_request_posts", "kept_delivery_expiries", "message_send_request_keys", "question_document_revisions",
	"question_owner_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed",
	"search_text_versions", "user_agent_thread_dismissed",
}

// narrowInserts takes the search for the rows of writtenAfterItems out of the inserts of insertPassTables.
func narrowInserts(classes RowSecurityList) {
	for _, name := range insertPassTables {
		table := classes[name]
		table.NarrowInsert = true
		table.Changes = slices.Clone(table.Changes)
		for index := range table.Changes {
			if table.Changes[index].Table == "broadcasts" {
				table.Changes[index].InsertWhen = "new.broadcast_id is not null"
			}
		}
		classes[name] = table
	}
	for _, name := range writtenAfterItems {
		table := classes[name]
		table.Parents, table.Targets = slices.Clone(table.Parents), slices.Clone(table.Targets)
		for _, edges := range []from{table.Parents, table.Targets} {
			for index := range edges {
				if slices.Contains(insertPassTables, edges[index].Table) {
					edges[index].Late, edges[index].LateWhen = false, ""
				}
			}
		}
		classes[name] = table
	}
}

// insertTriggerSQL is the trigger by which an insert of a NarrowInsert table passes its keys on, and empty where no step
// needs it. A Late row can be there whatever the new row holds.
func insertTriggerSQL(parent string, steps []propagationStep) string {
	var conditions []string
	for _, step := range steps {
		if step.inserted != "" {
			conditions = append(conditions, cmp.Or(step.edges[0].InsertWhen, "true"))
		}
	}
	if len(conditions) == 0 {
		return ""
	}
	return "create or replace trigger " + insertPassTrigger + " after insert on public." + parent + " for each row when (" +
		strings.Join(conditions, " or ") + ") execute function public." + parent + "_row_security_propagate();\n"
}

func insertPassSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	installed := activePropagationTables(classes)
	for _, name := range insertPassTables {
		propagation, err := classes.propagateSQL(name, installed)
		if err != nil {
			return "", err
		}
		sql.WriteString(propagation)
	}
	return sql.String(), nil
}

// RowSecurityInsertPassSQL renders the propagations of insertPassTables, whose inserts look for no earlier row.
func RowSecurityInsertPassSQL() (string, error) {
	sql, err := insertPassSQL(contentBeforeDirectPosts())
	return triggersAtOnce(insertPassHead + sql), err
}

// RowSecurityInsertPassDownSQL puts back the propagations that stood before.
func RowSecurityInsertPassDownSQL() (string, error) {
	classes := contentFinalRegistry()
	sql, err := insertPassSQL(classes)
	return insertPassDownHead + classes.readsStopped("500ms", insertPassTables,
		"drop trigger "+insertPassTrigger+" on public.messages;\n"+sql), err
}
