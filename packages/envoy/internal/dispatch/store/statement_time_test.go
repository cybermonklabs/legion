package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgtrace"
	"github.com/sjawhar/envoy/poolguard"
)

type statementSeriesKeyTest struct {
	module    string
	statement string
}

type statementObservation struct {
	count int64
	sum   float64
}

func readStatementSeries(t *testing.T, registry *metrics.Registry) map[statementSeriesKeyTest]statementObservation {
	t.Helper()
	out := map[statementSeriesKeyTest]statementObservation{}
	for line := range strings.SplitSeq(string(registry.Text(StatementDurationMetric)), "\n") {
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		var suffix string
		var rest string
		var ok bool
		if rest, ok = strings.CutPrefix(line, StatementDurationMetric+"_count{"); ok {
			suffix = "_count"
		} else if rest, ok = strings.CutPrefix(line, StatementDurationMetric+"_sum{"); ok {
			suffix = "_sum"
		} else {
			continue
		}
		cut := strings.LastIndexByte(rest, '}')
		if cut < 0 {
			continue
		}
		labelsPart := rest[:cut]
		valStr := strings.TrimSpace(rest[cut+1:])
		var key statementSeriesKeyTest
		for pair := range strings.SplitSeq(labelsPart, ",") {
			k, v, found := strings.Cut(pair, "=")
			if !found {
				continue
			}
			unquoted, err := strconv.Unquote(v)
			if err != nil {
				continue
			}
			switch k {
			case "module":
				key.module = unquoted
			case "statement":
				key.statement = unquoted
			}
		}
		obs := out[key]
		if suffix == "_count" {
			n, err := strconv.ParseInt(valStr, 10, 64)
			if err != nil {
				t.Fatalf("parse count in %q: %v", line, err)
			}
			obs.count = n
		} else {
			f, err := strconv.ParseFloat(valStr, 64)
			if err != nil {
				t.Fatalf("parse sum in %q: %v", line, err)
			}
			obs.sum = f
		}
		out[key] = obs
	}
	return out
}

func statementCountDelta(before, after map[statementSeriesKeyTest]statementObservation, module, fnPrefix string) (int64, float64) {
	var count int64
	var sum float64
	for k, afterObs := range after {
		if k.module != module {
			continue
		}
		if fnPrefix != "" && !strings.HasPrefix(k.statement, fnPrefix+"/") {
			continue
		}
		b := before[k]
		if d := afterObs.count - b.count; d > 0 {
			count += d
			sum += afterObs.sum - b.sum
		}
	}
	return count, sum
}

func TestStatementTimerObservesAFailedConnectStatement(t *testing.T) {
	t.Parallel()
	timer := newStatementTimer()
	registry := metrics.New()
	timer.observe(registry)
	ctx := timer.TraceConnectStart(context.Background(), pgx.TraceConnectStartData{})
	want := errors.New("the connection setup failed")
	err := pgtrace.UntracedConnect(ctx, "select 1 as failed_connect_statement", func(context.Context) error {
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("the setup returned %v, want its original failure", err)
	}
	key := statementSeriesKeyTest{module: "store", statement: "TestStatementTimerObservesAFailedConnectStatement/" + StatementFingerprint("select 1 as failed_connect_statement")}
	if count := readStatementSeries(t, registry)[key].count; count != 1 {
		t.Fatalf("a failed setup has %d observations, want 1", count)
	}
}

func TestStatementTimerPreservesFallbackContextAfterEnd(t *testing.T) {
	t.Parallel()
	for _, decorated := range []bool{false, true} {
		name := "direct"
		if decorated {
			name = "decorated"
		}
		t.Run(name, func(t *testing.T) {
			timer := newStatementTimer()
			registry := metrics.New()
			timer.observe(registry)

			type parentValueKey struct{}
			type decorationKey struct{}
			firstDeadline := time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
			secondDeadline := firstDeadline.Add(time.Hour)
			firstParent, cancelFirst := context.WithDeadline(context.WithValue(context.Background(), parentValueKey{}, "first"), firstDeadline)
			firstData := pgx.TraceQueryStartData{SQL: "select 1 as retained_first_parent"}
			firstStarted := time.Now()
			first := timer.TraceQueryStart(firstParent, nil, firstData)
			firstChild, cancelFirstChild := context.WithCancel(first)
			defer func() {
				cancelFirst()
				cancelFirstChild()
			}()
			firstEnd := first
			if decorated {
				firstEnd = context.WithValue(first, decorationKey{}, true)
			}
			firstDone, firstChildDone := firstParent.Done(), firstChild.Done()

			checkContext := func(stage string, ctx context.Context, value string, deadline time.Time, done <-chan struct{}, wantErr error) {
				t.Helper()
				defer func() {
					if recovered := recover(); recovered != nil {
						t.Errorf("%s: retained context panicked: %v", stage, recovered)
					}
				}()
				if got := ctx.Value(parentValueKey{}); got != value {
					t.Errorf("%s: parent value = %v, want %q", stage, got, value)
				}
				if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
					t.Errorf("%s: deadline = %v, %v, want %v, true", stage, got, ok, deadline)
				}
				if got := ctx.Done(); got != done {
					t.Errorf("%s: cancellation channel changed", stage)
				}
				if got := ctx.Err(); got != wantErr {
					t.Errorf("%s: cancellation error = %v, want %v", stage, got, wantErr)
				}
				select {
				case <-ctx.Done():
					if wantErr == nil {
						t.Errorf("%s: context canceled before its parent", stage)
					}
				default:
					if wantErr != nil {
						t.Errorf("%s: context did not cancel with its parent", stage)
					}
				}
			}
			checkFirst := func(stage string, wantErr error) {
				t.Helper()
				checkContext(stage+" start", first, "first", firstDeadline, firstDone, wantErr)
				checkContext(stage+" end", firstEnd, "first", firstDeadline, firstDone, wantErr)
				checkContext(stage+" child", firstChild, "first", firstDeadline, firstChildDone, wantErr)
			}
			firstKey := statementSeriesKeyTest{module: "store", statement: "TestStatementTimerPreservesFallbackContextAfterEnd/" + StatementFingerprint(firstData.SQL)}
			secondData := pgx.TraceQueryStartData{SQL: "select 1 as retained_second_parent"}
			secondKey := statementSeriesKeyTest{module: "store", statement: "TestStatementTimerPreservesFallbackContextAfterEnd/" + StatementFingerprint(secondData.SQL)}
			var firstElapsed, secondElapsed time.Duration
			checkObservations := func(wantFirst, wantSecond int64) {
				t.Helper()
				observations := readStatementSeries(t, registry)
				for _, row := range []struct {
					key     statementSeriesKeyTest
					count   int64
					elapsed time.Duration
				}{
					{firstKey, wantFirst, firstElapsed},
					{secondKey, wantSecond, secondElapsed},
				} {
					got := observations[row.key]
					if got.count != row.count {
						t.Errorf("%s: observations = %d, want %d", row.key.statement, got.count, row.count)
					}
					if math.IsNaN(got.sum) || math.IsInf(got.sum, 0) || got.sum < 0 || got.sum > row.elapsed.Seconds() {
						t.Errorf("%s: observed duration = %v, want between 0 and %v", row.key.statement, got.sum, row.elapsed.Seconds())
					}
					delete(observations, row.key)
				}
				if len(observations) != 0 {
					t.Errorf("unexpected statement observations: %v", observations)
				}
			}

			checkFirst("before end", nil)
			timer.TraceQueryEnd(firstEnd, nil, pgx.TraceQueryEndData{})
			firstElapsed = time.Since(firstStarted)
			checkObservations(1, 0)
			checkFirst("after end", nil)

			secondParent, cancelSecond := context.WithDeadline(context.WithValue(context.Background(), parentValueKey{}, "second"), secondDeadline)
			secondStarted := time.Now()
			second := timer.TraceQueryStart(secondParent, nil, secondData)
			secondChild, cancelSecondChild := context.WithCancel(second)
			defer func() {
				cancelSecond()
				cancelSecondChild()
			}()
			secondEnd := second
			if decorated {
				secondEnd = context.WithValue(second, decorationKey{}, true)
			}
			secondDone, secondChildDone := secondParent.Done(), secondChild.Done()
			checkSecond := func(stage string, wantErr error) {
				t.Helper()
				checkContext(stage+" start", second, "second", secondDeadline, secondDone, wantErr)
				checkContext(stage+" end", secondEnd, "second", secondDeadline, secondDone, wantErr)
				checkContext(stage+" child", secondChild, "second", secondDeadline, secondChildDone, wantErr)
			}

			checkFirst("during later query", nil)
			checkSecond("during later query", nil)
			cancelFirst()
			checkFirst("after first parent cancellation", context.Canceled)
			checkSecond("after first parent cancellation", nil)
			checkObservations(1, 0)

			timer.TraceQueryEnd(secondEnd, nil, pgx.TraceQueryEndData{})
			secondElapsed = time.Since(secondStarted)
			checkObservations(1, 1)
			checkFirst("after later end", context.Canceled)
			checkSecond("after later end", nil)
			cancelSecond()
			checkFirst("after both parent cancellations", context.Canceled)
			checkSecond("after both parent cancellations", context.Canceled)
			checkObservations(1, 1)
		})
	}
}

