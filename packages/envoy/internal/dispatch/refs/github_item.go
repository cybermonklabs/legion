package refs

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
