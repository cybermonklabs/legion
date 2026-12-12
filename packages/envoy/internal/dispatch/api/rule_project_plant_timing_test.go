//go:build plant

package api

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The recorder and person reader come from references_size_test.go and
// references_size_plant_test.go at 87577952346f6b0cb73806f02ca09603e7bf9b8b.
// Statements come from this build's refs.Closure, including its real loadArtifactNodes call.
// This file is copied unchanged to c62e57598f7327e611e8589535879477cc6c9d2c.
//
//go:embed rule_project_plant_timing_test.go
var ruleProjectPlantTimingSource []byte

const (
	rulePlantPerson   = "bench-reader@seed.invalid"
	rulePlantOutsider = "plant-reader-outside@example.test"
	rulePlantCalls    = 20
)

type rulePlantCase struct{ issue, reader, login string }

var rulePlantCases = []rulePlantCase{
	{"SEED1-2495", "member", rulePlantPerson},
	{"SEED7-1017", "member", rulePlantPerson},
	{"SEED7-1017", "outsider", rulePlantOutsider},
}

func TestThePlantStatementsAtTheBase(t *testing.T) {
	// Not parallel: it measures statement latency on the one restored plant.
	database, _ := openRulePlant(t)
	prepareRulePlantReaders(t, database)
	measureRulePlant(t, database)
}

func openRulePlant(t *testing.T) (*store.Store, string) {
	t.Helper()
	url := os.Getenv("DISPATCH_PLANT_DATABASE_URL")
	if url == "" {
		if os.Getenv("DISPATCH_MEASUREMENT_COMMIT") != "" || os.Getenv("DISPATCH_PLANT_COPY") != "" || os.Getenv("DISPATCH_PLANT_SKIP_FILL_TABLE") != "" {
			t.Fatal("a plant measurement was requested without DISPATCH_PLANT_DATABASE_URL; the measurement must not skip")
		}
		t.Skip("DISPATCH_PLANT_DATABASE_URL must name an isolated restore of the required plant")
	}
	if os.Getenv("DISPATCH_PLANT_COPY") != "plant-4-20261203a" {
		t.Fatal("DISPATCH_PLANT_COPY must be plant-4-20261203a; this measurement admits no substitute corpus")
	}
	commit := os.Getenv("DISPATCH_MEASUREMENT_COMMIT")
	if len(commit) != 40 || strings.Trim(commit, "0123456789abcdef") != "" {
		t.Fatal("set DISPATCH_MEASUREMENT_COMMIT to the full source commit used to build this test binary")
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				if commit != "" && commit != setting.Value {
					t.Fatalf("DISPATCH_MEASUREMENT_COMMIT=%s differs from the built revision %s", commit, setting.Value)
				}
			}
		}
	}
	fmt.Printf("c-plant4-cost: build: commit=%s timing_sha256=%x machine=%s copy=plant-4-20261203a\n",
		commit, sha256.Sum256(ruleProjectPlantTimingSource), os.Getenv("DISPATCH_MEASUREMENT_MACHINE"))
	database, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatalf("open the isolated plant: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the restored plant: %v", err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
		config.ConnConfig.RuntimeParams["jit"] = "off"
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "auto"
	})
	for _, held := range []struct {
		table string
		least int64
	}{
		{"issues", 15200}, {"artifacts", 120138}, {"refs", 1172069}, {"block_refs", 1463200},
	} {
		var rows int64
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from public.`+pgx.Identifier{held.table}.Sanitize()).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("c-plant4-cost: corpus: table=%s rows=%d\n", held.table, rows)
		if rows < held.least {
			t.Fatalf("%s holds %d rows, fewer than the required plant's predecessor (%d)", held.table, rows, held.least)
		}
	}
	var documents int64
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = 'SEED7-1017'`).Scan(&documents); err != nil || documents < 1800 {
		t.Fatalf("the required heavy issue holds %d own documents, want at least 1800: %v", documents, err)
	}
	return database, commit
}

