package store_test

// row_security_controls_test.go holds the controls of the row-security differential run
// (INFRA-7193 R3): each plants a fault the run exists to catch, or takes away what it reads, and
// requires the run to fail for that reason, so a clean run is one that could have failed.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestRowSecurityDifferentialRunCatchesAPolicyOnTheWrongColumn plants a policy that judges a
// check result by the issue of its check in place of its own issue
// (testdata/row_security_faults/wrong_column.sql) in a scratch database, beside a clean one holding
// the same world, and requires the run over check_results to find nothing on the clean database,
// to fail on the faulted one naming check_results, a read path and a row, and to expect the same
// rows of both: the expected answer comes from the generator's record, which the policy cannot
// move.
func TestRowSecurityDifferentialRunCatchesAPolicyOnTheWrongColumn(t *testing.T) {
	t.Parallel()
	fault, err := os.ReadFile(filepath.Join("testdata", "row_security_faults", "wrong_column.sql"))
	if err != nil {
		t.Fatal(err)
	}
	world := rsWorldWhereACallerSeesOneOfTwoProjects(t)
	runs := map[string]*rsRun{}
	for _, name := range []string{"clean", "faulted"} {
		database := store.OpenMigratedForTest(t)
		if name == "faulted" {
			if _, err := database.Pool.Exec(context.Background(), string(fault)); err != nil {
				t.Fatalf("plant the wrong column: %v", err)
			}
		}
		run := newRSRun(t, world, database, newRSTally())
		run.restrict("check_results")
		run.readAll([]rsReader{readQuery, readQueryRow})
		runs[name] = run
	}
	clean, faulted := runs["clean"], runs["faulted"]
	if len(clean.findings) > 0 || len(clean.unknown) > 0 {
		t.Fatalf("seed %d: the clean database's check_results differ from the rule, so the control proves nothing:\n%v\n%v", world.seed, clean.findings, clean.unknown)
	}
	if len(faulted.findings) == 0 {
		t.Fatalf("seed %d: the run found nothing on a policy of check_results that reads check_issue_key: it cannot see a wrong column", world.seed)
	}
	for _, finding := range faulted.findings {
		if !strings.Contains(finding.statement, "check_results") || finding.path == "" || finding.row == "" || finding.detail != "" {
			t.Errorf("a finding on the wrong column does not name check_results, its read path and a row: %s", finding)
		}
	}
	t.Logf("seed %d: the wrong column is caught, %d findings, the first: %s", world.seed, len(faulted.findings), faulted.findings[0])
	for _, caller := range world.callers {
		for _, statement := range clean.statements {
			if want, got := clean.expected(caller, statement, false), faulted.expected(caller, statement, false); !maps.Equal(want, got) {
				t.Errorf("seed %d, %s, %s: the expected answer moves with the policy (clean %v, faulted %v)", world.seed, caller.name, statement.name, want, got)
			}
		}
	}
}

// rsWorldWhereACallerSeesOneOfTwoProjects is the world of the first seed in which some caller sees
// one project and not another, so a check result of the hidden project whose check is the visible
// project's issue leaks to that caller under a policy on the wrong column.
func rsWorldWhereACallerSeesOneOfTwoProjects(t *testing.T) *rsWorld {
	t.Helper()
	for seed := uint64(1); seed < 100; seed++ {
		world := newRSWorld(seed)
		for _, caller := range world.callers {
			for _, hidden := range world.projects {
				for _, seen := range world.projects {
					if world.callerSees(caller, seen.key) && !world.callerSees(caller, hidden.key) {
						return world
					}
				}
			}
		}
	}
	t.Fatal("no seed below 100 makes a caller who sees one project and not another")
	return nil
}

// restrict narrows the run to the statements and the secured table of table alone.
func (r *rsRun) restrict(table string) {
	var statements []rsStatement
	for _, statement := range r.statements {
		if statement.table == table {
			statements = append(statements, statement)
		}
	}
	r.statements = statements
	var tables []rsTable
	for _, candidate := range r.tables {
		if candidate.name == table {
			tables = append(tables, candidate)
		}
	}
	r.tables = tables
}

