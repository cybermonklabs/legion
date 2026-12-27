package refs

import "github.com/sjawhar/envoy/internal/dispatch/store"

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

func scopeAccessOwner(issue, artifact string) string {
	return `row(coalesce((select scope_issue.project_key from issues scope_issue where scope_issue.key = ` + issue + `),
		(select scope_owner.project_key from artifacts scope_owner where scope_owner.id = ` + artifact + `)),
		(select scope_owner.session_id from artifacts scope_owner where scope_owner.id = ` + artifact + `))`
}

func commentEvidenceWalk(start string) string {
	owner := scopeAccessOwner(`c.issue_key`, `c.artifact_id`)
	askCrosses := commentOwnScopeOf(`null::uuid`) + ` is null and k.id is not null
		and ` + scopeAccessOwner(`k.issue_key`, `k.artifact_id`) + ` is distinct from ` + owner + `
		and not ` + reservedNode("ask", `k.id::text`) + ` and not ` + reservedNode("artifact", documentAddressOf(askScope))
	askReserved := commentOwnScopeOf(`null::uuid`) + ` is null and k.block_artifact_id is null
		and ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + ` is not null and ` + reservedNode("ask", `k.id::text`)
	replyCrosses := `exists (select 1 from comments scope_parent where scope_parent.id = c.reply_to
		and ` + scopeAccessOwner(`scope_parent.issue_key`, `scope_parent.artifact_id`) + ` is distinct from ` + owner + `
		and not ` + reservedNode("comment", `scope_parent.id::text`) + `
		and not ` + reservedNode("artifact", documentAddressOf(replySelection(`scope_parent.id`))) + `)`
	joins := commentOwnScopeJoin + ` ` + commentSpecJoin + `
		cross join lateral (select ` + commentOwnScope + ` is null or (` + askCrosses + `) or (` + askReserved + `) as passes offset 0) scope_passes`
	step := commentOwnScope + `, c.reply_to, cs.id, c.issue_key, c.artifact_id, scope_passes.passes,
		scope_passes.passes and (c.reply_to is null or ` + replyCrosses + `)`
	return `walk (depth, id, own_doc, reply_to, spec_doc, issue_key, artifact_id, passes, spec_read, path) as (
		select 1, c.id, ` + step + `, array[c.id]
		from comments c ` + joins + `
		where c.id = ` + start + `
		union all
		select w.depth + 1, c.id, ` + step + `, w.path || c.id
		from walk w join comments c on c.id = w.reply_to ` + joins + `
		where w.passes and w.reply_to is not null and not (w.reply_to = any(w.path))
	)`
}

func sourceEvidence(kind string) string {
	switch kind {
	case "artifact":
		return `row('artifact'::text, scope_source.id)::text`
	case "ask":
		return `row('ask'::text, scope_source.id, ` + scopeAskEvidence(`scope_source.id`) + `)::text`
	case "comment":
		return `row('comment'::text, scope_source.id, (with recursive ` + commentEvidenceWalk(`scope_source.id`) + `
			select array_agg(row(w.id, w.own_doc, w.reply_to, w.spec_doc,
			       ` + scopeOwnerEvidence(`w.issue_key`, `w.artifact_id`) + `,
			       ` + visibilityEvidence("comment", `w.id::text`) + `,
			       (select case when ` + commentOwnScopeOf(`null::uuid`) + ` is null then ` + scopeAskEvidence(`c.ask_id`) + ` end from comments c where c.id = w.id),
			       ` + scopeDocumentEvidence(`w.own_doc`) + `,
			       case when w.spec_read then ` + scopeDocumentEvidence(`w.spec_doc`) + ` end)::text order by w.depth)::text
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
// and author reservations that ScopeColumn reads. A comment's evidence also holds its own issue's
// spec, and the chain past its ask, where its replied-to comment or ask has another project or
// session than the comment and no author reservation: project or conversation access can then
// hide that intermediary from a reader who still reads the comment. It holds them too where its
// ask is reserved for its author, holds no block and is anchored to a document: that ask then
// adds nothing for a reader it is reserved from. It is reader-independent; a cache must carry the
// scope reader beside it and invalidate on project and session-access changes, including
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
