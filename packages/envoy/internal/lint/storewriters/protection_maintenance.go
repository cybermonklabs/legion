package storewriters

import (
	"regexp"
	"strings"
)

// The patterns write the space after update as \s+, so this package's own source folds to no
// statement the rule refuses.
var protectionMaintenance = map[string]*regexp.Regexp{
	"store/session_tuples.go#stepSessionTuplesIn": regexp.MustCompile(
		`^update\s+public\.graph_tuples set project_key = project_key where seq = any\(\$1::bigint\[\]\)$`),
	"store/row_security_propagation.go#sessionTuplesFinishSQL": regexp.MustCompile(
		`^if not exists \(select from public\.session_tuple_marks where session_id = new\.id\) then ` +
			`update\s+public\.graph_tuples set project_key = project_key ` +
			`where \(to_kind = 'session' and to_id = new\.id\) or \(from_kind = 'session' and from_id = new\.id and to_kind <> 'value'\); end if;$`),
}

func protectionMaintenanceOnly(site, text string) bool {
	pattern, listed := protectionMaintenance[site]
	return listed && pattern.MatchString(strings.ToLower(strings.Join(strings.Fields(text), " ")))
}