// TestRowSecurityDifferentialRunNamesAReadMethodItNeverCalls plants a read method no reader calls,
// (*Store).IssueTitles (testdata/row_security_faults/unvisited_read_method.go.txt), in a scratch
// copy of package store, and requires the path check to name it while the lists do not class it,
// and the coverage check to name it as a read path that ran no call once rsReadPaths lists it.
func TestRowSecurityDifferentialRunNamesAReadMethodItNeverCalls(t *testing.T) {
	t.Parallel()
	const planted = "(*Store).IssueTitles"
	scratch := t.TempDir()
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		copyFile(t, source, filepath.Join(scratch, source))
	}
	copyFile(t, filepath.Join("testdata", "row_security_faults", "unvisited_read_method.go.txt"), filepath.Join(scratch, "zz_unvisited_read_method.go"))
	api := rsStoreAPIOf(t, scratch)
	refusals := rsPathRefusals(api)
	if !slices.ContainsFunc(refusals, func(line string) bool { return strings.HasPrefix(line, planted+" ") }) {
		t.Fatalf("the path check does not name %s, a read method no list classes; it answers:\n%s", planted, strings.Join(refusals, "\n"))
	}
	if len(refusals) != 1 {
		t.Errorf("the path check of the planted copy names more than the planted method:\n%s", strings.Join(refusals, "\n"))
	}
	tally := newRSTally()
	for _, path := range rsReadPaths {
		tally.call(1, path)
	}
	coverage := rsCoverageRefusals(tally, append(slices.Clone(rsReadPaths), planted))
	if !slices.Contains(coverage, "the read path "+planted+" ran no call") {
		t.Fatalf("the coverage check does not name %s, a listed read path no reader calls; it answers:\n%s", planted, strings.Join(coverage, "\n"))
	}
	for _, line := range coverage {
		if strings.HasPrefix(line, "the read path ") && !strings.Contains(line, planted) {
			t.Errorf("the coverage check names a read path the tally counted: %s", line)
		}
	}
}

// copyFile copies from to to, failing t.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRowSecurityDifferentialRunAnswersUnknownForAnEmptyGenerator runs the differential run over a
// world the generator left empty (no person, no project, no caller) and requires its coverage
// check to answer UNKNOWN for each thing it enumerated none of: worlds, callers, rows, each read
// path and each class, rather than pass.
func TestRowSecurityDifferentialRunAnswersUnknownForAnEmptyGenerator(t *testing.T) {
	t.Parallel()
	tally := newRSTally()
	run := newRSRun(t, &rsWorld{seed: 0}, store.OpenMigratedForTest(t), tally)
	run.readAll(rsReaders)
	refusals := rsCoverageRefusals(tally, rsReadPaths)
	want := []string{"the generator made no world with a project", "the generator made no caller", "the generator recorded no row"}
	for _, path := range rsReadPaths {
		want = append(want, "the read path "+path+" ran no call")
	}
	for _, class := range rsClasses() {
		if class == store.RowSecurityNoPrivilege {
			want = append(want, "no table of class X was read, so none was seen refused")
		} else {
			want = append(want, "no table of class "+string(class)+" held a row")
		}
	}
	for _, line := range want {
		if !slices.Contains(refusals, line) {
			t.Errorf("an empty generator's run does not say %q; it answers:\n%s", line, strings.Join(refusals, "\n"))
		}
	}
	if len(run.findings) > 0 {
		t.Errorf("an empty generator's run found differences in what it never read: %v", run.findings)
	}
}

