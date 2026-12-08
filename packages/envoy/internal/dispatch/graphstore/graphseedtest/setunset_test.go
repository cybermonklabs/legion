package graphseedtest

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// Both seeds do the same database work with the recorder set and unset: their errors, rows and
// tuples, and their statements in order. Each copy seeds new and existing supertags, makes a node,
// reserves it from another visibility and reserves it again. A bad second node leaves the first
// node's queued write intact. A read-only transaction gives SeedSupertags a server-side failure.
// Helper errors are values, not failures of the copy, so the comparison judges a changed error.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{storetest.DatabaseURLEnv},
		Spans:     []string{"seed graphseedtest.SeedAuthorOnly", "seed graphseedtest.SeedSupertags"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			observer, err := pgx.Connect(ctx, setunset.Upstream(t, storetest.DatabaseURLEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(ctx)
			var name string
			t.Run("the seeds", func(t *testing.T) {
				database := storetest.Open(t)
				name = database.Pool.Config().ConnConfig.Database
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				tags := []string{"setunset-seed", "setunset-other"}
				setunset.Value(t, "SeedSupertags new: %v", SeedSupertags(ctx, tx, tags...))
				setunset.Value(t, "SeedSupertags existing: %v", SeedSupertags(ctx, tx, tags...))
				setunset.Value(t, "SeedSupertags empty: %v", SeedSupertags(ctx, tx))

				node := graphstore.Node{
					Kind: tags[0], ID: "made", Supertag: tags[0], State: graphstore.StateLive,
					Project: "SEED", Parties: []string{graphstore.PartyPerson("alice")},
					Attributes: map[string]any{"text": "the seeded node"},
					MadeAt:     time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
					MadeBy:     model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
				}
				setunset.Value(t, "SeedAuthorOnly new: %v", SeedAuthorOnly(ctx, tx, node))
				if _, err := tx.Exec(ctx, "update graph_nodes set visibility = 'project' where kind = $1 and id = $2", node.Kind, node.ID); err != nil {
					t.Fatal(err)
				}
				setunset.Value(t, "SeedAuthorOnly moved: %v", SeedAuthorOnly(ctx, tx, node))
				setunset.Value(t, "SeedAuthorOnly already reserved: %v", SeedAuthorOnly(ctx, tx, node))
				setunset.Value(t, "SeedAuthorOnly empty: %v", SeedAuthorOnly(ctx, tx))
				queued, bad := node, node
				queued.ID, queued.Attributes, queued.Project, queued.Parties = "queued-before-error", nil, "", nil
				bad.ID, bad.Attributes = "bad", map[string]any{"not JSON": math.Inf(1)}
				setunset.Value(t, "SeedAuthorOnly with a bad second node: %v", SeedAuthorOnly(ctx, tx, queued, bad))

				for _, read := range []struct{ label, query string }{
					{"supertags", `select jsonb_build_array(id, supertag, visibility, state, attributes, made_at = now(), made_by, source_event)::text
						from graph_nodes where kind = 'supertag' and id = any($1::text[]) order by id`},
					{"nodes", `select jsonb_build_array(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)::text
						from graph_nodes where kind = ($1::text[])[1] order by id`},
					{"tuples", `select jsonb_build_array(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)::text
						from graph_tuples where from_kind = ($1::text[])[1] order by seq`},
				} {
					rows, err := tx.Query(ctx, read.query, tags)
					if err != nil {
						t.Fatal(err)
					}
					values, err := pgx.CollectRows(rows, pgx.RowTo[string])
					setunset.Value(t, "%s after the seeds: %q, %v", read.label, values, err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				readonly, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				setunset.Value(t, "SeedSupertags in a read-only transaction: %v", SeedSupertags(ctx, readonly, tags...))
				if err := readonly.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				database.Pool.Close()
				testwait.Until(t, "the seed database's backends to end before its drop", func() (int, bool) {
					var n int
					if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", name).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n, n == 0
				})
			})
			storetest.WaitForDrops(t)
			setunset.Value(t, "the seed database is dropped")
		},
	})
}
