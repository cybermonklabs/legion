//go:build testhooks

package issuelists_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const planRuns = 10

const planBuffersRatio = 2

// TestPrioritiesReadKeepsItsPlans holds the priorities read, whole and its summary, to touch at most
// planBuffersRatio times the shared buffers of the plan made for its values, statement by statement,
// and to answer the same bytes. The reads of every project run on a connection left to choose its
// plans, over enough runs that it may settle on a generic one. The reads that name a project run
// under the generic plan by setting: on a corpus of this size a connection may keep to plans for
// the values, and the read would then be held to itself. SPD01 is the project named, since it holds
// members of every priority. Such a read is counted on a connection that has read every project
// before, as the baseline's has: the first read of a connection also touches the index pages it
// then keeps in its own memory.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds shared-buffer counts of its own statements to a ratio, and the shared buffers and their caching are the whole Postgres server's, which the package's parallel tests use at the same time; it runs alone, as it did on main.
func TestPrioritiesReadKeepsItsPlans(t *testing.T) {
	corpus := seedSpeedCorpus(t)
	baselineServer := newPriorityPlanServer(t, corpus.server, "set plan_cache_mode = force_custom_plan")
	choosing := newPriorityPlanServer(t, corpus.server)
	generic := newPriorityPlanServer(t, corpus.server, "set plan_cache_mode = force_generic_plan")

	everyProject, oneProject := []string{}, []string{"SPD01"}
	generic.Read(t, everyProject, false)
	reads := []struct {
		name     string
		projects []string
		summary  bool
		held     priorityPlanServer
	}{
		{"the whole priorities body", everyProject, false, choosing},
		{"the priorities summary", everyProject, true, choosing},
		{"the whole priorities body of one project", oneProject, false, generic},
		{"the priorities summary of one project", oneProject, true, generic},
	}
	baselines := make([]priorityPlanRun, len(reads))
	for index, read := range reads {
		baseline := baselineServer.Read(t, read.projects, read.summary)
		total := 0.0
		for _, statement := range baseline.statements {
			total += statement.buffers
		}
		if len(baseline.statements) == 0 || total == 0 {
			t.Fatalf("%s under force_custom_plan reported %d statements touching %.0f shared buffers: auto_explain reported no plan, so nothing would be held",
				read.name, len(baseline.statements), total)
		}
		baselines[index] = baseline
		t.Logf("%s answers %d bytes, sha256 %x; under force_custom_plan its %d statements touch %s shared buffers",
			read.name, len(baseline.body), sha256.Sum256(baseline.body), len(baseline.statements), baseline.Counts())
		for number, statement := range baseline.statements {
			t.Logf("  statement %d of %s: %.70s…", number+1, read.name, strings.Join(strings.Fields(statement.text), " "))
		}
	}

	for run := 1; run <= planRuns; run++ {
		for index, read := range reads {
			baseline := baselines[index]
			held := read.held.Read(t, read.projects, read.summary)
			ordered, unmatched := held.inOrderOf(baseline)
			if len(unmatched) > 0 || len(held.statements) != len(baseline.statements) {
				t.Errorf("run %d of %s reported %d statements, want the %d the baseline reported; %d of them are not the baseline's: %q",
					run, read.name, len(held.statements), len(baseline.statements), len(unmatched), unmatched)
				continue
			}
			t.Logf("run %2d of %s: %s shared buffers, against %s under force_custom_plan",
				run, read.name, ordered.Counts(), baseline.Counts())
			for number, statement := range ordered.statements {
				allowed := planBuffersRatio * baseline.statements[number].buffers
				if statement.buffers > allowed {
					t.Errorf("run %d of %s: statement %d (%.60s…) touched %.0f shared buffers, %.1fx the %.0f it touches under force_custom_plan, want at most %dx (%.0f)",
						run, read.name, number+1, strings.Join(strings.Fields(statement.text), " "), statement.buffers,
						statement.buffers/baseline.statements[number].buffers, baseline.statements[number].buffers, planBuffersRatio, allowed)
				}
			}
			if !bytes.Equal(held.body, baseline.body) {
				t.Errorf("run %d of %s answered %d bytes, sha256 %x, want the baseline's %d bytes, sha256 %x, byte for byte",
					run, read.name, len(held.body), sha256.Sum256(held.body), len(baseline.body), sha256.Sum256(baseline.body))
			}
		}
	}

	for index, read := range reads {
		if len(read.projects) == 0 {
			continue
		}
		for _, statement := range baselines[index].statements {
			generics, customs := plannedRuns(t, read.held.store.Pool, apitest.SpeedStatement{Sent: statement.text})
			if generics < planRuns || customs != 0 {
				t.Errorf("%s ran %.60s… under %d generic and %d custom plans, want all of at least %d runs under the generic one",
					read.name, strings.Join(strings.Fields(statement.text), " "), generics, customs, planRuns)
			}
		}
	}
}

