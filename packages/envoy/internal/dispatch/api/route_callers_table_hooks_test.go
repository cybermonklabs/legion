//go:build testhooks

package api

import (
	"maps"
	"slices"
)

func callerTableOf(rows []callerAnswer) callerAnswers {
	byMount := map[[5]string]map[string]string{}
	for _, row := range rows {
		name := [5]string{row.Pattern, row.Method, row.Hooks, row.IssueCreateScope, row.Projects}
		if byMount[name] == nil {
			byMount[name] = map[string]string{}
		}
		byMount[name][row.Caller] = row.reply().String()
	}
	table := callerAnswers{Command: callerAnswersCommand, Callers: callerEntries()}
	for _, name := range slices.SortedFunc(maps.Keys(byMount), func(a, b [5]string) int { return slices.Compare(a[:], b[:]) }) {
		table.Mounts = append(table.Mounts, callerMountAnswers{
			Pattern: name[0], Method: name[1], Hooks: name[2], IssueCreateScope: name[3], Projects: name[4], Answers: byMount[name],
		})
	}
	return table
}

func callerEntries() []callerEntry {
	entries := make([]callerEntry, len(capturedCallers))
	for at, kind := range capturedCallers {
		entries[at] = callerEntry{ID: kind.id, What: kind.what}
	}
	return entries
}
