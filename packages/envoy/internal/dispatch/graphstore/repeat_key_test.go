package graphstore

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

type repeatGuard struct {
	name    string
	stand   []string
	indexes []string
}

const (
	onceIndex      = "graph_tuples_once"
	valueOnceIndex = "graph_tuples_value_once"
	repeatIndex    = "graph_tuples_repeat_key"
)

var columnGuards = repeatGuard{
	name:  "the two column indexes alone",
	stand: []string{onceIndex, valueOnceIndex}, indexes: []string{onceIndex},
}

var repeatGuards = []repeatGuard{
	columnGuards,
	{
		name:  "the hash index beside the two column indexes",
		stand: []string{onceIndex, valueOnceIndex, repeatIndex}, indexes: []string{onceIndex, repeatIndex},
	},
	{
		name:  "the hash index alone",
		stand: []string{repeatIndex}, indexes: []string{repeatIndex},
	},
}

func (g repeatGuard) open(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	buildRepeatIndex, err := os.ReadFile("../store/migrations/20261231003000_graph_tuples_repeat_key.up.sql")
	if err != nil {
		t.Fatalf("read the build of %s: %v", repeatIndex, err)
	}
	statements := []string{
		`create unique index if not exists graph_tuples_once on graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event, asserted)
			where to_kind <> 'value' and source_event <> 0`,
		`create unique index if not exists graph_tuples_value_once on graph_tuples (from_kind, from_id, kind, md5(to_id), source_event, asserted)
			where to_kind = 'value' and source_event <> 0`,
		string(buildRepeatIndex),
	}
	for _, index := range []string{onceIndex, valueOnceIndex, repeatIndex} {
		if !slices.Contains(g.stand, index) {
			statements = append(statements, "drop index "+index)
		}
	}
	for _, statement := range statements {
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
		FromKind: tuple.FromKind, FromID: tuple.FromID, Kind: tuple.Name(), ToKind: tuple.ToKind, ToID: tuple.ToID,
		SourceEvent: tuple.SourceEvent, Asserted: tuple.Asserted,
	}
}

