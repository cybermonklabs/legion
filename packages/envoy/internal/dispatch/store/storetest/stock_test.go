package storetest

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost"
)

// stockedClone is a clone entering the stock, with the key whose template it copies.
type stockedClone struct{ key, name string }

// stockHook turns the stock on with keep clones of each key, as KeepClonesReady turns it on with
// the binary's -test.parallel, and answers each clone entering it, in order. The hook never waits:
// its buffer holds more than any test here makes.
func stockHook(keep int) <-chan stockedClone {
	stocked := make(chan stockedClone, 64)
	keepReady(keep)
	stock.Lock()
	stock.aheadStocked = func(key, name string) {
		select {
		case stocked <- stockedClone{key, name}:
		default:
		}
	}
	stock.Unlock()
	return stocked
}

// stockOn is stockHook for t's run alone: once t ends it stops the stock as Run does (stopStock),
// waits for the producer and for every drop, and leaves the stock off, so the binary's other tests
// clone as under Main. The stock is the binary's, so t is not parallel.
func stockOn(t *testing.T, keep int) <-chan stockedClone {
	t.Helper()
	stocked := stockHook(keep)
	testcleanup.Add(t, func() {
		stopStock()
		testwait.Returns(t, "the stock's producer to end once stopped", stock.producer.Wait)
		testwait.Returns(t, "every drop, the stock's spares' among them", shared.drops.Wait)
		stock.Lock()
		stock.aheadAcquiring, stock.aheadCreated, stock.aheadStocked = nil, nil, nil
		stock.Unlock()
	})
	return stocked
}

// nextStocked is the next clone of key to enter the stock, read from stocked, passing over the
// clones of other keys.
func nextStocked(t testing.TB, stocked <-chan stockedClone, key string) string {
	t.Helper()
	for {
		if clone := testwait.Receive(t, "a clone of "+key+" entering the stock", stocked); clone.key == key {
			return clone.name
		}
	}
}

// openOf opens a clone of key's template, which migrate makes, in a subtest of t named name, and
// answers the clone's database.
func openOf(t *testing.T, name, key string, migrate func(string) error) string {
	t.Helper()
	var database string
	if !t.Run(name, func(t *testing.T) {
		database = OpenFrom(t, key, migrate).Pool.Config().ConnConfig.Database
	}) {
		t.FailNow()
	}
	return database
}

// noMigration is a template's migrate that adds nothing to template1's copy: these rows need
// clones, not a schema.
func noMigration(string) error { return nil }

// The keys of TestTheThirdCloneOfAKeyIsMadeBeforeItIsAskedFor, each of its own, so each key's
// asks are the test's alone.
const (
	stockOffKey = "the stock's key while it is off (TestTheThirdCloneOfAKeyIsMadeBeforeItIsAskedFor)"
	stockOnKey  = "the stock's key while it is on (TestTheThirdCloneOfAKeyIsMadeBeforeItIsAskedFor)"
	stockBigKey = "the stock's key past its limit (TestTheThirdCloneOfAKeyIsMadeBeforeItIsAskedFor)"
)

// overStockLimit makes its template larger than stockLimit: an unlogged table, so its rows write
// no write-ahead log, whose pages are a tenth full (fillfactor 10), so 320,000 rows of one integer,
// some 22 to a page, take about 120 MB on top of template1's copy.
func overStockLimit(databaseURL string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "create unlogged table stock_filler (n integer) with (fillfactor = 10)"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "insert into stock_filler select generate_series(1, 320000)")
	return err
}

