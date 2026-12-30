package graphstore

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type repeatGuard struct {
	name    string
	setup   []string
	indexes []string
}

const dropColumnGuards = `drop index graph_tuples_once, graph_tuples_value_once`

var columnGuards = repeatGuard{name: "the two column indexes alone", indexes: []string{"graph_tuples_once"}}

var repeatGuards = []repeatGuard{
	columnGuards,
	{
		name:  "the hash index beside the two column indexes",
		setup: []string{RepeatIndexSQL}, indexes: []string{"graph_tuples_once", RepeatIndex},
	},
	{
		name:  "the hash index alone",
		setup: []string{RepeatIndexSQL, dropColumnGuards}, indexes: []string{RepeatIndex},
	},
}

func (g repeatGuard) open(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range g.setup {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, statement); err != nil {
			t.Fatalf("guard the tuples with %s: %v", g.name, err)
		}
	}
	return database
}

type statedFact struct {
	FromKind, FromID, Kind, ToKind, ToID string
	SourceEvent                          int64
	Asserted                             bool
}

func factOf(tuple Tuple) statedFact {
	return statedFact{
		FromKind: tuple.FromKind, FromID: tuple.FromID, Kind: tuple.Kind, ToKind: tuple.ToKind, ToID: tuple.ToID,
		SourceEvent: tuple.SourceEvent, Asserted: tuple.Asserted,
	}
}

func factsOf(tuples []Tuple, times int) map[statedFact]int {
	facts := make(map[statedFact]int, len(tuples))
	for _, tuple := range tuples {
		facts[factOf(tuple)] = times
	}
	return facts
}