func TestStatementFingerprintIgnoresValues(t *testing.T) {
	t.Parallel()

	inList := func(n int) string {
		parts := make([]string, n)
		for i := range n {
			parts[i] = fmt.Sprintf("$%d", i+1)
		}
		return "select id from issues where id in (" + strings.Join(parts, ", ") + ")"
	}
	valuesList := func(n int) string {
		rows := make([]string, n)
		for i := range n {
			rows[i] = fmt.Sprintf("($%d, $%d)", 2*i+1, 2*i+2)
		}
		return "insert into t (a, b) values " + strings.Join(rows, ", ")
	}
	typedValuesList := func(n int) string {
		rows := make([]string, n)
		for i := range n {
			rows[i] = fmt.Sprintf("($%d::int, $%d::text)", 2*i+1, 2*i+2)
		}
		return "insert into t (a, b) values " + strings.Join(rows, ", ")
	}
	repeatJoined := func(term, sep string, n int) string {
		parts := make([]string, n)
		for i := range n {
			parts[i] = term
		}
		return strings.Join(parts, sep)
	}
	partition := func(key string) string { return "meaning_vectors_p_" + key }
	partitionTable := func(key string) string { return pgx.Identifier{"public", partition(key)}.Sanitize() }
	createPartition := func(key string) string {
		return "create table " + partitionTable(key) + " (like public.meaning_vectors including all)"
	}
	constrainPartition := func(key string) string {
		return "alter table " + partitionTable(key) + " add constraint " + pgx.Identifier{partition(key) + "_project_check"}.Sanitize() +
			" check (project_key = '" + strings.ToUpper(key) + "')"
	}
	attachPartition := func(key string) string {
		return "alter table public.meaning_vectors attach partition " + partitionTable(key) + " for values in ('" + strings.ToUpper(key) + "')"
	}
	buildPartitionIndex := func(key string) string {
		return "create index concurrently if not exists " + pgx.Identifier{partition(key) + "_hnsw"}.Sanitize() + " on " + partitionTable(key) +
			" using hnsw (embedding_prefix halfvec_cosine_ops)\n\t\twith (m = 16, ef_construction = 64)"
	}
	dropPartitionIndex := func(key string) string {
		return "drop index concurrently if exists " + pgx.Identifier{"public", partition(key) + "_hnsw"}.Sanitize()
	}
	const freeze = "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) "

	samePairs := []struct {
		name string
		a, b string
	}{
		{
			name: "two literal numbers",
			a:    "select id from issues where number = 1 and priority = 2.5",
			b:    "select id from issues where number = 9999 and priority = 1e-3",
		},
		{
			name: "two string literals including escaped and dollar-quoted",
			a:    "select id from issues where title = 'hello' and body = 'it''s fine'",
			b:    "select id from issues where title = 'world' and body = $$something else$$",
		},
		{
			name: "IN list of 3 and of 30 placeholders",
			a:    inList(3),
			b:    inList(30),
		},
		{
			name: "VALUES list of 2 and of 20 rows",
			a:    valuesList(2),
			b:    valuesList(20),
		},
		{
			name: "typed VALUES list of 2 and of 20 rows",
			a:    typedValuesList(2),
			b:    typedValuesList(20),
		},
		{
			name: "comments dropped (line and nested block)",
			a:    "select id from issues where key = $1",
			b:    "/* outer /* inner */ comment */ select id -- line comment\n from issues where key = $1",
		},
		{
			name: "extra whitespace and keyword casing",
			a:    "select id from issues where key = $1",
			b:    "  SELECT\t\tid\n\nFROM   issues\r\nWHERE   key=$1  ",
		},
		{
			name: "repeated sum sequence at top level (1 vs 5)",
			a:    "select " + repeatJoined("(select count(*) from a where x = 'old') + (select count(*) from b where y = 'old')", " + ", 1),
			b:    "select " + repeatJoined("(select count(*) from a where x = 'old') + (select count(*) from b where y = 'old')", " + ", 5),
		},
		{
			name: "repeated sum sequence inside parentheses (1 vs 5)",
			a:    "select (" + repeatJoined("a + b", " + ", 1) + ") from t",
			b:    "select (" + repeatJoined("a + b", " + ", 5) + ") from t",
		},
		{
			name: "repeated or sequence at top level (1 vs 5)",
			a:    "select id from t where " + repeatJoined("repo = 'a' or url = 'b'", " or ", 1),
			b:    "select id from t where " + repeatJoined("repo = 'a' or url = 'b'", " or ", 5),
		},
		{
			name: "repeated or sequence inside parentheses (1 vs 5)",
			a:    "select id from t where (" + repeatJoined("a = $1", " or ", 1) + ") and active = true",
			b:    "select id from t where (" + repeatJoined("a = $1", " or ", 5) + ") and active = true",
		},
		{
			name: "repeated and sequence at top level (1 vs 5)",
			a:    "select id from t where " + repeatJoined("a = $1 and b = $2", " and ", 1) + " order by id",
			b:    "select id from t where " + repeatJoined("a = $1 and b = $2", " and ", 5) + " order by id",
		},
		{
			name: "repeated and sequence inside parentheses (1 vs 5)",
			a:    "select id from t where (" + repeatJoined("a = $1", " and ", 1) + ") or fallback = true",
			b:    "select id from t where (" + repeatJoined("a = $1", " and ", 5) + ") or fallback = true",
		},
		{
			name: "repeated union all sequence at top level (1 vs 5)",
			a:    repeatJoined("select id from t where k = $1", " union all ", 1),
			b:    repeatJoined("select id from t where k = $1", " union all ", 5),
		},
		{
			name: "repeated union all sequence inside parentheses (1 vs 5)",
			a:    "select count(*) from (" + repeatJoined("select id from t where k = $1", " union all ", 1) + ") u",
			b:    "select count(*) from (" + repeatJoined("select id from t where k = $1", " union all ", 5) + ") u",
		},
		{
			name: "repeated comma sequence inside brackets (overwriteArguments)",
			a:    "select cardinality(array[$1::int])",
			b:    "select cardinality(array[$1::int,$2::int,$3::int,$4::int,$5::int])",
		},
		{
			name: "repeated case when arms",
			a:    "select case lower(repo) when 'a/b' then 'c/d' else repo end from pr",
			b:    "select case lower(repo) when 'a/b' then 'c/d' when 'e/f' then 'g/h' when 'i/j' then 'k/l' else repo end from pr",
		},
		{
			name: "a project's partition, of two projects",
			a:    createPartition("acme"),
			b:    createPartition("infra2"),
		},
		{
			name: "a project's partition constraint, of two projects",
			a:    constrainPartition("acme"),
			b:    constrainPartition("infra2"),
		},
		{
			name: "the attach of a project's partition, of two projects",
			a:    attachPartition("acme"),
			b:    attachPartition("infra2"),
		},
		{
			name: "the index build of a project's partition, of two projects",
			a:    buildPartitionIndex("acme"),
			b:    buildPartitionIndex("infra2"),
		},
		{
			name: "the drop of a project's leftover index, of two projects",
			a:    dropPartitionIndex("acme"),
			b:    dropPartitionIndex("infra2"),
		},
		{
			name: "the freeze of two tables, one whose names hold a space and a quote",
			a:    freeze + partitionTable("acme"),
			b:    freeze + pgx.Identifier{"tenant two", `vectors "b"`}.Sanitize(),
		},
		{
			name: "two statements that differ only in a quoted table",
			a:    `select id from "issues" where key = $1`,
			b:    `select id from "documents" where key = $1`,
		},
	}

	for _, tc := range samePairs {
		t.Run("same/"+tc.name, func(t *testing.T) {
			t.Parallel()
			fpA := StatementFingerprint(tc.a)
			fpB := StatementFingerprint(tc.b)
			if fpA != fpB {
				t.Errorf("fingerprints differ:\n  a norm = %q (%s)\n  b norm = %q (%s)",
					normalizeStatement(tc.a), fpA, normalizeStatement(tc.b), fpB)
			}
			if len(fpA) != 8 {
				t.Errorf("fingerprint length = %d, want 8 (%q)", len(fpA), fpA)
			}
		})
	}

	diffPairs := []struct {
		name string
		a, b string
	}{
		{
			name: "different table",
			a:    "select id from issues where key = $1",
			b:    "select id from artifacts where key = $1",
		},
		{
			name: "different column",
			a:    "select id from issues where key = $1",
			b:    "select title from issues where key = $1",
		},
		{
			name: "different clause",
			a:    "select id from issues where key = $1",
			b:    "select id from issues where key = $1 order by id desc",
		},
		{
			name: "distinct non-repeating sum terms",
			a:    "select a + b from t",
			b:    "select a + b + c from t",
		},
		{
			name: "distinct non-repeating or terms",
			a:    "select id from t where a = $1 or b = $2",
			b:    "select id from t where a = $1",
		},
		{
			name: "distinct non-repeating and terms",
			a:    "select id from t where a = $1 and b = $2",
			b:    "select id from t where a = $1",
		},
		{
			name: "distinct non-repeating union all branches",
			a:    "select id from t1 union all select id from t2",
			b:    "select id from t1",
		},
		{
			name: "between does not fold its two bounds",
			a:    "select id from t where x between $1 and $2",
			b:    "select id from t where x between $1",
		},
		{
			name: "shared operand across and is not folded",
			a:    "select id from t where a = b and b = c",
			b:    "select id from t where a = b = c",
		},
		{
			name: "a quoted identifier and a string literal",
			a:    `select "kind" from t`,
			b:    `select 'kind' from t`,
		},
	}

	for _, tc := range diffPairs {
		t.Run("distinct/"+tc.name, func(t *testing.T) {
			t.Parallel()
			fpA := StatementFingerprint(tc.a)
			fpB := StatementFingerprint(tc.b)
			if fpA == fpB {
				t.Errorf("expected distinct fingerprints, both gave %s:\n  a norm = %q\n  b norm = %q",
					fpA, normalizeStatement(tc.a), normalizeStatement(tc.b))
			}
		})
	}

	t.Run("pinned fingerprint of fixed statement", func(t *testing.T) {
		t.Parallel()
		const fixedSQL = "SELECT id FROM issues WHERE key = $1"
		const wantNorm = "select id from issues where key = ?"
		if gotNorm := normalizeStatement(fixedSQL); gotNorm != wantNorm {
			t.Fatalf("normalizeStatement(%q) = %q, want %q", fixedSQL, gotNorm, wantNorm)
		}
		sum := sha256.Sum256([]byte(wantNorm))
		wantFP := hex.EncodeToString(sum[:4])
		const pinnedFP = "ca7d2aed"
		if wantFP != pinnedFP {
			t.Fatalf("expected sha256(%q)[:8] = %s, got %s", wantNorm, pinnedFP, wantFP)
		}
		if got := StatementFingerprint(fixedSQL); got != pinnedFP {
			t.Fatalf("StatementFingerprint(%q) = %s, want %s", fixedSQL, got, pinnedFP)
		}
	})
}