// With the stock on, a key's first and second clones are made inline, each a create span of its
// test, and its third is the clone the producer made before the test asked: the test records a
// take span naming that database, and no create, while the producer's create of it is a create
// span of no test's, marked background, so the reader counts one create for the database. A
// template larger than stockLimit (100 MB, its size as makeTemplate records it) gets no stock: its
// second clone starts none, and its third is a create of its test too. With the stock off, the
// default, no clone is made ahead: three clones of a key are three creates of their tests, and no
// background create is written. The large template is dropped here, as Run drops it at the
// binary's end, and taken out of the templates Run drops, so its 120 MB are not held for the rest
// of the run.
func TestTheThirdCloneOfAKeyIsMadeBeforeItIsAskedFor(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and the stock it turns on is the whole binary's.
	ready(t)
	dir := testdbcost.Divert(t)
	off := [3]string{
		openOf(t, "off/first", stockOffKey, noMigration),
		openOf(t, "off/second", stockOffKey, noMigration),
		openOf(t, "off/third", stockOffKey, noMigration),
	}
	for _, line := range spanLines(t, dir) {
		if attrs, _ := line["attrs"].(map[string]any); line["kind"] == "create" && attrs["background"] == true {
			t.Errorf("with the stock off, a background create of %v was written", attrs["db"])
		}
	}

	stocked := stockOn(t, 1)
	first := openOf(t, "on/first", stockOnKey, noMigration)
	second := openOf(t, "on/second", stockOnKey, noMigration)
	ahead := nextStocked(t, stocked, stockOnKey)
	third := openOf(t, "on/third", stockOnKey, noMigration)
	if third != ahead {
		t.Errorf("the third clone of %q is %s, want %s, the one the producer made before it was asked for", stockOnKey, third, ahead)
	}
	// The spare the producer makes once the third took the one ready, left to the teardown.
	nextStocked(t, stocked, stockOnKey)

	// Exercise the exact SI boundary with real clones of small templates, changing only the
	// recorded size that eligibility reads. The real oversized-template check remains below.
	for _, boundary := range []struct {
		name     string
		bytes    int64
		eligible bool
	}{
		{"at the SI cap", 100_000_000, true},
		{"one byte above the SI cap", 100_000_001, false},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			key := t.Name()
			OpenFrom(t, key, noMigration)
			templates.Lock()
			template := templates.byKey[key]
			actualBytes := template.bytes
			template.bytes = boundary.bytes
			templates.Unlock()
			defer func() {
				templates.Lock()
				template.bytes = actualBytes
				templates.Unlock()
			}()
			OpenFrom(t, key, noMigration)
			stock.Lock()
			entry := stock.keys[key]
			started := entry != nil && entry.started
			stock.Unlock()
			if started != boundary.eligible {
				t.Errorf("recorded template size %d bytes: stock started = %t, want %t at the SI cap of 100,000,000 bytes", boundary.bytes, started, boundary.eligible)
			}
			if boundary.eligible && started {
				ahead := nextStocked(t, stocked, key)
				third := OpenFrom(t, key, noMigration).Pool.Config().ConnConfig.Database
				if third != ahead {
					t.Errorf("a template recorded at 100,000,000 bytes handed out %s, want its stocked clone %s", third, ahead)
				}
			}
		})
	}

	bigFirst := openOf(t, "big/first", stockBigKey, overStockLimit)
	bigSecond := openOf(t, "big/second", stockBigKey, overStockLimit)
	templates.Lock()
	big := templates.byKey[stockBigKey]
	templates.Unlock()
	if big.bytes <= stockLimit {
		t.Fatalf("the template made to be larger than the stock's limit holds %d bytes as makeTemplate records it, no more than stockLimit's %d, so this row proves nothing", big.bytes, stockLimit)
	}
	stock.Lock()
	entry := stock.keys[stockBigKey]
	started := entry != nil && entry.started
	stock.Unlock()
	if started {
		t.Errorf("the second clone of %q, whose template holds %d bytes, started its key's stock: a template larger than %d bytes gets none", stockBigKey, big.bytes, stockLimit)
	}
	bigThird := openOf(t, "big/third", stockBigKey, overStockLimit)
	templates.Lock()
	delete(templates.byKey, stockBigKey)
	templates.Unlock()
	goDrop(big.name, true)

	lines := spanLines(t, dir)
	for _, inline := range []struct{ name, db string }{
		{"off/first", off[0]}, {"off/second", off[1]}, {"off/third", off[2]},
		{"on/first", first}, {"on/second", second},
		{"big/first", bigFirst}, {"big/second", bigSecond}, {"big/third", bigThird},
	} {
		test := t.Name() + "/" + inline.name
		line, attrs, ok := spanOf(lines, "create", "storetest.clone", inline.db)
		if !ok {
			t.Errorf("no create span of %s's clone %s among the %d lines written", test, inline.db, len(lines))
			continue
		}
		if line["test"] != test || line["error"] != false || attrs["background"] != nil {
			t.Errorf("the create span of %s: test %v, error %v, background %v; want test %q, no error, and no background", inline.db, line["test"], line["error"], attrs["background"], test)
		}
		if _, _, taken := spanOf(lines, "take", "storetest.clone", inline.db); taken {
			t.Errorf("%s, the clone %s made inline, has a take span", test, inline.db)
		}
	}
	takenBy := t.Name() + "/on/third"
	if line, attrs, ok := spanOf(lines, "take", "storetest.clone", third); !ok {
		t.Errorf("no take span for %s among the %d lines written", third, len(lines))
	} else if line["test"] != takenBy || line["error"] != false || attrs["database"] != "test" {
		t.Errorf("the take span of %s: test %v, error %v, database %v; want test %q, no error, database test", third, line["test"], line["error"], attrs["database"], takenBy)
	}
	creates := 0
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		if line["kind"] == "create" && line["test"] == takenBy {
			t.Errorf("the test that took %s records a create span of %v", third, attrs["db"])
		}
		if line["kind"] != "create" || attrs["db"] != third {
			continue
		}
		creates++
		if line["test"] != "" || attrs["background"] != true || attrs["database"] != "test" || attrs["from"] != "template" || line["error"] != false {
			t.Errorf("the create span of %s: test %v, background %v, database %v, from %v, error %v; want no test, background, database test, from template, no error",
				third, line["test"], attrs["background"], attrs["database"], attrs["from"], line["error"])
		}
	}
	if creates != 1 {
		t.Errorf("%s has %d create spans, want the producer's one", third, creates)
	}
}

