package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemLinkIssueKeysSQL returns the SQL expression matching every issue_external_links row
// that links the normalized repository ($repoExpr) and positive integer item number ($numberExpr).
// The repository expression is matched both bare and with a trailing .git suffix.
func GitHubItemLinkIssueKeysSQL(repoExpr, numberExpr string) string {
	item := store.GitHubItemOfLink("l.url")
	var addresses []string
	for _, page := range []string{"/pull/", "/issues/", ".git/pull/", ".git/issues/"} {
		addresses = append(addresses, "("+repoExpr+")::text || '"+page+"' || ("+numberExpr+")::text")
	}
	return `select distinct l.issue_key
		from public.issue_external_links l
		where ` + item + ` is not null
			and ` + item + ` = any(array[` + strings.Join(addresses, ", ") + `])`
}
