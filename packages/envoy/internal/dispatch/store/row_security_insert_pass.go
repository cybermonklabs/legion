package store

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

const insertPassHead = `-- 20270101125500_insert_pass.up.sql: an insert of a document, a comment or a message looks for no row that named it before.
-- In the tables whose row rules are installed, such a row is written after the item, and its own trigger reads the keys.
-- An update of the item passes them on as before. Only a broadcast is written before the row whose keys it takes, a
-- message, so a message with a broadcast_id still passes its keys on to it at its insert, by a trigger of its own that
-- PostgreSQL calls for no other message. The insert of an event had nothing to pass on, and no longer calls its function.
-- A node of the graph is written before its item too, but the rules of the relationships are not installed yet.
-- The four tables are locked at once or not at all, against writes alone. No row is read or written.
`

const insertPassDownHead = `-- Lets each insert of a document, a comment or a message look for rows that named it before, as it did. Each insert of an
-- event calls its function again, which passes nothing on.
`

const insertPassTrigger = "zz_row_security_propagate_insert"

var changedRow = regexp.MustCompile(`\bt\.`)

var insertPassTables = []string{"artifacts", "comments", "events", "messages"}

// beforeInsertPass gives classes the form that the files before 20270101125500_insert_pass render: each insert of
// insertPassTables looked for the rows of these tables that name it.
func beforeInsertPass(classes RowSecurityList) RowSecurityList {
	for _, name := range insertPassTables {
		table := classes[name]
		table.NarrowInsert = false
		classes[name] = table
	}
	for _, name := range []string{
		"check_state_sets", "check_states", "comment_fallback_copies", "document_search", "embedding_window_states", "embeddings",
		"going_request_posts", "kept_delivery_expiries", "message_send_request_keys", "question_document_revisions",
		"question_owner_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed",
		"search_text_versions", "user_agent_thread_dismissed",
	} {
		for _, edges := range []from{classes[name].Parents, classes[name].Targets} {
			for index := range edges {
				if slices.Contains(insertPassTables, edges[index].Table) {
					edges[index].Late = true
				}
			}
		}
	}
	return classes
}

func (t RowSecurityTable) passesAtInsert(changed RowSecurityParent) bool {
	return changed.Late || !t.NarrowInsert
}

// insertTriggerSQL is the trigger by which an insert of a NarrowInsert table passes its keys on, and empty where no edge
// needs it. A Late child can be there whatever the new row holds.
func insertTriggerSQL(parent string, steps []propagationStep) string {
	var conditions []string
	for _, step := range steps {
		condition := "true"
		if step.above && step.edges[0].LateWhen != "" {
			condition = changedRow.ReplaceAllString(step.edges[0].LateWhen, "new.")
		}
		if step.inserted != "" {
			conditions = append(conditions, condition)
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
	classes := contentNewestRegistry()
	maps.Copy(classes, droppedTables)
	sql, err := insertPassSQL(classes)
	return triggersAtOnce(insertPassHead + sql), err
}

// RowSecurityInsertPassDownSQL puts back the propagations that stood before.
func RowSecurityInsertPassDownSQL() (string, error) {
	classes := contentFinalRegistry()
	sql, err := insertPassSQL(classes)
	return insertPassDownHead + classes.readsStopped("500ms", insertPassTables,
		"drop trigger "+insertPassTrigger+" on public.messages;\n"+sql), err
}
