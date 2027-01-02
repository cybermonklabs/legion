//go:build testhooks

package store

import "strings"

// FoundSQL returns the SQL condition that query, which selects one column, finds a row. It reads the whole answer. An EXISTS
// stops at the first row, and the planner expects many rows of a text that it cannot know. So it would read a large table from
// its start until a row comes, which is the whole table where none does.
func FoundSQL(query string) string { return "(array(" + query + ") <> '{}')" }

// RepositoryNamedByHiddenSQL returns the SQL condition that one of the projects hidden names one of names by a live
// link. Both are SQL text[] expressions, which can read the query around the condition; a name is in lower case, once
// without a .git suffix and once with it.
func RepositoryNamedByHiddenSQL(names, hidden string) string {
	links := make([]string, len(repositoryNamings))
	for index, l := range repositoryNamings {
		links[index] = "exists (select from " + l.rows + l.where(l.repository+" = any(("+names+")::text[])", l.project+" = any(("+hidden+")::text[])") + ")"
	}
	return "(" + strings.Join(links, "\n\t\tor ") + ")"
}
