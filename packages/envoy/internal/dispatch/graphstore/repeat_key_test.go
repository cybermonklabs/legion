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

type factWriter struct {
	name   string
	stated Tuple
	states func(Tuple) bool
	write  func(ctx context.Context, conn *pgxpool.Conn, facts []Tuple) error
}

func factWriters() []factWriter {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	writers := []factWriter{{
		name:   "QueueFrameTuple",
		stated: FrameTuple("cd", "ij", at),
		states: func(fact Tuple) bool {
			return fact.FromKind == KindInteraction && fact.Kind == AttributeFrame && fact.ToKind == KindValue
		},
		write: func(ctx context.Context, conn *pgxpool.Conn, facts []Tuple) error {
			var batch pgx.Batch
			for _, fact := range facts {
				if err := QueueFrameTuple(&batch, fact); err != nil {
					return err
				}
			}
			return conn.SendBatch(ctx, &batch).Close()
		},
	}}
	for _, writer := range storeWriters {
		writers = append(writers, factWriter{
			name: writer.name,
			stated: Tuple{
				FromKind: "ab", FromID: "cd", Kind: "ef", ToKind: "gh", ToID: "ij",
				At: at, Who: model.Actor{Kind: "user", ID: "alice"}, Asserted: true,
			},
			states: func(Tuple) bool { return true },
			write: func(ctx context.Context, conn *pgxpool.Conn, facts []Tuple) error {
				return writer.write(ctx, conn, nil, facts)
			},
		})
	}
	return writers
}

func TestARepeatedFactIsStoredOnceBesideEachFactThatDiffersInOneColumn(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("a value longer than a btree key can be. ", 100)
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			for index, writer := range factWriters() {
				event := int64(9400001 + 10*index)
				stated := writer.stated
				stated.SourceEvent = event
				facts := []Tuple{stated}
				for _, change := range []func(*Tuple){
					func(fact *Tuple) { fact.FromKind = "xy" },
					func(fact *Tuple) { fact.FromID = "xy" },
					func(fact *Tuple) { fact.Kind = "xy" },
					func(fact *Tuple) { fact.ToKind = "xy" },
					func(fact *Tuple) { fact.ToID = "xy" },
					func(fact *Tuple) { fact.SourceEvent = event + 1 },
					func(fact *Tuple) { fact.Asserted = false },
					func(fact *Tuple) { fact.ToKind, fact.ToID = KindValue, "a value" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = "gh", "a value" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = KindValue, long+"a" },
					func(fact *Tuple) { fact.ToKind, fact.ToID = KindValue, long+"b" },
				} {
					fact := stated
					change(&fact)
					facts = append(facts, fact)
				}
				facts = append(facts, factsApartInOneBoundary(stated)...)
				facts = slices.DeleteFunc(facts, func(fact Tuple) bool { return !writer.states(fact) })
				for range 2 {
					if err := onOneConnection(ctx, database, func(conn *pgxpool.Conn) error {
						return writer.write(ctx, conn, slices.Concat(facts, facts))
					}); err != nil {
						t.Fatalf("%s of each fact twice: %v", writer.name, err)
					}
				}
				requireFacts(t, writer.name, storedFacts(t, ctx, database, event, event+1), factsOf(facts, 1))
			}
		})
	}
}

func factsApartInOneBoundary(stated Tuple) []Tuple {
	var facts []Tuple
	for _, columns := range []func(*Tuple) (*string, *string){
		func(fact *Tuple) (*string, *string) { return &fact.FromKind, &fact.FromID },
		func(fact *Tuple) (*string, *string) { return &fact.FromID, &fact.Kind },
		func(fact *Tuple) (*string, *string) { return &fact.Kind, &fact.ToKind },
		func(fact *Tuple) (*string, *string) { return &fact.ToKind, &fact.ToID },
	} {
		apart := func(before, after string) {
			fact := stated
			first, second := columns(&fact)
			*first, *second = before, after
			facts = append(facts, fact)
		}
		for _, separator := range []string{"", " ", "|", "/", "\n", "\x1f"} {
			apart("a"+separator+"bc", "d")
			apart("a", "bc"+separator+"d")
		}
		apart("m", strings.Repeat("m", 11))
		apart(strings.Repeat("m", 11), "m")
	}
	return facts
}