// stockChildEnv selects, in a child of this test binary, the case
// TestRunDropsEachStockedCloneOnceWithinItsBoundChild runs.
const stockChildEnv = "STORETEST_STOCK_CHILD"

// stockChildTimeout is each child's -timeout: its connect end (testdb.ConnectEnd), by which its
// template, its clones and the producer's take their admin connections, is 30 s into its run, as
// the past-end row's is (pastEndChildTimeout says why that is enough), and its teardown's bound is
// testdb.TeardownGrace past it, counted from the start of its tests.
const stockChildTimeout = 60 * time.Second

// stockChildLine is a line in which the child names a database: one handed to its test, one
// entering the stock, one the producer held in flight or failed after its create, or the one the
// producer made while drops held every admin connection.
var stockChildLine = regexp.MustCompile(`storetest stock child: (handed|stocked|in flight|failed|waited for the pool) (dispatch_test_[0-9a-f]+)`)

// stockChildReleased is the line in which the child says when it let the drops that held every
// admin connection go, in Unix seconds, as a span's start is written.
var stockChildReleased = regexp.MustCompile(`storetest stock child: let the drops go at ([0-9.]+)`)

// Run drops each database the stock made exactly once, within its teardown's bound. Each case runs
// in a child of this test binary (TestRunDropsEachStockedCloneOnceWithinItsBoundChild), whose Run
// is the teardown, with the stock on and a test hook holding the producer at the step the case
// names: a ready spare no test takes; a create in flight when Run stops, which the producer drops
// once it ends; a failure of the JIT statement after the create, which the producer drops itself
// and Run reports, failing the run; two takers at once, each of whom takes one of the two clones
// ready; a full stock at shutdown; every admin connection held by a drop while the producer waits
// for one, which it gets once they let go; and a create in flight at the teardown's bound, which
// Run names as it names an unfinished drop. Each database the child made, named from its own span
// file (dispatch_test_ names are shared by every binary on the server), has exactly one drop span,
// which succeeded, and is gone from the server, which is not taken to be empty, and no clone is
// handed twice. The database held in flight past the bound is left on the server by design, named
// there, and dropped here.
//
// It waits about 90 s for the case of the bound, and only on its children, so it runs beside this
// package's other rows that only wait on a child (t.Parallel), as the teardown-end row does.
func TestRunDropsEachStockedCloneOnceWithinItsBound(t *testing.T) {
	if os.Getenv(stockChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
	t.Parallel()
	ready(t)
	for _, c := range []struct {
		name, child string
		code        int
	}{
		{"a ready spare", "spare", 0},
		{"a create in flight when Run stops", "stopped", 0},
		{"a failure of the JIT statement after the create", "failed", 1},
		{"two takers at once", "takers", 0},
		{"a full stock at shutdown", "full", 0},
		{"every admin connection held by drops while the producer waits", "pool", 0},
		{"a create in flight at the teardown's bound", "bound", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			output, lines, code := runStockChild(t, c.child)
			named := map[string][]string{}
			for _, match := range stockChildLine.FindAllStringSubmatch(output, -1) {
				named[match[1]] = append(named[match[1]], match[2])
			}
			if c.child == "bound" {
				for _, name := range named["in flight"] {
					testcleanup.Add(t, func() { dropDatabase(name) })
				}
			}
			if strings.Contains(output, "--- SKIP: TestRunDropsEachStockedCloneOnceWithinItsBoundChild (") {
				t.Skipf("the child skipped:\n%s", output)
			}
			if !strings.Contains(output, "--- PASS: TestRunDropsEachStockedCloneOnceWithinItsBoundChild (") {
				t.Fatalf("the child's row did not pass:\n%s", output)
			}
			if code != c.code {
				t.Fatalf("the child exited %d, want %d:\n%s", code, c.code, output)
			}
			requireEachDroppedOnce(t, lines, named["handed"], c.child != "bound", output)
			switch c.child {
			case "stopped", "failed":
				what := map[string]string{"stopped": "in flight", "failed": "failed"}[c.child]
				if len(named[what]) != 1 {
					t.Fatalf("the child named %d databases %s, want the producer's one:\n%s", len(named[what]), what, output)
				}
				line, attrs, ok := spanOf(lines, "create", "storetest.clone", named[what][0])
				if !ok || attrs["background"] != true || line["error"] != (c.child == "failed") {
					t.Errorf("the producer's create of %s, %s: span %v, background %v, error %v; want a background create, failed only where its JIT statement failed", named[what][0], what, ok, attrs["background"], line["error"])
				}
				if c.child == "failed" && !strings.Contains(output, "storetest: the stock's producer: ") {
					t.Errorf("Run did not report the producer's failure:\n%s", output)
				}
			case "pool":
				released := stockChildReleased.FindStringSubmatch(output)
				waited := named["waited for the pool"]
				if released == nil || len(waited) != 1 {
					t.Fatalf("the child did not name the clone the producer made while drops held every admin connection, and when it let them go:\n%s", output)
				}
				at, err := strconv.ParseFloat(released[1], 64)
				if err != nil {
					t.Fatalf("the child let the drops go at %q, which does not read as Unix seconds", released[1])
				}
				line, _, ok := spanOf(lines, "create", "storetest.clone", waited[0])
				start, _ := line["start"].(float64)
				seconds, _ := line["seconds"].(float64)
				if !ok || start >= at || start+seconds <= at {
					t.Errorf("the producer's create of %s ran from %.6f for %.3fs (span written: %v), want it begun before the drops let the pool go at %.6f and ended after: it did not wait for an admin connection", waited[0], start, seconds, ok, at)
				}
			case "bound":
				if len(named["in flight"]) != 1 {
					t.Fatalf("the child named %d databases in flight, want the producer's one:\n%s", len(named["in flight"]), output)
				}
				inFlight := named["in flight"][0]
				came := map[string]string{}
				for _, match := range teardownEndBound.FindAllStringSubmatch(output, -1) {
					came[match[1]] = match[2]
				}
				after, ok := came[inFlight]
				if !ok {
					t.Fatalf("the child ended without the line %q, so its teardown did not name the stock's create in flight at its bound:\n%s", "storetest: drop database "+inFlight+": still waiting at the teardown's bound", output)
				}
				at, err := time.ParseDuration(after)
				if err != nil {
					t.Fatalf("Run names %s at its teardown's bound %q after the child's tests began, which does not read as a duration:\n%s", inFlight, after, output)
				}
				if bound := stockChildTimeout + testdb.TeardownGrace; at < bound {
					t.Fatalf("Run names %s at its teardown's bound %s after the child's tests began, before that bound, %s in:\n%s", inFlight, at, bound, output)
				}
			}
		})
	}
}

