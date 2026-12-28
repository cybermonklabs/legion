package refs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twiceNamedAgent = "twice-named-agent"

// TestASaveAndAPlacementOfASessionItNamesTwiceMeetAtTheSession: two decisions of one agent in a document are two links to
// its session. A save that drops both and a placement of the session each write the two in an order of their own, so
// neither may hold one of them while it waits for the other. The second of the two has to wait at the session.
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
		for _, saveFirst := range []bool{true, false} {
			order := " while the save is open"
			if !saveFirst {
				order = " that is open when the save starts"
			}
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
				record := d.writeVersion(t, 1, decided.markdown, agent)
				commitIndex(t, w.database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
					return index(tx, 1, decided, record.at)
				}, record.event)
				requireLinks("before the placement", "d1 open", "d2 open", "d3 open")

				dropped := renderTypedVersion(t, ":::decision{#d3}\nThree.\n:::\n")
				record = d.writeVersion(t, 2, dropped.markdown, agent)
				save, err := w.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the save: %v", err)
				}
				defer save.Rollback(ctx)
				place, err := w.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the placement: %v", err)
				}
				defer place.Rollback(ctx)

				var stated graphstore.Uncaused
				runSave := func() (err error) {
					stated, err = index(save, 2, dropped, record.at)
					return err
				}
				runPlacement := func() error {
					_, err := place.Exec(ctx, placement.statement, twiceNamedAgent, storedCountHidden)
					return err
				}
				commitSave := func() {
					t.Helper()
					if err := graphstore.Caused(ctx, save, stated, record.event); err != nil {
						t.Fatalf("append what the save stated: %v", err)
					}
					if err := save.Commit(ctx); err != nil {
						t.Fatalf("commit the save: %v", err)
					}
				}
				second := make(chan error, 1)
				if saveFirst {
					if err := runSave(); err != nil {
						t.Fatalf("index the save: %v", err)
					}
					go func() { second <- runPlacement() }()
					storetest.WaitForLockWaiters(t, save, 1)
					if locked := lockstep.TablesLockedBy(t, ctx, w.database, place.Conn().PgConn().PID()); slices.Contains(locked, "block_refs") {
						t.Errorf("the placement waits for the save and has already reached the links: it holds locks on %v", locked)
					}
					commitSave()
					if err := testwait.Receive(t, "the placement to end after the save", second); err != nil {
						t.Fatalf("place the session: %v", err)
					}
					if err := place.Commit(ctx); err != nil {
						t.Fatalf("commit the placement: %v", err)
					}
				} else {
					if err := runPlacement(); err != nil {
						t.Fatalf("place the session: %v", err)
					}
					go func() { second <- runSave() }()
					storetest.WaitForLockWaiters(t, place, 1)
					if waiting := lockstep.WaitingStatement(t, w.database, save.Conn().PgConn().PID()); !strings.Contains(waiting, "dispatch_lock_graph_inputs") {
						t.Errorf("the save waits for the placement at %q, want it to wait where it locks its sources", waiting)
					}
					if err := place.Commit(ctx); err != nil {
						t.Fatalf("commit the placement: %v", err)
					}
					if err := testwait.Receive(t, "the save to be indexed after the placement", second); err != nil {
						t.Fatalf("index the save: %v", err)
					}
					commitSave()
				}
				requireLinks("after both commits", "d3 hidden")
			})
		}
	}
}