func storedFacts(t *testing.T, ctx context.Context, database *store.Store, events ...int64) map[statedFact]int {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select from_kind, from_id, kind, to_kind, to_id, source_event, asserted
		from graph_tuples where source_event = any($1)`, events)
	if err != nil {
		t.Fatalf("read the facts of events %v: %v", events, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[statedFact])
	if err != nil {
		t.Fatalf("read the facts of events %v: %v", events, err)
	}
	facts := map[statedFact]int{}
	for _, fact := range stored {
		facts[fact]++
	}
	return facts
}

func requireFacts(t *testing.T, what string, stored, want map[statedFact]int) {
	t.Helper()
	if maps.Equal(stored, want) {
		return
	}
	for fact, times := range want {
		if stored[fact] != times {
			t.Errorf("%s: %+v is stored %d times, want %d", what, fact, stored[fact], times)
		}
	}
	for fact, times := range stored {
		if want[fact] == 0 {
			t.Errorf("%s: %+v is stored %d times and nothing stated it", what, fact, times)
		}
	}
}

func TestARepeatedFactIsStoredOnceBesideEachFactThatDiffersInOneColumn(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	long := strings.Repeat("a value longer than a btree key can be. ", 100)
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			for index, writer := range storeWriters {
				event := int64(9400001 + 10*index)
				stated := Tuple{
					FromKind: "ab", FromID: "cd", Kind: "ef", ToKind: "gh", ToID: "ij",
					At: at, Who: who, SourceEvent: event, Asserted: true,
				}
				facts := []Tuple{stated}
				for _, change := range []func(*Tuple){
					func(fact *Tuple) { fact.FromKind = "xy" },
					func(fact *Tuple) { fact.FromID = "xy" },
					func(fact *Tuple) { fact.Kind = "xy" },
					func(fact *Tuple) { fact.ToKind = "xy" },
					func(fact *Tuple) { fact.ToID = "xy" },
					func(fact *Tuple) { fact.SourceEvent = event + 1 },
					func(fact *Tuple) { fact.Asserted = false },
					func(fact *Tuple) { fact.ToKind = KindValue },
					func(fact *Tuple) { fact.FromKind, fact.FromID = "a", "bcd" },
					func(fact *Tuple) { fact.FromID, fact.Kind = "c", "def" },
					func(fact *Tuple) { fact.Kind, fact.ToKind = "e", "fgh" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = "g", "hij" },
					func(fact *Tuple) { fact.FromID, fact.ToID = "", "cdij" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = KindValue, long+"a" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = KindValue, long+"b" },
				} {
					fact := stated
					change(&fact)
					facts = append(facts, fact)
				}
				for range 2 {
					if err := onOneConnection(ctx, database, func(conn *pgxpool.Conn) error {
						return writer.write(ctx, conn, nil, slices.Concat(facts, facts))
					}); err != nil {
						t.Fatalf("%s of each fact twice: %v", writer.name, err)
					}
				}
				requireFacts(t, writer.name, storedFacts(t, ctx, database, event, event+1), factsOf(facts, 1))
			}
		})
	}
}

func TestAFactOfNoEventIsStoredEachTimeItIsStated(t *testing.T) {
	ctx := context.Background()
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			before := storedFacts(t, ctx, database, NoEvent)
			relation := Tuple{
				FromKind: "ab", FromID: "cd", Kind: "ef", ToKind: "gh", ToID: "ij",
				At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Who: FrameWriter, SourceEvent: NoEvent, Asserted: true,
			}
			value := relation
			value.ToKind = KindValue
			facts := []Tuple{relation, value}
			for _, writer := range storeWriters {
				if err := onOneConnection(ctx, database, func(conn *pgxpool.Conn) error {
					return writer.write(ctx, conn, nil, facts)
				}); err != nil {
					t.Fatalf("%s: %v", writer.name, err)
				}
			}
			want := maps.Clone(before)
			maps.Copy(want, factsOf(facts, len(storeWriters)))
			requireFacts(t, "each writer's one write", storedFacts(t, ctx, database, NoEvent), want)
		})
	}
}

func onOneConnection(ctx context.Context, database *store.Store, run func(*pgxpool.Conn) error) error {
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return run(conn)
}

func heldBy(role, session string, event int64) Claim {
	return Claim{
		FromKind: KindRole, FromID: role, Kind: TupleHeldBy, ToKind: KindSession, ToID: session,
		At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Who: model.Actor{Kind: "system", ID: "dispatch-outbox"}, SourceEvent: event,
	}
}

func TestAClaimWithOneRepeatedStepWritesNoneOfItsSteps(t *testing.T) {
	ctx := context.Background()
	const role = "repeat-role"
	const first, second, third, last = int64(9500001), int64(9500002), int64(9500003), int64(9500004)
	step := func(session string, event int64, asserted bool) Tuple {
		return Tuple{FromKind: KindRole, FromID: role, Kind: TupleHeldBy, ToKind: KindSession, ToID: session, SourceEvent: event, Asserted: asserted}
	}
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			var want []Tuple
			for _, row := range []struct {
				name   string
				claim  Claim
				writes []Tuple
			}{
				{"the first claim", heldBy(role, "a", first), []Tuple{step("a", first, true)}},
				{"a claim that moves the role", heldBy(role, "b", second), []Tuple{step("a", second, false), step("b", second, true)}},
				{"a claim that moves it on", heldBy(role, "c", third), []Tuple{step("b", third, false), step("c", third, true)}},
				{"the second claim again, whose assertion is stored", heldBy(role, "b", second), nil},
				{"a claim that moves it back", heldBy(role, "b", last), []Tuple{step("c", last, false), step("b", last, true)}},
				{"another claim of the third event, whose retraction is stored", heldBy(role, "d", third), nil},
			} {
				arms, params, err := WriteArms(1, nil, nil, []Claim{row.claim})
				if err != nil {
					t.Fatalf("build %s: %v", row.name, err)
				}
				if _, err := database.Pool.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
					t.Fatalf("write %s: %v", row.name, err)
				}
				want = append(want, row.writes...)
				requireFacts(t, row.name, storedFacts(t, ctx, database, first, second, third, last), factsOf(want, 1))
			}
		})
	}
}

type repeatedFacts struct {
	held    Claim
	tuples  []Tuple
	claim   Claim
	stores  []Tuple
	written int64
}

func repeatedFactsOf(event int64) repeatedFacts {
	role := fmt.Sprintf("repeat-role-%d", event)
	held, claim := heldBy(role, "before", event), heldBy(role, "after", event+1)
	relation := Tuple{
		FromKind: "ab", FromID: role, Kind: "ef", ToKind: "gh", ToID: "ij",
		At: claim.At, Who: claim.Who, SourceEvent: claim.SourceEvent, Asserted: true,
	}
	value := relation
	value.ToKind = KindValue
	retracted, asserted := relation, relation
	retracted.FromKind, retracted.Kind, retracted.ToKind, retracted.ToID, retracted.Asserted = KindRole, TupleHeldBy, KindSession, held.ToID, false
	asserted.FromKind, asserted.Kind, asserted.ToKind, asserted.ToID = KindRole, TupleHeldBy, KindSession, claim.ToID
	return repeatedFacts{
		held: held, tuples: []Tuple{relation, value}, claim: claim,
		stores: []Tuple{relation, value, retracted, asserted}, written: claim.SourceEvent,
	}
}

type repeatWriter struct {
	name  string
	write func(ctx context.Context, tx pgx.Tx, facts repeatedFacts) error
}

var armsWriter = repeatWriter{name: "WriteArms", write: func(ctx context.Context, tx pgx.Tx, facts repeatedFacts) error {
	arms, params, err := WriteArms(1, nil, facts.tuples, []Claim{facts.claim})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "with "+arms+"\nselect 1", params...)
	return err
}}

var appendWriter = repeatWriter{name: "Write", write: func(ctx context.Context, tx pgx.Tx, facts repeatedFacts) error {
	return Write(ctx, tx, nil, facts.stores)
}}

func olderArmsWriter(t *testing.T) repeatWriter {
	t.Helper()
	statement, err := os.ReadFile("testdata/write_arms_62_8_0.sql")
	if err != nil {
		t.Fatalf("read the statement a server of 62.8.0 sends: %v", err)
	}
	return repeatWriter{name: "WriteArms of 62.8.0", write: func(ctx context.Context, tx pgx.Tx, facts repeatedFacts) error {
		_, params, err := WriteArms(1, nil, facts.tuples, []Claim{facts.claim})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, string(statement), params...)
		return err
	}}
}

func stateHeld(t *testing.T, ctx context.Context, database *store.Store, facts repeatedFacts) {
	t.Helper()
	arms, params, err := WriteArms(1, nil, nil, []Claim{facts.held})
	if err != nil {
		t.Fatalf("build the claim before event %d: %v", facts.written, err)
	}
	if _, err := database.Pool.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
		t.Fatalf("write the claim before event %d: %v", facts.written, err)
	}
}

func startRepeat(t *testing.T, ctx context.Context, database *store.Store, writer repeatWriter, facts repeatedFacts, start <-chan struct{}) (*pgxpool.Conn, chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", writer.name, err)
	}
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		<-start
		done <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return writer.write(ctx, tx, facts) })
	}()
	return conn, done
}

func requireRepeatsStoredOnce(t *testing.T, ctx context.Context, database *store.Store, firstEvent int64, writers ...repeatWriter) {
	t.Helper()
	const rounds = 40
	event := firstEvent
	next := func() repeatedFacts {
		facts := repeatedFactsOf(event)
		event += 2
		stateHeld(t, ctx, database, facts)
		return facts
	}
	for range rounds {
		facts := next()
		start := make(chan struct{})
		var done []chan error
		for _, writer := range writers {
			_, ended := startRepeat(t, ctx, database, writer, facts, start)
			done = append(done, ended)
		}
		close(start)
		for index, ended := range done {
			requireCommitted(t, ended, writers[index].name+" beside the other sessions")
		}
		requireFacts(t, "sessions that start together", storedFacts(t, ctx, database, facts.written), factsOf(facts.stores, 1))
	}
	started := make(chan struct{})
	close(started)
	for _, end := range []struct {
		name string
		end  func(pgx.Tx) error
	}{
		{"commits", func(tx pgx.Tx) error { return tx.Commit(ctx) }},
		{"rolls back", func(tx pgx.Tx) error { return tx.Rollback(ctx) }},
	} {
		for index, first := range writers[:2] {
			second := writers[1-index]
			what := fmt.Sprintf("%s behind %s, which %s", second.name, first.name, end.name)
			facts := next()
			holder, _ := beginHolder(t, ctx, database)
			if err := first.write(ctx, holder, facts); err != nil {
				t.Fatalf("%s: write the facts first: %v", what, err)
			}
			conn, done := startRepeat(t, ctx, database, second, facts, started)
			requireQueued(t, holder, conn, done, what)
			if err := end.end(holder); err != nil {
				t.Fatalf("%s: end the first session: %v", what, err)
			}
			requireCommitted(t, done, what)
			requireFacts(t, what, storedFacts(t, ctx, database, facts.written), factsOf(facts.stores, 1))
		}
	}
}

func TestSessionsThatStateOneFactAtOnceStoreItOnce(t *testing.T) {
	ctx := context.Background()
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			for index, writer := range []repeatWriter{armsWriter, appendWriter} {
				requireRepeatsStoredOnce(t, ctx, database, int64(9600001+100000*index), slices.Repeat([]repeatWriter{writer}, 6)...)
			}
		})
	}
}

func TestAServerOf62_8_0AndOneOfThisBuildStoreOneFactOnce(t *testing.T) {
	ctx := context.Background()
	database := columnGuards.open(t, ctx)
	requireRepeatsStoredOnce(t, ctx, database, 9800001, slices.Repeat([]repeatWriter{olderArmsWriter(t), armsWriter}, 3)...)
}

func requireRepeatProbedThrough(t *testing.T, ctx context.Context, database *store.Store, indexes []string, before []explaintest.Statement, statement explaintest.Statement) {
	t.Helper()
	for _, mode := range explaintest.PlanCacheModes {
		probes := 0
		for _, node := range explaintest.Nodes(t, explaintest.ExplainAfter(t, ctx, database.Pool, before, statement, mode, "json")) {
			if node.Alias != "once" {
				continue
			}
			probes++
			hashed := node.Index != RepeatIndex || strings.Contains(node.IndexCond, "md5(")
			if !slices.Contains(indexes, node.Index) || !hashed || node.RowsRemovedByFilter > 0 {
				t.Errorf("under %s the claim arms look for a stored repeat by %s under %q and drop %.0f rows of each read, want one row's probe through one of %v:\n%s",
					mode, node, node.IndexCond, node.RowsRemovedByFilter, indexes, explaintest.ExplainAfter(t, ctx, database.Pool, before, statement, mode, "text"))
			}
		}
		if probes == 0 {
			t.Errorf("under %s the claim arms' plan reads no stored repeat", mode)
		}
	}
}
