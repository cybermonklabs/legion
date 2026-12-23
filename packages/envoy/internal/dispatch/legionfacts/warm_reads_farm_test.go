//go:build farm

package legionfacts

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// warmRead is one class of statement a pass sends that this change touches, by its text: the read
// of a scope's whole observations (production's Query Insights hash 11253776882193994615), the
// read of the observations written since (its replacement on a warm pass), the counted read of
// the runs (1185114960049454905), the read of the plans (7933425712597189698), and the other reads
// by issue, which the change also sends for the cold issues alone.
type warmRead struct {
	name    string
	matches *regexp.Regexp
}

// warmReads match each class by text pg_stat_statements keeps, which writes a $n in place of each
// literal, so no pattern names a literal of its statement.
var warmReads = []warmRead{
	{"readObservations (scope's whole history)", regexp.MustCompile(`from legion_observations where project = \$1 and issue_key = any\(\$2\)`)},
	{"readObservationsSince (rows after the last computation)", regexp.MustCompile(`from legion_observations where id > \$1 order by id limit \$2`)},
	{"newest observation id", regexp.MustCompile(`max\(observation\.id\)`)},
	{"workflowstore.readSteps counted (IssuesSteps)", regexp.MustCompile(`select t\.to_id, n\.id, n\.attributes, \(select count\(\*\)`)},
	{"workflowstore.IssuesPlans", regexp.MustCompile(`select t\.seq, t\.to_id, n\.id, n\.attributes, n\.made_at`)},
	{"status marks", regexp.MustCompile(`from events where issue_key = any\(\$1::text\[\]\) and type like`)},
	{"ask turns", regexp.MustCompile(`from events where issue_key = any\(\$1::text\[\]\) and type in`)},
	{"role events (issue_sessions first_at)", regexp.MustCompile(`select issue_key, session_id, first_at from issue_sessions`)},
	{"phase work (issue_sessions, handoffs)", regexp.MustCompile(`select issue_key, session_id from issue_sessions|select distinct issue_key from handoffs where`)},
	{"handoffs", regexp.MustCompile(`select issue_key, phase, version, created_at from handoffs`)},
	{"merge times", regexp.MustCompile(`select issue_key, merged_at from delivery_pull_requests`)},
}

// passTotal names the sum of every statement of the database pg_stat_statements recorded over a
// pass, each class above among them.
const passTotal = "every statement of the pass"

// statementCost is what pg_stat_statements recorded of one class of statement over one pass:
// its calls, the rows they answered, and the shared blocks they hit and read.
type statementCost struct {
	calls, rows, buffers int64
}