// runStockChild runs the case child of TestRunDropsEachStockedCloneOnceWithinItsBoundChild in a
// copy of this test binary, and answers what it wrote, the span lines of its own file and its exit
// code. The child writes its spans where this binary's go (testdbcost: DATABASE_COST_DIR, else
// under RUNNER_TEMP), so CI's record keeps them, or, where they go nowhere, under a directory of
// t's; its file is named after its pid, which no other binary of the run holds, so the lines read
// are its own.
func runStockChild(t *testing.T, child string) (output string, lines []map[string]any, code int) {
	t.Helper()
	dir := os.Getenv("DATABASE_COST_DIR")
	if runnerTemp := os.Getenv("RUNNER_TEMP"); dir == "" && runnerTemp != "" {
		dir = filepath.Join(runnerTemp, "go-test-events", "database-cost")
	}
	if dir == "" {
		dir = t.TempDir()
	}
	ctx := testwait.Context(t)
	var out bytes.Buffer
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunDropsEachStockedCloneOnceWithinItsBoundChild$", "-test.v",
		"-test.timeout="+stockChildTimeout.String(), "-test.parallel="+flag.Lookup("test.parallel").Value.String())
	command.Env = append(os.Environ(), "DATABASE_COST_DIR="+dir, stockChildEnv+"="+child)
	command.Stdout, command.Stderr = &out, &out
	err := command.Run()
	if ctx.Err() != nil {
		t.Fatalf("the child was still running where this test's waits give up, so it was killed: its teardown waits with no bound:\n%s", &out)
	}
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		code = exited.ExitCode()
	case err != nil:
		t.Fatalf("run the child: %v", err)
	}
	row := os.Getenv("GO_CPU_PARENT")
	if row == "" {
		row = "none"
	}
	return out.String(), spanFileLines(t, filepath.Join(dir, row+"-"+strconv.Itoa(command.Process.Pid)+".jsonl")), code
}