//nolint:paralleltest // testing.AllocsPerRun measures the process-wide heap.
func TestStatementTimerAllocatesNothingAfterItsFirstStatement(t *testing.T) {
	ctx := context.Background()
	data := pgx.TraceQueryStartData{SQL: "select id from issues where key = $1"}
	endData := pgx.TraceQueryEndData{}

	dormant := newStatementTimer()
	dormantAllocs := testing.AllocsPerRun(100, func() {
		c := dormant.TraceQueryStart(ctx, nil, data)
		dormant.TraceQueryEnd(c, nil, endData)
	})
	if dormantAllocs != 0 {
		t.Fatalf("dormant statementTimer allocated %v times per query, want 0", dormantAllocs)
	}

	database := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, database)
	database.Pool.Close()
	active := findStatementTimer(conn.Config().Tracer)
	if active == nil {
		t.Fatal("the connected session has no statement timer")
	}
	registry := metrics.New()
	active.observe(registry)

	runOnce := func() {
		c := active.TraceQueryStart(ctx, conn, data)
		active.TraceQueryEnd(c, conn, endData)
	}
	runOnce()
	allocs := testing.AllocsPerRun(100, runOnce)
	if allocs != 0 {
		t.Fatalf("active connected statementTimer allocated %v times per query after first statement, want 0", allocs)
	}
	key := statementSeriesKeyTest{module: "store", statement: "TestStatementTimerAllocatesNothingAfterItsFirstStatement/" + StatementFingerprint(data.SQL)}
	if count := readStatementSeries(t, registry)[key].count; count != 102 {
		t.Fatalf("the warm-up and allocation measurement have %d observations, want 102", count)
	}
}

type testOwnerReceiver struct{}

func (r *testOwnerReceiver) pointerMethod(t *statementTimer) {
	c := t.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "select 1"})
	t.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
}

func (r testOwnerReceiver) valueMethod(t *statementTimer) {
	c := t.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "select 1"})
	t.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
}

func closureOwnerHelper(t *statementTimer) {
	func() {
		c := t.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "select 1"})
		t.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
	}()
}