func TestAFactOfNoEventIsStoredEachTimeItIsStated(t *testing.T) {
	ctx := context.Background()
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			want := storedFacts(t, ctx, database, NoEvent)
			for _, writer := range factWriters() {
				relation := writer.stated
				relation.SourceEvent, relation.FromID = NoEvent, writer.name
				value := relation
				value.ToKind, value.ToID = KindValue, "a value"
				facts := slices.DeleteFunc([]Tuple{relation, value}, func(fact Tuple) bool { return !writer.states(fact) })
				for range 2 {
					if err := onOneConnection(ctx, database, func(conn *pgxpool.Conn) error {
						return writer.write(ctx, conn, facts)
					}); err != nil {
						t.Fatalf("%s: %v", writer.name, err)
					}
				}
				maps.Copy(want, factsOf(facts, 2))
				requireFacts(t, writer.name+" of each fact twice", storedFacts(t, ctx, database, NoEvent), want)
			}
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

type repeatWriter struct {
	name  string
	write func(ctx context.Context, tx pgx.Tx, event int64) error
}

type repeatRace struct {
	name    string
	before  func(event int64) []Claim
	stores  func(event int64) []Tuple
	writers []repeatWriter
}

func execArms(ctx context.Context, tx pgx.Tx, arms string, params []any, err error) error {
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "with "+arms+"\nselect 1", params...)
	return err
}

func racedRole(event int64) string { return fmt.Sprintf("repeat-role-%d", event) }

func claimBefore(event int64) []Claim {
	return []Claim{heldBy(racedRole(event), "before", event-1)}
}

func racedClaim(event int64) Claim { return heldBy(racedRole(event), "after", event) }

func racedTuples(event int64) (relations, values []Tuple) {
	claim := racedClaim(event)
	relation := Tuple{
		FromKind: "ab", FromID: claim.FromID, Kind: "ef", ToKind: "gh", ToID: "ij",
		At: claim.At, Who: claim.Who, SourceEvent: event, Asserted: true,
	}
	value := relation
	value.ToKind = KindValue
	return []Tuple{relation}, []Tuple{value}
}

func racedTuplesAndClaim(event int64) []Tuple {
	relations, values := racedTuples(event)
	claim := racedClaim(event)
	asserted := Tuple{
		FromKind: claim.FromKind, FromID: claim.FromID, Kind: claim.Kind, ToKind: claim.ToKind, ToID: claim.ToID,
		At: claim.At, Who: claim.Who, SourceEvent: event, Asserted: true,
	}
	retracted := asserted
	retracted.ToID, retracted.Asserted = "before", false
	return slices.Concat(relations, values, []Tuple{retracted, asserted})
}

var armsWriter = repeatWriter{name: "WriteArms", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
	relations, values := racedTuples(event)
	arms, params, err := WriteArms(1, nil, slices.Concat(relations, values), []Claim{racedClaim(event)})
	return execArms(ctx, tx, arms, params, err)
}}

func racedNode(event int64) Node {
	return Node{
		Kind: KindIssue, ID: fmt.Sprintf("RACE-%d", event), Supertag: KindIssue, Visibility: VisibilityProject, State: StateLive, Project: "RACE",
		MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: event,
	}
}

func racedAttributes(event int64) []Tuple {
	node := racedNode(event)
	var tuples []Tuple
	for _, attribute := range [][2]string{{AttributeProject, node.Project}, {AttributeState, node.State}, {AttributeVisibility, node.Visibility}} {
		tuples = append(tuples, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: attribute[0], ToKind: KindValue, ToID: attribute[1],
			At: node.MadeAt, Who: node.MadeBy, SourceEvent: event, Asserted: true,
		})
	}
	return tuples
}

func racedFrames(event int64) []Tuple {
	frame := FrameTuple(racedRole(event), "a frame", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	frame.SourceEvent = event
	return []Tuple{frame}
}

var repeatRaces = []repeatRace{
	{
		name: "the relation, value and claim arms", before: claimBefore, stores: racedTuplesAndClaim,
		writers: []repeatWriter{armsWriter, {name: "WriteArmsWhere", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
			relations, values := racedTuples(event)
			arms, params, err := WriteArmsWhere(1, nil, values, []Claim{racedClaim(event)}, ConditionalTuples{Where: "true", Tuples: relations})
			return execArms(ctx, tx, arms, params, err)
		}}},
	},
	{
		name: "the arm of a node's attributes", stores: racedAttributes,
		writers: []repeatWriter{
			{name: "WriteArms of the node", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
				arms, params, err := WriteArms(1, []Node{racedNode(event)}, nil, nil)
				return execArms(ctx, tx, arms, params, err)
			}},
			{name: "WriteArms of its attributes", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
				arms, params, err := WriteArms(1, nil, racedAttributes(event), nil)
				return execArms(ctx, tx, arms, params, err)
			}},
		},
	},
	{
		name: "QueueFrameTuple", stores: racedFrames,
		writers: slices.Repeat([]repeatWriter{{name: "QueueFrameTuple", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
			var batch pgx.Batch
			for _, frame := range racedFrames(event) {
				if err := QueueFrameTuple(&batch, frame); err != nil {
					return err
				}
			}
			return tx.SendBatch(ctx, &batch).Close()
		}}}, 2),
	},
	{
		name: "Write", stores: racedTuplesAndClaim,
		writers: slices.Repeat([]repeatWriter{{name: "Write", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
			return Write(ctx, tx, nil, racedTuplesAndClaim(event))
		}}}, 2),
	},
}

