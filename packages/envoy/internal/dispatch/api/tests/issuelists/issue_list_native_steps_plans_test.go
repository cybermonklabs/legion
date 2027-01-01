//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func nativeStepSQLPhase(sql string) string {
	if !strings.Contains(sql, "workflow_task_attempt_keys") && !strings.Contains(sql, "workflow_task_attempts") {
		return ""
	}
	switch {
	case strings.Contains(sql, "workflow_task_attempts unchanged_attempt"):
		return ""
	case strings.Contains(sql, "with picked as materialized"):
		return "picker"
	case strings.Contains(sql, "count(*) as runs"):
		return "count"
	case strings.Contains(sql, "b(issue text, task text, started timestamptz, id uuid)"):
		return "twins"
	default:
		return "unclassified native query"
	}
}

const nativeStepSettingsSQL = `select current_setting('transaction_isolation'), current_setting('transaction_read_only'),
	current_setting('plan_cache_mode'), current_setting('work_mem')`

type nativeStepPlanSettings struct {
	isolation string
	readOnly  string
	cacheMode string
	workMem   string
}

func readNativeStepPlanSettings(ctx context.Context, conn *pgx.Conn) (nativeStepPlanSettings, error) {
	results, err := conn.PgConn().Exec(ctx, nativeStepSettingsSQL).ReadAll()
	if err != nil {
		return nativeStepPlanSettings{}, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 4 {
		return nativeStepPlanSettings{}, fmt.Errorf("unexpected result from the settings query: %v", results)
	}
	row := results[0].Rows[0]
	return nativeStepPlanSettings{string(row[0]), string(row[1]), string(row[2]), string(row[3])}, nil
}

type nativeStepPlanProbe struct {
	sql      string
	backend  uint32
	settings nativeStepPlanSettings
	err      error
}

type nativeStepPlanTrace struct {
	returnedRows
	mu     sync.Mutex
	probes []nativeStepPlanProbe
}

func (trace *nativeStepPlanTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) != nil && nativeStepSQLPhase(data.SQL) != "" {
		settings, err := readNativeStepPlanSettings(ctx, conn)
		trace.mu.Lock()
		trace.probes = append(trace.probes, nativeStepPlanProbe{data.SQL, conn.PgConn().PID(), settings, err})
		trace.mu.Unlock()
	}
	return trace.returnedRows.TraceQueryStart(ctx, conn, data)
}

func (trace *nativeStepPlanTrace) takeProbes() []nativeStepPlanProbe {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	probes := trace.probes
	trace.probes = nil
	return probes
}

type mountedNativeStepPlans struct {
	store   *store.Store
	handler http.Handler
	trace   *nativeStepPlanTrace
	notices *explainedStatements
	backend uint32
}

func checkMountedNativeStepPlans(t *testing.T, rig testserver.TaskWorkflowRig, steps nativeParityStepPage, attempts, twins int) {
	t.Helper()
	trace, notices := &nativeStepPlanTrace{}, &explainedStatements{}
	serving, backend := explainingConnectionWithTracer(t, rig.Database, notices, trace,
		"set client_min_messages = notice",
		"set auto_explain.sample_rate = 1",
		"set auto_explain.log_verbose = on",
		"set auto_explain.log_settings = on",
		"set auto_explain.log_timing = off",
		"set auto_explain.log_parameter_max_length = 0",
		"set work_mem = '4MB'",
		"set plan_cache_mode = auto")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: serving, Admins: []string{"alice"}})
	mounted := mountedNativeStepPlans{serving, handler, trace, notices, backend}
	session := mounted.sessionSettings(t)
	if session.cacheMode != "auto" {
		t.Fatalf("filtered serving backend starts with plan_cache_mode %s, want auto", session.cacheMode)
	}
	auto := nativeStepPlanSettings{"repeatable read", "on", session.cacheMode, session.workMem}
	routes := []struct{ name, path string }{
		{"global", "/api/v2/issues"},
		{"project", "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"},
	}
	var forceGeneric []struct{ name, path string }
	for _, route := range routes {
		filtered := route.path + "?include=steps&key=" + url.QueryEscape(rig.Issue.Key)
		t.Run(route.name+"_filtered_auto", func(t *testing.T) {
			if !mounted.check(t, filtered, rig.Issue.Key, steps, false, auto, attempts, twins) {
				forceGeneric = append(forceGeneric, route)
			}
		})
	}
	for _, route := range routes {
		t.Run(route.name+"_plain_custom", func(t *testing.T) {
			mounted.check(t, route.path+"?include=steps", rig.Issue.Key, steps, true, auto, attempts, twins)
		})
	}
	if restored := mounted.sessionSettings(t); restored != session {
		t.Errorf("plain requests changed the serving session settings from %+v to %+v", session, restored)
	}
	if len(forceGeneric) == 0 {
		return
	}
	if _, err := serving.Pool.Exec(t.Context(), "set plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("set the serving backend to force_generic_plan: %v", err)
	}
	generic := nativeStepPlanSettings{"repeatable read", "on", "force_generic_plan", session.workMem}
	for _, route := range forceGeneric {
		t.Run(route.name+"_filtered_forced_generic", func(t *testing.T) {
			target := route.path + "?include=steps&key=" + url.QueryEscape(rig.Issue.Key)
			mounted.check(t, target, rig.Issue.Key, steps, false, generic, attempts, twins)
		})
	}
}