// requireEachDroppedOnce fails t for each database lines, a child's span file, name as made that
// has other than one drop span, or whose drop failed, or that is still on the server; for each
// clone handed that has no create span, or was handed twice; and where lines hold no background
// create, since then the stock made nothing and the case proves nothing.
func requireEachDroppedOnce(t *testing.T, lines []map[string]any, handed []string, backgroundRequired bool, output string) {
	t.Helper()
	made := map[string]bool{}
	drops := map[string][]bool{}
	background := 0
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		name, _ := attrs["db"].(string)
		switch line["kind"] {
		case "create":
			made[name] = true
			if attrs["background"] == true {
				background++
			}
		case "drop":
			drops[name] = append(drops[name], line["error"] == true)
		}
	}
	if backgroundRequired && background == 0 {
		t.Errorf("the child's spans hold no background create, so the stock made no clone and the case proves nothing:\n%s", output)
	}
	names := slices.Sorted(maps.Keys(made))
	for _, name := range names {
		if failed := drops[name]; len(failed) != 1 || failed[0] {
			t.Errorf("%s, made by the child, has %d drop spans (failed: %v), want one that succeeded", name, len(failed), failed)
		}
	}
	seen := map[string]bool{}
	for _, name := range handed {
		if seen[name] {
			t.Errorf("the child was handed %s twice", name)
		}
		seen[name] = true
		if !made[name] {
			t.Errorf("the child was handed %s, which has no create span", name)
		}
	}
	var left []string
	if err := shared.admin.QueryRow(context.Background(), "select coalesce(array_agg(datname::text order by datname), '{}') from pg_database where datname = any($1)", names).Scan(&left); err != nil {
		t.Fatalf("read which of the child's databases are on the server: %v", err)
	}
	if len(left) > 0 {
		for _, name := range left {
			dropDatabase(name)
		}
		t.Errorf("the child left %v on the server", left)
	}
}