// TestStatementTimerOwnerWalkSkipRules exercises the owner stack walk, receiver/closure naming,
// and skip rules without requiring Postgres.
func TestStatementTimerOwnerWalkSkipRules(t *testing.T) {
	t.Parallel()
	timer := newStatementTimer()
	registry := metrics.New()
	timer.observe(registry)

	fp := StatementFingerprint("select 1")
	var recv testOwnerReceiver
	recv.pointerMethod(timer)
	recv.valueMethod(timer)
	closureOwnerHelper(timer)

	got := readStatementSeries(t, registry)
	for _, wantFn := range []string{
		"(*testOwnerReceiver).pointerMethod",
		"(testOwnerReceiver).valueMethod",
		"closureOwnerHelper",
	} {
		key := statementSeriesKeyTest{module: "store", statement: wantFn + "/" + fp}
		if got[key].count != 1 {
			t.Errorf("series %+v count = %d, want 1 (all=%+v)", key, got[key].count, got)
		}
	}

	mustSkip := []string{
		"github.com/jackc/pgx/v5.(*Conn).Exec",
		"github.com/jackc/pgx/v5/pgxpool.(*Pool).Query",
		"github.com/jackc/pgx/v5/multitracer.(*Tracer).TraceQueryStart",
		"github.com/sjawhar/envoy/internal/pgtrace.Untraced",
		"github.com/sjawhar/envoy/internal/pgtrace.UntracedConnect",
		"github.com/sjawhar/envoy/internal/pgtrace.trace",
		"github.com/sjawhar/envoy/internal/dispatch/api.queueExec",
		"github.com/sjawhar/envoy/internal/dispatch/api.queueExec.func1",
		"github.com/sjawhar/envoy/internal/dispatch/api.closureBudget.Query",
		"github.com/sjawhar/envoy/internal/dispatch/api.closureBudget.QueryRow",
		"github.com/sjawhar/envoy/internal/dispatch/refs.taggedQueryer.Query",
		"github.com/sjawhar/envoy/internal/dispatch/refs.taggedQueryer.QueryRow",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*Pool).Query",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*Pool).queryAtCut.func1",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*cutTx).Query",
		"github.com/sjawhar/envoy/internal/dispatch/store.cutRow.Scan",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*cutBatchResults).Close",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*trackedTx).Commit",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*trackedRows).Close",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*WriteBatch).Send",
		"github.com/sjawhar/envoy/internal/dispatch/store.(*Batch).Send",
		"github.com/sjawhar/envoy/internal/dispatch/store.endRead",
		"github.com/sjawhar/envoy/internal/dispatch/store.bindBatch",
		"github.com/sjawhar/envoy/internal/dispatch/store.QueueExec",
		"github.com/sjawhar/envoy/internal/dispatch/store.QueueExec.func1",
		"github.com/sjawhar/envoy/internal/dispatch/store.QueueExecOwned",
		"github.com/sjawhar/envoy/internal/dispatch/store.queueExec",
		"github.com/sjawhar/envoy/internal/dispatch/store.queueExec.func1",
		"github.com/sjawhar/envoy/internal/dispatch/store.RunWrite",
		"github.com/sjawhar/envoy/internal/dispatch/store.ExecLockWait",
		"github.com/sjawhar/envoy/internal/dispatch/store.ExecLockWaitTag",
		"github.com/sjawhar/envoy/internal/dispatch/store.execLockWait",
		"github.com/sjawhar/envoy/internal/dispatch/store.QueueLockWait",
	}
	for _, fn := range mustSkip {
		if !shouldSkipFunction(fn) {
			t.Errorf("shouldSkipFunction(%q) = false, want true", fn)
		}
	}

	mustKeep := []struct {
		fn     string
		module string
		name   string
	}{
		{"github.com/sjawhar/envoy/internal/dispatch/store.Open", "store", "Open"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.(*Pool).readSchemaVersion", "store", "(*Pool).readSchemaVersion"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.(*Pool).PingHealthWithin", "store", "(*Pool).PingHealthWithin"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.recordDefaultStatementTimeout", "store", "recordDefaultStatementTimeout"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.(*WriteBatch).QueueStatementTimeout", "store", "(*WriteBatch).QueueStatementTimeout"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.(*WriteBatch).QueueLockWait", "store", "(*WriteBatch).QueueLockWait"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.setApplicationName", "store", "setApplicationName"},
		{"github.com/sjawhar/envoy/internal/dispatch/store.argumentReleaser.TraceRelease", "store", "(argumentReleaser).TraceRelease"},
		{"github.com/sjawhar/envoy/internal/dispatch/api.closureBudget.spend", "api", "(closureBudget).spend"},
		{"github.com/sjawhar/envoy/internal/dispatch/api.(*server).readEventRows", "api", "(*server).readEventRows"},
		{"github.com/sjawhar/envoy/internal/dispatch/refs.readLinkRows", "refs", "readLinkRows"},
		{"github.com/sjawhar/envoy/internal/dispatch/legion/metrics.readSampled", "legion/metrics", "readSampled"},
		{"github.com/sjawhar/envoy/internal/pgmigrate.ResetSession", "internal/pgmigrate", "ResetSession"},
		{"github.com/sjawhar/envoy/internal/pgmigrate.Locking.Exec", "internal/pgmigrate", "(Locking).Exec"},
		{"github.com/sjawhar/envoy/internal/pglisten.(*Listener).listen", "internal/pglisten", "(*Listener).listen"},
		{"github.com/sjawhar/envoy/cmd/dispatch.main", "cmd/dispatch", "main"},
		{"main.logExtensionVersions", "cmd/dispatch", "logExtensionVersions"},
	}
	for _, tc := range mustKeep {
		if shouldSkipFunction(tc.fn) {
			t.Errorf("shouldSkipFunction(%q) = true, want false", tc.fn)
		}
		gotOwner := ownerOfFunction(tc.fn)
		if gotOwner.module != tc.module || gotOwner.function != tc.name {
			t.Errorf("ownerOfFunction(%q) = %+v, want {%q, %q}", tc.fn, gotOwner, tc.module, tc.name)
		}
	}

	checkWrapperAndForwarderInventory(t)
}