func (mounted mountedNativeStepPlans) sessionSettings(t *testing.T) nativeStepPlanSettings {
	t.Helper()
	tx, err := mounted.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin on the serving connection: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if pid := store.BackendPID(tx); pid != mounted.backend {
		t.Fatalf("session settings came from backend %d, want %d", pid, mounted.backend)
	}
	settings, err := readNativeStepPlanSettings(t.Context(), storetest.ConnOf(tx))
	if err != nil {
		t.Fatalf("read the serving session settings: %v", err)
	}
	return settings
}

type nativeStepPhase struct {
	name string
	read returnedStatement
}

func mountedNativeStepPhases(t *testing.T, backend uint32, trace []returnedStatement, twins int) []nativeStepPhase {
	t.Helper()
	want := []string{"count", "history", "picker"}
	if twins != 0 {
		want = append(want, "twins")
	}
	var phases []nativeStepPhase
	var seenBegin, inPage, refreshed, committed bool
	for _, read := range trace {
		if read.backend != backend {
			t.Fatalf("traced SQL ran on backend %d, want %d:\n%s", read.backend, backend, read.sql)
		}
		switch strings.TrimSpace(read.sql) {
		case apitest.BeginSnapshot:
			if seenBegin || read.err != nil || read.before != 'I' || read.after != 'T' {
				t.Fatalf("unexpected page BEGIN, statuses %c to %c: %v", read.before, read.after, read.err)
			}
			seenBegin, inPage = true, true
		case apitest.CommitRead:
			if inPage {
				if read.err != nil || read.before != 'T' || read.after != 'I' {
					t.Fatalf("page COMMIT, statuses %c to %c: %v", read.before, read.after, read.err)
				}
				inPage, committed = false, true
			}
		}
		if apitest.IsViewerResolve(read.sql) && inPage && read.err == nil && read.before == 'T' && read.after == 'T' {
			refreshed = true
		}
		phase := nativeStepSQLPhase(read.sql)
		if phase == "" && readsRunNodes(read) {
			phase = "history"
		}
		if phase == "" {
			continue
		}
		if !inPage || !refreshed || read.err != nil || read.before != 'T' || read.after != 'T' {
			t.Fatalf("%s ran outside the refreshed page transaction or failed, statuses %c to %c: %v\n%s",
				phase, read.before, read.after, read.err, read.sql)
		}
		phases = append(phases, nativeStepPhase{phase, read})
	}
	seen := make([]string, 0, len(phases))
	for _, phase := range phases {
		seen = append(seen, phase.name)
	}
	if !committed || !slices.Equal(seen, want) {
		t.Fatalf("page committed=%t with step queries %v, want %v", committed, seen, want)
	}
	return phases
}

type nativeStepPreparedRuns struct{ generic, custom int64 }