// takeTogether releases n goroutines together and waits for all of them. They share t's cleanup
// lifetime, but do not consume parallel-subtest slots: even -parallel=1 exercises concurrent takes.
func takeTogether(t *testing.T, n int, take func(testing.TB, int)) {
	t.Helper()
	start, waiting := make(chan struct{}), make(chan struct{}, n)
	failed, returned := make(chan string, n), make(chan struct{})
	defer close(returned)
	var takers sync.WaitGroup
	for i := range n {
		takers.Go(func() {
			waiting <- struct{}{}
			<-start
			take(stopsOnFatal{T: t, failed: failed, returned: returned}, i)
		})
	}
	for range n {
		testwait.Receive(t, "each concurrent taker to reach the start", waiting)
	}
	close(start)
	testwait.Returns(t, "all concurrent takers to return", takers.Wait)
	close(failed)
	for failure := range failed {
		t.Error(failure)
	}
}

// holdFirstCreate has the producer's first clone, once its create has run, send its database on
// the channel it answers, then wait for release before its JIT statement: a create in flight. A
// nil release holds it for good.
func holdFirstCreate(release <-chan struct{}) <-chan string {
	held := make(chan string, 1)
	var once sync.Once
	stock.Lock()
	stock.aheadCreated = func(name string) error {
		first := false
		once.Do(func() { first = true })
		if first {
			held <- name
			<-release
		}
		return nil
	}
	stock.Unlock()
	return held
}

