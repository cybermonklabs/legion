//go:build testhooks

package asks_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

var readSizeReaders = []struct {
	name  string
	actor model.Actor
}{
	{"person", model.Actor{Kind: "user", ID: "seed@dispatch.invalid", Proven: true}},
	{"session", model.Actor{Kind: "session", ID: "seed-session-00001", Proven: true}},
	{"nobody", model.Actor{}},
}

const readSizeExplain = "explain (analyze, buffers, settings, format json) "

type readSize struct {
	t               *testing.T
	conn            *pgx.Conn
	pass, out, head string
	measurements    []readSizeMeasurement
}

type readSizeMeasurement struct {
	Head        string   `json:"head"`
	Pass        string   `json:"pass"`
	Route       string   `json:"route"`
	Statement   string   `json:"statement"`
	StatementID string   `json:"statement_id"`
	Subject     string   `json:"subject"`
	Reader      string   `json:"reader"`
	PlanMode    string   `json:"plan_mode"`
	Planning    float64  `json:"planning_ms"`
	Execution   float64  `json:"execution_ms"`
	Read        int64    `json:"shared_read"`
	Hit         int64    `json:"shared_hit"`
	TopNodes    []string `json:"top_nodes,omitempty"`
}

func openReadSize(t *testing.T) *readSize {
	t.Helper()
	dsn := os.Getenv(benchtime.DatabaseURLEnv)
	if dsn == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a seeded measurement database; CI leaves it unset")
	}
	b := &readSize{t: t, pass: cmp.Or(os.Getenv("DISPATCH_BENCH_PASS"), "warm"), out: os.Getenv("DISPATCH_BENCH_OUT"), head: cmp.Or(os.Getenv("DISPATCH_BENCH_HEAD"), "unknown")}
	if b.pass != "cold" && b.pass != "warm" {
		t.Fatalf("DISPATCH_BENCH_PASS = %q; want cold or warm", b.pass)
	}
	config, err := store.PoolConfig(dsn)
	if err != nil {
		t.Fatalf("read %s: %v", benchtime.DatabaseURLEnv, err)
	}
	config.MaxConns = 1
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.ConnConfig.RuntimeParams["jit"] = "off"
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_custom_plan"
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the measurement database: %v", err)
	}
	testcleanup.Add(t, opened.Close)
	conn, err := opened.Acquire(t.Context())
	if err != nil {
		t.Fatalf("connect to the measurement database: %v", err)
	}
	testcleanup.Add(t, conn.Release)
	b.conn = conn.Conn()
	return b
}

func (b *readSize) measure(route, subject, reader, name, sql string, args ...any) {
	b.t.Helper()
	sum := sha256.Sum256([]byte(sql))
	m := readSizeMeasurement{Head: b.head, Pass: b.pass, Route: route, Statement: name, StatementID: fmt.Sprintf("%x", sum[:6]), Subject: subject, Reader: reader, PlanMode: "custom"}
	if b.pass == "warm" {
		for range 3 {
			if _, err := b.conn.Exec(b.t.Context(), sql, args...); err != nil {
				b.Fail(m, "warm", err)
			}
		}
	}
	var raw []byte
	if err := b.conn.QueryRow(b.t.Context(), readSizeExplain+sql, args...).Scan(&raw); err != nil {
		b.Fail(m, "explain", err)
	}
	b.keep(m, raw)
	if b.pass == "warm" {
		m.PlanMode = "generic"
		b.keep(m, b.explainGeneric(m, sql, args))
	}
}

