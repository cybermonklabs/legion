//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
)

const eventsSourceRuleHead = `-- An event that copies a deploy, a pull request or a stack's lending takes the source rule of that row: where no project claims
-- the row, a full member reads it only if no project hidden from them keeps its repository. The policy of events asks for the
-- rule beside the event's project and its targets.
`

const eventKeysSourceRuleHead = `-- The function that finds the newest event of an agent asks for the source rule of an event that copies a row of a repository.
`

// eventKeysOfAnyType are the functions that find events of every type, and so also one that copies a row of a repository. Each
// other one names its types, and a source rule changes none of their answers.
func eventKeysOfAnyType() []eventKeyRead {
	return slices.DeleteFunc(slices.Clone(eventKeyReads), func(read eventKeyRead) bool { return strings.Contains(read.body, "t.type ") })
}

// eventKeysSourceRuleSQL is a migration of its own, because a function that is written locks each table that its text names,
// and the change of a policy takes the lock of events alone.
func eventKeysSourceRuleSQL() (string, error) {
	sql, err := eventKeysOfAnyTypeSQL(RowSecurityClasses)
	return eventKeysSourceRuleHead + sql, err
}

func eventKeysSourceRuleDownSQL() (string, error) {
	return eventKeysOfAnyTypeSQL(beforeDirectPosts(releasedRegistry))
}

func eventKeysOfAnyTypeSQL(classes RowSecurityList) (string, error) {
	sql, err := eventKeyFunctionsSQL(classes, eventKeysOfAnyType())
	return strings.ReplaceAll(sql, "create function ", "create or replace function "), err
}

func eventsSourceRuleSQL() (string, error) {
	sql, err := eventsPolicySQL(RowSecurityClasses)
	return eventsSourceRuleHead + sql, err
}

func eventsSourceRuleDownSQL() (string, error) {
	return eventsPolicySQL(contentFinalRegistry())
}

func eventsPolicySQL(classes RowSecurityList) (string, error) {
	policies, err := rowSecurityPolicies(classes, "events")
	if err != nil {
		return "", err
	}
	requests := policies[0]
	return classes.readsStopped("500ms", []string{"events"}, fmt.Sprintf("alter policy %s on public.events using (%s) with check (%s);\n",
		requests.Name, requests.Using, requests.WithCheck)), nil
}