type priorityPlanServer struct {
	served  *api.ServerForTest
	store   *store.Store
	plans   *explainedStatements
	backend uint32
}

func newPriorityPlanServer(t *testing.T, of *api.ServerForTest, settings ...string) priorityPlanServer {
	t.Helper()
	plans := &explainedStatements{}
	deps := (*api.ServerDepsForTest(of))
	explaining, backend := explainingConnection(t, deps.Store, plans, settings...)
	deps.Store = explaining
	return priorityPlanServer{served: testserver.DirectServer(deps), store: explaining, plans: plans, backend: backend}
}

func (s priorityPlanServer) Read(t *testing.T, projects []string, summary bool) priorityPlanRun {
	t.Helper()
	s.plans.Take(t)
	body, _, err := api.ServerReadPrioritiesForTest(s.served, context.Background(), nil, projects, summary)
	if err != nil {
		t.Fatalf("read the priorities of %v (summary %t): %v", projects, summary, err)
	}
	response := httptest.NewRecorder()
	core.WriteJSON(response, http.StatusOK, body)
	run := priorityPlanRun{body: response.Body.Bytes(), statements: s.plans.Take(t)}
	for _, statement := range run.statements {
		if statement.backend != s.backend {
			t.Fatalf("a plan of the read came from server process %d, want the held connection's %d", statement.backend, s.backend)
		}
	}
	return run
}

type priorityPlanRun struct {
	body       []byte
	statements []explainedStatement
}

func (r priorityPlanRun) Counts() string {
	counts := make([]string, len(r.statements))
	for index, statement := range r.statements {
		counts[index] = fmt.Sprintf("%.0f", statement.buffers)
	}
	return "[" + strings.Join(counts, " ") + "]"
}

func (r priorityPlanRun) inOrderOf(baseline priorityPlanRun) (priorityPlanRun, []string) {
	ordered := priorityPlanRun{body: r.body, statements: make([]explainedStatement, len(baseline.statements))}
	matched := make([]bool, len(baseline.statements))
	var unmatched []string
	for _, statement := range r.statements {
		found := false
		for index, wanted := range baseline.statements {
			if !matched[index] && wanted.text == statement.text {
				ordered.statements[index], matched[index], found = statement, true, true
				break
			}
		}
		if !found {
			unmatched = append(unmatched, fmt.Sprintf("%.60s…", strings.Join(strings.Fields(statement.text), " ")))
		}
	}
	return ordered, unmatched
}

type explainedStatements struct {
	mu         sync.Mutex
	statements []explainedStatement
	faults     []string
}

type explainedStatement struct {
	backend  uint32
	text     string
	buffers  float64
	temp     float64
	plan     json.RawMessage
	settings json.RawMessage
}

func (e *explainedStatements) notice(connection *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained struct {
		Text     string          `json:"Query Text"`
		Plan     json.RawMessage `json:"Plan"`
		Settings json.RawMessage `json:"Settings"`
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var top apitest.AnalyzedNode
	err := json.Unmarshal([]byte(plan), &explained)
	if err == nil {
		err = json.Unmarshal(explained.Plan, &top)
	}
	if err != nil {
		e.faults = append(e.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	e.statements = append(e.statements, explainedStatement{
		backend:  connection.PID(),
		text:     explained.Text,
		buffers:  top.SharedHitBlocks + top.SharedReadBlocks,
		temp:     top.TempReadBlocks + top.TempWriteBlocks,
		plan:     explained.Plan,
		settings: explained.Settings,
	})
}

func (e *explainedStatements) Take(t *testing.T) []explainedStatement {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", e.faults)
	}
	statements := e.statements
	e.statements = nil
	return statements
}

func explainingConnection(t *testing.T, database *store.Store, plans *explainedStatements, settings ...string) (*store.Store, uint32) {
	t.Helper()
	return explainingConnectionWithTracer(t, database, plans, nil, settings...)
}

func explainingConnectionWithTracer(t *testing.T, database *store.Store, plans *explainedStatements, tracer pgx.QueryTracer, settings ...string) (*store.Store, uint32) {
	t.Helper()
	ctx := context.Background()
	explaining := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = plans.notice
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
		afterConnect := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, connection *pgx.Conn) error {
			if afterConnect != nil {
				if err := afterConnect(ctx, connection); err != nil {
					return err
				}
			}
			for _, statement := range append([]string{
				"load 'auto_explain'",
				"set auto_explain.log_min_duration = 0",
				"set auto_explain.log_analyze = on",
				"set auto_explain.log_buffers = on",
				"set auto_explain.log_format = json",
				"set auto_explain.log_level = notice",
			}, settings...) {
				if _, err := connection.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s on the connection the plans are read on: %w", statement, err)
				}
			}
			return nil
		}
	})
	var backend uint32
	if err := explaining.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&backend); err != nil {
		t.Fatalf("read the connection the plans are read on: %v", err)
	}
	return explaining, backend
}
