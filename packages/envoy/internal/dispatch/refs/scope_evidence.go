package refs

func scopeOwnerEvidence(issue, artifact string) string {
	return `row((select row(scope_issue.key, scope_issue.project_key)::text from issues scope_issue where scope_issue.key = ` + issue + `),
		(select row(scope_owner.id, scope_owner.project_key, scope_owner.session_id)::text from artifacts scope_owner where scope_owner.id = ` + artifact + `))::text`
}

func scopeDocumentEvidence(id string) string {
	return `(select row(scope_document.id, scope_document.ref_key, scope_document.project_key, scope_document.session_id,
		` + visibilityEvidence("artifact", `scope_document.ref_key`) + `)::text
		from artifacts scope_document where scope_document.id = ` + id + `)`
}

func scopeAskEvidence(id string) string {
	return `(select row(k.id, ` + askDocuments("k") + `, ` + askScope + `, ` + scopeOwnerEvidence(`k.issue_key`, `k.artifact_id`) + `,
		` + visibilityEvidence("ask", `k.id::text`) + `, ` + scopeDocumentEvidence(askScope) + `)::text
		` + askScopeFrom(id) + `)`
}

func sourceEvidence(kind string) string {
	switch kind {
	case "artifact":
		return `row('artifact'::text, scope_source.id)::text`
	case "ask":
		return `row('ask'::text, scope_source.id, ` + scopeAskEvidence(`scope_source.id`) + `)::text`
	case "comment":
		return `row('comment'::text, scope_source.id, (with recursive ` + storedCommentScopeWalk(`scope_source.id`) + `
			select array_agg(row(w.id, w.own_doc, w.reply_to, w.spec_doc,
			       ` + scopeOwnerEvidence(`w.issue_key`, `w.artifact_id`) + `,
			       ` + visibilityEvidence("comment", `w.id::text`) + `,
			       (select case when ` + commentOwnScopeOf(`null::uuid`) + ` is null then ` + scopeAskEvidence(`c.ask_id`) + ` end from comments c where c.id = w.id),
			       ` + scopeDocumentEvidence(`w.own_doc`) + `,
			       case when w.own_doc is null and w.reply_to is null then ` + scopeDocumentEvidence(`w.spec_doc`) + ` end)::text order by w.depth)::text
			from walk w))::text`
	case "message":
		return `row('message'::text, scope_source.id, (select row(m.id, s.id,
			` + scopeOwnerEvidence(`m.issue_key`, `null::uuid`) + `,
			` + visibilityEvidence("message", `m.id::text`) + `, ` + scopeDocumentEvidence(`s.id`) + `)::text
			` + messageScopeFrom(`scope_source.id`) + `))::text`
	}
	return `null::text`
}

// ScopeEvidence records the stored selection, target existence, source and intermediary owners,
// and author reservations that ScopeColumn reads. It is reader-independent; a cache must carry
// the scope reader beside it and invalidate on project and session-access changes, including
// time-dependent listener grants. Artifact sources keep their request-supplied identity.
func ScopeEvidence(kind, id string, viewer ...string) string {
	if kind != "artifact" && kind != "ask" && kind != "comment" && kind != "message" {
		return `(select null::text from (select ` + id + ` as id) scope_source)`
	}
	reader := ""
	if len(viewer) > 0 {
		reader = viewer[0]
	}
	return `(select concat_ws('|', ` + sourceEvidence(kind) + `, ` + ScopeAccessEvidence("'"+kind+"'", "scope_source.id", reader) + `)
		from (select ` + id + ` as id) scope_source)`
}

// ScopeEvidenceByKind is ScopeEvidence for a text kind expression and uuid id expression.
func ScopeEvidenceByKind(kind, id string, viewer ...string) string {
	reader := ""
	if len(viewer) > 0 {
		reader = viewer[0]
	}
	return sourceByKind(kind, id, ``, func(scoped string) string {
		return `concat_ws('|', ` + sourceEvidence(scoped) + `, ` + ScopeAccessEvidence("'"+scoped+"'", "scope_source.id", reader) + `)`
	})
}
