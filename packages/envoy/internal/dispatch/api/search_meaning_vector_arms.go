package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The issue, ask and message meaning arms over meaning_vectors (meaningItemArm.statement,
// searchMeaningVectorArm): each kind's owner table, read by the copy's owner_id, its visibility
// test, its project rule and q's three filters, all applied inside each walk and exact read, before
// their limits. A copy passes only while its owner's project is the partition's (live), so a stale
// copy of an owner that left the project answers nothing, though it can still take a place in the
// graph's walk. The ask arm alone reads windows of no project, an ask on an agent conversation's
// file, exactly from embeddings, under its owner's rule (access.OwnedRowClause) before that read's
// limit.
var (
	meaningVectorIssueArm = &meaningVectorArmKind{
		name: "meaning_issue", kind: "issue", search: searchIssueKind, exactWhenUnwalkable: true, exactWhenShort: true,
		graph: meaningGraphKind("issue"), relations: []string{"issues"},
		selection: `i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at`,
		reads: `
    join lateral (select * from issues i where i.key = v.owner_id limit 1) i on true`,
		live: func(credential string) string {
			return `i.project_key = v.project_key and ` + refs.VisibleKind("issue", "i.key", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
		},
		projection: searchMeaningIssueProjection,
	}
	meaningVectorAskArm = &meaningVectorArmKind{
		name: "meaning_ask", kind: "ask_part", search: searchAskKind, exactWhenUnwalkable: true, exactWhenShort: true,
		graph: meaningGraphKind("ask"), relations: []string{"asks", "issues", "artifacts", "projects", "document_blocks", "session_projects_filled"},
		noneColumns: []meaningColumn{{"issue_key", "text"}, {"artifact_id", "uuid"}, {"block_artifact_id", "uuid"}, {"anchor", "jsonb"},
			{"id", "uuid"}, {"block_id", "text"}, {"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"},
			{"issue_status", "text"}, {"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"}, {"updated_at", "timestamptz"}},
		selection: `k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, ` + askBlockNodeSQL + ` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at`,
		reads: meaningVectorAskOwners(`v.owner_id::uuid`),
		live: func(credential string) string {
			return `coalesce(i.project_key, a.project_key) = v.project_key and ` + refs.VisibleKind("ask", "k.id::text", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
		},
		projection: searchMeaningAskProjection,
		none: &meaningVectorNoProjectRead{
			reads: meaningVectorAskOwners(windowItemUUID),
			where: func(credential string) string {
				return `coalesce(i.project_key, a.project_key) is null and ` + searchOwnedReadable("null::text", "a.session_id") + `
     and ` + refs.VisibleKind("ask", "k.id::text", credential)
			},
		},
	}
	meaningVectorMessageArm = &meaningVectorArmKind{
		name: "meaning_message", kind: "message_block", search: searchMessageKind, exactWhenUnwalkable: true, exactWhenShort: true,
		graph: meaningGraphKind("message"), relations: []string{"messages", "issues"},
		selection: `m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at`,
		reads: `
    join lateral (select * from messages m where m.id = v.owner_id::uuid limit 1) m on true
    join lateral (select * from issues i where i.key = m.issue_key limit 1) i on true`,
		live: func(credential string) string {
			return `i.project_key = v.project_key and m.deleted_at is null and ` + refs.VisibleKind("message", "m.id::text", credential)
		},
		readable: searchReadable("v.project_key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
		},
		projection: searchMeaningMessageProjection,
	}
)

// meaningVectorAskOwners is the ask arm's owners of the ask whose id the expression id gives: the
// ask, its issue, the document it or its block stands on, and that document's project. Each is a
// lateral probe of its key, as every arm's owner read is, so a walk reads each
// owner the same way whether its sorts are off or on: a plain join lets the planner hash a whole
// table under a read sorted after the fact and probe it under the walk, and the forced walk must
// change nothing but the walk's order (TestEveryWalkedSliceReadsItsKindsGraph).
func meaningVectorAskOwners(id string) string {
	return `
    join lateral (select * from asks k where k.id = ` + id + ` limit 1) k on true
    left join lateral (select * from issues i where i.key = k.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = coalesce(k.artifact_id, k.block_artifact_id) limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true`
}

// searchMeaningVectorArms is the three arms every meaning statement of the present holds, in their
// binding order (meaningVectorParams), the first of meaningVectorArmKinds.
var searchMeaningVectorArms = []*meaningVectorArmKind{meaningVectorIssueArm, meaningVectorAskArm, meaningVectorMessageArm}

// meaningVectorBindings is what a statement that ranks a vector arm binds where
// meaningVectorParams places every registered arm's arrays: the reach's arguments, which, where the
// reach reaches nothing (a search of no project its caller may read), are every arm's empty project
// lists and no rows of no project, so its arms read nothing.
func meaningVectorBindings(reach meaningVectorReach) []any {
	return reach.argumentsOf(meaningVectorArmKinds)
}
