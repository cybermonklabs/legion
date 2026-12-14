package asof_test

// oldShadowIssueLinks is issueLinksShadow as asof/shadows_issues.go held it at eb5d2a84
// (history_oracle_test.go), over the frozen issueStateAt (history_oracle_issues_test.go).

func oldShadowIssueLinks(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}