func (mounted mountedNativeStepPlans) preparedRuns(t *testing.T, phases []nativeStepPhase) map[string]nativeStepPreparedRuns {
	t.Helper()
	tx, err := mounted.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin on the serving connection for prepared counters: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if pid := store.BackendPID(tx); pid != mounted.backend {
		t.Fatalf("prepared counters came from backend %d, want %d", pid, mounted.backend)
	}
	runs := map[string]nativeStepPreparedRuns{}
	for _, phase := range phases {
		if phase.name != "history" {
			generic, custom := plannedRuns(t, tx, apitest.SpeedStatement{Sent: phase.read.sql})
			runs[phase.name] = nativeStepPreparedRuns{generic, custom}
		}
	}
	return runs
}

func (mounted mountedNativeStepPlans) check(t *testing.T, target, issue string, steps nativeParityStepPage, plain bool, want nativeStepPlanSettings, attempts, twins int) bool {
	t.Helper()
	request := func() ([]nativeStepPhase, []nativeStepPlanProbe, []explainedStatement) {
		mounted.notices.Take(t)
		response := apitest.WantStatus(t, target, apitest.CountedGet(t, mounted.handler, target), http.StatusOK)
		page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, response)
		index := slices.IndexFunc(page.Items, func(row includedStepsRow) bool { return row.Key == issue })
		if index < 0 || page.Items[index].Steps == nil || page.Items[index].StepCount == nil {
			t.Fatalf("%s did not answer the fixture issue with steps and step_count: %s", target, response.Body)
		}
		row := page.Items[index]
		if *row.StepCount != steps.Total {
			t.Errorf("%s returned step_count %d, dedicated route returned %d", target, *row.StepCount, steps.Total)
		}
		if !slices.Equal(rawTexts(*row.Steps), rawTexts(steps.Items)) {
			t.Errorf("%s returned a different ordered step prefix (%d records, count %d) from the dedicated route (%d records, count %d)",
				target, len(*row.Steps), *row.StepCount, len(steps.Items), steps.Total)
		}
		if !t.Failed() {
			t.Logf("%s returned the dedicated route's %d ordered steps and exact count %d", target, len(steps.Items), steps.Total)
		}
		return mountedNativeStepPhases(t, mounted.backend, mounted.trace.take(), twins), mounted.trace.takeProbes(), mounted.notices.Take(t)
	}

	const warmRequests = 6
	var warm []nativeStepPhase
	for range warmRequests {
		warm, _, _ = request()
	}
	before := mounted.preparedRuns(t, warm)
	for phase, runs := range before {
		if runs.generic+runs.custom < warmRequests {
			t.Fatalf("%s only has %+v after %d mounted warm requests on backend %d", phase, runs, warmRequests, mounted.backend)
		}
	}
	phases, probes, notices := request()
	if len(probes) != len(phases)-1 {
		t.Fatalf("read effective settings for %d native statements, want %d", len(probes), len(phases)-1)
	}
	plainWorkMem := ""
	if plain {
		plainWorkMem = probes[0].settings.workMem
		if plainWorkMem == "" || plainWorkMem == want.workMem {
			t.Errorf("%s did not override the serving session's work_mem %q", target, want.workMem)
		}
		want.workMem = plainWorkMem
		mode := probes[0].settings.cacheMode
		if mode == "" || mode == want.cacheMode {
			t.Errorf("%s did not override the serving session's plan_cache_mode %q", target, want.cacheMode)
		}
		want.cacheMode = mode
	}
	after := mounted.preparedRuns(t, phases)
	allGeneric := true
	for index, phase := range phases {
		if warm[index].read.sql != phase.read.sql {
			t.Fatalf("%s SQL changed between warming and measurement", phase.name)
		}
		if phase.name != "history" {
			probe := probes[0]
			probes = probes[1:]
			if probe.sql != phase.read.sql || probe.backend != mounted.backend || probe.err != nil {
				t.Fatalf("%s settings probe does not match its serving statement/backend: %+v", phase.name, probe)
			}
			if probe.settings != want {
				t.Errorf("%s effective settings %+v, want %+v", phase.name, probe.settings, want)
			}
			old, now := before[phase.name], after[phase.name]
			delta := nativeStepPreparedRuns{now.generic - old.generic, now.custom - old.custom}
			switch delta {
			case nativeStepPreparedRuns{generic: 1}:
				if plain {
					t.Errorf("%s used a generic plan for a plain request with plan_cache_mode %q", phase.name, probe.settings.cacheMode)
				}
			case nativeStepPreparedRuns{custom: 1}:
				allGeneric = false
				if want.cacheMode == "force_generic_plan" {
					t.Errorf("%s used a custom plan under force_generic_plan", phase.name)
				}
			default:
				t.Errorf("%s prepared counters changed from %+v to %+v, want exactly one use", phase.name, old, now)
				allGeneric = false
			}
			t.Logf("%s backend %d in repeatable-read, read-only transaction, effective settings %+v, prepared counters %+v to %+v",
				phase.name, mounted.backend, probe.settings, old, now)
		}
		checkMountedNativeStepPhase(t, target, mounted.backend, phase, notices, attempts, plainWorkMem)
	}
	for _, notice := range notices {
		if nativeStepSQLPhase(notice.text) != "" && !slices.ContainsFunc(phases, func(phase nativeStepPhase) bool {
			return strings.TrimSpace(phase.read.sql) == strings.TrimSpace(notice.text)
		}) {
			t.Errorf("unmatched native plan on backend %d:\n%s", notice.backend, notice.text)
		}
	}
	return allGeneric
}

