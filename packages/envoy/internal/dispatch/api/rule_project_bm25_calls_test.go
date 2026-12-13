package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func testRuleProjectCorrelatedOwnerCalls(t *testing.T) {
	database := ruleProjectOwnerDatabase(t, ruleProjectOwnerCase{})
	seedPeople(t, database, "owner@example.com")
	database, counter := newRuleProjectNoticeCounter(t, database)
	tracer := &identicalTracer{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, system: database, tracer: tracer})
	viewer := model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true}
	read := func() *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/search?q=fixture&keywords_only=true", nil, "owner@example.com")
		request = request.WithContext(context.WithValue(request.Context(), identicalTraceMark{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("search: %d %s", response.Code, response.Body.String())
		}
		awaitBackgroundWrites(t, served)
		return response
	}
	var ids []string
	measure := func() ruleProjectCorrelatedRun {
		t.Helper()
		read()
		tracer.take()
		counter.reset(t)
		response := read()
		if !strings.Contains(response.Body.String(), ids[len(ids)-1]) {
			t.Fatal("the correlated owner read did not answer the newly seeded document")
		}
		correlated := false
		for _, statement := range tracer.take() {
			correlated = correlated || strings.Contains(statement.SQL, "dispatch_bm25_item_matches_for_projects")
		}
		if !correlated {
			t.Fatal("the production search sent no correlated dispatch_bm25_item_matches_for_projects call")
		}
		run := ruleProjectCorrelatedRun{
			results: decodeBody[struct {
				Results json.RawMessage `json:"results"`
			}](t, response).Results,
			search:   counter.counts(t),
			readOnly: counter.callsIn("dispatch_viewer_projects", ruleProjectReadOnlyScan),
		}
		ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
			counter.reset(t)
			run.rows = ruleProjectReadRows(t, tx, `select item.id from unnest($1::text[]) as item(id)
				where exists (select from public.dispatch_bm25_item_matches_for_projects('document', item.id, 'fixture', '', true, (select public.dispatch_viewer_projects())))`, ids)
			run.direct = counter.counts(t)
		})
		return run
	}
	var smallSearch int64
	var unchanged ruleProjectCorrelatedRun
	seeded := 0
	for _, size := range []int{1, 9} {
		var last string
		for number := seeded + 1; number <= size; number++ {
			last = fmt.Sprintf("00000000-0000-4000-8000-%012d", 300+number)
			ids = append(ids, last)
			copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values($1::uuid,'ACME-1','ACME',$2,'Fixture','doc','{}')`, last, fmt.Sprintf("item-%d", number))
			copiedProjectExec(t, database.Pool, `insert into artifact_versions(artifact_id,number,markdown,authors) values($1::uuid,1,'A fixture document.','[]')`, last)
		}
		seeded = size
		drainSearchItems(t, t.Context(), database)
		unchanged = measure()
		if findings := unchanged.findings(size, smallSearch); len(findings) != 0 {
			t.Fatalf("correlated owner reads of %d rows: %s", size, strings.Join(findings, "; "))
		}
		if size == 1 {
			smallSearch = unchanged.search["dispatch_viewer_projects"]
		}
		t.Logf("%d rows: search viewer-set calls=%d (%d in a repeatable-read read-only transaction), direct viewer-set calls=%d",
			size, unchanged.search["dispatch_viewer_projects"], unchanged.readOnly, unchanged.direct["dispatch_viewer_projects"])
	}
	ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		legacy := ruleProjectReadRows(t, tx, `select kind, id from public.dispatch_bm25_item_matches('document', $1, 'fixture', '', true)`, ids[0])
		if len(legacy) != 1 {
			t.Fatalf("5-arg legacy matches=%d, want 1", len(legacy))
		}
		ruleProjectNoRowCalls(t, counter.counts(t))
		counter.reset(t)
		readingOff := ruleProjectReadRows(t, tx, `select kind, id from public.dispatch_bm25_item_matches_for_projects('document', $1, 'fixture', '', true, null)`, ids[0])
		ruleProjectSameRows(t, legacy, readingOff)
		if counter.counts(t)["dispatch_artifact_row_visible"] != 1 {
			t.Fatalf("null viewer set did not take the base artifact fallback: %v", counter.counts(t))
		}
	})
	for _, mutant := range []struct {
		name, probe string
		rejections  []string
	}{{
		name:       "a helper that calls dispatch_sees_project for each match",
		probe:      `select coalesce(public.dispatch_sees_project(m.id), false) as value`,
		rejections: []string{"the correlated owner reader looked up", "dispatch_sees_project called"},
	}, {
		name:       "a helper that reads the viewer set in each call",
		probe:      `select coalesce(cardinality(public.dispatch_viewer_projects()), -1) as value`,
		rejections: []string{"search correlated viewer-set calculations grew", "direct correlated viewer-set calls="},
	}} {
		restore := mutateRuleProjectCorrelatedHelper(t, database, mutant.probe)
		mutated := measure()
		restore()
		if !bytes.Equal(mutated.results, unchanged.results) {
			t.Fatalf("%s changed the search's results\nunchanged: %s\nmutated: %s", mutant.name, unchanged.results, mutated.results)
		}
		ruleProjectSameRows(t, unchanged.rows, mutated.rows)
		findings := mutated.findings(len(ids), smallSearch)
		for _, rejection := range mutant.rejections {
			if !slices.ContainsFunc(findings, func(finding string) bool { return strings.HasPrefix(finding, rejection) }) {
				t.Errorf("%s: no finding starts %q; the unchanged checks found %q", mutant.name, rejection, findings)
			}
		}
	}
}

type ruleProjectCorrelatedRun struct {
	results  json.RawMessage
	search   map[string]int64
	readOnly int64
	rows     []string
	direct   map[string]int64
}

// findings answers each check the run fails, so a mutated helper's run can be shown to fail them
// without failing the test. smallSearch is the search's viewer-set calls at one row, 0 while that
// run is measured.
func (r ruleProjectCorrelatedRun) findings(size int, smallSearch int64) []string {
	var findings []string
	if calls := r.search["dispatch_sees_project"]; calls != 0 {
		findings = append(findings, fmt.Sprintf("the correlated owner reader looked up %d held projects", calls))
	}
	switch calls := r.search["dispatch_viewer_projects"]; {
	case calls == 0:
		findings = append(findings, "no statement-cached viewer set was read")
	case smallSearch != 0 && calls != smallSearch:
		findings = append(findings, fmt.Sprintf("search correlated viewer-set calculations grew from %d to %d", smallSearch, calls))
	}
	if r.readOnly == 0 {
		findings = append(findings, "no counted viewer-set call of the search ran in a repeatable-read read-only transaction")
	}
	if len(r.rows) != size {
		findings = append(findings, fmt.Sprintf("direct correlated matches=%d, want %d", len(r.rows), size))
	}
	findings = append(findings, ruleProjectHeldProjectCalls(r.direct)...)
	if calls := r.direct["dispatch_viewer_projects"]; calls != 1 {
		findings = append(findings, fmt.Sprintf("direct correlated viewer-set calls=%d, want 1", calls))
	}
	return findings
}

// mutateRuleProjectCorrelatedHelper replaces dispatch_bm25_item_matches_for_projects with a helper
// that answers the rows of an unchanged copy and evaluates probe for each of them (m names the
// row), until restore. probe must answer a value that is never null: the value sits in an OFFSET 0
// subquery and is tested, so Postgres evaluates the call, and the test keeps every row.
func mutateRuleProjectCorrelatedHelper(t *testing.T, database *store.Store, probe string) (restore func()) {
	t.Helper()
	const helper = "public.dispatch_bm25_item_matches_for_projects"
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure)`, helper+"(text,text,text,text,boolean,text[])").Scan(&definition); err != nil {
		t.Fatalf("read %s: %v", helper, err)
	}
	copiedProjectExec(t, database.Pool, strings.Replace(definition, helper+"(", "public.rp_unmutated_bm25_item_matches(", 1))
	copiedProjectExec(t, database.Pool, `create or replace function `+helper+`(p_kind text, p_id text, p_words text, p_must text, p_with_words boolean, p_viewer_projects text[])
		returns table(kind text, id text) language sql stable security definer rows 1 set search_path = pg_catalog, public as $mutant$
		select m.kind, m.id from public.rp_unmutated_bm25_item_matches($1, $2, $3, $4, $5, $6) m
		cross join lateral (`+probe+` offset 0) probe
		where probe.value is not null $mutant$`)
	return func() { copiedProjectExec(t, database.Pool, definition) }
}

