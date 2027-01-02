//go:build testhooks

package store

import (
	_ "embed"
	"slices"
	"strings"
)

//go:embed busy_tables.txt
var busyTablesText string

var busyTables = readBusyTables(busyTablesText)

func readBusyTables(text string) []string {
	var names []string
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "#")
		if fields := strings.Fields(line); len(fields) != 0 {
			names = append(names, fields[0])
		}
	}
	return names
}

// busyRank is the place of the table name in busy_tables.txt, and the length of the list where it has none.
func busyRank(name string) int {
	rank := slices.IndexFunc(busyTables, func(busy string) bool {
		prefix, begins := strings.CutSuffix(busy, "*")
		return name == busy || begins && strings.HasPrefix(name, prefix)
	})
	if rank < 0 {
		return len(busyTables)
	}
	return rank
}

func busyTable(name string) bool { return busyRank(name) < len(busyTables) }