func checkMountedNativeStepPhase(t *testing.T, target string, backend uint32, phase nativeStepPhase, notices []explainedStatement, attempts int, workMem string) {
	t.Helper()
	var matching []explainedStatement
	for _, notice := range notices {
		if strings.TrimSpace(notice.text) == strings.TrimSpace(phase.read.sql) {
			matching = append(matching, notice)
		}
	}
	if len(matching) != 1 || matching[0].backend != backend {
		t.Fatalf("%s needs one matching %s notice on backend %d, got %d: %+v", target, phase.name, backend, len(matching), matching)
	}
	statement := matching[0]
	if workMem != "" {
		var settings struct {
			WorkMem string `json:"work_mem"`
		}
		if err := json.Unmarshal(statement.settings, &settings); err != nil || settings.WorkMem != workMem {
			t.Errorf("%s %s plan work_mem %q, want the request's %q: %v", target, phase.name, settings.WorkMem, workMem, err)
		}
	}
	plan := statement.plan
	blocks, diskSorts := apitest.PlanSpills(t, plan)
	t.Logf("%s %s backend %d temp written blocks %.0f disk sorts %d, planner settings %s\nSQL: %s\nPlan: %s",
		target, phase.name, backend, blocks, diskSorts, statement.settings, statement.text, plan)
	nodes := explaintest.Nodes(t, plan)
	if nodes[0].Loops != 1 || nodes[0].Rows != float64(phase.read.rows) {
		t.Errorf("%s %s notice returned %.0f rows in %.0f loops, traced statement returned %d rows", target, phase.name, nodes[0].Rows, nodes[0].Loops, phase.read.rows)
	}
	if blocks > 0 || diskSorts != 0 {
		t.Errorf("%s %s serving plan spilled: %.0f temporary blocks and %d disk sorts", target, phase.name, blocks, diskSorts)
	}
	switch phase.name {
	case "count":
		if phase.read.rows != 1 {
			t.Errorf("%s count returned %d task groups, want 1", target, phase.read.rows)
		}
		checkNativeStepMetadataReads(t, target, phase.name, phase.read, nodes, "", attempts)
	case "history":
		checkHistoricalStepPlan(t, target, plan, 0)
	case "picker":
		checkNativeStepPayloadRead(t, target, phase.read, plan)
	case "twins":
		if phase.read.rows != 1 {
			t.Errorf("%s historical twins returned %d rows, want the fixture's one twin", target, phase.read.rows)
		}
		checkNativeStepMetadataReads(t, target, phase.name, phase.read, nodes, "", 1)
	}
}