func (f statedFact) tuple(stated Tuple) Tuple {
	stated.FromKind, stated.FromID, stated.ToKind, stated.ToID = f.FromKind, f.FromID, f.ToKind, f.ToID
	stated.SourceEvent, stated.Asserted = f.SourceEvent, f.Asserted
	return named(f.Kind, stated)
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

var repeatedBy = model.Actor{Kind: "user", ID: "repeats"}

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
			return fact.FromKind == KindInteraction && fact.Name() == AttributeFrame && fact.ToKind == KindValue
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
			stated: named("invented_ef", Tuple{
				FromKind: "invented_ab", FromID: "cd", ToKind: "invented_gh", ToID: "ij",
				At: at, Who: model.Actor{Kind: "user", ID: "alice"}, Asserted: true,
			}),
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
				for _, change := range []func(*statedFact){
					func(fact *statedFact) { fact.FromKind = "invented_xy" },
					func(fact *statedFact) { fact.FromID = "xy" },
					func(fact *statedFact) { fact.Kind = "invented_xy" },
					func(fact *statedFact) { fact.ToKind = "invented_xy" },
					func(fact *statedFact) { fact.ToID = "xy" },
					func(fact *statedFact) { fact.SourceEvent = event + 1 },
					func(fact *statedFact) { fact.Asserted = false },
					func(fact *statedFact) { fact.ToKind, fact.ToID = KindValue, "a value" },
					func(fact *statedFact) { fact.ToKind, fact.ToID = "invented_gh", "a value" },
					func(fact *statedFact) { fact.ToKind, fact.ToID = KindValue, long+"a" },
					func(fact *statedFact) { fact.ToKind, fact.ToID = KindValue, long+"b" },
				} {
					fact := factOf(stated)
					change(&fact)
					facts = append(facts, fact.tuple(stated))
				}
				facts = append(facts, factsApartInOneBoundary(stated)...)
				facts = slices.DeleteFunc(facts, func(fact Tuple) bool { return !writer.states(fact) })
				repeats := slices.Clone(facts)
				for index := range repeats {
					repeats[index].Who, repeats[index].At = repeatedBy, stated.At.Add(time.Hour)
				}
				for range 2 {
					if err := onOneConnection(ctx, database, func(conn *pgxpool.Conn) error {
						return writer.write(ctx, conn, slices.Concat(facts, repeats))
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
	for _, columns := range []func(*statedFact) (*string, *string){
		func(fact *statedFact) (*string, *string) { return &fact.FromKind, &fact.FromID },
		func(fact *statedFact) (*string, *string) { return &fact.FromID, &fact.Kind },
		func(fact *statedFact) (*string, *string) { return &fact.Kind, &fact.ToKind },
		func(fact *statedFact) (*string, *string) { return &fact.ToKind, &fact.ToID },
	} {
		apart := func(before, after string) {
			fact := factOf(stated)
			first, second := columns(&fact)
			*first, *second = before, after
			facts = append(facts, fact.tuple(stated))
		}
		for _, separator := range []string{"", " ", "|", "/", "\n", "\x1f"} {
			apart("invented_a"+separator+"invented_bc", "invented_d")
			apart("invented_a", "invented_bc"+separator+"invented_d")
		}
		const word = "invented_mm"
		apart(word, strings.Repeat(word, 101))
		apart(strings.Repeat(word, 101), word)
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
				value = named(relation.Name(), value)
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
		FromKind: KindRole, FromID: role, Kind: LinkHeldBy, ToKind: KindSession, ToID: session,
		At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Who: model.Actor{Kind: "system", ID: "dispatch-outbox"}, SourceEvent: event,
	}
}

func TestAClaimWithOneRepeatedStepWritesNoneOfItsStepsAndLeavesTheOthersAlone(t *testing.T) {
	ctx := context.Background()
	const role = "repeat-role"
	const first, second, third, last = int64(9500001), int64(9500002), int64(9500003), int64(9500004)
	step := func(role, session string, event int64, asserted bool) Tuple {
		return Tuple{FromKind: KindRole, FromID: role, Kind: LinkHeldBy, ToKind: KindSession, ToID: session, SourceEvent: event, Asserted: asserted}
	}
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			var want []Tuple
			for index, row := range []struct {
				name   string
				claim  Claim
				writes []Tuple
			}{
				{"the first claim", heldBy(role, "a", first), []Tuple{step(role, "a", first, true)}},
				{"a claim that moves the role", heldBy(role, "b", second), []Tuple{step(role, "a", second, false), step(role, "b", second, true)}},
				{"a claim that moves it on", heldBy(role, "c", third), []Tuple{step(role, "b", third, false), step(role, "c", third, true)}},
				{"the second claim again, whose assertion is stored", heldBy(role, "b", second), nil},
				{"a claim that moves it back", heldBy(role, "b", last), []Tuple{step(role, "c", last, false), step(role, "b", last, true)}},
				{"another claim of the third event, whose retraction is stored", heldBy(role, "d", third), nil},
			} {
				if row.writes == nil {
					row.claim.Who = repeatedBy
				}
				other := fmt.Sprintf("other-role-%d", index)
				sql, params, err := armsStatement(WriteArms(1, nil, nil, []Claim{heldBy(other, "a", first), row.claim, heldBy(other, "b", second)}))
				if err != nil {
					t.Fatalf("build %s: %v", row.name, err)
				}
				if _, err := database.Pool.Exec(ctx, sql, params...); err != nil {
					t.Fatalf("write %s: %v", row.name, err)
				}
				want = append(want, step(other, "a", first, true), step(other, "b", second, true))
				want = append(want, row.writes...)
				requireFacts(t, row.name, storedFacts(t, ctx, database, first, second, third, last), factsOf(want, 1))
			}
		})
	}
}

type repeatWriter struct {
	name     string
	recorded string
	build    func(event int64) (string, []any, error)
	sent     func(event int64) ([]any, error)
	write    func(ctx context.Context, tx pgx.Tx, event int64) error
}

func sends(name, recorded string, build func(event int64) (string, []any, error)) repeatWriter {
	return repeatWriter{name: name, recorded: recorded, build: build, write: func(ctx context.Context, tx pgx.Tx, event int64) error {
		sql, params, err := build(event)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, sql, params...)
		return err
	}}
}

func (w repeatWriter) recordedWith(params func(event int64) ([]any, error)) repeatWriter {
	w.sent = params
	return w
}

func (w repeatWriter) of62_8_0(t *testing.T) repeatWriter {
	t.Helper()
	sent, err := os.ReadFile("testdata/sent_by_62_8_0/" + w.recorded)
	if err != nil {
		t.Fatalf("read the statement a server of 62.8.0 sends: %v", err)
	}
	return sends(w.name+" of 62.8.0", "", func(event int64) (string, []any, error) {
		if w.sent != nil {
			params, err := w.sent(event)
			return string(sent), params, err
		}
		_, params, err := w.build(event)
		return string(sent), params, err
	})
}

