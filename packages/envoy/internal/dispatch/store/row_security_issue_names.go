package store

import (
	"fmt"
	"maps"
	"strings"
)

var issueNameTables = []string{"issue_facts", "issue_filings"}

func namesNoIssue(column string) string {
	return "nullif(t." + column + ", '') is not null and " + noneOf(from{rowOf("issues", "p.key = t."+column)})
}

// beforeIssueNames gives the classes of a stage that runs before a stamp marks a row for the name of an issue that
// nobody stores.
func beforeIssueNames(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for _, name := range issueNameTables {
		table := classes[name]
		table.NobodyWhen = ""
		classes[name] = table
	}
	return classes
}

func (l RowSecurityList) issueNameStampsSQL() (string, error) {
	var functions strings.Builder
	for _, name := range issueNameTables {
		stamp, err := l.stampSQL(name)
		if err != nil {
			return "", err
		}
		function, _, found := strings.Cut(stamp, "\ncreate or replace trigger ")
		if !found {
			return "", fmt.Errorf("row security: the stamp of %s holds no trigger", name)
		}
		functions.WriteString(function + "\n")
	}
	return functions.String(), nil
}

// RowSecurityIssueNamesSQL renders the stamps that mark a row for the name of an issue that nobody stores, and has them
// judge the finished rows with such a name.
func RowSecurityIssueNamesSQL(classes RowSecurityList) (string, error) {
	stamps, err := classes.issueNameStampsSQL()
	if err != nil {
		return "", err
	}
	var again strings.Builder
	for _, name := range issueNameTables {
		fmt.Fprintf(&again, "update public.%s t set root_key = t.root_key\nwhere t.target_project_keys is not null and (%s);\n", name, classes[name].NobodyWhen)
	}
	return `-- The daemon names the tree of an issue, and a session's title names the issue that it works on. Nothing checks either
-- name, so a row can hold the name of an issue that nobody stores. Such a row takes the marker '!': under the row
-- policies nobody reads it once something is private, and it is missing from the numbers of its project for everybody
-- until it is written again with the issue there. Where no policy judges a request, nothing changes. The key is finished all the same, because one write
-- stores the figures of every project, and a refused row would hold back all of them.
--
-- The key fill passes over a row whose key is finished, so the updates have the new stamps judge the finished rows that
-- name no issue. They change no other column. The lock keeps out a write that still runs an earlier stamp.
set local lock_timeout = '500ms';
` + lockAtOnce("share row exclusive", issueNameTables) + stamps + again.String(), nil
}

// RowSecurityIssueNamesDownSQL renders those stamps as they were before.
func RowSecurityIssueNamesDownSQL(classes RowSecurityList) (string, error) {
	return beforeIssueNames(classes).issueNameStampsSQL()
}