func prepareRulePlantReaders(t *testing.T, database *store.Store) {
	t.Helper()
	seedPeople(t, database, "alice", rulePlantPerson, rulePlantOutsider)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SEED1', 'person', $1, '{"kind":"user","id":"alice"}') on conflict do nothing`, rulePlantPerson); err != nil {
		t.Fatal(err)
	}
	var private int
	if err := database.Pool.QueryRow(ctx, `select count(*) from projects where visibility <> 'public' or closing_since is not null`).Scan(&private); err != nil || private != 0 {
		t.Fatalf("the fresh restore must have every project public; found %d private or closing projects: %v", private, err)
	}
	for _, login := range []string{rulePlantPerson, rulePlantOutsider} {
		viewer := personViewer(t, database, login)
		if !viewer.Open || !viewer.ReadsEveryRow() {
			t.Fatalf("%s is not a full member on the all-public fast path", login)
		}
		if login == rulePlantOutsider && len(viewer.Lists) != 0 {
			t.Fatalf("the added full member is on project lists %v, want no list", viewer.Lists)
		}
	}
}

type rulePlantStatement struct {
	family, sql string
	arguments   []any
}

type rulePlantRecorder struct {
	store.Queryer
	sent []rulePlantStatement
}

func (r *rulePlantRecorder) keep(sql string, arguments []any) {
	family := ""
	// Role probes share ClosureTag with the hot statements, so their position cannot identify a direction.
	if strings.HasPrefix(sql, refs.ClosureTag) {
		statement := strings.TrimSpace(strings.TrimPrefix(sql, refs.ClosureTag))
		switch {
		case strings.HasPrefix(statement, "with own_documents as (") && strings.Contains(statement, "sources (kind, id) as ("):
			family = "out"
		case strings.HasPrefix(statement, "with own_documents as (") && strings.Contains(statement, "targets (kind, id) as (") && strings.Contains(statement, "keys (kind, ids) as ("):
			family = "in"
		case strings.Contains(statement, "from artifacts a") && strings.Contains(statement, "latest.authors"):
			family = "loadArtifactNodes"
		}
	}
	r.sent = append(r.sent, rulePlantStatement{family: family, sql: sql, arguments: arguments})
}

func (r *rulePlantRecorder) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	r.keep(sql, arguments)
	return r.Queryer.Query(ctx, sql, arguments...)
}

func (r *rulePlantRecorder) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	r.keep(sql, arguments)
	return r.Queryer.QueryRow(ctx, sql, arguments...)
}

