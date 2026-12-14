package asof_test

// oldShadowIssueExternalLinks is issueExternalLinksShadow as asof/shadows_issues.go held it at
// eb5d2a84 (history_oracle_test.go), over the frozen issueStateAt (history_oracle_issues_test.go).

func oldShadowIssueExternalLinks(cut string) string {
	return `select i.key as issue_key,
		x.link->>'url' as url,
		coalesce(nullif(x.link->>'kind', ''), 'url') as kind
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as x(link)
	where jsonb_typeof(x.link) = 'object' and x.link->>'url' is not null`
}
