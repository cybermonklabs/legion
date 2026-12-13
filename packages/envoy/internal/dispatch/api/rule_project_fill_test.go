package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The copied-project fill and the switch that turns copies on and off: each subtest runs on a
// database of its own (storetest.OpenCopiesOff where copies start off, storetest.Open where they
// start acting), driving passes directly with storetest.AgeRuleProjectMark before each pass that
// needs to start. Where a fixture writes a stale or empty copy while P4 triggers are active, it
// disables only a_rule_project_copy for that fixture write and enables it again immediately.

// ruleProjectFillTestCommit is the commit each test's fill names on its lines.
const ruleProjectFillTestCommit = "rule-project-fill-test"

// ruleProjectFillWorld is one test's database, its fill's log and the fill's settings.
type ruleProjectFillWorld struct {
	t        *testing.T
	database *store.Store
	logs     *logtest.Buffer
}

func newRuleProjectFillWorld(t *testing.T, database *store.Store) *ruleProjectFillWorld {
	t.Helper()
	return &ruleProjectFillWorld{t: t, database: database, logs: &logtest.Buffer{}}
}

// fill is the test's settings of the fill: its commit, its batch, a fast poll and its own log.
func (w *ruleProjectFillWorld) fill(batch int) store.RuleProjectFill {
	return store.RuleProjectFill{Commit: ruleProjectFillTestCommit, Batch: batch, Poll: 10 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(w.logs, nil))}
}

func (w *ruleProjectFillWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

// text reads one nullable text, "" for null.
func (w *ruleProjectFillWorld) text(sql string, args ...any) string {
	w.t.Helper()
	var value *string
	if err := w.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
	if value == nil {
		return ""
	}
	return *value
}

func (w *ruleProjectFillWorld) number(sql string, args ...any) int64 {
	w.t.Helper()
	var value int64
	if err := w.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (w *ruleProjectFillWorld) project(key string) {
	w.t.Helper()
	w.exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'owner@example.com')`, key)
}

func (w *ruleProjectFillWorld) issue(key, project string, number int) {
	w.t.Helper()
	w.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, $1, '{}', $4)`,
		key, project, number, fmt.Sprintf("a%04d", number))
}

func (w *ruleProjectFillWorld) age() {
	w.t.Helper()
	if err := storetest.AgeRuleProjectMark(context.Background(), w.database); err != nil {
		w.t.Fatal(err)
	}
}