func (b *readSize) explainGeneric(m readSizeMeasurement, sql string, args []any) []byte {
	b.t.Helper()
	ctx := b.t.Context()
	const prepared = "read_size"
	described, err := b.conn.Prepare(ctx, prepared, sql)
	if err != nil {
		b.Fail(m, "prepare", err)
	}
	defer func() {
		if err := b.conn.Deallocate(ctx, prepared); err != nil {
			b.Fail(m, "deallocate", err)
		}
	}()
	execute := "execute " + prepared + apitest.DismissedScaleLiterals(b.t, b.conn, m.Statement, described.ParamOIDs, args)
	tx, err := b.conn.Begin(ctx)
	if err != nil {
		b.Fail(m, "begin", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		b.Fail(m, "force generic plan", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, readSizeExplain+execute).Scan(&raw); err != nil {
		b.Fail(m, "explain", err)
	}
	return raw
}

func (b *readSize) Fail(m readSizeMeasurement, action string, err error) {
	b.t.Helper()
	b.t.Fatalf("%s %s (%s; %s, %s plan): %v", action, m.Statement, m.Subject, m.Reader, m.PlanMode, err)
}

type readSizePlan struct {
	Type     string         `json:"Node Type"`
	Relation string         `json:"Relation Name"`
	Index    string         `json:"Index Name"`
	Time     float64        `json:"Actual Total Time"`
	Loops    float64        `json:"Actual Loops"`
	Read     int64          `json:"Shared Read Blocks"`
	Hit      int64          `json:"Shared Hit Blocks"`
	Children []readSizePlan `json:"Plans"`
}

func (b *readSize) keep(m readSizeMeasurement, raw []byte) {
	b.t.Helper()
	var explained []struct {
		Plan          readSizePlan
		Planning      readSizePlan
		PlanningTime  *float64 `json:"Planning Time"`
		ExecutionTime *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &explained); err != nil {
		b.Fail(m, "decode plan of", err)
	}
	if len(explained) != 1 || explained[0].PlanningTime == nil || explained[0].ExecutionTime == nil {
		b.Fail(m, "decode plan of", fmt.Errorf("want one analyzed plan with planning and execution times"))
	}
	plan := explained[0]
	m.Planning, m.Execution = *plan.PlanningTime, *plan.ExecutionTime
	m.Hit, m.Read = plan.Plan.Hit+plan.Planning.Hit, plan.Plan.Read+plan.Planning.Read
	if m.Planning+m.Execution > 60 {
		m.TopNodes = readSizeTopNodes(plan.Plan)
	}
	b.measurements = append(b.measurements, m)
}

func readSizeTopNodes(root readSizePlan) []string {
	type cost struct {
		name string
		ms   float64
	}
	var costs []cost
	var walk func(readSizePlan)
	walk = func(plan readSizePlan) {
		self := plan.Time * plan.Loops
		for _, child := range plan.Children {
			self -= child.Time * child.Loops
			walk(child)
		}
		name := plan.Type
		if target := cmp.Or(plan.Index, plan.Relation); target != "" {
			name += " on " + target
		}
		costs = append(costs, cost{name, max(0, self)})
	}
	walk(root)
	slices.SortStableFunc(costs, func(a, b cost) int { return cmp.Compare(b.ms, a.ms) })
	nodes := make([]string, 0, min(3, len(costs)))
	for _, cost := range costs[:cap(nodes)] {
		nodes = append(nodes, fmt.Sprintf("%s %.2f ms self", cost.name, cost.ms))
	}
	return nodes
}

func (b *readSize) Finish() {
	b.t.Helper()
	if len(b.measurements) == 0 {
		b.t.Fatal("the benchmark did not measure any statements")
	}
	var report strings.Builder
	fmt.Fprintf(&report, "# %s\n\nHead: `%s`. Pass: %s. Times in ms (planning + execution).\n\n", b.t.Name(), b.head, b.pass)
	report.WriteString("| Statement | SQL ID | Pass | Plan mode | n | p50 | p95 | p99 | Max | Target (p95 ≤ 60, max ≤ 400) |\n| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | --- |\n")
	type key struct{ statement, id, mode string }
	byKey := map[key][]float64{}
	for _, m := range b.measurements {
		k := key{m.Statement, m.StatementID, m.PlanMode}
		byKey[k] = append(byKey[k], m.Planning+m.Execution)
	}
	keys := slices.SortedFunc(maps.Keys(byKey), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.statement, b.statement), cmp.Compare(a.id, b.id), cmp.Compare(a.mode, b.mode))
	})
	for _, k := range keys {
		times := byKey[k]
		slices.Sort(times)
		p95, highest := readSizePercentile(times, .95), times[len(times)-1]
		verdict := "meets"
		if p95 > 60 || highest > 400 {
			verdict = "misses"
		}
		fmt.Fprintf(&report, "| `%s` | `%s` | %s | %s | %d | %.3f | %.3f | %.3f | %.3f | %s |\n",
			k.statement, k.id, b.pass, k.mode, len(times), readSizePercentile(times, .50), p95, readSizePercentile(times, .99), highest, verdict)
	}
	var readings strings.Builder
	encoder := json.NewEncoder(&readings)
	for _, m := range b.measurements {
		if err := encoder.Encode(m); err != nil {
			b.t.Fatalf("encode reading for %s: %v", m.Statement, err)
		}
	}
	b.t.Log("\n" + report.String())
	if b.out != "" {
		prefix := b.out + "-" + b.t.Name()
		for _, file := range []struct{ suffix, content string }{{".jsonl", readings.String()}, {".md", report.String()}} {
			if err := os.WriteFile(prefix+file.suffix, []byte(file.content), 0o644); err != nil {
				b.t.Fatalf("write %s: %v", prefix+file.suffix, err)
			}
		}
	}
}

func readSizePercentile(sorted []float64, fraction float64) float64 {
	return sorted[int(math.Ceil(fraction*float64(len(sorted))))-1]
}