const ruleProjectNoticeHint = "rule project function call"

// ruleProjectNoticeMode is the detail of each counted call's notice: the isolation and the
// read-only setting of the transaction the call ran in.
const ruleProjectNoticeMode = `current_setting('transaction_isolation') || '/' || current_setting('transaction_read_only')`

// ruleProjectReadOnlyScan is the detail of a call in the transaction beginSearchScan opens.
const ruleProjectReadOnlyScan = "repeatable read/on"

type ruleProjectNoticeKey struct{ name, mode string }

type ruleProjectNoticeCounter struct {
	mu      sync.Mutex
	calls   map[string]int64
	modes   map[ruleProjectNoticeKey]int64
	unknown []string
}

// newRuleProjectNoticeCounter wraps the functions newRuleProjectCounter wraps, but each call
// raises a notice instead of taking nextval: the search's scan runs REPEATABLE READ READ ONLY,
// where nextval on a permanent sequence fails with SQLSTATE 25006. The returned store's pool is
// opened with the collector already on its configuration, and every pool a server or a request
// store opens beside it copies that configuration, so each of their connections reports its
// notices here.
func newRuleProjectNoticeCounter(t *testing.T, database *store.Store) (*store.Store, *ruleProjectNoticeCounter) {
	t.Helper()
	counter := &ruleProjectNoticeCounter{calls: map[string]int64{"party_session_inputs": 0}, modes: map[ruleProjectNoticeKey]int64{}}
	names := wrapRuleProjectCounterFunctions(t, database, func(name string) string {
		record := fmt.Sprintf("raise notice using message = '%s', hint = '%s', detail = %s;", name, ruleProjectNoticeHint, ruleProjectNoticeMode)
		if name == "dispatch_party_visible" {
			record += fmt.Sprintf(`declare party text; begin
				for party in select p from unnest($1) p where p like 'session:%%' loop
					raise notice using message = 'party_session_inputs', hint = '%s', detail = %s;
				end loop;
			end;`, ruleProjectNoticeHint, ruleProjectNoticeMode)
		}
		return record
	})
	for _, name := range names {
		counter.calls[name] = 0
	}
	counted := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		previous := config.ConnConfig.OnNotice
		config.ConnConfig.OnNotice = func(connection *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.Hint == ruleProjectNoticeHint {
				counter.mu.Lock()
				if _, known := counter.calls[notice.Message]; known {
					counter.calls[notice.Message]++
					counter.modes[ruleProjectNoticeKey{notice.Message, notice.Detail}]++
				} else {
					counter.unknown = append(counter.unknown, notice.Message)
				}
				counter.mu.Unlock()
			}
			if previous != nil {
				previous(connection, notice)
			}
		}
	})
	return counted, counter
}

func (c *ruleProjectNoticeCounter) reset(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for name := range c.calls {
		c.calls[name] = 0
	}
	clear(c.modes)
}

func (c *ruleProjectNoticeCounter) counts(t *testing.T) map[string]int64 {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.unknown) != 0 {
		t.Fatalf("counter notices named no wrapped function: %q", c.unknown)
	}
	return maps.Clone(c.calls)
}

func (c *ruleProjectNoticeCounter) callsIn(name, mode string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.modes[ruleProjectNoticeKey{name, mode}]
}