func (w *ruleProjectFillWorld) state() store.RuleProjectFillState {
	w.t.Helper()
	st, err := w.database.RuleProjectFillState(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return st
}

// register writes a server_processes row of instance at rule_project_writer writer, whose
// heartbeat is ago before now: 0 for a build before the copies, whose insert is an arrival, and 1
// (processes.RuleProjectWriter) for this build's.
func (w *ruleProjectFillWorld) register(instance string, writer int, ago time.Duration) {
	w.t.Helper()
	w.exec(`insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer)
		values ($1::uuid, '{}', now() - make_interval(secs => $2), 1, $3)`, instance, ago.Seconds(), writer)
}

// lines counts the fill's log lines of msg.
func (w *ruleProjectFillWorld) lines(msg string) int {
	return strings.Count(w.logs.String(), `msg="`+msg+`"`)
}

// run runs a pass of the fill to its end, failing the test on its error.
func (w *ruleProjectFillWorld) run(fill store.RuleProjectFill) {
	w.t.Helper()
	if _, err := fill.Run(context.Background(), w.database); err != nil {
		w.t.Fatalf("run the rule project fill: %v\n%s", err, w.logs.String())
	}
}

// requireActing fails the test unless writing and reading are both on.
func (w *ruleProjectFillWorld) requireActing(what string) {
	w.t.Helper()
	if st := w.state(); !st.Writing || !st.Reading {
		w.t.Fatalf("%s: writing %t, reading %t, want both on\n%s", what, st.Writing, st.Reading, w.logs.String())
	}
}

// advisoryWaiter answers whether a backend of the database waits for an advisory lock, as an
// arrival waits for R1's gate.
func (w *ruleProjectFillWorld) advisoryWaiter() bool {
	return w.number(`select count(*) from pg_locks l join pg_database d on d.oid = l.database
		where l.locktype = 'advisory' and not l.granted and d.datname = current_database()`) > 0
}

// awaitAdvisoryWaiter waits until a backend of the database waits for an advisory lock.
func (w *ruleProjectFillWorld) awaitAdvisoryWaiter(what string) {
	w.t.Helper()
	testwait.Until(w.t, what, func() (bool, bool) {
		waiting := w.advisoryWaiter()
		return waiting, waiting
	})
}

// ruleProjectFillRefs writes eight refs from one document end that no document holds, whose copy
// is rightly empty, to the issues PX-1 to PX-5 of project PX and to three issue keys no issue holds,
// whose copies are rightly empty too.
func ruleProjectFillRefs(w *ruleProjectFillWorld) (from string, targets []string) {
	w.t.Helper()
	w.project("PX")
	for number := 1; number <= 5; number++ {
		w.issue(fmt.Sprintf("PX-%d", number), "PX", number)
	}
	from = "00000000-0000-4000-8000-00000000000a"
	targets = []string{"PX-1", "PX-2", "PX-3", "PX-4", "PX-5", "Q-7", "Q-8", "Q-9"}
	for _, target := range targets {
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`, from, target)
	}
	return from, targets
}

// requireRefsCopies fails the test unless each ref of ruleProjectFillRefs holds its lookup's
// answer: P for a P issue, empty for an issue no row holds, and an empty from copy.
func requireRefsCopies(w *ruleProjectFillWorld, from string, targets []string) {
	w.t.Helper()
	for _, target := range targets {
		want := ""
		if strings.HasPrefix(target, "PX-") {
			want = "PX"
		}
		got := w.text(`select coalesce(from_rule_project, '') || '|' || coalesce(to_rule_project, '')
			from refs where from_id = $1 and to_id = $2`, from, target)
		if got != "|"+want {
			w.t.Errorf("the ref to %s holds copies %q (from|to), want an empty from copy and the to copy %q", target, got, want)
		}
	}
}

// TestTheFillSetsEachOldRowAndKeepsEachAnswer (c-row-project, R1 and R4): the fill sets each row
// that existed before the copies, and the switch keeps the copies off while a build without them
// may serve. These are the subtests whose subject is the fill or the switch (plan section 12's
// lists); the drive world's rows and readers are T6's.
func TestTheFillSetsEachOldRowAndKeepsEachAnswer(t *testing.T) {
	t.Parallel()
	t.Run("deletion_marks_fill_and_repair_without_changing_visibility", testDeletionMarkFill)

	t.Run("the_cursor_follows_rows_examined", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		from, _ := ruleProjectFillRefs(w)
		w.age()
		type place struct {
			key               string
			examined, written int64
		}
		var places []place
		fill := w.fill(3)
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched && table == "refs" {
				var p place
				if err := w.database.Pool.QueryRow(ctx, `select coalesce(cursor -> 'key' ->> 3, ''), examined, written
					from rule_project_fill where table_name = 'refs'`).Scan(&p.key, &p.examined, &p.written); err != nil {
					return err
				}
				places = append(places, p)
			}
			return nil
		}
		w.run(fill)
		// Three batches of three rows in (from_kind, from_id, to_kind, to_id) order, each boundary
		// inside the group of refs from one end, the second ending at a ref whose copy is rightly
		// empty and the third examining two refs and writing none, then the batch that finds no
		// row and ends the walk.
		want := []place{{"PX-3", 3, 3}, {"Q-7", 6, 5}, {"Q-9", 8, 5}, {"Q-9", 8, 5}}
		if fmt.Sprint(places) != fmt.Sprint(want) {
			t.Fatalf("refs' place after each batch (cursor's last key column, examined, written) was %v, want %v: the cursor moves to the last row a batch examined, not the last it wrote", places, want)
		}
		requireRefsCopies(w, from, []string{"PX-1", "PX-2", "PX-3", "PX-4", "PX-5", "Q-7", "Q-8", "Q-9"})
		w.requireActing("after the pass")
	})

	t.Run("an_interrupted_fill_resumes", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		from, targets := ruleProjectFillRefs(w)
		w.age()
		interrupted := errors.New("the test stops the pass, as a process that ends between two batches stops it")
		batches := 0
		fill := w.fill(3)
		fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched && table == "refs" {
				if batches++; batches == 2 {
					return interrupted
				}
			}
			return nil
		}
		if _, err := fill.Run(context.Background(), w.database); !errors.Is(err, interrupted) {
			t.Fatalf("the interrupted pass answered %v, want the interruption", err)
		}
		generation := w.state().Generation
		if st := w.state(); !st.Writing || st.Reading {
			t.Fatalf("after the interruption writing is %t and reading %t, want writing on and reading off", st.Writing, st.Reading)
		}
		if examined := w.number(`select examined from rule_project_fill where table_name = 'refs' and done_at is null`); examined != 6 {
			t.Fatalf("the interrupted walk of refs recorded %d rows examined, want the two committed batches' 6", examined)
		}
		w.run(w.fill(3))
		if examined := w.number(`select examined from rule_project_fill where table_name = 'refs'`); examined != int64(len(targets)) {
			t.Errorf("refs' walk examined %d rows over the two passes, want %d: the second pass resumes at the cursor rather than walking again", examined, len(targets))
		}
		if turned := w.lines("dispatch: the rule project fill turned writing on"); turned != 1 {
			t.Errorf("writing was turned on %d times, want once: the resumed pass is the interrupted one", turned)
		}
		if st := w.state(); st.Generation != generation || st.PassGeneration == nil || *st.PassGeneration != generation {
			t.Errorf("the resumed pass recorded generation %v of the mark's %d, want the interrupted pass's %d", st.PassGeneration, st.Generation, generation)
		}
		requireRefsCopies(w, from, targets)
		w.requireActing("after the resumed pass")
	})

	t.Run("the_fill_waits_while_an_earlier_writer_lives", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.age()
		earlier := "00000000-0000-4000-8000-0000000000e1"
		w.register(earlier, 0, 0)
		if _, err := w.fill(7).Run(context.Background(), w.database); !errors.Is(err, store.ErrRuleProjectFleetNotOneBuild) {
			t.Fatalf("with a live process of an earlier build the pass answered %v, want ErrRuleProjectFleetNotOneBuild", err)
		}
		if st := w.state(); st.Writing || st.Reading {
			t.Fatalf("the pass turned the copies on while an earlier build lives: writing %t, reading %t", st.Writing, st.Reading)
		}
		w.exec(`delete from server_processes where instance = $1::uuid`, earlier)
		if _, err := w.fill(7).Run(context.Background(), w.database); !errors.Is(err, store.ErrRuleProjectFleetNotOneBuild) {
			t.Fatalf("with the earlier build's registration younger than store.OwnerLockMarkWindow the pass answered %v, want ErrRuleProjectFleetNotOneBuild", err)
		}
		if w.lines("dispatch: the rule project fill waits for the fleet to be one build") == 0 {
			t.Error("the fill wrote no line saying it waits for the fleet to be one build")
		}
		generation := w.state().Generation
		w.age()
		w.run(w.fill(7))
		w.requireActing("once the mark is older than its window")
		if st := w.state(); st.PassGeneration == nil || *st.PassGeneration != generation {
			t.Errorf("the pass recorded generation %v, want the arrival's %d", st.PassGeneration, generation)
		}
	})

	t.Run("a_late_earlier_build_repeats_the_walk", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.project("AX")
		w.project("BX")
		w.issue("AX-1", "AX", 1)
		w.exec(`insert into user_issue_state (login, issue_key) values ('reader@example.com', 'AX-1')`)
		w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('issue', 'AX-1', 'issue', 'public', 'live', now(), '{}', 0)`)
		w.exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', 'AX-1', 'mentions', 'value', 'x', now(), '{}', 0)`)
		w.age()
		earlier := "00000000-0000-4000-8000-0000000000e2"
		fill := w.fill(7)
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, _ string) error {
			if step != store.RuleProjectFillWalked {
				return nil
			}
			// The walk is over and the end is still to come: an earlier build arrives, fills a graph
			// node's project with its own node fill (graphstore's FillScopes statement, which repairs
			// no tuple) and moves a source to another project, and deregisters.
			for _, statement := range []string{
				`insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer) values ('` + earlier + `'::uuid, '{}', now(), 1, 0)`,
				`update graph_nodes set project_key = 'AX' where kind = 'issue' and id = 'AX-1' and project_key is null`,
				`update issues set project_key = 'BX' where key = 'AX-1'`,
				`delete from server_processes where instance = '` + earlier + `'::uuid`,
			} {
				if _, err := w.database.Pool.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return nil
		}
		if _, err := fill.Run(context.Background(), w.database); !errors.Is(err, store.ErrRuleProjectFleetNotOneBuild) {
			t.Fatalf("the pass the earlier build overtook answered %v, want ErrRuleProjectFleetNotOneBuild while its arrival's mark is young\n%s", err, w.logs.String())
		}
		if w.lines("dispatch: the rule project fill finished") != 0 {
			t.Fatalf("the overtaken pass wrote its end line:\n%s", w.logs.String())
		}
		if st := w.state(); st.Writing || st.Reading {
			t.Fatalf("after the arrival writing is %t and reading %t, want both off", st.Writing, st.Reading)
		}
		if stale := w.text(`select rule_project from user_issue_state where issue_key = 'AX-1'`); stale != "AX" {
			t.Fatalf("the child of the moved issue holds %q before the second pass, want the stale A the first pass set", stale)
		}
		readingBeforeSet := true
		w.age()
		again := w.fill(7)
		again.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched && (table == "user_issue_state" || table == "graph_tuples") {
				var reading bool
				if err := w.database.Pool.QueryRow(ctx, `select reading from rule_project_reading`).Scan(&reading); err != nil {
					return err
				}
				readingBeforeSet = readingBeforeSet && !reading
			}
			return nil
		}
		w.run(again)
		if !readingBeforeSet {
			t.Error("reading was on while the second pass still set the stale copies")
		}
		if child := w.text(`select rule_project from user_issue_state where issue_key = 'AX-1'`); child != "BX" {
			t.Errorf("the moved issue's child holds %q after the second full pass, want B", child)
		}
		if tuple := w.text(`select from_rule_project from graph_tuples where from_id = 'AX-1'`); tuple != "AX" {
			t.Errorf("the tuple of the node the earlier build filled holds %q after the second full pass, want A", tuple)
		}
		if turned := w.lines("dispatch: the rule project fill turned writing on"); turned != 2 {
			t.Errorf("writing was turned on %d times, want twice: the second pass is a full pass of its own", turned)
		}
		w.requireActing("after the second pass")

		// An arrival transaction that spans the start's read, holding the gate while the start
		// waits: the start reads the generation it commits.
		arrival, err := w.database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer arrival.Rollback(context.Background())
		for _, statement := range []string{
			`insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer) values ('` + earlier + `'::uuid, '{}', now(), 1, 0)`,
			`delete from server_processes where instance = '` + earlier + `'::uuid`,
			`update rule_project_earlier_mark set seen_at = now() - interval '2 hours'`,
		} {
			if _, err := arrival.Exec(context.Background(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		passed := make(chan error, 1)
		go func() {
			fill := w.fill(7)
			fill.Step = nil
			_, err := fill.Run(context.Background(), w.database)
			passed <- err
		}()
		w.awaitAdvisoryWaiter("the pass's start to wait for the gate the arrival holds")
		var arrived int64
		if err := arrival.QueryRow(context.Background(), `select generation from rule_project_earlier_mark`).Scan(&arrived); err != nil {
			t.Fatal(err)
		}
		if err := arrival.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the pass that waited for the arrival", passed); err != nil {
			t.Fatalf("the pass after the arrival: %v", err)
		}
		if st := w.state(); st.PassGeneration == nil || *st.PassGeneration != arrived {
			t.Errorf("the pass whose start waited for the arrival recorded generation %v, want the arrival's %d", st.PassGeneration, arrived)
		}
	})

	t.Run("a_late_commit_after_the_switch", func(t *testing.T) {
		t.Parallel()
		// late runs one case: begin, run before the switch on a writer's connection; after, run once
		// the switch committed; release, what ends the writer's transaction. The pass must not start
		// its walk until release has run, and the child holds its project after the pass.
		type lateWriter struct {
			name    string
			begin   func(t *testing.T, w *ruleProjectFillWorld) (after, release func() error)
			control bool
		}
		insertChild := func(tx pgx.Tx, login string) error {
			_, err := tx.Exec(context.Background(), `insert into user_issue_state (login, issue_key) values ($1, 'PX-1')`, login)
			return err
		}
		connect := func(t *testing.T, w *ruleProjectFillWorld) *pgx.Conn {
			conn, err := pgx.Connect(context.Background(), w.database.Pool.Config().ConnConfig.ConnString())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { conn.Close(context.Background()) })
			return conn
		}
		cases := []lateWriter{
			{name: "an_open_writer", begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				tx, err := w.database.Pool.Begin(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { tx.Rollback(context.Background()) })
				if err := insertChild(tx, "open@example.com"); err != nil {
					t.Fatal(err)
				}
				return func() error { return nil }, func() error { return tx.Commit(context.Background()) }
			}},
			{name: "an_imported_snapshot", begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				exporter, err := w.database.Pool.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { exporter.Rollback(context.Background()) })
				var snapshot string
				if err := exporter.QueryRow(context.Background(), `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
					t.Fatal(err)
				}
				importer := connect(t, w)
				return func() error {
						if _, err := importer.Exec(context.Background(), `begin isolation level repeatable read`); err != nil {
							return err
						}
						if _, err := importer.Exec(context.Background(), `set transaction snapshot '`+snapshot+`'`); err != nil {
							return err
						}
						if _, err := importer.Exec(context.Background(), `insert into user_issue_state (login, issue_key) values ('imported@example.com', 'PX-1')`); err != nil {
							return err
						}
						return exporter.Commit(context.Background())
					}, func() error {
						_, err := importer.Exec(context.Background(), `commit`)
						return err
					}
			}},
			{name: "a_prepared_writer", begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				if prepared := w.text(`select current_setting('max_prepared_transactions')`); prepared == "0" {
					t.Skip("max_prepared_transactions is 0 on this server, so no transaction can be prepared (CI's Postgres runs with 10)")
				}
				gid := fmt.Sprintf("rule-project-fill-%d", time.Now().UnixNano())
				writer := connect(t, w)
				if _, err := writer.Exec(context.Background(), `begin`); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(context.Background(), `insert into user_issue_state (login, issue_key) values ('prepared@example.com', 'PX-1')`); err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { w.database.Pool.Exec(context.Background(), `rollback prepared '`+gid+`'`) })
				return func() error {
						_, err := writer.Exec(context.Background(), `prepare transaction '`+gid+`'`)
						return err
					}, func() error {
						_, err := w.database.Pool.Exec(context.Background(), `commit prepared '`+gid+`'`)
						return err
					}
			}},
			{name: "a_hidden_writer", begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				writer := connect(t, w)
				if _, err := writer.Exec(context.Background(), `set track_activities = off`); err != nil {
					var pgErr *pgconn.PgError
					if errors.As(err, &pgErr) && pgErr.Code == "42501" {
						t.Skipf("this server's login may not set track_activities (%v): the case runs in CI, whose login is the superuser postgres", err)
					}
					t.Fatal(err)
				}
				if _, err := writer.Exec(context.Background(), `begin`); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(context.Background(), `insert into user_issue_state (login, issue_key) values ('hidden@example.com', 'PX-1')`); err != nil {
					t.Fatal(err)
				}
				return func() error { return nil }, func() error {
					_, err := writer.Exec(context.Background(), `commit`)
					return err
				}
			}},
			{name: "a_writer_with_no_transaction_id_at_the_switch", begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				tx, err := w.database.Pool.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { tx.Rollback(context.Background()) })
				if _, err := tx.Exec(context.Background(), `select count(*) from issues`); err != nil {
					t.Fatal(err)
				}
				return func() error { return insertChild(tx, "late@example.com") }, func() error { return tx.Commit(context.Background()) }
			}},
			{name: "a_writer_with_no_transaction_id_at_the_switch_against_an_xmin_wait", control: true, begin: func(t *testing.T, w *ruleProjectFillWorld) (func() error, func() error) {
				tx, err := w.database.Pool.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { tx.Rollback(context.Background()) })
				if _, err := tx.Exec(context.Background(), `select count(*) from issues`); err != nil {
					t.Fatal(err)
				}
				return func() error { return insertChild(tx, "late@example.com") }, func() error { return tx.Commit(context.Background()) }
			}},
		}
		for _, late := range cases {
			t.Run(late.name, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
				w.project("PX")
				w.issue("PX-1", "PX", 1)
				w.age()
				after, release := late.begin(t, w)
				walking := make(chan struct{})
				fill := w.fill(7)
				fill.Step = func(_ context.Context, step store.RuleProjectFillStep, _ string) error {
					switch step {
					case store.RuleProjectFillSwitched:
						return after()
					case store.RuleProjectFillWalking:
						close(walking)
					}
					return nil
				}
				if late.control {
					// The negative control waits only for pg_snapshot_xmin to pass the switch's id,
					// which a writer that held no transaction id at the switch never held back.
					fill.Controls.Waits = func(ctx context.Context, switched store.RuleProjectSwitch) error {
						for {
							var passed bool
							if err := w.database.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text::numeric > $1::text::numeric`,
								fmt.Sprint(switched.Xact)).Scan(&passed); err != nil {
								return err
							}
							if passed {
								return nil
							}
							time.Sleep(10 * time.Millisecond)
						}
					}
				}
				passed := make(chan error, 1)
				go func() {
					_, err := fill.Run(context.Background(), w.database)
					passed <- err
				}()
				if late.control {
					if err := testwait.Receive(t, "the pass whose wait passes the writer", passed); err != nil {
						t.Fatalf("the control's pass: %v", err)
					}
					if err := release(); err != nil {
						t.Fatal(err)
					}
					if child := w.text(`select rule_project from user_issue_state where login = 'late@example.com'`); child != "" {
						t.Fatalf("with the xmin wait the late writer's child holds %q after the pass, want it empty: this control shows the xmin wait misses the writer", child)
					}
					return
				}
				// This case holds the only writer on its own database. The pass logs its
				// transaction, snapshot or prepared transaction only after reading it as
				// outstanding. Wait for that fact before releasing it, not for a quiet span;
				// a pass that skips the wait must fail as soon as it walks or returns.
				testwait.Until(t, "the fill to log its wait for the open writer", func() (string, bool) {
					logged := w.logs.String()
					select {
					case <-walking:
						t.Fatalf("the pass started its walk while a writer that began before its switch was open\n%s", logged)
					case err := <-passed:
						t.Fatalf("the pass ended (%v) while a writer that began before its switch was open\n%s", err, logged)
					default:
					}
					return logged, strings.Contains(logged, `msg="dispatch: the rule project fill waits for a transaction that began before its switch"`) ||
						strings.Contains(logged, `msg="dispatch: the rule project fill waits for a snapshot taken before its switch"`) ||
						strings.Contains(logged, `msg="dispatch: the rule project fill waits for a prepared transaction"`)
				})
				if err := release(); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the pass once the writer ended", passed); err != nil {
					t.Fatalf("the pass: %v", err)
				}
				if child := w.text(`select rule_project from user_issue_state where login <> ''`); child != "PX" {
					t.Errorf("the late writer's child holds %q after the pass, want P", child)
				}
				w.requireActing("after the pass")
			})
		}
	})

	t.Run("an_arrival_between_batches", func(t *testing.T) {
		t.Parallel()
		for _, control := range []bool{false, true} {
			name := "the_next_batch_writes_nothing"
			if control {
				name = "without_the_mark_read_the_watermark_moves"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
				w.project("PX")
				w.project("BX")
				w.issue("PX-1", "PX", 1)
				for index := 1; index <= 8; index++ {
					w.exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'PX-1', '{}', 'a remark')`,
						fmt.Sprintf("00000000-0000-4000-8000-%012d", index))
				}
				stale := "00000000-0000-4000-8000-000000000008"
				w.exec(`alter table comments disable trigger a_rule_project_copy`)
				w.exec(`update comments set rule_project = 'BX' where id = $1::uuid`, stale)
				w.exec(`alter table comments enable trigger a_rule_project_copy`)
				w.age()
				var watermark int64
				var xmin string
				fill := w.fill(7)
				fill.Controls.NoMarkRead = control
				fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
					if step != store.RuleProjectFillBatched || table != "comments" || watermark != 0 {
						return nil
					}
					if err := w.database.Pool.QueryRow(ctx, `select seq from comment_watermarks where issue_key = 'PX-1'`).Scan(&watermark); err != nil {
						return err
					}
					if err := w.database.Pool.QueryRow(ctx, `select xmin::text from comments where id = $1::uuid`, stale).Scan(&xmin); err != nil {
						return err
					}
					_, err := w.database.Pool.Exec(ctx, `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer)
						values ('00000000-0000-4000-8000-0000000000e3'::uuid, '{}', now(), 1, 0)`)
					return err
				}
				_, err := fill.Run(context.Background(), w.database)
				if !errors.Is(err, store.ErrRuleProjectFleetNotOneBuild) {
					t.Fatalf("the overtaken pass answered %v, want ErrRuleProjectFleetNotOneBuild while the earlier build lives\n%s", err, w.logs.String())
				}
				moved := w.number(`select seq from comment_watermarks where issue_key = 'PX-1'`)
				copied := w.text(`select rule_project from comments where id = $1::uuid`, stale)
				now := w.text(`select xmin::text from comments where id = $1::uuid`, stale)
				if control {
					// With writing off, the copy trigger restores BX, so the attempted repair is
					// still an UPDATE but no longer a copy change that the watermark guard skips.
					if moved <= watermark || now == xmin || copied != "BX" {
						t.Fatalf("without the batch's read of the mark: watermark %d -> %d, stale comment xmin %s -> %s, copy %q; want an advanced watermark and a new row version with the old copy", watermark, moved, xmin, now, copied)
					}
					return
				}
				if moved != watermark {
					t.Errorf("the comment watermark moved from %d to %d after the arrival: the batch after it wrote a content row", watermark, moved)
				}
				if copied != "BX" {
					t.Errorf("the stale comment holds %q after the arrival, want BX, which no batch after it wrote", copied)
				}
				if now != xmin {
					t.Errorf("the stale comment's row is a new version (xmin %s, was %s) after the arrival", now, xmin)
				}
				if w.lines("dispatch: the rule project fill finished") != 0 {
					t.Errorf("the overtaken pass wrote its end line:\n%s", w.logs.String())
				}
			})
		}
	})

	t.Run("an_arrival_waits_for_the_end", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.age()
		ending, release := make(chan struct{}), make(chan struct{})
		fill := w.fill(7)
		fill.Step = func(_ context.Context, step store.RuleProjectFillStep, _ string) error {
			if step == store.RuleProjectFillEnding {
				close(ending)
				<-release
			}
			return nil
		}
		passed := make(chan error, 1)
		go func() {
			_, err := fill.Run(context.Background(), w.database)
			passed <- err
		}()
		testwait.Receive(t, "the pass's end transaction to hold the gate", ending)
		published, registered := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := w.database.Pool.Exec(context.Background(), `insert into dashboard_builds (build, entry, owner_lock_protocol, rule_project_writer) values ('earlier', '', 1, 0)`)
			published <- err
		}()
		w.awaitAdvisoryWaiter("the earlier build's publish to wait for the gate")
		registeredAt := time.Now()
		go func() {
			_, err := w.database.Pool.Exec(context.Background(), `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer)
				values ('00000000-0000-4000-8000-0000000000e4'::uuid, '{}', now(), 1, 0)`)
			registered <- err
		}()
		err := testwait.Receive(t, "the earlier build's registration to give up at its lock timeout", registered)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("the registration while the end held the gate answered %v, want 55P03 at its 5 s lock_timeout", err)
		}
		if waited := time.Since(registeredAt); waited < 4*time.Second {
			t.Errorf("the registration gave up after %s, want its 5 s lock_timeout", waited)
		}
		select {
		case err := <-published:
			t.Fatalf("the earlier build's publish returned (%v) while the end held the gate", err)
		default:
		}
		close(release)
		if err := testwait.Receive(t, "the pass to end", passed); err != nil {
			t.Fatalf("the pass: %v", err)
		}
		if err := testwait.Receive(t, "the publish once the end committed", published); err != nil {
			t.Fatalf("the earlier build's publish: %v", err)
		}
		if w.lines("dispatch: the rule project fill turned reading on") != 1 {
			t.Errorf("the end did not turn reading on before the arrival:\n%s", w.logs.String())
		}
		if st := w.state(); st.Writing || st.Reading || !st.Moved() {
			t.Errorf("after the arrival that waited for the end, writing %t, reading %t, generation %d of the pass's %v: want the copies off and the generation moved", st.Writing, st.Reading, st.Generation, st.PassGeneration)
		}
	})

	t.Run("an_arrival_after_the_end_starts_a_pass", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		w.project("PX")
		w.issue("PX-1", "PX", 1)
		w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('issue', 'PX-1', 'issue', 'public', 'live', now(), '{}', 0)`)
		w.exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', 'PX-1', 'mentions', 'value', 'x', now(), '{}', 0)`)
		fake := clocktest.New(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			runRuleProjectFillOn(ctx, fake, w.database, sweepLeases(t, w.database), w.fill(7), w.database.RuleProjectFillState)
		}()
		defer func() {
			stop()
			<-returned
		}()
		logtest.AwaitLogged(t, w.logs, "the pass at this start", `msg="dispatch: the rule project fill's pass at start finished"`)
		watch := fake.AwaitArmed(t, "the watcher's wait", 1)
		w.exec(`insert into dashboard_builds (build, entry, commit, owner_lock_protocol, rule_project_writer) values ('earlier', '', 'earliercommit', 1, 0)`)
		w.exec(`update graph_nodes set project_key = 'PX' where kind = 'issue' and id = 'PX-1' and project_key is null`)
		if st := w.state(); st.Writing || st.Reading {
			t.Fatalf("the earlier build's publish left writing %t and reading %t, want both off", st.Writing, st.Reading)
		}
		w.age()
		fake.Set(watch[0])
		logtest.AwaitLogged(t, w.logs, "the watcher's full pass",
			`msg="dispatch: the rule project fill saw an earlier build turn the copies off"`, `arrived_commit=earliercommit`,
			`msg="dispatch: the rule project fill turned writing on"`, `msg="dispatch: the rule project fill turned reading on"`,
			`msg="dispatch: the rule project fill finished"`, `commit=`+ruleProjectFillTestCommit)
		if tuple := w.text(`select from_rule_project from graph_tuples where from_id = 'PX-1'`); tuple != "PX" {
			t.Errorf("the tuple of the node the earlier build filled holds %q after the watcher's pass, want P", tuple)
		}
		w.requireActing("after the watcher's pass")
	})

	t.Run("a_stalled_peer_turns_the_copies_on_again", func(t *testing.T) {
		t.Parallel()
		for _, control := range []bool{false, true} {
			name := "the_watcher_runs_a_full_pass"
			if control {
				name = "without_the_watchers_test_the_copies_stay_off"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.Open(t))
				peerA, peerB := "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000b1"
				w.register(peerA, 1, 0)
				w.register(peerB, 1, 0)
				state := w.database.RuleProjectFillState
				if control {
					state = func(ctx context.Context) (store.RuleProjectFillState, error) {
						st, err := w.database.RuleProjectFillState(ctx)
						generation := st.Generation
						st.Writing, st.Reading, st.PassGeneration = true, true, &generation
						return st, err
					}
				}
				fake := clocktest.New(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
				ctx, stop := context.WithCancel(context.Background())
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					runRuleProjectFillOn(ctx, fake, w.database, sweepLeases(t, w.database), w.fill(7), state)
				}()
				defer func() {
					stop()
					<-returned
				}()
				logtest.AwaitLogged(t, w.logs, "process A's pass at start", `msg="dispatch: the rule project fill's pass at start finished"`)
				watch := fake.AwaitArmed(t, "process A's watcher's wait", 1)
				// A stalls past processes.LiveWindow, as a stall of the database leaves it, and B stops
				// gracefully: the trigger at the last deregistration reads no live row of this build.
				w.exec(`update server_processes set heartbeat_at = now() - interval '1 minute' where instance = $1::uuid`, peerA)
				w.exec(`delete from server_processes where instance = $1::uuid`, peerB)
				if st := w.state(); st.Writing || st.Reading {
					t.Fatalf("B's graceful stop beside a stalled A left writing %t and reading %t, want both off", st.Writing, st.Reading)
				}
				if w.text(`select public.dispatch_viewer_projects()::text`) != "" {
					t.Fatal("dispatch_viewer_projects answers a set with reading off: a reader would take a copy rather than #6138's rule")
				}
				fake.Set(watch[0])
				if control {
					next := fake.AwaitArmed(t, "process A's watcher's next wait, its read of the switch done", 1)
					if st := w.state(); st.Writing || st.Reading {
						t.Fatalf("without the watcher's test of the switch the copies turned on (writing %t, reading %t): this control shows the test is what starts the pass", st.Writing, st.Reading)
					}
					_ = next
					return
				}
				logtest.AwaitLogged(t, w.logs, "process A's watcher's full pass", `msg="dispatch: the rule project fill finished"`)
				if turned := w.lines("dispatch: the rule project fill turned writing on"); turned != 1 {
					t.Errorf("the watcher's pass turned writing on %d times, want once: no restart", turned)
				}
				if w.lines("dispatch: the rule project fill's pass did not turn reading on") != 0 {
					t.Errorf("the watcher's pass restarted:\n%s", w.logs.String())
				}
				w.requireActing("after process A's watcher's pass")
			})
		}
	})

	t.Run("the_walk_follows_the_copies_it_reads", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		plan, err := w.database.RuleProjectFillPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		position := map[string]int{}
		for index, table := range plan {
			position[table.Table] = index
		}
		// Each table's lookups and the copies they read, read from pg_depend here as the test's own
		// reading: the functions the table's content update calls, and the copy columns of the class
		// the bodies of those functions and of every function they call record.
		reads := map[string]map[string]bool{}
		rows, err := w.database.Pool.Query(context.Background(), `
			with recursive called(root, fn) as (
				select p.oid, p.oid from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname like 'dispatch\_rule\_project\_of\_%'
				union
				select c.root, d.refobjid from called c join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = c.fn and d.refclassid = 'pg_proc'::regclass
			)
			select distinct r.proname::text, t.relname::text
			from called c join pg_proc r on r.oid = c.root
			join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = c.fn and d.refclassid = 'pg_class'::regclass
			join pg_class t on t.oid = d.refobjid
			join pg_attribute a on a.attrelid = t.oid and a.attnum = d.refobjsubid
			where a.attname = any(public.dispatch_rule_project_columns(t.relname::text)) and a.attname <> 'rule_project_writer'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var lookup, table string
			if err := rows.Scan(&lookup, &table); err != nil {
				t.Fatal(err)
			}
			if reads[lookup] == nil {
				reads[lookup] = map[string]bool{}
			}
			reads[lookup][table] = true
		}
		rows.Close()
		for _, table := range plan {
			content := table.Statements[len(table.Statements)-3].SQL
			for lookup, copies := range reads {
				if !strings.Contains(content, "public."+lookup+"(") {
					continue
				}
				for read := range copies {
					if read != table.Table && position[read] > position[table.Table] {
						t.Errorf("the walk sets %s (position %d) before %s (position %d), whose copy its lookup %s reads", table.Table, position[table.Table], read, position[read], lookup)
					}
				}
			}
		}
		for _, pair := range [][2]string{{"artifacts", "document_blocks"}, {"asks", "ask_blocks"}, {"comments", "comment_blocks"}, {"workflow_nodes", "workflow_tuples"}} {
			if position[pair[0]] > position[pair[1]] {
				t.Errorf("the walk sets %s before %s", pair[1], pair[0])
			}
		}
		// A workflow node whose issue comes from a part_of tuple alone, and its tuples: each is set
		// right after one pass.
		w.project("PX")
		w.issue("PX-1", "PX", 1)
		w.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', 's1', 'step', 'public', 'live', '{}', now(), '{}', 0)`)
		for _, tuple := range [][2]string{{"part_of", "issue/PX-1"}, {"next", "step/s2"}} {
			kind, id, _ := strings.Cut(tuple[1], "/")
			w.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('step', 's1', $1, $2, $3, now(), '{}', 0)`, tuple[0], kind, id)
		}
		w.age()
		w.run(w.fill(7))
		if node := w.text(`select rule_project from workflow_nodes where id = 's1'`); node != "PX" {
			t.Errorf("the workflow node holds %q after one pass, want its part_of tuple's issue's P", node)
		}
		if tuples := w.number(`select count(*) from workflow_tuples where from_id = 's1' and from_rule_project = 'PX' and to_rule_project is null`); tuples != 2 {
			t.Errorf("%d of the node's 2 tuples hold its project after one pass", tuples)
		}
	})

	t.Run("a_heap_rewrite_restarts_the_walk", func(t *testing.T) {
		t.Parallel()
		for _, control := range []bool{false, true} {
			name := "the_walk_restarts"
			if control {
				name = "without_the_relfilenode_check_a_post_keeps_its_stale_copy"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
				w.project("PX")
				w.project("BX")
				request := "00000000-0000-4000-8000-0000000000c1"
				w.exec(`insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, '{}', 'PX', 'going', now() + interval '1 day')`, request)
				posts := make([]string, 10)
				for index := range posts {
					posts[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
					w.exec(`insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, request, posts[index])
				}
				w.age()
				rewritten := false
				fill := w.fill(7)
				fill.Controls.NoHeapCheck = control
				fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
					if step != store.RuleProjectFillBatched || table != "going_request_posts" || rewritten {
						return nil
					}
					rewritten = true
					// After the first batch, the posts it walked lose three rows and a post it has not
					// reached is moved by an update and holds a stale project: VACUUM FULL then packs the
					// live posts below the cursor's ctid.
					for _, write := range []struct {
						sql  string
						args []any
					}{
						{`delete from going_request_posts where comment_id = any($1::uuid[])`, []any{posts[:3]}},
						{`alter table going_request_posts disable trigger a_rule_project_copy`, nil},
						{`update going_request_posts set rule_project = 'BX' where comment_id = $1::uuid`, []any{posts[8]}},
						{`alter table going_request_posts enable trigger a_rule_project_copy`, nil},
						{`vacuum full going_request_posts`, nil},
					} {
						if _, err := w.database.Pool.Exec(ctx, write.sql, write.args...); err != nil {
							return fmt.Errorf("%s: %w", write.sql, err)
						}
					}
					return nil
				}
				w.run(fill)
				left := w.number(`select count(*) from going_request_posts where rule_project is distinct from 'PX'`)
				if control {
					if left == 0 {
						t.Fatal("without the relfilenode check every post holds its project: this control shows the check is what restarts the walk")
					}
					return
				}
				if left != 0 {
					t.Errorf("%d posts hold no project or a stale one when reading turns on after the heap rewrite\n%s", left, w.logs.String())
				}
				if w.lines("dispatch: the rule project fill restarted a table's walk after a rewrite of its heap") != 1 {
					t.Errorf("the restart of the walk was not logged once:\n%s", w.logs.String())
				}
			})
		}

		t.Run("a_rewrite_behind_the_last_batch_waits_for_it", func(t *testing.T) {
			t.Parallel()
			w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
			w.project("PX")
			request := "00000000-0000-4000-8000-0000000000c2"
			w.exec(`insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, '{}', 'PX', 'going', now() + interval '1 day')`, request)
			// With writing off, the copy trigger clears even an explicit project on insert.
			// Keep correct copies so the first scan writes nothing: an update would move a
			// post's ctid past the cursor and leave another populated batch before EOF.
			w.exec(`alter table going_request_posts disable trigger a_rule_project_copy`)
			for index := 1; index <= 3; index++ {
				w.exec(`insert into going_request_posts (request_id, comment_id, rule_project) values ($1::uuid, $2::uuid, 'PX')`, request, fmt.Sprintf("00000000-0000-4000-8000-%012d", index))
			}
			w.exec(`alter table going_request_posts enable trigger a_rule_project_copy`)
			w.age()
			var vacuumed chan error
			fill := w.fill(7)
			fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
				if table != "going_request_posts" || step != store.RuleProjectFillBatchLocked || vacuumed != nil ||
					w.number(`select examined from rule_project_fill where table_name = 'going_request_posts'`) == 0 {
					return nil
				}
				if written := w.number(`select written from rule_project_fill where table_name = 'going_request_posts'`); written != 0 {
					return fmt.Errorf("the posts already holding their project were rewritten %d times before the empty final batch", written)
				}
				// The batch that finds no next row holds its table's lock: a VACUUM FULL waits for it,
				// and runs once the batch has committed the walk's end.
				vacuumed = make(chan error, 1)
				go func() {
					if _, err := w.database.Pool.Exec(context.Background(), `vacuum full going_request_posts`); err != nil {
						vacuumed <- err
						return
					}
					var done bool
					if err := w.database.Pool.QueryRow(context.Background(),
						`select done_at is not null from rule_project_fill where table_name = 'going_request_posts'`).Scan(&done); err != nil {
						vacuumed <- err
						return
					}
					if !done {
						vacuumed <- errors.New("the VACUUM FULL ended before the last batch committed the walk's end")
						return
					}
					vacuumed <- nil
				}()
				testwait.Until(t, "the VACUUM FULL to wait for the batch's lock", func() (bool, bool) {
					waiting := w.number(`select count(*) from pg_locks l join pg_class c on c.oid = l.relation
						where l.database = (select oid from pg_database where datname = current_database())
							and c.relname = 'going_request_posts' and l.mode = 'AccessExclusiveLock' and not l.granted`) > 0
					return waiting, waiting
				})
				return nil
			}
			w.run(fill)
			if vacuumed == nil {
				t.Fatal("no batch of going_request_posts found its walk's end")
			}
			if err := testwait.Receive(t, "the VACUUM FULL behind the last batch", vacuumed); err != nil {
				t.Fatalf("%v\n%s", err, w.logs.String())
			}
			if left := w.number(`select count(*) from going_request_posts where rule_project is distinct from 'PX'`); left != 0 {
				t.Errorf("%d posts hold no project after the pass", left)
			}
		})
		t.Run("a_rewrite_behind_the_last_nonempty_batch_restarts", testLastPopulatedRuleProjectBatchRewrite)
	})

	t.Run("the_reset_holds_the_switch_through_its_deletes", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.project("PX")
		w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			values ('issue', 'reset-node', 'issue', 'public', 'live', now(), '{}', 0, 'PX')`)
		w.age()
		w.run(w.fill(7))
		ctx := t.Context()
		reset, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer reset.Rollback(context.Background())
		for _, sql := range []string{
			`select pg_advisory_xact_lock(1380995658, 0)`,
			`update rule_project_earlier_mark set writing = false, generation = generation + 1 where singleton`,
			`update rule_project_reading set reading = false where singleton`,
		} {
			if _, err := reset.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		passed := make(chan error, 1)
		go func() {
			_, err := w.fill(7).Run(ctx, w.database)
			passed <- err
		}()
		w.awaitAdvisoryWaiter("the watcher's pass to wait for the reset's transaction")
		if _, err := reset.Exec(ctx, `delete from graph_nodes where kind = 'issue' and id = 'reset-node'`); err != nil {
			t.Fatalf("the reset's delete with writing off: %v", err)
		}
		if err := reset.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the pass after the reset's deletes committed", passed); err != nil {
			t.Fatal(err)
		}
		w.requireActing("after the reset and the pass")

		// The control commits the switch-off by itself, before the deletes. A watcher can then
		// turn writing on between those two commits, so P12 refuses the reset's graph-node delete.
		// P12 is T2's trigger: until it exists this control fails on its last check alone.
		t.Run("a_switch_off_of_its_own_lets_a_delete_meet_P12", func(t *testing.T) {
			w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('issue', 'control-node', 'issue', 'public', 'live', now(), '{}', 0, 'PX')`)
			w.exec(`select pg_advisory_xact_lock(1380995658, 0);
				update rule_project_earlier_mark set writing = false, generation = generation + 1 where singleton;
				update rule_project_reading set reading = false where singleton`)
			w.run(w.fill(7))
			if writing := w.text(`select writing::text from rule_project_earlier_mark where singleton`); writing != "true" {
				t.Fatalf("writing is %s after the watcher's pass, want true before the control's delete", writing)
			}
			_, err := w.database.Pool.Exec(ctx, `delete from graph_nodes where kind = 'issue' and id = 'control-node'`)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != "0A000" {
				t.Fatalf("the control's delete after the separate switch-off and the watcher's pass answered %v, want P12's 0A000", err)
			}
		})
	})

	t.Run("the_pass_at_each_start_sets_each_raced_row", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		from, targets := ruleProjectFillRefs(w)
		w.age()
		w.run(w.fill(3))
		// The race leaves an empty copy. A nonempty stale copy is a separate control: the pass at
		// start must not replace it. Disable P4 for this fixture alone, as the plan's fill setup
		// requires, so the same test keeps exercising the pass once those triggers exist.
		w.exec(`alter table refs disable trigger a_rule_project_copy;
			update refs set to_rule_project = null where to_id in ('PX-1', 'PX-2', 'PX-3', 'PX-4');
			update refs set to_rule_project = 'unchanged' where to_id = 'PX-5';
			alter table refs enable trigger a_rule_project_copy`)
		before := w.text(`select jsonb_agg(to_jsonb(r) - 'from_rule_project' - 'to_rule_project' - 'from_source_rule_project' - 'to_source_rule_project' - 'to_check_rule_project' order by to_id)::text from refs r`)
		w.exec(`insert into rule_project_own_updates (xact, table_name, row_key)
			values (pg_current_xact_id(), 'refs', 'ended transaction')`)
		stop := errors.New("interrupt the pass at start")
		fill := w.fill(2)
		fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched && table == "refs" {
				return stop
			}
			return nil
		}
		if _, err := fill.Run(t.Context(), w.database); !errors.Is(err, stop) {
			t.Fatalf("the interrupted pass at start answered %v", err)
		}
		if pass := w.number(`select pass from rule_project_fill where table_name = 'refs'`); pass != 1 {
			t.Fatalf("the pass at start's number is %d, want 1 after the full pass 0", pass)
		}
		w.run(w.fill(2))
		if copied := w.text(`select to_rule_project from refs where to_id = 'PX-5'`); copied != "unchanged" {
			t.Fatalf("the pass at start changed a nonempty copy to %q", copied)
		}
		requireRefsCopies(w, from, targets[:4])
		if after := w.text(`select jsonb_agg(to_jsonb(r) - 'from_rule_project' - 'to_rule_project' - 'from_source_rule_project' - 'to_source_rule_project' - 'to_check_rule_project' order by to_id)::text from refs r`); after != before {
			t.Error("the pass at start changed a base column")
		}
		if left := w.number(`select count(*) from rule_project_own_updates where row_key = 'ended transaction'`); left != 0 {
			t.Error("the pass at start retained a marker of an ended transaction")
		}
		logtest.AwaitLogged(t, w.logs, "the resumed pass at start's set counts beside a count of the table",
			`msg="dispatch: the rule project fill's pass at start finished"`, `tables.refs="4 set of 8"`)
	})
}

