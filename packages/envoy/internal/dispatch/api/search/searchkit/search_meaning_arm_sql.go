package searchkit

import (
	"strings"
)

func searchParamsUnread(text string, last int) []int {
	named := make([]bool, last+1)
	for at := 0; at < len(text); at++ {
		if text[at] != '$' {
			continue
		}
		end, number := at+1, 0
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			number = number*10 + int(text[end]-'0')
			end++
		}
		if end > at+1 && number <= last {
			named[number] = true
		}
		at = end - 1
	}
	var unread []int
	for number := 1; number <= last; number++ {
		if !named[number] {
			unread = append(unread, number)
		}
	}
	return unread
}

func meaningArmsUnreadSQL(unread []int) string {
	names := []string{"true"}
	for _, number := range unread {
		names = append(names, searchParam(number)+"::text")
	}
	return "meaning_arms_unread as (select " + strings.Join(names, ", ") + ")\n"
}

var meaningArmRow = [...]struct{ name, typeName string }{
	{"kind", "text"}, {"list", "text"}, {"issue_key", "text"}, {"owner_artifact_id", "uuid"}, {"artifact_id", "uuid"},
	{"id", "text"}, {"block_id", "text"}, {"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"},
	{"issue_status", "text"}, {"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"},
	{"updated_at", "timestamptz"}, {"own", "boolean"}, {"r", "double precision"},
}

var meaningArmColumns, meaningArmColumnNames = func() (string, string) {
	columns, names := make([]string, len(meaningArmRow)), make([]string, len(meaningArmRow))
	for index, column := range meaningArmRow {
		names[index] = column.name
		columns[index] = column.name + " " + column.typeName
	}
	return strings.Join(columns, ", "), strings.Join(names, ", ")
}()

const meaningArmOrder = "a.id"

func meaningArmsBoundSQL(p meaningVectorParams, gate int, arms []*meaningVectorArmKind) string {
	columns := append([]string{searchParam(gate) + "::boolean as current"}, meaningVectorReachColumns(p)...)
	bound := "meaning_vector_graphs as materialized (\n  select " + strings.Join(columns, ",\n         ") + "\n),\n"
	for index, arm := range arms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(gate+1+index) + "::jsonb) as a(" + meaningArmColumns + ")" + searchSeenReadSQL(arm) + "\n),\n"
	}
	return bound
}
