package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemLinkPattern matches a GitHub issue or pull-request address in lower case, capturing
// owner ($1), repository name ($2) and positive item number ($3), regardless of subpage or fragment.
const GitHubItemLinkPattern = `^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$`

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