func recordRulePlantStatements(t *testing.T, ctx context.Context, tx pgx.Tx, subject rulePlantCase) []rulePlantStatement {
	t.Helper()
	recorder := &rulePlantRecorder{Queryer: tx}
	who := model.Actor{Kind: "user", ID: subject.login, Proven: true}
	if _, err := refs.Closure(ctx, recorder, who, subject.issue, text.NewOrigins("https://dispatch.seed.invalid")); err != nil {
		t.Fatalf("record the production closure for %s as %s: %v", subject.issue, subject.reader, err)
	}
	var statements []rulePlantStatement
	for _, family := range []string{"in", "out", "loadArtifactNodes"} {
		var found []rulePlantStatement
		for _, statement := range recorder.sent {
			if statement.family == family {
				found = append(found, statement)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the production closure for %s as %s sent %d %s statements, want one", subject.issue, subject.reader, len(found), family)
		}
		statements = append(statements, found[0])
	}
	return statements
}

func runRulePlantStatement(ctx context.Context, tx pgx.Tx, statement rulePlantStatement) (time.Duration, int64, error) {
	began := time.Now()
	rows, err := tx.Query(ctx, statement.sql, statement.arguments...)
	if err != nil {
		return 0, 0, err
	}
	var count int64
	for rows.Next() {
		count++
	}
	rows.Close()
	return time.Since(began), count, rows.Err()
}

type rulePlantReading struct {
	median time.Duration
	sqlSum [32]byte
}

func measureRulePlantPhase(t *testing.T, database, requests *store.Store, phase string) map[string]rulePlantReading {
	t.Helper()
	readings := map[string]rulePlantReading{}
	for _, subject := range rulePlantCases {
		viewer := personViewer(t, database, subject.login)
		if !viewer.Open || (phase == "private" && viewer.SeesProject("SEED1") != (subject.reader == "member")) {
			t.Fatalf("the %s reader has the wrong viewer for phase %s", subject.reader, phase)
		}
		ctx := store.WithViewer(context.Background(), viewer)
		tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer tx.Rollback(ctx)
			var role, mode, jit string
			if err := tx.QueryRow(ctx, `select current_user, current_setting('plan_cache_mode'), current_setting('jit')`).Scan(&role, &mode, &jit); err != nil {
				t.Fatal(err)
			}
			if role != store.RequestRole || mode != "auto" || jit != "off" {
				t.Fatalf("the statement connection runs role=%s plan_cache_mode=%s jit=%s", role, mode, jit)
			}
			statements := recordRulePlantStatements(t, ctx, tx, subject)
			for _, statement := range statements {
				key := subject.issue + "/" + subject.reader + "/" + statement.family
				for range 3 {
					if _, _, err := runRulePlantStatement(ctx, tx, statement); err != nil {
						t.Fatalf("warm %s: %v", key, err)
					}
				}
				calls := make([]time.Duration, rulePlantCalls)
				for index := range calls {
					elapsed, rows, err := runRulePlantStatement(ctx, tx, statement)
					if err != nil || elapsed <= 0 {
						t.Fatalf("%s %s call %d: elapsed=%s rows=%d: %v", phase, key, index+1, elapsed, rows, err)
					}
					calls[index] = elapsed
					fmt.Printf("c-plant4-cost: call: phase=%s issue=%s viewer=%s statement=%s call=%d rows=%d milliseconds=%.3f\n",
						phase, subject.issue, subject.reader, statement.family, index+1, rows, rulePlantMilliseconds(elapsed))
				}
				slices.Sort(calls)
				median := calls[len(calls)/2-1] + (calls[len(calls)/2]-calls[len(calls)/2-1])/2
				if _, duplicate := readings[key]; duplicate {
					t.Fatalf("duplicate timing series %s", key)
				}
				reading := rulePlantReading{median: median, sqlSum: sha256.Sum256([]byte(statement.sql))}
				readings[key] = reading
				fmt.Printf("c-plant4-cost: median: phase=%s issue=%s viewer=%s statement=%s calls=%d milliseconds=%.3f statement_sha256=%x\n",
					phase, subject.issue, subject.reader, statement.family, len(calls), rulePlantMilliseconds(median), reading.sqlSum)
			}
		}()
	}
	if len(readings) != 9 {
		t.Fatalf("phase %s measured %d series, want nine", phase, len(readings))
	}
	return readings
}

func measureRulePlant(t *testing.T, database *store.Store) map[string]float64 {
	t.Helper()
	requests := storetest.Request(t, database)
	public := measureRulePlantPhase(t, database, requests, "public")
	makeRLSPrivate(t, database, events.NewBroker(), "SEED1")
	private := measureRulePlantPhase(t, database, requests, "private")
	ratios := make(map[string]float64, 9)
	for _, subject := range rulePlantCases {
		for _, family := range []string{"in", "out", "loadArtifactNodes"} {
			key := subject.issue + "/" + subject.reader + "/" + family
			before, beforeFound := public[key]
			after, afterFound := private[key]
			if !beforeFound || !afterFound || before.median <= 0 || after.median <= 0 {
				t.Errorf("%s has no pair of nonempty timing series", key)
				continue
			}
			ratio := float64(after.median) / float64(before.median)
			ratios[key] = ratio
			fmt.Printf("c-plant4-cost: ratio: issue=%s viewer=%s statement=%s public_ms=%.3f private_ms=%.3f ratio=%.6f\n",
				subject.issue, subject.reader, family, rulePlantMilliseconds(before.median), rulePlantMilliseconds(after.median), ratio)
			if before.sqlSum != after.sqlSum {
				t.Errorf("%s changed its production statement text between the public and private series", key)
			}
		}
	}
	return ratios
}

func rulePlantMilliseconds(elapsed time.Duration) float64 {
	return float64(elapsed) / float64(time.Millisecond)
}
