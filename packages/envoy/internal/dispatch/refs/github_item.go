package refs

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