type repeatRace struct {
	before  func(event int64) (string, []any, error)
	stores  func(event int64) []Tuple
	writers []repeatWriter
}

func armsStatement(arms string, params []any, err error) (string, []any, error) {
	return "with " + arms + "\nselect 1", params, err
}

func racedRole(event int64) string { return fmt.Sprintf("repeat-role-%d", event) }

func racedClaim(event int64) Claim { return heldBy(racedRole(event), "after", event) }

func racedTuples(event int64) (relation, conditional, value Tuple) {
	claim := racedClaim(event)
	relation = named("invented_ef", Tuple{
		FromKind: "invented_ab", FromID: claim.FromID, ToKind: "invented_gh", ToID: "ij",
		At: claim.At, Who: claim.Who, SourceEvent: event, Asserted: true,
	})
	value = relation
	value.ToKind = KindValue
	return relation, named("invented_conditional", relation), named("invented_ef", value)
}

func racedTuplesAndClaim(event int64) []Tuple {
	relation, conditional, value := racedTuples(event)
	claim := racedClaim(event)
	asserted := Tuple{
		FromKind: claim.FromKind, FromID: claim.FromID, Kind: claim.Kind, ToKind: claim.ToKind, ToID: claim.ToID,
		At: claim.At, Who: claim.Who, SourceEvent: event, Asserted: true,
	}
	retracted := asserted
	retracted.ToID, retracted.Asserted = "before", false
	return []Tuple{relation, conditional, value, retracted, asserted}
}

func racedNode(event int64) Node {
	return Node{
		Type: TypeIssue, ID: fmt.Sprintf("RACE-%d", event), Visibility: VisibilityProject, State: StateLive, Project: "RACE",
		MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: event,
	}
}

func racedAttributes(event int64) []Tuple {
	node := racedNode(event)
	var tuples []Tuple
	for _, attribute := range [][2]string{{AttributeProject, node.Project}, {AttributeState, node.State}, {AttributeVisibility, node.Visibility}} {
		tuples = append(tuples, Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: attribute[0], ToKind: KindValue, ToID: attribute[1],
			At: node.MadeAt, Who: node.MadeBy, SourceEvent: event, Asserted: true,
		})
	}
	return tuples
}

func racedFrame(event int64) Tuple {
	frame := FrameTuple(racedRole(event), "a frame", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	frame.SourceEvent = event
	return frame
}

var (
	racedArms = sends("the relation, value and claim arms", "arms.sql", func(event int64) (string, []any, error) {
		relation, conditional, value := racedTuples(event)
		return armsStatement(WriteArms(1, nil, []Tuple{relation, conditional, value}, []Claim{racedClaim(event)}))
	}).recordedWith(racedParamsOfFourArms)
	racedNodeArm = sends("the arm of a node", "node.sql", func(event int64) (string, []any, error) {
		return armsStatement(WriteArms(1, []Node{racedNode(event)}, nil, nil))
	})
	racedAttributeArm = sends("the arm of its attributes' values", "values.sql", func(event int64) (string, []any, error) {
		return armsStatement(WriteArms(1, nil, racedAttributes(event), nil))
	})
	racedFrameAppend = sends("QueueFrameTuple", "frame.sql", func(event int64) (string, []any, error) {
		var batch pgx.Batch
		if err := QueueFrameTuple(&batch, racedFrame(event)); err != nil {
			return "", nil, err
		}
		return batch.QueuedQueries[0].SQL, batch.QueuedQueries[0].Arguments, nil
	})
	racedWrite = repeatWriter{name: "Write", write: func(ctx context.Context, tx pgx.Tx, event int64) error {
		return Write(ctx, tx, nil, racedTuplesAndClaim(event))
	}}
)

func racedParamsOfFourArms(event int64) ([]any, error) {
	relation, conditional, value := racedTuples(event)
	var params []any
	for _, arm := range []struct {
		tuples []Tuple
		claims []Claim
	}{
		{tuples: []Tuple{relation}}, {tuples: []Tuple{conditional}}, {tuples: []Tuple{value}}, {claims: []Claim{racedClaim(event)}},
	} {
		_, args, err := WriteArms(1, nil, arm.tuples, arm.claims)
		if err != nil {
			return nil, err
		}
		params = append(params, args...)
	}
	return params, nil
}

func claimBefore(event int64) (string, []any, error) {
	return armsStatement(WriteArms(1, nil, nil, []Claim{heldBy(racedRole(event), "before", event-1)}))
}

func storesFrame(event int64) []Tuple { return []Tuple{racedFrame(event)} }

var repeatRaces = []repeatRace{
	{before: claimBefore, stores: racedTuplesAndClaim, writers: []repeatWriter{racedArms}},
	{stores: racedAttributes, writers: []repeatWriter{racedNodeArm, racedAttributeArm}},
	{stores: storesFrame, writers: []repeatWriter{racedFrameAppend}},
	{stores: racedTuplesAndClaim, writers: []repeatWriter{racedWrite}},
}

func (r repeatRace) begin(t *testing.T, ctx context.Context, database *store.Store, event int64) {
	t.Helper()
	if r.before == nil {
		return
	}
	sql, params, err := r.before(event)
	if err == nil {
		_, err = database.Pool.Exec(ctx, sql, params...)
	}
	if err != nil {
		t.Fatalf("write the claim before event %d: %v", event, err)
	}
}

func repeatSessions(t *testing.T, ctx context.Context, database *store.Store, count int) []*pgxpool.Conn {
	t.Helper()
	conns := make([]*pgxpool.Conn, 0, count)
	for range count {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			for _, held := range conns {
				held.Release()
			}
			t.Fatalf("acquire connection %d of %d: %v", len(conns)+1, count, err)
		}
		conns = append(conns, conn)
	}
	return conns
}

