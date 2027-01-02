package docs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func nestedSpec(slug string) string {
	return ":::::callout{#outer kind=\"note\" title=\"\"}\nOuter of " + slug + ".\n\n" +
		"::::callout{#middle kind=\"note\" title=\"\"}\nMiddle of " + slug + ".\n\n" +
		":::callout{#inner kind=\"note\" title=\"\"}\nInner of " + slug + ", after dispatch://CORE-2.\n:::\n\n::::\n\n:::::\n\n" +
		"Tail of " + slug + ".\n"
}

func drainBlockIndex(t *testing.T, service *Service, what string) int {
	t.Helper()
	cursor := ""
	for ticks := 1; ticks <= 64; ticks++ {
		tick := reconcileBlockIndex(t, service, cursor)
		cursor = tick.Cursor.Documents
		t.Logf("%s: tick %d indexed %d document(s), %d owed after it", what, ticks, tick.Documents, tick.OwedDocuments)
		if tick.Documents == 0 && tick.OwedDocuments == 0 {
			return ticks
		}
	}
	t.Fatalf("%s: the block index still owes documents after 64 ticks", what)
	return 0
}

func storeSeededRows(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	drainBlockIndex(t, service, "seed")
	writeObjectNodes(t, database)
	writeCommentNodes(t, database)
	awaitedBlockIndexTick(t, service)
	requireCensusReadsZero(t, database, "once the store holds the seeded rows")
}

func writeObjectNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	rows, err := database.Pool.Query(ctx, `
		select $1::text, key, project_key, created_at from issues
		where not exists (select 1 from graph_nodes where kind = $1 and id = key)
		union all
		select $2::text, ref_key, project_key, created_at from artifacts
		where not exists (select 1 from graph_nodes where kind = $2 and id = ref_key)
		union all
		select $3::text, substring(route from 6), '', min(created_at) from issues
		where route like 'role:%' and not exists (select 1 from graph_nodes where kind = $3 and id = substring(route from 6))
		group by route
	`, graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindRole)
	if err != nil {
		t.Fatalf("read the issues, documents and routed roles with no node: %v", err)
	}
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	var kind, id, project string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &project, &at}, func() error {
		switch kind {
		case graphstore.KindIssue:
			nodes = append(nodes, graphstore.IssueNode(id, project, alice, at))
		case graphstore.KindArtifact:
			nodes = append(nodes, graphstore.ArtifactNode(id, project, "", alice, at))
		case graphstore.KindRole:
			page := graphstore.RolePageID(id)
			nodes = append(nodes, graphstore.RoleNode(id, alice, at, graphstore.NoEvent), graphstore.PageNode(page, alice, at, graphstore.NoEvent))
			tuples = append(tuples, graphstore.Tuple{
				FromKind: graphstore.KindPage, FromID: page, Kind: graphstore.LinkPartOf,
				ToKind: graphstore.KindRole, ToID: id, At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the issues, documents and routed roles with no node: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		t.Fatalf("write the nodes of the issues, documents and routed roles: %v", err)
	}
}

func writeCommentNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var ids []string
		if err := tx.QueryRow(ctx, `select array_agg(id::text) from comments where node_kind is null`).Scan(&ids); err != nil {
			return err
		}
		if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
			return err
		}
		comments, err := refs.CommentsNamingNoNode(ctx, tx, ids, make([]int64, len(ids)))
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			comments.Queue(b)
			return nil
		})
	}); err != nil {
		t.Fatalf("write the nodes of the comments: %v", err)
	}
}

func takeStoreCensus(t *testing.T, database *store.Store) *graphcensus.StoreReport {
	t.Helper()
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	return report
}

func censusOfBlocks(t *testing.T, report *graphcensus.StoreReport) graphcensus.KindReport {
	t.Helper()
	for _, kind := range report.Kinds {
		if kind.Kind == refs.BlockNodeKind {
			return kind
		}
	}
	t.Fatalf("the census holds no block kind: %#v", report.Kinds)
	return graphcensus.KindReport{}
}
