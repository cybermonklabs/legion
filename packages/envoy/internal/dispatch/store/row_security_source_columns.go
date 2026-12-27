package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	sqlString       = regexp.MustCompile(`'(?:[^']|'')*'`)
	rowRecordMember = regexp.MustCompile(`\bto_jsonb\(([a-z_]+)\) ->>? '([a-z_][a-z0-9_]*)'`)
	rowColumn       = regexp.MustCompile(`(^|[^\w."$])([a-z_]+)\.([a-z_][a-z0-9_]*)\b`)
	rowWord         = regexp.MustCompile(`(^|[^\w.])"?(\w+)`)
	rowHandover     = regexp.MustCompile(`\bt := new;|\breturn new;`)
	unreadSQL       = regexp.MustCompile(`--|/\*|\$|"|\b[eExXbBuU]&?'`)
)

// columnsRead returns the columns of the rows named rows that rendered SQL uses. It reads only what the generator
// writes: it refuses a quoted name, a comment, a dollar quote, and any use of such a row but one of its columns,
// because a trigger's column list cannot name what those depend on.
func columnsRead(sql string, rows ...string) ([]string, error) {
	if unread := unreadSQL.FindString(sqlString.ReplaceAllString(sql, "''")); unread != "" {
		return nil, fmt.Errorf("row security: rendered SQL holds %q, which the column reader does not read", unread)
	}
	var columns []string
	take := func(pattern *regexp.Regexp, row, column int) {
		sql = pattern.ReplaceAllStringFunc(sql, func(found string) string {
			parts := pattern.FindStringSubmatch(found)
			if !slices.Contains(rows, parts[row]) {
				return found
			}
			columns = append(columns, parts[column])
			return " "
		})
	}
	take(rowRecordMember, 1, 2)
	sql = sqlString.ReplaceAllString(sql, "''")
	take(rowColumn, 2, 3)
	for _, word := range rowWord.FindAllStringSubmatch(rowHandover.ReplaceAllString(sql, ""), -1) {
		if slices.Contains(rows, strings.ToLower(word[2])) {
			return nil, fmt.Errorf("row security: a rendered statement reads the whole row %s, whose columns no trigger can list", word[2])
		}
	}
	slices.Sort(columns)
	return slices.Compact(columns), nil
}

func quotedColumns(columns []string) string {
	return `"` + strings.Join(columns, `", "`) + `"`
}