// passCost is each class of warmReads' cost over the pass that run made, from pg_stat_statements
// reset right before it: every statement of the instance whose normalized text one class matches.
func passCost(t *testing.T, m *farmMeasurement, name string, wantEvents int) map[string]statementCost {
	t.Helper()
	pool := m.run.database.Pool
	if _, err := pool.Exec(t.Context(), `select pg_stat_statements_reset()`); err != nil {
		t.Fatalf("reset pg_stat_statements: %v", err)
	}
	m.measuredPass(t, name, wantEvents)
	rows, err := pool.Query(t.Context(), `
		select regexp_replace(query, '\s+', ' ', 'g'), calls, rows, shared_blks_hit + shared_blks_read
		from pg_stat_statements where dbid = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	costs := map[string]statementCost{}
	type statement struct {
		query string
		cost  statementCost
	}
	var every []statement
	for rows.Next() {
		var query string
		var cost statementCost
		if err := rows.Scan(&query, &cost.calls, &cost.rows, &cost.buffers); err != nil {
			t.Fatal(err)
		}
		every = append(every, statement{query, cost})
		total := costs[passTotal]
		total.calls, total.rows, total.buffers = total.calls+cost.calls, total.rows+cost.rows, total.buffers+cost.buffers
		costs[passTotal] = total
		for _, read := range warmReads {
			if read.matches.MatchString(query) {
				held := costs[read.name]
				held.calls, held.rows, held.buffers = held.calls+cost.calls, held.rows+cost.rows, held.buffers+cost.buffers
				costs[read.name] = held
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, read := range append(slices.Clone(warmReads), warmRead{name: passTotal}) {
		cost := costs[read.name]
		t.Logf("%s | %s | calls=%d rows=%d buffers=%d", name, read.name, cost.calls, cost.rows, cost.buffers)
	}
	slices.SortFunc(every, func(a, b statement) int { return int(b.cost.buffers - a.cost.buffers) })
	for _, one := range every[:min(len(every), 6)] {
		t.Logf("%s | costliest | calls=%d rows=%d buffers=%d | %.140s", name, one.cost.calls, one.cost.rows, one.cost.buffers, one.query)
	}
	return costs
}

// TestTheWarmPassReadsOnTheSeededDatabase measures, on the database cmd/dispatch-seed --scale 1
// wrote, the buffers and rows of each statement this change touches over five passes of one
// process, in pg_stat_statements: the same requests, with the same data, parameters and settings,
// on main's build and on this change's (the file runs unchanged on both). It takes the seed's
// largest tree by stored rows and its issue with the most observations:
//
//   - the cold pass: a claim of that issue moves, after a whole read of the project, which keeps
//     no input, so the pass reads the tree as a process that has just started does;
//   - the warm claim pass: the same claim moves back, with the tree's inputs held;
//   - the warm event pass: the issue's implementer writes a status event, which names the issue;
//   - the first admission pass: the project's admission block moves, which states every open row
//     with its tree, most of which no pass of this process has read yet;
//   - the second admission pass: the block moves back, with every one of those trees held.
//
// Each line it logs is one class of statement of one pass, which the pull request's table holds,
// and the six statements of the pass that read the most buffers.
//
// It is one arm of a main/head pair, so it takes the pair's one clock (farmClockEnv) and fails
// without it: an arm that chose its own clock would settle the seed and stamp its inputs at a
// moment of its own. It logs what makes the two arms' inputs comparable byte for byte: the clock, a
// digest of the stored facts after the settling pass (each row less its write moment), and each
// row of legion_observations and events each step writes, every column as text (logInputs).
//
//nolint:paralleltest // it reads and resets pg_stat_statements, which every statement of the instance writes, and mutates one disposable seed.
func TestTheWarmPassReadsOnTheSeededDatabase(t *testing.T) {
	if os.Getenv(benchtime.DatabaseURLEnv) != "" && os.Getenv(farmClockEnv) == "" {
		t.Fatalf("%s must name the one clock both arms of the main/head pair take, chosen once before either arm runs", farmClockEnv)
	}
	m := openFarmMeasurementOn(t, os.Getenv(benchtime.DatabaseURLEnv), nil)
	pool := m.run.database.Pool
	if _, err := pool.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("create pg_stat_statements on the seed: %v", err)
	}
	m.measuredPass(t, "untimed seed settling pass", 0)
	m.catchUp(t)
	var facts string
	var rows int
	if err := pool.QueryRow(t.Context(), `
		select md5(coalesce(string_agg((to_jsonb(fact) - 'updated_at')::text, E'\n' order by fact.project_key, fact.issue_key), '')), count(*)::int
		from issue_facts fact`).Scan(&facts, &rows); err != nil {
		t.Fatalf("digest the stored facts after the settling pass: %v", err)
	}
	t.Logf("input | settled issue_facts | rows=%d md5=%s (each row less updated_at)", rows, facts)

	var root, issue string
	var size int
	if err := pool.QueryRow(t.Context(), `
		with trees as (select root_key, count(*) as size from issue_facts where project_key = $1 group by root_key order by 2 desc, 1 limit 1)
		select trees.root_key, trees.size::int, observation.issue_key
		from trees join issue_facts fact on fact.project_key = $1 and fact.root_key = trees.root_key
		join legion_observations observation on observation.project = $1 and observation.issue_key = fact.issue_key
		group by 1, 2, 3 order by count(*) desc, 3 limit 1`, m.run.fixture.Project).Scan(&root, &size, &issue); err != nil {
		t.Fatalf("choose the seed's largest tree: %v", err)
	}
	var scopeMarks, allMarks int64
	if err := pool.QueryRow(t.Context(), `
		select (select count(*) from legion_observations observation join issue_facts fact
		        on fact.project_key = observation.project and fact.issue_key = observation.issue_key
		        where observation.project = $1 and fact.root_key = $2),
		       (select count(*) from legion_observations)`, m.run.fixture.Project, root).Scan(&scopeMarks, &allMarks); err != nil {
		t.Fatal(err)
	}
	t.Logf("seed's largest tree %s: %d stored rows, %d marks of its stored rows, %d marks in legion_observations; measured issue %s",
		root, size, scopeMarks, allMarks, issue)

	claim := legion.ClaimFieldPrefix + "implementer"
	for _, step := range []struct {
		name  string
		write func()
	}{
		{"the cold pass", func() { m.observe(t, issue, claim, []byte(`"working"`)) }},
		{"the warm claim pass", func() { m.observe(t, issue, claim, []byte(`"idle"`)) }},
		{"the warm event pass", func() {
			m.run.writeEventAs(t, issue, fmt.Sprintf(`{"kind":"session","id":"farm-warm-implementer","origin":{"session_title":"Legion implementer · %s"}}`, issue),
				"issue.updated", `{"status":"in_progress"}`, m.run.at.Add(-time.Second))
		}},
		{"the first admission pass", func() { m.moveAdmission(t) }},
		{"the second admission pass", func() { m.moveAdmission(t) }},
	} {
		m.run.at = m.run.at.Add(time.Second)
		observed, logged := m.run.head(t, `select coalesce(max(id), 0) from legion_observations`), m.run.head(t, `select coalesce(max(id), 0) from events`)
		step.write()
		logInputs(t, m, step.name, observed, logged)
		if _, err := m.run.deps.Horizon.Await(t.Context()); err != nil {
			t.Fatal(err)
		}
		events := 0
		if strings.Contains(step.name, "event") {
			events = 1
		}
		passCost(t, m, step.name, events)
	}
}

// logInputs logs, a line each, every row of legion_observations after id observed and of events
// after id logged, every column as text, so the log of main's arm and the head's can be compared
// line for line: the inputs step wrote.
func logInputs(t *testing.T, m *farmMeasurement, step string, observed, logged int64) {
	t.Helper()
	for _, read := range []struct{ table, query string }{
		{"legion_observations", `select row_to_json(row)::text from (select * from legion_observations where id > $1 order by id) row`},
		{"events", `select row_to_json(row)::text from (select * from events where id > $1 order by id) row`},
	} {
		after := observed
		if read.table == "events" {
			after = logged
		}
		rows, err := m.run.database.Pool.Query(t.Context(), read.query, after)
		if err != nil {
			t.Fatalf("read the %s rows %s wrote: %v", read.table, step, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the %s rows %s wrote: %v", read.table, step, err)
		}
		for _, line := range lines {
			t.Logf("input | %s | %s | %s", step, read.table, line)
		}
	}
}