func checkWrapperAndForwarderInventory(t *testing.T) {
	t.Helper()
	envoyRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve packages/envoy root: %v", err)
	}

	wrapperTypes := map[string]bool{
		"Pool":            true,
		"cutTx":           true,
		"cutRow":          true,
		"cutBatchResults": true,
		"trackedTx":       true,
		"trackedRows":     true,
		"WriteBatch":      true,
		"Batch":           true,
		"Queued":          true,
	}
	docsWriteLayer := map[string]bool{
		"writeStatement":     true,
		"appendPlan":         true,
		"Ledger.Queue":       true,
		"Ledger.AfterWrites": true,
	}

	fset := token.NewFileSet()
	var checkedWrapperMethods, checkedDocsMethods int
	var checkedForwarders, checkedOwners []string

	for _, dir := range []string{"internal", "cmd/dispatch"} {
		root := filepath.Join(envoyRoot, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			importsPgx := false
			for _, imported := range file.Imports {
				name, err := strconv.Unquote(imported.Path.Value)
				if err != nil {
					return err
				}
				if name == pgxPkgPath || strings.HasPrefix(name, pgxPkgPath+"/") {
					importsPgx = true
					break
				}
			}
			if !importsPgx {
				return nil
			}
			relDir, err := filepath.Rel(envoyRoot, filepath.Dir(path))
			if err != nil {
				return err
			}
			pkgPath := "github.com/sjawhar/envoy/" + filepath.ToSlash(relDir)

			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
					continue
				}
				recvName, isPtr := receiverTypeName(fn.Recv.List[0].Type)
				if recvName == "" {
					continue
				}
				var fullName string
				if isPtr {
					fullName = pkgPath + ".(*" + recvName + ")." + fn.Name.Name
				} else {
					fullName = pkgPath + "." + recvName + "." + fn.Name.Name
				}
				if pkgPath == storePkgPath && wrapperTypes[recvName] ||
					pkgPath == docsPkgPath && (docsWriteLayer[recvName] || docsWriteLayer[recvName+"."+fn.Name.Name]) {
					if pkgPath == docsPkgPath {
						checkedDocsMethods++
					} else {
						checkedWrapperMethods++
					}
					ownsSQL := pkgPath == storePkgPath && owningStoreMethods[recvName+"."+fn.Name.Name]
					if shouldSkipFunction(fullName) == ownsSQL {
						t.Errorf("wrapper method %s skip = %v, want %v", fullName, ownsSQL, !ownsSQL)
					}
					if shouldSkipFunction(fullName+".func1") == ownsSQL {
						t.Errorf("closure of wrapper method %s skip = %v, want %v", fullName, ownsSQL, !ownsSQL)
					}
					continue
				}
				if pkgPath == storePkgPath || !forwardingMethodNames[fn.Name.Name] {
					continue
				}
				if isForwardingQueryMethod(fn) {
					checkedForwarders = append(checkedForwarders, fullName)
					if !shouldSkipFunction(fullName) {
						t.Errorf("forwarding method %s is not skipped by owner walk", fullName)
					}
					continue
				}
				checkedOwners = append(checkedOwners, fullName)
				if shouldSkipFunction(fullName) {
					t.Errorf("method %s takes no context, SQL and arguments, so it owns what it sends, and the walk skips it: name it in notForwardingMethods", fullName)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	if checkedWrapperMethods == 0 || checkedDocsMethods == 0 {
		t.Fatalf("go/parser found %d wrapper methods in store and %d in docs's write layer", checkedWrapperMethods, checkedDocsMethods)
	}
	if len(checkedOwners) != len(notForwardingMethods) {
		t.Errorf("methods with a forwarding name that own what they send: found %v, notForwardingMethods names %d", checkedOwners, len(notForwardingMethods))
	}
	for _, want := range []string{
		"github.com/sjawhar/envoy/internal/dispatch/api.closureBudget.Query",
		"github.com/sjawhar/envoy/internal/dispatch/api.closureBudget.QueryRow",
		"github.com/sjawhar/envoy/internal/dispatch/refs.taggedQueryer.Query",
		"github.com/sjawhar/envoy/internal/dispatch/refs.taggedQueryer.QueryRow",
	} {
		if !slices.Contains(checkedForwarders, want) {
			t.Errorf("expected forwarding method %s in inventory, found %v", want, checkedForwarders)
		}
	}

	for _, fn := range []string{
		storePkgPath + ".(*Pool).queryAtCut",
		storePkgPath + ".(*Pool).queryRowAtCut",
		storePkgPath + ".(*Pool).execAtCut",
		storePkgPath + ".(*Pool).sendBatchAtCut",
		storePkgPath + ".bindBatch",
		storePkgPath + ".endRead",
		storePkgPath + ".QueueExec",
		storePkgPath + ".QueueExecOwned",
		storePkgPath + ".queueExec",
		storePkgPath + ".RunWrite",
		storePkgPath + ".ExecLockWait",
		storePkgPath + ".ExecLockWaitTag",
		storePkgPath + ".execLockWait",
		storePkgPath + ".QueueLockWait",
		apiPkgPath + ".queueExec",
		apiPkgPath + ".queueExec.func1",
		pgtracePkgPath + ".Untraced",
		pgtracePkgPath + ".UntracedConnect",
		pgtracePkgPath + ".trace",
		docsPkgPath + ".write",
		docsPkgPath + ".writeExec",
		docsPkgPath + ".execStep",
		docsPkgPath + ".execStep.func1",
	} {
		if !shouldSkipFunction(fn) {
			t.Errorf("named free function %s is not skipped by owner walk", fn)
		}
	}
}

func receiverTypeName(expr ast.Expr) (string, bool) {
	if star, ok := expr.(*ast.StarExpr); ok {
		name, _ := receiverTypeName(star.X)
		return name, true
	}
	if idx, ok := expr.(*ast.IndexExpr); ok {
		return receiverTypeName(idx.X)
	}
	if idx, ok := expr.(*ast.IndexListExpr); ok {
		return receiverTypeName(idx.X)
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name, false
	}
	return "", false
}

func isForwardingQueryMethod(fn *ast.FuncDecl) bool {
	if fn.Type.Params == nil {
		return false
	}
	var paramTypes []ast.Expr
	for _, field := range fn.Type.Params.List {
		count := len(field.Names)
		if count == 0 {
			count = 1
		}
		for range count {
			paramTypes = append(paramTypes, field.Type)
		}
	}
	if len(paramTypes) < 2 || !isSelectorType(paramTypes[0], "context", "Context") {
		return false
	}
	switch fn.Name.Name {
	case "Query", "QueryRow", "Exec":
		if len(paramTypes) != 3 {
			return false
		}
		id, ok := paramTypes[1].(*ast.Ident)
		if !ok || id.Name != "string" {
			return false
		}
		_, isEllipsis := paramTypes[2].(*ast.Ellipsis)
		return isEllipsis
	case "SendBatch":
		if len(paramTypes) != 2 {
			return false
		}
		star, ok := paramTypes[1].(*ast.StarExpr)
		return ok && isSelectorType(star.X, "pgx", "Batch")
	case "CopyFrom":
		return len(paramTypes) == 4 && isSelectorType(paramTypes[1], "pgx", "Identifier")
	default:
		return false
	}
}

func isSelectorType(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg && sel.Sel.Name == name
}

// TestEveryPoolOfTheStoreTimesItsStatements verifies that every way the store opens a pool or
// connection carries the statement timer and observes statements into the store's registry, and
// uses reflection to catch any new pool/connection method added to *Pool without a row here.
func TestEveryPoolOfTheStoreTimesItsStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	poolType := reflect.TypeOf((*Pool)(nil))
	pgxPoolType := reflect.TypeOf((*pgxpool.Pool)(nil))
	pgxConnType := reflect.TypeOf((*pgx.Conn)(nil))
	leaseCallersType := reflect.TypeOf((*LeaseCallers)(nil))

	coveredMethods := map[string]bool{
		"Rooms":       true,
		"RoomAppends": true,
		"Outbox":      true,
		"Compaction":  true,
		"TextTrees":   true,
		"Horizon":     true,
		"Listener":    true,
		"Dedicated":   true,
		"Leases":      true,
	}
	for i := range poolType.NumMethod() {
		m := poolType.Method(i)
		returnsConnOrPool := false
		for j := range m.Type.NumOut() {
			out := m.Type.Out(j)
			if out == pgxPoolType || out == poolType || out == pgxConnType || out == leaseCallersType {
				returnsConnOrPool = true
				break
			}
		}
		if returnsConnOrPool && !coveredMethods[m.Name] {
			t.Errorf("*Pool.%s returns a pool or connection and has no row in TestEveryPoolOfTheStoreTimesItsStatements", m.Name)
		}
	}

	selectOneFP := StatementFingerprint("select 1")
	runSelect1 := func(t *testing.T, q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) {
		t.Helper()
		var n int
		if err := q.QueryRow(ctx, "select 1").Scan(&n); err != nil {
			t.Fatalf("select 1: %v", err)
		}
	}

	rows := []struct {
		name     string
		wantMod  string
		wantStmt string
		run      func(t *testing.T)
	}{
		{
			name:     "shared pool",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run:      func(t *testing.T) { runSelect1(t, database.Pool) },
		},
		{
			name:     "Rooms",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.Rooms()
				if err != nil {
					t.Fatalf("Rooms: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "RoomAppends",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.RoomAppends()
				if err != nil {
					t.Fatalf("RoomAppends: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "Outbox",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.Outbox()
				if err != nil {
					t.Fatalf("Outbox: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "Compaction",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.Compaction()
				if err != nil {
					t.Fatalf("Compaction: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "TextTrees",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.TextTrees()
				if err != nil {
					t.Fatalf("TextTrees: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "Horizon",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.Horizon()
				if err != nil {
					t.Fatalf("Horizon: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "health pool via HealthyWithin",
			wantMod:  "store",
			wantStmt: "(*Pool).readSchemaVersion/" + StatementFingerprint("select coalesce(max(version), 0)::bigint from schema_migrations"),
			run: func(t *testing.T) {
				version, err := database.Pool.HealthyWithin(ctx, 5*time.Second)
				if err != nil {
					t.Fatalf("HealthyWithin: %v", err)
				}
				if version == 0 {
					t.Fatalf("HealthyWithin returned version 0 on migrated database")
				}
			},
		},
		{
			name:     "health pool via PingHealthWithin",
			wantMod:  "store",
			wantStmt: "(*Pool).PingHealthWithin/" + selectOneFP,
			run: func(t *testing.T) {
				if err := database.Pool.PingHealthWithin(ctx, 5*time.Second); err != nil {
					t.Fatalf("PingHealthWithin: %v", err)
				}
			},
		},
		{
			name:     "Listener",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				conn, err := database.Pool.Listener(ctx)
				if err != nil {
					t.Fatalf("Listener: %v", err)
				}
				defer conn.Close(ctx)
				runSelect1(t, conn)
			},
		},
		{
			name:     "Dedicated",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				conn, err := database.Pool.Dedicated(ctx, "statement-timer-test")
				if err != nil {
					t.Fatalf("Dedicated: %v", err)
				}
				defer conn.Close(ctx)
				runSelect1(t, conn)
			},
		},
		{
			name:     "Leases",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				callers, err := database.Pool.Leases()
				if err != nil {
					t.Fatalf("Leases: %v", err)
				}
				leasePool, err := callers.For("statement-timer-test")
				if err != nil {
					t.Fatalf("Leases.For: %v", err)
				}
				conn, err := leasePool.Acquire(ctx)
				if err != nil {
					t.Fatalf("LeasePool.Acquire: %v", err)
				}
				defer conn.Release()
				runSelect1(t, conn)
			},
		},
		{
			name:     "pool opened from Pool.Config()",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				cfg := database.Pool.Config()
				cfg.MaxConns = 1
				extra, err := pgxpool.NewWithConfig(ctx, cfg)
				if err != nil {
					t.Fatalf("open pool from Pool.Config(): %v", err)
				}
				defer extra.Close()
				runSelect1(t, extra)
			},
		},
		{
			name:     "relay pool",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				if err := database.Pool.OpenRelay(); err != nil {
					t.Fatalf("OpenRelay: %v", err)
				}
				runSelect1(t, database.Pool.pgxFor(OnRelayPool(ctx)))
			},
		},
		{
			name:     "GitHub bulk GraphQL",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.githubGraphQLPool(true)
				if err != nil {
					t.Fatalf("bulk GraphQL pool: %v", err)
				}
				runSelect1(t, p)
			},
		},
		{
			name:     "GitHub targeted GraphQL",
			wantMod:  "store",
			wantStmt: "TestEveryPoolOfTheStoreTimesItsStatements/" + selectOneFP,
			run: func(t *testing.T) {
				p, err := database.Pool.githubGraphQLPool(false)
				if err != nil {
					t.Fatalf("targeted GraphQL pool: %v", err)
				}
				runSelect1(t, p)
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := readStatementSeries(t, registry)
			row.run(t)
			after := readStatementSeries(t, registry)
			wantKey := statementSeriesKeyTest{module: row.wantMod, statement: row.wantStmt}
			if diff := after[wantKey].count - before[wantKey].count; diff != 1 {
				t.Errorf("%s: observations for %+v = %d, want 1 (all=%+v)", row.name, wantKey, diff, after)
			}
		})
	}
}

func directQueryOwner(ctx context.Context, p *Pool) error {
	rows, err := p.Query(ctx, "select 1 as direct_query_col")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return err
		}
	}
	return rows.Err()
}

func directQueryRowOwner(ctx context.Context, p *Pool) error {
	var n int
	return p.QueryRow(ctx, "select 1 as direct_queryrow_col").Scan(&n)
}

func directExecOwner(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, "select 1 as direct_exec_col")
	return err
}

func beginTxFuncClosureOwner(ctx context.Context, p *Pool) error {
	return pgx.BeginTxFunc(ctx, p, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1 as begin_tx_func_col")
		return err
	})
}

type pointerReceiverSQLOwner struct{}

func (*pointerReceiverSQLOwner) runPointerQuery(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, "select 1 as ptr_recv_col")
	return err
}

func helperTakingCallerSQL(ctx context.Context, p *Pool, sql string) error {
	_, err := p.Exec(ctx, sql)
	return err
}

func writeBatchOwner(ctx context.Context, p *Pool) error {
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return RunWrite(ctx, tx, func(b *WriteBatch) error {
		b.Queue("writebatch", "select 1 as writebatch_col")
		return nil
	})
}

func queueExecHelperOwner(ctx context.Context, p *Pool) error {
	var b Batch
	QueueExec(&b, "qexec", "select 1 as queue_exec_col")
	return b.Send(ctx, p).Close()
}

func cutQueryCaller(ctx context.Context, p *Pool) error {
	rows, err := p.Query(ctx, "select 1 as cut_query_col")
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

func cutExecCaller(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, "select 1 as cut_exec_col")
	return err
}

func callQueryRowAtCut(ctx context.Context, p *Pool) pgx.Row {
	return p.QueryRow(ctx, "select 1 as cut_split_row_col")
}

func scanRowAtCut(row pgx.Row) error {
	var n int
	return row.Scan(&n)
}

func cutSavepointCaller(ctx context.Context, p *Pool) error {
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := sp.Exec(ctx, "select 1 as cut_sp_col"); err != nil {
		return err
	}
	return sp.Rollback(ctx)
}

func trackedTxCommitCaller(ctx context.Context, p *Pool) error {
	tx, err := p.Begin(poolguard.WithTransactionTracking(ctx))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func trackedTxRollbackCaller(ctx context.Context, p *Pool) error {
	tx, err := p.Begin(poolguard.WithTransactionTracking(ctx))
	if err != nil {
		return err
	}
	return tx.Rollback(ctx)
}

func cutRowsCloseOwner(rows pgx.Rows) { rows.Close() }

func cutRowsNextDrainOwner(rows pgx.Rows) {
	for rows.Next() {
	}
}

func cutRowsScanFailOwner(rows pgx.Rows) {
	if rows.Next() {
		var badInt int
		_ = rows.Scan(&badInt)
	}
}

func cutRowsValuesFailOwner(rows pgx.Rows) {
	_, _ = rows.Values()
}

func dedicatedCallerOwner(ctx context.Context, p *Pool) error {
	conn, err := p.Dedicated(ctx, "dedicated-owner-test")
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "select 1 as dedicated_next_col")
	return err
}

func backgroundContextOwner(p *Pool) error {
	_, err := p.Exec(context.Background(), "select 1 as bg_ctx_col")
	return err
}

func TestStatementTimerNamesTheOwningFunction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	cut, err := asof.ParseCut("2026-11-10T00:00:00Z")
	if err != nil {
		t.Fatalf("parse cut: %v", err)
	}
	atCut := asof.WithCut(ctx, cut)

	assertObserved := func(t *testing.T, before map[statementSeriesKeyTest]statementObservation, module, fn, sql string) {
		t.Helper()
		after := readStatementSeries(t, registry)
		key := statementSeriesKeyTest{module: module, statement: fn + "/" + StatementFingerprint(sql)}
		if diff := after[key].count - before[key].count; diff < 1 {
			t.Errorf("expected observation for %+v, got delta %d (all=%+v)", key, diff, after)
		}
	}

	t.Run("direct Query, QueryRow, Exec", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := directQueryOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "directQueryOwner", "select 1 as direct_query_col")

		b = readStatementSeries(t, registry)
		if err := directQueryRowOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "directQueryRowOwner", "select 1 as direct_queryrow_col")

		b = readStatementSeries(t, registry)
		if err := directExecOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "directExecOwner", "select 1 as direct_exec_col")
	})

	t.Run("pgx.BeginTxFunc closure folds into enclosing function", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := beginTxFuncClosureOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "beginTxFuncClosureOwner", "select 1 as begin_tx_func_col")
		assertObserved(t, b, "store", "beginTxFuncClosureOwner", "begin")
		assertObserved(t, b, "store", "beginTxFuncClosureOwner", "commit")
	})

	t.Run("method with pointer receiver", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		var r pointerReceiverSQLOwner
		if err := r.runPointerQuery(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "(*pointerReceiverSQLOwner).runPointerQuery", "select 1 as ptr_recv_col")
	})

	t.Run("helper taking caller SQL is labelled with helper name", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := helperTakingCallerSQL(ctx, database.Pool, "select 1 as helper_sql_col"); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "helperTakingCallerSQL", "select 1 as helper_sql_col")
	})

	t.Run("wrapper types and free functions skip to caller", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := writeBatchOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "writeBatchOwner", "select 1 as writebatch_col")

		b = readStatementSeries(t, registry)
		if err := queueExecHelperOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "queueExecHelperOwner", "select 1 as queue_exec_col")
	})

	t.Run("go/parser inventory of wrapper types, forwarding methods, and named free functions", func(t *testing.T) {
		checkWrapperAndForwarderInventory(t)
	})

	t.Run("cut Query and Exec", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := cutQueryCaller(atCut, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "cutQueryCaller", "select 1 as cut_query_col")

		b = readStatementSeries(t, registry)
		if err := cutExecCaller(atCut, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "cutExecCaller", "select 1 as cut_exec_col")
	})

	t.Run("QueryRow at cut called in one function and scanned in another", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		row := callQueryRowAtCut(atCut, database.Pool)
		if err := scanRowAtCut(row); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "callQueryRowAtCut", "select 1 as cut_split_row_col")
		assertObserved(t, b, "store", "scanRowAtCut", "rollback")
	})

	t.Run("savepoint inside cutTx", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := cutSavepointCaller(atCut, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "cutSavepointCaller", "select 1 as cut_sp_col")
	})

	t.Run("commit and rollback of trackedTx", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := trackedTxCommitCaller(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "trackedTxCommitCaller", "commit")

		b = readStatementSeries(t, registry)
		if err := trackedTxRollbackCaller(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "trackedTxRollbackCaller", "rollback")
	})

	t.Run("cut read end through trackedRows Close, Next, Scan error, and Values error", func(t *testing.T) {
		rows, err := database.Pool.Query(atCut, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		b := readStatementSeries(t, registry)
		cutRowsCloseOwner(rows)
		assertObserved(t, b, "store", "cutRowsCloseOwner", "rollback")

		rows, err = database.Pool.Query(atCut, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		b = readStatementSeries(t, registry)
		cutRowsNextDrainOwner(rows)
		assertObserved(t, b, "store", "cutRowsNextDrainOwner", "rollback")

		rows, err = database.Pool.Query(atCut, "select 'not-an-int'::text")
		if err != nil {
			t.Fatal(err)
		}
		b = readStatementSeries(t, registry)
		cutRowsScanFailOwner(rows)
		assertObserved(t, b, "store", "cutRowsScanFailOwner", "rollback")

		rows, err = database.Pool.Query(atCut, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		b = readStatementSeries(t, registry)
		cutRowsValuesFailOwner(rows)
		assertObserved(t, b, "store", "cutRowsValuesFailOwner", "rollback")
	})

	t.Run("argumentReleaser overwrite labelled store (argumentReleaser).TraceRelease", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		big := strings.Repeat("x", largeArgumentBytes+1024)
		if _, err := database.Pool.Exec(ctx, "select length($1::text)", big); err != nil {
			t.Fatalf("large argument exec: %v", err)
		}
		assertObserved(t, b, "store", "(argumentReleaser).TraceRelease", "select cardinality(array[$1::int])")
	})

	t.Run("Dedicated names setup store.setApplicationName and next statement under caller", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := dedicatedCallerOwner(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "setApplicationName", "select set_config('application_name', $1, false)")
		assertObserved(t, b, "store", "dedicatedCallerOwner", "select 1 as dedicated_next_col")
	})

	t.Run("statement on background context with no request", func(t *testing.T) {
		b := readStatementSeries(t, registry)
		if err := backgroundContextOwner(database.Pool); err != nil {
			t.Fatal(err)
		}
		assertObserved(t, b, "store", "backgroundContextOwner", "select 1 as bg_ctx_col")
	})
}

