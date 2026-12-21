package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The issue, ask and message meaning arms over meaning_vectors (searchMeaningVectorArm): each
// kind's owner table, read by the copy's owner_id, its visibility test, its project rule and q's
// three filters, all applied inside the walk and the exact read, before their limits. A copy
// passes only while its owner's project is the partition's (live), so a stale copy of an owner
// that left the project answers nothing, though it can still take a place in the graph's walk.
// The ask arm alone reads windows of no project, an ask on an agent conversation's file, exactly
// from embeddings, under its owner's rule (access.OwnedRowClause) before that read's limit.
var (
	meaningVectorIssueArm = &meaningVectorArmKind{
		name: "meaning_issue", kind: "issue", search: searchIssueKind, exactWhenUnwalkable: true, exactWhenShort: true,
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
		selection: `m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at`,
		reads: `
    join lateral (select * from messages m where m.id = v.owner_id::uuid limit 1) m on true
    join issues i on i.key = m.issue_key`,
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
// ask, probed by its key, its issue, the document it or its block stands on, and that document's
// project.
func meaningVectorAskOwners(id string) string {
	return `
    join lateral (select * from asks k where k.id = ` + id + ` limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key`
}

// searchMeaningVectorArms registers the three arms in their binding order (meaningVectorParams)
// and holds them in it. Every statement that ranks them reads this list, so Go initializes it,
// and the registration with it, before any of those statements is built.
var searchMeaningVectorArms = registerMeaningVectorArms(meaningVectorIssueArm, meaningVectorAskArm, meaningVectorMessageArm)

func registerMeaningVectorArms(arms ...*meaningVectorArmKind) []*meaningVectorArmKind {
	meaningVectorArmKinds = append(meaningVectorArmKinds, arms...)
	return arms
}

// meaningVectorExactBound is the most copies of a kind in one project that the vector arms of
// this server read exactly rather than walk (meaningVectorReachOf): store.MeaningVectorExactWindows,
// or what a test set (meaningVectorExactWindows).
func (s *server) meaningVectorExactBound() int64 {
	return cmp.Or(s.meaningVectorExactWindows, store.MeaningVectorExactWindows)
}

// meaningVectorBindings is what a statement that ranks a vector arm binds where
// meaningVectorParams places it: the reach's arguments, or, where the reach reaches nothing (a
// search of no project its caller may read), every arm's empty project lists and no rows of no
// project, so its arms read nothing.
func meaningVectorBindings(reach meaningVectorReach) []any {
	if reach.runs() {
		return reach.arguments()
	}
	arguments := make([]any, 0, 2*len(meaningVectorArmKinds)+1)
	for range meaningVectorArmKinds {
		arguments = append(arguments, []string{}, []string{})
	}
	return append(arguments, false)
}

// meaningVectorReachExactly is reach with every project it walks read exactly instead.
func meaningVectorReachExactly(reach meaningVectorReach) meaningVectorReach {
	exact := maps.Clone(reach.exact)
	if exact == nil && len(reach.walked) > 0 {
		exact = map[int][]string{}
	}
	for kind, walked := range reach.walked {
		exact[kind] = slices.Sorted(slices.Values(slices.Concat(exact[kind], walked)))
	}
	return meaningVectorReach{exact: exact, skipped: reach.skipped, noProject: reach.noProject, failed: reach.failed}
}

// lockMeaningVectorGraphs takes the lock of the partitions and graphs of walked
// (meaningVectorLocksSQL), which holds them until tx ends.
func lockMeaningVectorGraphs(ctx context.Context, tx pgx.Tx, walked []string) error {
	if len(walked) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, meaningVectorLocksSQL, walked); err != nil {
		return fmt.Errorf("lock the meaning vector partitions to walk: %w", err)
	}
	return nil
}

// meaningVectorGraphsMoved answers whether a graph reach walked no longer matches tx's snapshot
// (meaningVectorGraphsHeld), and logs the projects whose graphs moved, each checked alone once the
// set fails: the statement that walked them is then run again with every project read exactly
// (meaningVectorReachExactly).
func meaningVectorGraphsMoved(ctx context.Context, tx pgx.Tx, reach meaningVectorReach) bool {
	walked := reach.walkedProjects()
	if len(walked) == 0 || meaningVectorGraphsHeld(ctx, tx, walked) {
		return false
	}
	moved := []string{}
	for _, project := range walked {
		if !meaningVectorGraphsHeld(ctx, tx, []string{project}) {
			moved = append(moved, project)
		}
	}
	slog.Info("dispatch search: a walked meaning graph moved during the statement; reading every project exactly", "projects", moved)
	return true
}
