package store

import (
	"fmt"
	"maps"
	"regexp"
	"strings"
)

const noSessionOrigins = "select null::text as session, null::timestamptz as written_at, null::text as kind where false"

var parentRow = regexp.MustCompile(`\bp\.`)

func init() {
	for name, origins := range sessionOriginCatalogue() {
		table := RowSecurityClasses[name]
		table.SessionOrigins = origins
		RowSecurityClasses[name] = table
	}
}

// SessionOriginsSQL selects the sessions whose words row t of name holds: its own SessionOrigins, and those of each row
// that it can take its owner from. A project's item gives none, so an entry on an issue has no origin through that issue.
func (l RowSecurityList) SessionOriginsSQL(name string) (string, error) {
	if _, found := l[name]; !found {
		return "", fmt.Errorf("session origins: unknown table %q", name)
	}
	origins := l.sessionOriginRows(name, "t", map[string]bool{})
	if len(origins) == 0 {
		return noSessionOrigins, nil
	}
	return "select distinct origin.session, origin.written_at, origin.kind from (" + strings.Join(origins, " union all ") +
		") origin where origin.session is null or origin.session <> ''", nil
}

func (l RowSecurityList) sessionOriginRows(name, alias string, path map[string]bool) []string {
	if path[name] {
		return nil
	}
	path = maps.Clone(path)
	path[name] = true
	over := func(sql string) string {
		return ofRow(sql, func(column string) string { return alias + "." + column })
	}
	var rows []string
	for _, origin := range l[name].SessionOrigins {
		writtenAt := "null::timestamptz"
		if origin.WrittenAt != "" {
			writtenAt = over(origin.WrittenAt)
		}
		row := "select (" + over(origin.Session) + ")::text as session, (" + writtenAt + ")::timestamptz as written_at, '" +
			string(origin.Kind) + "'::text as kind"
		if origin.When != "" {
			row += " where " + over(origin.When)
		}
		rows = append(rows, row)
	}
	for index, parent := range l[name].Parents {
		if parent.Second || !l.HoldsOwner(parent.Table) {
			continue
		}
		above := fmt.Sprintf("%s_%d", alias, index)
		inherited := l.sessionOriginRows(parent.Table, above, path)
		if len(inherited) == 0 {
			continue
		}
		on := parentRow.ReplaceAllLiteralString(over(parent.On), above+".")
		rows = append(rows, "select above.session, above.written_at, above.kind from public."+parent.Table+" "+above+
			" cross join lateral ("+strings.Join(inherited, " union all ")+") above where "+on)
	}
	return rows
}