func runDistinctStatements(ctx context.Context, p *Pool, val int) error {
	for i := range 70 {
		sql := fmt.Sprintf("select %d as distinct_col_%d", val, i)
		if _, err := p.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func TestStatementTimerNamesEveryDistinctStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	if err := runDistinctStatements(ctx, database.Pool, 1); err != nil {
		t.Fatalf("first 70 statements: %v", err)
	}
	afterFirst := readStatementSeries(t, registry)
	var firstNames []string
	for k, obs := range afterFirst {
		if k.module == "store" && strings.HasPrefix(k.statement, "runDistinctStatements/") {
			firstNames = append(firstNames, k.statement)
			if obs.count != 1 {
				t.Errorf("first pass %s count = %d, want 1", k.statement, obs.count)
			}
		}
	}
	if len(firstNames) != 70 {
		t.Fatalf("first pass produced %d distinct series, want 70", len(firstNames))
	}

	if err := runDistinctStatements(ctx, database.Pool, 2); err != nil {
		t.Fatalf("second 70 statements: %v", err)
	}
	afterSecond := readStatementSeries(t, registry)
	var secondNames []string
	for k, obs := range afterSecond {
		if k.module == "store" && strings.HasPrefix(k.statement, "runDistinctStatements/") {
			secondNames = append(secondNames, k.statement)
			if obs.count != 2 {
				t.Errorf("second pass %s count = %d, want 2", k.statement, obs.count)
			}
		}
	}
	slices.Sort(firstNames)
	slices.Sort(secondNames)
	if !slices.Equal(firstNames, secondNames) {
		t.Fatalf("second pass changed series set: got %d vs %d", len(secondNames), len(firstNames))
	}
}

func sendThreeStatementBatch(ctx context.Context, p *Pool, hold func()) error {
	var b pgx.Batch
	b.Queue("select 1 as batch_s1")
	b.Queue("select pg_sleep(0.01) as batch_s2")
	q3 := b.Queue("select 3 as batch_s3")
	if hold != nil {
		q3.Fn = func(br pgx.BatchResults) error {
			if _, err := br.Exec(); err != nil {
				return err
			}
			hold()
			return nil
		}
	}
	return p.SendBatch(ctx, &b).Close()
}

func TestStatementTimerObservesEachStatementOfABatch(t *testing.T) {
	// Not parallel: captures process-wide accesslog output via accesslog.SetOutput.
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	t.Run("three statements sum within 5ms of db_ms", func(t *testing.T) {
		logged := captureRequestLines(t)
		before := readStatementSeries(t, registry)
		var batchErr error
		serveLogged(func(_ http.ResponseWriter, r *http.Request) {
			batchErr = sendThreeStatementBatch(r.Context(), database.Pool, nil)
		})
		if batchErr != nil {
			t.Fatalf("sendThreeStatementBatch: %v", batchErr)
		}
		after := readStatementSeries(t, registry)
		count, sumSec := statementCountDelta(before, after, "store", "sendThreeStatementBatch")
		if count != 3 {
			t.Fatalf("batch observations = %d, want 3", count)
		}
		timings := requestTimingsOf(t, logged)
		dbMS := float64(timings[0])
		sumMS := sumSec * 1000
		if math.Abs(sumMS-dbMS) > 5 {
			t.Errorf("sum of batch statement observations = %.2f ms, db_ms = %.0f ms, want within 5 ms", sumMS, dbMS)
		}
	})

	t.Run("the last callback's hold is attributed to the last statement", func(t *testing.T) {
		logged := captureRequestLines(t)
		before := readStatementSeries(t, registry)
		var batchErr, holdErr error
		var held time.Duration
		hold := func() {
			start := time.Now()
			_, holdErr = database.Pool.Exec(context.Background(), "select pg_sleep(0.02) as held_on_another_connection")
			held = time.Since(start)
		}
		serveLogged(func(_ http.ResponseWriter, r *http.Request) {
			batchErr = sendThreeStatementBatch(r.Context(), database.Pool, hold)
		})
		if batchErr != nil || holdErr != nil {
			t.Fatalf("sendThreeStatementBatch with a held last callback: %v; the hold's statement: %v", batchErr, holdErr)
		}
		after := readStatementSeries(t, registry)
		count, sumSec := statementCountDelta(before, after, "store", "sendThreeStatementBatch")
		if count != 3 {
			t.Fatalf("batch observations = %d, want 3", count)
		}
		lastKey := statementSeriesKeyTest{
			module:    "store",
			statement: "sendThreeStatementBatch/" + StatementFingerprint("select 3 as batch_s3"),
		}
		lastSumMS := (after[lastKey].sum - before[lastKey].sum) * 1000
		if heldMS := float64(held) / float64(time.Millisecond); lastSumMS < heldMS {
			t.Errorf("last statement observation = %.2f ms, want at least the %.2f ms its callback was held", lastSumMS, heldMS)
		}
		timings := requestTimingsOf(t, logged)
		dbMS := float64(timings[0])
		sumMS := sumSec * 1000
		if math.Abs(sumMS-dbMS) > 5 {
			t.Errorf("sum of batch statement observations = %.2f ms, db_ms = %.0f ms, want within 5 ms", sumMS, dbMS)
		}
	})
}

func sendBatchWithFailingFirstCallback(ctx context.Context, p *Pool) error {
	var b pgx.Batch
	q1 := b.Queue("insert into batch_cb_probe (n) values (1)")
	q1.Fn = func(br pgx.BatchResults) error {
		if _, err := br.Exec(); err != nil {
			return err
		}
		return errors.New("stop after first result")
	}
	b.Queue("insert into batch_cb_probe (n) values (2) returning n")
	b.Queue("insert into batch_cb_probe (n) values (3) returning n as inserted")
	return p.SendBatch(ctx, &b).Close()
}

func TestStatementTimerObservesTheStatementsAfterAFailedCallback(t *testing.T) {
	// Not parallel: captures process-wide accesslog output via accesslog.SetOutput.
	ctx := context.Background()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(ctx, "create table batch_cb_probe (n int)"); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	logged := captureRequestLines(t)
	before := readStatementSeries(t, registry)
	var batchErr error
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		batchErr = sendBatchWithFailingFirstCallback(r.Context(), database.Pool)
	})
	if batchErr == nil || !strings.Contains(batchErr.Error(), "stop after first result") {
		t.Fatalf("batch error = %v, want callback error", batchErr)
	}

	var rowCount int
	if err := database.Pool.QueryRow(ctx, "select count(*) from batch_cb_probe").Scan(&rowCount); err != nil {
		t.Fatalf("count probe rows: %v", err)
	}
	if rowCount != 3 {
		t.Fatalf("probe rows = %d, want 3 (all three statements ran on server)", rowCount)
	}

	after := readStatementSeries(t, registry)
	count, sumSec := statementCountDelta(before, after, "store", "sendBatchWithFailingFirstCallback")
	if count != 3 {
		t.Fatalf("batch observations after failed callback = %d, want 3 (all=%+v)", count, after)
	}
	for _, sql := range []string{
		"insert into batch_cb_probe (n) values (1)",
		"insert into batch_cb_probe (n) values (2) returning n",
		"insert into batch_cb_probe (n) values (3) returning n as inserted",
	} {
		key := statementSeriesKeyTest{
			module:    "store",
			statement: "sendBatchWithFailingFirstCallback/" + StatementFingerprint(sql),
		}
		if diff := after[key].count - before[key].count; diff != 1 {
			t.Errorf("statement %q observations = %d, want 1", sql, diff)
		}
	}
	timings := requestTimingsOf(t, logged)
	dbMS := float64(timings[0])
	sumMS := sumSec * 1000
	if math.Abs(sumMS-dbMS) > 5 {
		t.Errorf("sum of batch observations = %.2f ms, db_ms = %.0f ms, want within 5 ms", sumMS, dbMS)
	}
}

