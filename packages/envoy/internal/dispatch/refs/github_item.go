package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemLinkPattern matches a GitHub issue or pull-request address in lower case, capturing
// owner ($1), repository name ($2) and positive item number ($3), regardless of subpage or fragment.
const GitHubItemLinkPattern = `^` + gitHubAddress + `([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$`

// GitHubItemAddressPattern matches what GitHubItemLinkPattern matches, capturing what stands before the repository's
// owner/name ($1), that owner/name ($2) and what stands after it ($3).
const GitHubItemAddressPattern = `^(` + gitHubAddress + `)([^/?#]+/[^/?#]+)(/(?:issues|pull)/[1-9][0-9]*(?:[/?#\s].*)?)$`

const gitHubAddress = `\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/`

// GitHubItemLinkIssueKeysSQL returns the SQL expression matching every issue_external_links row
// that links the item named repoExpr with the positive integer number numberExpr. The name is in
// lower case with one trailing .git taken off. So an address spells it with that .git, or as it
// is where it does not itself end in .git: that address would be another item's.
func GitHubItemLinkIssueKeysSQL(repoExpr, numberExpr string) string {
	item := store.GitHubItemOfLink("l.url")
	repo, number := "("+repoExpr+")::text", "("+numberExpr+")::text"
	var addresses []string
	for _, page := range []string{"/pull/", "/issues/"} {
		addresses = append(addresses, repo+" || '.git"+page+"' || "+number,
			"case when right("+repo+", 4) <> '.git' then "+repo+" || '"+page+"' || "+number+" end")
	}
	return `select distinct l.issue_key
		from public.issue_external_links l
		where ` + item + ` is not null
			and ` + item + ` = any(array[` + strings.Join(addresses, ", ") + `])`
}