func (r repeatRace) begin(t *testing.T, ctx context.Context, database *store.Store, event int64) {
	t.Helper()
	if r.before == nil {
		return
	}
	arms, params, err := WriteArms(1, nil, nil, r.before(event))
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return execArms(ctx, tx, arms, params, err) }); err != nil {
		t.Fatalf("%s: write the claim before event %d: %v", r.name, event, err)
	}
}

func startRepeat(t *testing.T, ctx context.Context, database *store.Store, writer repeatWriter, event int64, start <-chan struct{}) (*pgxpool.Conn, chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", writer.name, err)
	}
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		<-start
		done <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return writer.write(ctx, tx, event) })
	}()
	return conn, done
}

func requireRepeatsStoredOnce(t *testing.T, ctx context.Context, database *store.Store, event int64, rounds int, race repeatRace) {
	t.Helper()
	const sessions = 8
	for range rounds {
		event += 2
		race.begin(t, ctx, database, event)
		start := make(chan struct{})
		done := make([]chan error, sessions)
		for index := range done {
			_, done[index] = startRepeat(t, ctx, database, race.writers[index%2], event, start)
		}
		close(start)
		for index, ended := range done {
			requireCommitted(t, ended, race.writers[index%2].name+" beside the other sessions")
		}
		requireFacts(t, race.name, storedFacts(t, ctx, database, event), factsOf(race.stores(event), 1))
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
		for index, first := range race.writers {
			second := race.writers[1-index]
			what := fmt.Sprintf("%s behind %s, which %s", second.name, first.name, end.name)
			event += 2
			race.begin(t, ctx, database, event)
			holder, _ := beginHolder(t, ctx, database)
			if err := first.write(ctx, holder, event); err != nil {
				t.Fatalf("%s: write the facts first: %v", what, err)
			}
			conn, done := startRepeat(t, ctx, database, second, event, started)
			requireQueued(t, holder, conn, done, what)
			if err := end.end(holder); err != nil {
				t.Fatalf("%s: end the first session: %v", what, err)
			}
			requireCommitted(t, done, what)
			requireFacts(t, what, storedFacts(t, ctx, database, event), factsOf(race.stores(event), 1))
		}
	}
}

const racedRounds = 20

func TestSessionsThatStateOneFactAtOnceStoreItOnce(t *testing.T) {
	ctx := context.Background()
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			for index, race := range repeatRaces {
				requireRepeatsStoredOnce(t, ctx, database, int64(9600000+100000*index), racedRounds, race)
			}
		})
	}
}

func raceWithTheOlderServer(t *testing.T) repeatRace {
	t.Helper()
	statement, err := os.ReadFile("testdata/write_arms_62_8_0.sql")
	if err != nil {
		t.Fatalf("read the statement a server of 62.8.0 sends: %v", err)
	}
	return repeatRace{
		name: "a server of 62.8.0 and one of this build", before: claimBefore, stores: racedTuplesAndClaim,
		writers: []repeatWriter{armsWriter, {name: "WriteArms of 62.8.0", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
			relations, values := racedTuples(event)
			_, params, err := WriteArms(1, nil, slices.Concat(relations, values), []Claim{racedClaim(event)})
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, string(statement), params...)
			return err
		}}},
	}
}

func TestAServerOf62_8_0AndOneOfThisBuildStoreOneFactOnce(t *testing.T) {
	ctx := context.Background()
	requireRepeatsStoredOnce(t, ctx, columnGuards.open(t, ctx), 9800000, racedRounds, raceWithTheOlderServer(t))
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
			keys := []string{"(from_kind = ", "(from_id = ", "(kind = ", "(to_kind = ", "(to_id = ", "(source_event = ", "(asserted = "}
			if node.Index == RepeatIndex {
				keys = []string{"(source_event = ", "::uuid = "}
			}
			keyed := !slices.ContainsFunc(keys, func(key string) bool { return !strings.Contains(node.IndexCond, key) })
			if !slices.Contains(indexes, node.Index) || !keyed || node.RowsRemovedByFilter > 0 {
				t.Errorf("under %s the claim arms look for a stored repeat by %s under %q and drop %.0f rows of each read, want one row's probe through one of %v:\n%s",
					mode, node, node.IndexCond, node.RowsRemovedByFilter, indexes, explaintest.ExplainAfter(t, ctx, database.Pool, before, statement, mode, "text"))
			}
		}
		if probes == 0 {
			t.Errorf("under %s the claim arms' plan reads no stored repeat", mode)
		}
	}
}