func startRepeat(ctx context.Context, conn *pgxpool.Conn, writer repeatWriter, event int64, start <-chan struct{}) chan error {
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		<-start
		done <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return writer.write(ctx, tx, event) })
	}()
	return done
}

func (r repeatRace) runTogether(t *testing.T, ctx context.Context, database *store.Store, event int64) error {
	t.Helper()
	r.begin(t, ctx, database, event)
	start := make(chan struct{})
	var done []chan error
	for index, conn := range repeatSessions(t, ctx, database, 8) {
		done = append(done, startRepeat(ctx, conn, r.writers[index%len(r.writers)], event, start))
	}
	close(start)
	var failed error
	for index, ended := range done {
		name := r.writers[index%len(r.writers)].name
		if err := testwait.Receive(t, name+" beside the other sessions", ended); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	return failed
}

func (r repeatRace) requireStoredOnce(t *testing.T, ctx context.Context, database *store.Store, event int64) {
	t.Helper()
	const rounds = 20
	for range rounds {
		event += 2
		if err := r.runTogether(t, ctx, database, event); err != nil {
			t.Fatalf("eight sessions at once: %v", err)
		}
		requireFacts(t, r.writers[0].name+" in eight sessions at once", storedFacts(t, ctx, database, event), factsOf(r.stores(event), 1))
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
		for first := range r.writers {
			for second := range r.writers {
				if first == second && len(r.writers) > 1 {
					continue
				}
				what := fmt.Sprintf("%s behind %s, which %s", r.writers[second].name, r.writers[first].name, end.name)
				event += 2
				r.begin(t, ctx, database, event)
				holder, _ := beginHolder(t, ctx, database)
				if err := r.writers[first].write(ctx, holder, event); err != nil {
					t.Fatalf("%s: write the facts first: %v", what, err)
				}
				conn := repeatSessions(t, ctx, database, 1)[0]
				done := startRepeat(ctx, conn, r.writers[second], event, started)
				requireQueued(t, holder, conn, done, what)
				if err := end.end(holder); err != nil {
					t.Fatalf("%s: end the first session: %v", what, err)
				}
				requireCommitted(t, done, what)
				requireFacts(t, what, storedFacts(t, ctx, database, event), factsOf(r.stores(event), 1))
			}
		}
	}
}

func TestSessionsThatStateOneFactAtOnceStoreItOnce(t *testing.T) {
	ctx := context.Background()
	for _, guard := range repeatGuards {
		t.Run(guard.name, func(t *testing.T) {
			database := guard.open(t, ctx)
			for index, race := range repeatRaces {
				race.requireStoredOnce(t, ctx, database, int64(9600000+100000*index))
			}
		})
	}
}

func TestAServerOf62_8_0AndOneOfThisBuildStoreOneFactOnce(t *testing.T) {
	ctx := context.Background()
	database := columnGuards.open(t, ctx)
	for index, race := range repeatRaces {
		var recorded []repeatWriter
		for _, writer := range race.writers {
			if writer.recorded != "" {
				recorded = append(recorded, writer.of62_8_0(t))
			}
		}
		if recorded == nil {
			continue
		}
		race.writers = slices.Concat(race.writers, recorded)
		race.requireStoredOnce(t, ctx, database, int64(9600000+100000*index))
	}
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
			if node.Index == repeatIndex {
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