func runFailingStatement(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, "select 1 / 0 as div_zero")
	return err
}

func TestStatementTimerObservesAFailedStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	before := readStatementSeries(t, registry)
	if err := runFailingStatement(ctx, database.Pool); err == nil {
		t.Fatal("expected division by zero error, got nil")
	}
	after := readStatementSeries(t, registry)
	key := statementSeriesKeyTest{
		module:    "store",
		statement: "runFailingStatement/" + StatementFingerprint("select 1 / 0 as div_zero"),
	}
	if diff := after[key].count - before[key].count; diff != 1 {
		t.Fatalf("failed statement observations = %d, want 1 (all=%+v)", diff, after)
	}
}

func runCopyStatement(ctx context.Context, p *Pool) (int64, error) {
	rows := [][]any{{"alpha"}, {"beta"}}
	return p.CopyFrom(ctx, pgx.Identifier{"copy_probe"}, []string{"val"}, pgx.CopyFromRows(rows))
}

func TestStatementTimerObservesACopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(ctx, "create table copy_probe (val text)"); err != nil {
		t.Fatalf("create copy_probe: %v", err)
	}
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	before := readStatementSeries(t, registry)
	copied, err := runCopyStatement(ctx, database.Pool)
	if err != nil {
		t.Fatalf("CopyFrom: %v", err)
	}
	if copied != 2 {
		t.Fatalf("copied rows = %d, want 2", copied)
	}
	after := readStatementSeries(t, registry)
	count, _ := statementCountDelta(before, after, "store", "runCopyStatement")
	if count != 1 {
		t.Fatalf("copy observations = %d, want 1 (all=%+v)", count, after)
	}
}