// TestACopiedProjectNeverOutlivesItsSource (c-row-project, R1's concurrency): its subtests of the
// fill's batches and of the switch's end; the other rows are T2's and T6's.
func TestACopiedProjectNeverOutlivesItsSource(t *testing.T) {
	t.Parallel()
	testRuleProjectGraphWriterRaces(t)
	testRuleProjectWriterTransactions(t)
	testRuleProjectGoWriterConcurrency(t)

	t.Run("every_fill_batch_locks_its_tables_first", func(t *testing.T) {
		t.Parallel()
		database := storetest.OpenCopiesOff(t)
		plan, err := database.RuleProjectFillPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		reader := newFillBatchLockReader(t, database)
		for _, table := range plan {
			for _, problem := range reader.problems(table) {
				t.Errorf("%s's batch: %s", table.Table, problem)
			}
		}
		t.Run("a_batch_without_issues_in_its_list_is_named", func(t *testing.T) {
			for _, table := range plan {
				if table.Table != "issue_links" {
					continue
				}
				var dropped []store.RuleProjectFillStatement
				for _, statement := range table.Statements {
					if statement.SQL != "lock table public.issues in row share mode nowait" {
						dropped = append(dropped, statement)
					}
				}
				if len(dropped) == len(table.Statements) {
					t.Fatal("issue_links' batch names no lock of issues to drop")
				}
				table.Statements = dropped
				problems := reader.problems(table)
				if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "public.issues") }) {
					t.Fatalf("with issues dropped from issue_links' lock statements the reading found %q, want a problem naming public.issues", problems)
				}
				return
			}
			t.Fatal("the plan holds no issue_links batch")
		})
	})

	t.Run("a_last_stop_against_the_fill_end", func(t *testing.T) {
		t.Parallel()
		for _, endFirst := range []bool{true, false} {
			name := "the_end_first"
			if !endFirst {
				name = "the_deregistration_first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
				last := "00000000-0000-4000-8000-0000000000d1"
				w.register(last, 1, 0)
				w.age()
				stopped := errors.New("the process ends at its pass's stop, as the last process of this build does")
				deregistered := make(chan error, 1)
				fill := w.fill(7)
				fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, _ string) error {
					switch {
					case step == store.RuleProjectFillEnding && endFirst:
						// The end holds the gate shared: the last deregistration waits for it.
						go func() {
							_, err := w.database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, last)
							deregistered <- err
						}()
						w.awaitAdvisoryWaiter("the last deregistration to wait for the end's gate")
					case step == store.RuleProjectFillWalked && !endFirst:
						tx, err := w.database.Pool.Begin(ctx)
						if err != nil {
							return err
						}
						if _, err := tx.Exec(ctx, `delete from server_processes where instance = $1::uuid`, last); err != nil {
							tx.Rollback(ctx)
							return err
						}
						go func() {
							// The end waits for the gate the deregistration holds; once it does, the
							// deregistration commits. The read is the test's own poll, off the test's
							// goroutine, which must not fail the test from here.
							for {
								var waiting bool
								if err := w.database.Pool.QueryRow(context.Background(), `select exists (select from pg_locks l
									join pg_database d on d.oid = l.database where l.locktype = 'advisory' and not l.granted
									and d.datname = current_database())`).Scan(&waiting); err != nil || waiting {
									break
								}
								time.Sleep(10 * time.Millisecond)
							}
							deregistered <- tx.Commit(context.Background())
						}()
					case step == store.RuleProjectFillStopped:
						return stopped
					}
					return nil
				}
				_, err := fill.Run(context.Background(), w.database)
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					t.Fatalf("the pass met %s against the last deregistration: %v", pgErr.Code, err)
				}
				if err := testwait.Receive(t, "the last deregistration", deregistered); err != nil {
					t.Fatalf("the last deregistration: %v", err)
				}
				if endFirst && err != nil {
					t.Fatalf("the end that went first answered %v, want it to commit", err)
				}
				if !endFirst && !errors.Is(err, stopped) {
					t.Fatalf("the end that came after the deregistration answered %v, want the pass stopped", err)
				}
				if st := w.state(); st.Writing || st.Reading {
					t.Errorf("after both committed writing is %t and reading %t, want the copies off", st.Writing, st.Reading)
				}
			})
		}
	})

	t.Run("a_fill_batch_behind_a_reindex", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.project("PX")
		w.issue("PX-1", "PX", 1)
		w.issue("PX-2", "PX", 2)
		w.exec(`insert into issue_links (issue_key, kind, target_key) values ('PX-1', 'blocked_by', 'PX-2')`)
		w.age()
		var reindex pgx.Tx
		reindexStarted := make(chan struct{})
		defer func() {
			if reindex != nil {
				reindex.Rollback(context.Background())
			}
		}()
		var waited bool
		fill := w.fill(7)
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step != store.RuleProjectFillBatchLocked || table != "issue_links" || waited {
				return nil
			}
			waited = true
			// Begin after the full pass's old-transaction wait: an idle hand transaction begun
			// before the switch is itself an old writer and must hold that wait.
			var err error
			reindex, err = w.database.Pool.Begin(context.Background())
			if err != nil {
				return err
			}
			// The batch holds its lock statements, issues' row share among them, and its own rows:
			// a REINDEX of issues_pkey, which takes issues SHARE and the index ACCESS EXCLUSIVE, now
			// holds the index the batch's issues statement plans on.
			if _, err := reindex.Exec(ctx, `reindex index issues_pkey`); err != nil {
				return err
			}
			close(reindexStarted)
			return nil
		}
		passed := make(chan error, 1)
		go func() {
			_, err := fill.Run(context.Background(), w.database)
			passed <- err
		}()
		testwait.Receive(t, "the reindex transaction starting after the fill's waits", reindexStarted)
		testwait.Until(t, "the batch's issues statement to wait for issues_pkey", func() (bool, bool) {
			waiting := w.number(`select count(*) from pg_locks l join pg_class c on c.oid = l.relation
				where l.database = (select oid from pg_database where datname = current_database())
					and c.relname = 'issues_pkey' and not l.granted`) > 0
			return waiting, waiting
		})
		select {
		case err := <-passed:
			t.Fatalf("the pass ended (%v) while the reindex held the index", err)
		default:
		}
		if err := reindex.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the pass once the reindex committed", passed); err != nil {
			t.Fatalf("the pass behind the reindex: %v", err)
		}
		if copies := w.text(`select rule_project || '|' || target_rule_project from issue_links`); copies != "PX|PX" {
			t.Errorf("the link holds %q after the pass, want PX|PX", copies)
		}
	})

	t.Run("a_fill_batch_behind_its_bookkeeping", testRuleProjectBatchBookkeeping)
	t.Run("a_deadlock_retries_only_its_batch", testRuleProjectBatchDeadlockRetry)
}
