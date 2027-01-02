//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const messagesLeftMigration = "20270102140000_messages_left"

var entriesBeforeMessagesLeft = map[string]RowSecurityTable{}

func init() {
	for _, name := range relationshipRelations {
		if table, found := entriesBeforeMessagesLeft[name]; found {
			table.Surface = "relationships"
			entriesBeforeMessagesLeft[name] = table
		}
	}
}

func keepEntryBeforeMessagesLeft(name string, table RowSecurityTable) {
	entriesBeforeMessagesLeft[name] = table
}

func contentBeforeMessagesLeft() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(withMessages(RowSecurityClasses))))
}

func (t RowSecurityTable) readsMessage() bool {
	return slices.ContainsFunc(slices.Concat(t.Parents, t.Targets), func(edge RowSecurityParent) bool { return strings.Contains(edge.On, "t.message_id") })
}

func withMessages(classes RowSecurityList) RowSecurityList {
	earlier := maps.Clone(classes)
	for name, table := range entriesBeforeMessagesLeft {
		if now, stands := earlier[name]; stands {
			table.Surface, table.Activated, table.Unkeyed, table.TargetOnly, table.GeneratorMarks, table.Leaving = now.Surface, now.Activated, now.Unkeyed, now.TargetOnly, now.GeneratorMarks, now.Leaving
		}
		earlier[name] = table
	}
	return cloneRowSecurityClasses(earlier)
}

func (l RowSecurityList) keptFactsSQL(name string) string {
	moved := l[name].FactsKeptWhen
	if moved == "" {
		return ""
	}
	var facts, keys strings.Builder
	for _, column := range rowSecurityStoredColumns(l, name) {
		if writerFact(column.Name) {
			fmt.Fprintf(&facts, "  new.%[1]s := old.%[1]s;\n", column.Name)
		} else {
			fmt.Fprintf(&keys, "    new.%[1]s := old.%[1]s;\n", column.Name)
		}
	}
	return "if tg_op = 'UPDATE' and old." + moved + " and " + outsideFill(name) + " then\n" + facts.String() +
		"  if was_unfilled then\n" + keys.String() + "    return new;\n  end if;\n  facts_kept := true;\n  replacing := false;\nend if;\n"
}

func messagesLeftRegistry() RowSecurityList {
	installed, before := contentNewestRegistry(), contentBeforeMessagesLeft()
	for _, name := range messageTables {
		installed[name] = before[name]
	}
	return installed
}

const messagesLeftRules = "-- The rules as RowSecurityMessagesLeftSQL renders them.\n"

// RowSecurityMessagesLeftSQL renders each function that gives a row its keys, or finds the rows that a request may read, in
// the form that reads the comment of a post and no message.
func RowSecurityMessagesLeftSQL() (string, error) {
	changed, err := changedStatements(contentBeforeMessagesLeft(), messagesLeftRegistry())
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	sql.WriteString(messagesLeftRules + installedTrigger.ReplaceAllString(changed, ""))
	for _, render := range []func(RowSecurityList) (string, error){
		rowSecurityGoingLocksSQL,
		RowSecurityBlockAnchorSQL, RowSecurityEventKeySQL, RowSecurityKeyLookupSQL, RowSecurityStatusCommentsSQL, RowSecurityTextSearchSQL,
	} {
		held, err := render(withMessages(RowSecurityClasses))
		if err != nil {
			return "", err
		}
		now, err := render(RowSecurityClasses)
		if err != nil {
			return "", err
		}
		before := functionsOf(held)
		for _, function := range functionsOf(now) {
			if !slices.Contains(before, function) {
				sql.WriteString(strings.Replace(function, "create function ", "create or replace function ", 1))
			}
		}
	}
	return sql.String(), nil
}

const messagesLeftTriggersHead = `-- 20270102140002_messages_left_triggers.up.sql: the triggers that give a row its keys no longer name what only the read of
-- a message needed. While a trigger names message_id, the column cannot be dropped.
-- The tables are locked at once or not at all, against writes alone. No row is read or written.
`

// RowSecurityMessagesLeftTriggersSQL renders the triggers of the functions of RowSecurityMessagesLeftSQL whose columns differ.
func RowSecurityMessagesLeftTriggersSQL() (string, error) {
	changed, err := changedStatements(contentBeforeMessagesLeft(), messagesLeftRegistry())
	if err != nil {
		return "", err
	}
	return triggersAtOnce(messagesLeftTriggersHead + "set local lock_timeout = '500ms';\n" + strings.Join(installedTrigger.FindAllString(changed, -1), "")), nil
}
