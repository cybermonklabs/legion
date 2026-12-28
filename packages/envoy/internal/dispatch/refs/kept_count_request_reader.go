package refs

import (
	"strconv"
	"strings"
)

func keptStoredCountChecks() []string {
	return []string{
		`c.target_kind = 'ask'`,
		`c.target_id = any($1::text[])`,
		`(not (select public.dispatch_request_role()) or ((select public.dispatch_viewer_sees_every_project()) and not c.source_restricted))`,
		`c.definition = $2::text`,
		`c.storage = ` + keptCountStorage,
		`not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)`,
		`(select count(*) from pending_rows) <= ` + strconv.Itoa(keptPendingReadLimit),
		`not exists (select 1 from pending_rows p where p.kind = 'everything')`,
		`not exists (select 1 from pending_reached r where r.ask = c.target_id)`,
	}
}

func keptStoredCountBody(checks []string) string {
	return `with ` + keptPendingRead + `
	select c.target_id, (` + keptReaderCount("c") + `)::integer
	from backlink_counts c
	where ` + strings.Join(checks, "\n\t\tand ")
}
