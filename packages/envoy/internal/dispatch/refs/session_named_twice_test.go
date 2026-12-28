package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twiceNamedAgent = "twice-named-agent"

// TestASaveAndAPlacementOfASessionItNamesTwiceMeetAtTheSession: two decisions of one agent in a document are two links to
// its session, and a save that drops both writes the links that a placement of the session writes.
func TestASaveAndAPlacementOfASessionItNamesTwiceMeetAtTheSession(t *testing.T) {
	t.Parallel()
	for _, placement := range []struct {
		name, statement string
		known           []string
	}{
		{"a first use", `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
			values ($1, $2, true, 'alice@example.com', array[$2::text])`, nil},
		{"a move", `update agent_sessions set project_key = $2 where id = $1`, []string{twiceNamedAgent}},
	} {
		for order, meet := range map[string]func(lockstep.Meeting, testing.TB, context.Context, *store.Store){
			" after the save":  lockstep.Meeting.WriteFirst,
			" before the save": lockstep.Meeting.ChangeFirst,
		} {
			t.Run(placement.name+order, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				w := newAgentLinkWorld(t, placement.known...)
				d := parentDocument{database: w.database, issue: storedCountOpen + "-1"}
				if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
					d.artifact, d.refKey = createReferenceArtifact(t, tx, d.issue, storedCountOpen, "decided-twice")
					return nil
				}); err != nil {
					t.Fatalf("create the document: %v", err)
				}
				agent := agentAt(twiceNamedAgent, storedCountOpen)
				index := func(tx pgx.Tx, number int, version typedVersion, at time.Time) (graphstore.Uncaused, error) {
					facts, err := versionFacts(ctx, tx, d.artifact, number, version, writerSources(tx, d.artifact, agent))
					if err != nil {
						return graphstore.Uncaused{}, err
					}
					_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, d.artifact, number, at,
						version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, facts)
					return write, err
				}
				requireLinks := func(when string, want ...string) {
					t.Helper()
					rows, err := w.database.Pool.Query(ctx, `
						select block_id || case when $2 = any(target_project_keys) then ' hidden' else ' open' end
						from block_refs where to_kind = 'session' and to_id = $1 order by block_id
					`, twiceNamedAgent, storedCountHidden)
					if err != nil {
						t.Fatalf("read the links to the session: %v", err)
					}
					got, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatalf("read the links to the session: %v", err)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("%s the document's links to the session are %q, want %q", when, got, want)
					}
				}

				decided := renderTypedVersion(t, ":::decision{#d1}\nOne.\n:::\n\n:::decision{#d2}\nTwo.\n:::\n\n:::decision{#d3}\nThree.\n:::\n")
				first := d.writeVersion(t, 1, decided.markdown, agent)
				commitIndex(t, w.database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
					return index(tx, 1, decided, first.at)
				}, first.event)
				requireLinks("before the placement", "d1 open", "d2 open", "d3 open")

				dropped := renderTypedVersion(t, ":::decision{#d3}\nThree.\n:::\n")
				second := d.writeVersion(t, 2, dropped.markdown, agent)
				meet(lockstep.Meeting{
					Links:    "block_refs",
					Link:     `select 1 from block_refs where artifact_id = $1::uuid and block_id = 'd2' for update`,
					LinkArgs: []any{d.artifact},
					Write: func(ctx context.Context) error {
						return pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
							stated, err := index(tx, 2, dropped, second.at)
							if err != nil {
								return err
							}
							return graphstore.Caused(ctx, tx, stated, second.event)
						})
					},
					Change: func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, placement.statement, twiceNamedAgent, storedCountHidden)
						return err
					},
				}, t, ctx, w.database)
				requireLinks("after both commits", "d3 hidden")
			})
		}
	}
}