// rsRefusalProbes calls each method rsNotReadPaths classes rsRefused on a request pool and
// answers its error; AcquireAllIdle, which returns none, answers store.ErrRequestPoolRefuses where
// it handed out no connection and an error naming what it handed out otherwise.
var rsRefusalProbes = map[string]func(ctx context.Context, pool *store.Pool) error{
	"(*Pool).Acquire": func(ctx context.Context, pool *store.Pool) error {
		conn, err := pool.Acquire(ctx)
		if conn != nil {
			conn.Release()
		}
		return err
	},
	"(*Pool).AcquireAllIdle": func(ctx context.Context, pool *store.Pool) error {
		if conns := pool.AcquireAllIdle(ctx); len(conns) > 0 {
			for _, conn := range conns {
				conn.Release()
			}
			return fmt.Errorf("handed out %d idle connections", len(conns))
		}
		return store.ErrRequestPoolRefuses
	},
	"(*Pool).AcquireFunc": func(ctx context.Context, pool *store.Pool) error {
		return pool.AcquireFunc(ctx, func(*pgxpool.Conn) error { return nil })
	},
	"(*Pool).Compaction": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.Compaction()
		return err
	},
	"(*Pool).CopyFrom": func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.CopyFrom(ctx, pgx.Identifier{"issues"}, []string{"key"}, pgx.CopyFromRows(nil))
		return err
	},
	"(*Pool).Dedicated": func(ctx context.Context, pool *store.Pool) error {
		conn, err := pool.Dedicated(ctx, "row-security-probe")
		if conn != nil {
			conn.Close(ctx)
		}
		return err
	},
	"(*Pool).Healthy": func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.Healthy(ctx)
		return err
	},
	"(*Pool).HealthyOn": func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.HealthyOn(ctx, clock.Real())
		return err
	},
	"(*Pool).HealthyOnBy": func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.HealthyOnBy(ctx, clock.Real(), clock.Deadline{})
		return err
	},
	"(*Pool).HealthyWithin": func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.HealthyWithin(ctx, time.Second)
		return err
	},
	"(*Pool).Horizon": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.Horizon()
		return err
	},
	"(*Pool).Leases": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.Leases()
		return err
	},
	"(*Pool).Listener": func(ctx context.Context, pool *store.Pool) error {
		conn, err := pool.Listener(ctx)
		if conn != nil {
			conn.Close(ctx)
		}
		return err
	},
	"(*Pool).Outbox": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.Outbox()
		return err
	},
	"(*Pool).RoomAppends": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.RoomAppends()
		return err
	},
	"(*Pool).Rooms": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.Rooms()
		return err
	},
	"(*Pool).TextTrees": func(_ context.Context, pool *store.Pool) error {
		_, err := pool.TextTrees()
		return err
	},
}

// TestRowSecurityRefusesEveryConnectionOnTheRequestPool holds the reason rsNotReadPaths gives for
// each method it classes rsRefused: called on a request pool under a viewer, the method answers
// store.ErrRequestPoolRefuses, so no statement goes through it outside the viewer's settings.
// Every method of that reason has a probe, and every probe names a method of that reason.
func TestRowSecurityRefusesEveryConnectionOnTheRequestPool(t *testing.T) {
	t.Parallel()
	ctx := store.WithViewer(store.WithTransactionTracking(context.Background()), seesNothing)
	database := store.OpenMigratedForTest(t)
	pool, err := store.OpenRequestPoolForTest(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	probed := 0
	for _, name := range slices.Sorted(maps.Keys(rsNotReadPaths)) {
		if rsNotReadPaths[name] != rsRefused {
			continue
		}
		probe, ok := rsRefusalProbes[name]
		if !ok {
			t.Errorf("rsNotReadPaths classes %s as refused on the request pool, and no probe of rsRefusalProbes holds it to that", name)
			continue
		}
		probed++
		if err := probe(ctx, pool); !errors.Is(err, store.ErrRequestPoolRefuses) {
			t.Errorf("%s on the request pool answers %v, not store.ErrRequestPoolRefuses", name, err)
		}
	}
	for name := range rsRefusalProbes {
		if rsNotReadPaths[name] != rsRefused {
			t.Errorf("rsRefusalProbes probes %s, which rsNotReadPaths does not class as refused on the request pool", name)
		}
	}
	if probed == 0 {
		t.Error("UNKNOWN: no method is classed as refused on the request pool, so none was probed")
	}
}

// seesNothing is a viewer that sees no project: the refusals come before any statement, whatever
// the viewer sees.
var seesNothing = model.Viewer{Person: "nobody@example.com", Open: true, AnyPrivate: true}
