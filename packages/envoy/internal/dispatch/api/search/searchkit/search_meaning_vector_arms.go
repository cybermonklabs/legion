package searchkit

import (
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	meaningVectorIssueArm = &meaningVectorArmKind{
		name: "meaning_issue", kind: "issue", search: searchIssueKind, exactWhenUnwalkable: true, exactWhenShort: true, cutFirst: true,
		graph: meaningGraphKind("issue"), relations: []string{"issues"},
		selection: `i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at`,
		reads: `
    join lateral (select * from issues i where i.key = v.owner_id limit 1) i on true`,
		live: func(credential string) string {
			return `i.project_key = v.project_key and ` + refs.VisibleKindGated("issue", "i.key", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
		},
		projection: searchMeaningIssueProjection,
	}
	meaningVectorAskArm = &meaningVectorArmKind{
		name: "meaning_ask", kind: "ask_part", search: searchAskKind, exactWhenUnwalkable: true, exactWhenShort: true, cutFirst: true,
		graph: meaningGraphKind("ask"), relations: []string{"asks", "issues", "artifacts", "projects", "document_blocks", "session_projects_filled"},
		selection: `k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, ` + askBlockNodeSQL + ` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at`,
		reads: meaningVectorAskOwners(`v.owner_id::uuid`, askrows.Author, askrows.CreatedAt, askrows.EditedAt),
		live: func(credential string) string {
			return `coalesce(i.project_key, a.project_key) = v.project_key and ` + refs.VisibleKindGated("ask", "k.id::text", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
		},
		projection: searchMeaningAskProjection,
	}
	meaningVectorMessageArm = &meaningVectorArmKind{
		name: "meaning_message", kind: "message_block", search: searchMessageKind, exactWhenUnwalkable: true, exactWhenShort: true, cutFirst: true,
		graph: meaningGraphKind("message"), relations: []string{"messages", "issues"},
		selection: `m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at`,
		reads: `
    join lateral (select * from messages m where m.id = v.owner_id::uuid limit 1) m on true
    join lateral (select * from issues i where i.key = m.issue_key limit 1) i on true`,
		live: func(credential string) string {
			return `i.project_key = v.project_key and m.deleted_at is null and ` + refs.VisibleKindGated("message", "m.id::text", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
		},
		projection: searchMeaningMessageProjection,
	}
)

func meaningVectorAskOwners(id string, also ...askrows.Column) string {
	columns := append([]askrows.Column{askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor}, also...)
	return `
    join lateral (select * from ` + askrows.Judged(columns...) + ` k where k.id = ` + id + ` limit 1) k on true
    left join lateral (select * from issues i where i.key = k.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = coalesce(k.artifact_id, k.block_artifact_id) limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true`
}

var searchMeaningVectorArms = []*meaningVectorArmKind{meaningVectorIssueArm, meaningVectorAskArm, meaningVectorMessageArm}

func meaningVectorBindings(reach meaningVectorReach) []any {
	return reach.argumentsOf(meaningVectorArmKinds)
}
