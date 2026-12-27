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

// GitHubItemLinkIssueKeysSQL returns the SQL expression matching every issue_external_links row
// that links the normalized repository ($repoExpr) and positive integer item number ($numberExpr).
// The repository expression is matched both bare and with a trailing .git suffix.
func GitHubItemLinkIssueKeysSQL(repoExpr, numberExpr string) string {
	return `select distinct l.issue_key
		from public.issue_external_links l
		cross join lateral (select regexp_match(lower(l.url), '` + GitHubItemLinkPattern + `') as part offset 0) link
		where strpos(lower(l.url), '/' || (` + repoExpr + `)::text) > 0
			and link.part is not null
			and regexp_replace(link.part[1] || '/' || link.part[2], '\.git$', '') = (` + repoExpr + `)::text
			and link.part[3] = (` + numberExpr + `)::text`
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
