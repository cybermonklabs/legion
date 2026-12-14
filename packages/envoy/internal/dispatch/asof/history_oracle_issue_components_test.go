package asof_test

// oldShadowIssueComponents is issueComponentsShadow as asof/shadows_issues.go held it at eb5d2a84
// (history_oracle_test.go), over the frozen issueStateAt (history_oracle_issues_test.go).

func oldShadowIssueComponents(cut string) string {
	return `select i.key as issue_key,
		s.payload->'components'->>'mode' as mode,
		s.payload->'components'->>'reason' as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