// TestRunDropsEachStockedCloneOnceWithinItsBoundChild is the child of
// TestRunDropsEachStockedCloneOnceWithinItsBound: it runs the case STORETEST_STOCK_CHILD names, with
// the stock on, which its binary's Run stops, and names on its standard output each database it
// was handed and each the producer made at the case's step.
func TestRunDropsEachStockedCloneOnceWithinItsBoundChild(t *testing.T) {
	child := os.Getenv(stockChildEnv)
	if child == "" {
		t.Skip(stockChildEnv + " is not set: this test is the child of TestRunDropsEachStockedCloneOnceWithinItsBound")
	}
	ready(t)
	key := "the stock child's template (" + child + ")"
	say := func(what, name string) { t.Logf("storetest stock child: %s %s", what, name) }
	open := func(name string) string {
		t.Helper()
		database := openOf(t, name, key, noMigration)
		say("handed", database)
		return database
	}
	keep := 1
	if child == "takers" || child == "full" {
		keep = 2
	}
	// Turned on for the binary, with no stop of this test's own: Run, the teardown under test, stops it.
	stocked := stockHook(keep)
	switch child {
	case "spare":
		open("first")
		open("second")
		say("stocked", nextStocked(t, stocked, key))
	case "stopped":
		stock.Lock()
		stop := stock.stop
		stock.Unlock()
		held := holdFirstCreate(stop)
		open("first")
		open("second")
		say("in flight", testwait.Receive(t, "the producer's create in flight", held))
	case "failed":
		failed := make(chan string, 1)
		stock.Lock()
		stock.aheadCreated = func(name string) error {
			select {
			case failed <- name:
			default:
			}
			return errors.New("a failure of the JIT statement after the create, planted by the test")
		}
		stock.Unlock()
		open("first")
		open("second")
		say("failed", testwait.Receive(t, "the producer's create failing after it ran", failed))
	case "takers":
		open("first")
		open("second")
		ready := []string{nextStocked(t, stocked, key), nextStocked(t, stocked, key)}
		var tookMu sync.Mutex
		var took []string
		t.Run("takers", func(t *testing.T) {
			takeTogether(t, 2, func(t testing.TB, _ int) {
				database := OpenFrom(t, key, noMigration).Pool.Config().ConnConfig.Database
				say("handed", database)
				tookMu.Lock()
				took = append(took, database)
				tookMu.Unlock()
			})
		})
		slices.Sort(ready)
		slices.Sort(took)
		if !slices.Equal(took, ready) {
			t.Errorf("two takers at once took %v, want each one of the two the stock held ready, %v", took, ready)
		}
	case "full":
		open("first")
		open("second")
		say("stocked", nextStocked(t, stocked, key))
		say("stocked", nextStocked(t, stocked, key))
	case "pool":
		open("first")
		open("second")
		ahead := nextStocked(t, stocked, key)
		say("stocked", ahead)
		ctx := context.Background()
		locker, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
		if err != nil {
			t.Fatalf("connect to hold the drops: %v", err)
		}
		defer locker.Close(ctx)
		lock, err := locker.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds the drops: %v", err)
		}
		defer lock.Rollback(ctx)
		conns := shared.admin.Config().MaxConns
		for i := range conns {
			t.Run(fmt.Sprintf("held drop %d", i), func(t *testing.T) {
				name := databaseOf(t, Empty(t))
				// A comment locks the database until the transaction ends, and the drop this
				// subtest's cleanup starts waits behind that lock on its admin connection.
				if _, err := lock.Exec(ctx, "comment on database "+name+" is 'held by the stock child'"); err != nil {
					t.Fatalf("lock %s: %v", name, err)
				}
			})
		}
		testwait.Until(t, "a drop on each admin connection", func() (int32, bool) {
			held := shared.admin.Stat().AcquiredConns()
			return held, held == conns
		})
		acquiring := make(chan string, 1)
		stock.Lock()
		stock.aheadAcquiring = func(name string) {
			select {
			case acquiring <- name:
			default:
			}
		}
		stock.Unlock()
		// The take needs no admin connection, and wakes the producer for the next clone.
		if third := open("third"); third != ahead {
			t.Fatalf("the third clone is %s, want %s, the one the stock held ready", third, ahead)
		}
		next := testwait.Receive(t, "the producer starting the stock's next clone", acquiring)
		testwait.Quiet(t, "a clone entering the stock while drops hold every admin connection", stocked, 500*time.Millisecond,
			"the producer waits inside pgxpool's Acquire, which reports nothing a test can read, so only a clone it made would show it did not wait")
		if held := shared.admin.Stat().AcquiredConns(); held != conns {
			t.Fatalf("%d admin connections are held while the producer waits, want the drops' %d", held, conns)
		}
		t.Logf("storetest stock child: let the drops go at %.6f", float64(time.Now().UnixMicro())/1e6)
		if err := lock.Rollback(ctx); err != nil {
			t.Fatalf("let the drops go: %v", err)
		}
		if got := nextStocked(t, stocked, key); got != next {
			t.Errorf("the clone entering the stock is %s, want %s, the one the producer began while drops held the pool", got, next)
		}
		say("waited for the pool", next)
	case "bound":
		held := holdFirstCreate(nil)
		open("first")
		open("second")
		say("in flight", testwait.Receive(t, "the producer's create in flight", held))
	default:
		t.Fatalf("%s=%q names no case", stockChildEnv, child)
	}
}

