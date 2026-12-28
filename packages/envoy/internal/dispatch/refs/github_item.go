package refs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemLinkPattern matches a GitHub issue or pull-request address in lower case, capturing
// owner ($1), repository name ($2) and positive item number ($3), regardless of subpage or fragment.
const GitHubItemLinkPattern = `^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$`

// gitHubItemOf is the SQL expression of the item that the address url names, as owner/name#number in lower case and
// without a trailing .git, and null where url names none. The index issue_external_links_item holds this expression, so
// a search that writes it another way reads every link.
func gitHubItemOf(url string) string {
	part := `(regexp_match(lower(` + url + `), '` + GitHubItemLinkPattern + `'))`
	return `(` + part + `[1] || '/' || regexp_replace(` + part + `[2], '\.git$', '') || '#' || ` + part + `[3])`
}

// GitHubItemLinkIssueKeysSQL returns the SQL query of every issue that links item numberExpr of repository repoExpr, a
// lower-case owner/name without a trailing .git.
func GitHubItemLinkIssueKeysSQL(repoExpr, numberExpr string) string {
	return `select distinct l.issue_key
		from public.issue_external_links l
		where ` + gitHubItemOf("l.url") + ` = (` + repoExpr + `)::text || '#' || (` + numberExpr + `)::text`
}

// GitHubItemProjects returns the distinct projects whose current issues link item number of
// repository (owner/name). An item is its repository and its number, not an address: a link in any
// letter case, to /issues/7, /pull/7 or a page under either, links the one item. q must see the
// rows of every project.
func GitHubItemProjects(ctx context.Context, q store.Queryer, repository string, number int) ([]string, error) {
	full := RepoKey(repository)
	var projects []string
	err := q.QueryRow(ctx, `
		select coalesce(array_agg(distinct i.project_key), '{}')
		from (`+GitHubItemLinkIssueKeysSQL("$1", "$2")+`) linked
		join public.issues i on i.key = linked.issue_key`, full, strconv.Itoa(number)).Scan(&projects)
	if err != nil {
		return nil, fmt.Errorf("read which issues link %s#%d: %w", full, number, err)
	}
	return projects, nil
}