// stockMarkedKeys are the keys of TestEachStockedCloneOfAKeyIsADatabaseOfItsOwn, each of whose
// templates holds its own key as its one marker row (markedTemplate).
var stockMarkedKeys = []string{
	"the stock's first marked key (TestEachStockedCloneOfAKeyIsADatabaseOfItsOwn)",
	"the stock's second marked key (TestEachStockedCloneOfAKeyIsADatabaseOfItsOwn)",
}

// markedTemplate is a template's migrate that leaves one row in stock_marker, key.
func markedTemplate(key string) func(databaseURL string) error {
	return func(databaseURL string) error {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "create table stock_marker (marker text not null)"); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "insert into stock_marker values ($1)", key)
		return err
	}
}

// markersOf is the marker rows database holds, in order.
func markersOf(t testing.TB, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), "select marker from stock_marker order by marker")
	if err != nil {
		t.Fatalf("read the markers: %v", err)
	}
	markers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the markers: %v", err)
	}
	return markers
}

// Takers of two keys at once, four of each on a stock of two, each get a database of their own,
// a copy of their own key's template: each sees that template's marker row alone, then its own
// write beside it alone, and no database is handed to two takers. Each clone the stocks held
// before the takers began goes to a taker of its own key.
func TestEachStockedCloneOfAKeyIsADatabaseOfItsOwn(t *testing.T) {
	// Not parallel: the stock it turns on is the whole binary's; its takers run beside each other inside it.
	ready(t)
	stocked := stockOn(t, 2)
	for _, key := range stockMarkedKeys {
		openOf(t, key+"/first", key, markedTemplate(key))
		openOf(t, key+"/second", key, markedTemplate(key))
	}
	held := map[string][]string{}
	for len(held[stockMarkedKeys[0]]) < 2 || len(held[stockMarkedKeys[1]]) < 2 {
		clone := testwait.Receive(t, "the stock of each marked key holding two clones", stocked)
		held[clone.key] = append(held[clone.key], clone.name)
	}
	const takers = 4
	var tookMu sync.Mutex
	took := map[string]string{}
	t.Run("takers", func(t *testing.T) {
		takeTogether(t, len(stockMarkedKeys)*takers, func(t testing.TB, i int) {
			key := stockMarkedKeys[i/takers]
			database := OpenFrom(t, key, markedTemplate(key))
			name := database.Pool.Config().ConnConfig.Database
			tookMu.Lock()
			other, twice := took[name]
			if !twice {
				took[name] = key
			}
			tookMu.Unlock()
			if twice {
				t.Errorf("%s was handed to a taker of %q and to one of %q", name, other, key)
			}
			if markers := markersOf(t, database); !slices.Equal(markers, []string{key}) {
				t.Errorf("%s, a clone handed to a taker of %q, holds the markers %q: want its template's alone", name, key, markers)
			}
			own := fmt.Sprintf("written by %s/%s/%d", t.Name(), key, i%takers)
			if _, err := database.Pool.Exec(context.Background(), "insert into stock_marker values ($1)", own); err != nil {
				t.Fatalf("write the taker's own marker: %v", err)
			}
			want := []string{key, own}
			slices.Sort(want)
			if markers := markersOf(t, database); !slices.Equal(markers, want) {
				t.Errorf("%s holds the markers %q after its taker's write: want %q, its template's and its own alone", name, markers, want)
			}
		})
	})
	for _, key := range stockMarkedKeys {
		for _, name := range held[key] {
			if got := took[name]; got != key {
				t.Errorf("%s, which the stock held for %q, was handed to a taker of %q (none where empty)", name, key, got)
			}
		}
	}
}
