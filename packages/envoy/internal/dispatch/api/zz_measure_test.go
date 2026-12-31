//go:build measure

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const measuredHub = "MEASURED HUB"

var leanSummary func(s *server) http.HandlerFunc

func measuredStore(t *testing.T) *store.Store {
	t.Helper()
	opened, err := store.Open(context.Background(), os.Getenv("MEASURE_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func measuredPick(t *testing.T, on *store.Store, sql string, args ...any) []string {
	t.Helper()
	rows, err := on.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	picked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return picked
}

// The body lengths of comments that cite INFRA-6469, sampled evenly over its rows.
var citingBytes = []int{535, 545, 879, 1092, 1502, 1618, 1831, 2415, 3460, 7553, 12631, 13577, 14826, 28294, 46996}

func citingBody(n int, citation string) string {
	sentence := "Measured comment " + strconv.Itoa(n) + " cites " + citation + " and then says what its author saw, which command showed it and what follows from it for the work at hand. "
	want := citingBytes[n%len(citingBytes)]
	var body strings.Builder
	body.WriteString(sentence)
	for body.Len() < want {
		body.WriteString("The run of the check named the same three files as the run before it, so the change reaches no other reader of the list. ")
		if body.Len()%5 == 0 {
			body.WriteString("\n\n")
		}
	}
	return body.String()
}

func TestMeasureSeed(t *testing.T) {
	links, err := strconv.Atoi(os.Getenv("MEASURE_LINKS_IN"))
	if err != nil {
		t.Fatal(err)
	}
	database := measuredStore(t)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, settle: 24 * time.Hour})
	issues := measuredPick(t, database, `select key from issues where closed_at is null order by md5(key) limit 130`)
	project := strings.SplitN(issues[0], "-", 2)[0]
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": measuredHub, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the hub: %d %s", response.Code, response.Body.String())
	}
	var made struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	comment := func(n int, issue, body string) {
		session := fmt.Sprintf("01a237b9-c296-7374-aac2-%012d", n%997)
		answer := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": body,
			"actor": map[string]any{"kind": "session", "id": session, "origin": map[string]string{
				"host": "omp", "machine": "example-machine-" + strconv.Itoa(n%40), "cwd": "/work/example/" + issue, "session_title": "Example worker on " + issue,
			}},
		}, "agent-token")
		if answer.Code != http.StatusCreated {
			t.Errorf("comment %d on %s: %d %.300s", n, issue, answer.Code, answer.Body.String())
		}
	}
	each := func(count, workers int, post func(n int)) {
		var done sync.WaitGroup
		for worker := range workers {
			done.Go(func() {
				for n := worker; n < count && !t.Failed(); n += workers {
					post(n)
				}
			})
		}
		done.Wait()
		if t.Failed() {
			t.FailNow()
		}
	}
	begun := time.Now()
	each(links, 8, func(n int) {
		comment(n, issues[(n%8)+8*((n/8)%(len(issues)/8))], citingBody(n, "dispatch://"+made.Key))
	})
	t.Logf("%d comments that cite %s in %s", links, made.Key, time.Since(begun).Round(time.Second))
	outgoing := slices.Concat(
		measuredPick(t, database, `select 'dispatch://' || issue_key || '/artifact/' || slug from artifacts where issue_key is not null order by md5(id::text) limit $1`, links*6/50),
		measuredPick(t, database, `select 'dispatch://' || issue_key || '/comment/' || id from comments where issue_key is not null and body not like 'Measured comment%' order by md5(id::text) limit $1`, links*8/50),
		measuredPick(t, database, `select 'dispatch://' || key from issues where key <> $2 order by md5(key) limit $1`, links*3/50, made.Key),
	)
	const cited = 20
	each((len(outgoing)+cited-1)/cited, 1, func(n int) {
		comment(n, made.Key, "Seen in "+strings.Join(outgoing[n*cited:min((n+1)*cited, len(outgoing))], ", ")+".")
	})
	t.Logf("%d links out of %s", len(outgoing), made.Key)
	if err := os.WriteFile(os.Getenv("MEASURE_HUB"), []byte(made.Key), 0o644); err != nil {
		t.Fatal(err)
	}
}

type statementTimes struct {
	mu    sync.Mutex
	total float64
	count int
	parts map[string]float64
}

var (
	explainedDuration = regexp.MustCompile(`^duration: ([0-9.]+) ms`)
	statementName     = regexp.MustCompile(`(?s)Query Text: \s*(/\*.*?\*/)?\s*(.{0,90})`)
)

func (s *statementTimes) note(_ *pgconn.PgConn, notice *pgconn.Notice) {
	found := explainedDuration.FindStringSubmatch(notice.Message)
	if found == nil {
		return
	}
	spent, _ := strconv.ParseFloat(found[1], 64)
	name := "?"
	if text := statementName.FindStringSubmatch(notice.Message); text != nil {
		name = strings.Join(strings.Fields(text[2]), " ")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total += spent
	s.count++
	s.parts[name] += spent
}

func (s *statementTimes) take() (float64, int, map[string]float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total, count, parts := s.total, s.count, s.parts
	s.total, s.count, s.parts = 0, 0, map[string]float64{}
	return total, count, parts
}

func medianOf(values []float64) float64 {
	slices.Sort(values)
	return values[len(values)/2]
}

func TestMeasure(t *testing.T) {
	hub, err := os.ReadFile(os.Getenv("MEASURE_HUB"))
	if err != nil {
		t.Fatal(err)
	}
	runs, err := strconv.Atoi(os.Getenv("MEASURE_RUNS"))
	if err != nil {
		t.Fatal(err)
	}
	database := measuredStore(t)
	times := &statementTimes{parts: map[string]float64{}}
	explained := database
	if os.Getenv("MEASURE_EXPLAIN") != "" {
		explained = storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.OnNotice = times.note
			for name, value := range map[string]string{
				"session_preload_libraries": "auto_explain", "auto_explain.log_min_duration": "0", "auto_explain.log_analyze": "off",
				"auto_explain.log_level": "notice", "auto_explain.log_nested_statements": "off",
			} {
				config.ConnConfig.RuntimeParams[name] = value
			}
		})
	}
	serve := func(on *store.Store) http.Handler {
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: on, settle: 24 * time.Hour})
		served.referencesBound = 5 * time.Minute
		if leanSummary == nil {
			return handler
		}
		lean := leanSummary(served)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/lean" {
				lean(w, r)
				return
			}
			handler.ServeHTTP(w, r)
		})
	}
	plain, watched := serve(database), serve(explained)
	usual := measuredPick(t, database, `select issue_key from comments where issue_key is not null group by issue_key order by abs(count(*) - 20), issue_key limit 1`)[0]
	for _, issue := range []string{strings.TrimSpace(string(hub)), usual} {
		t.Logf("issue %s", issue)
		measureIssue(t, plain, watched, times, issue, issue != usual, runs)
	}
}

func measureIssue(t *testing.T, plain, watched http.Handler, times *statementTimes, issue string, isHub bool, runs int) {
	v1, v2 := "/api/v1/issues/"+issue+"/references", "/api/v2/issues/"+issue+"/references"
	for _, form := range []struct{ name, target string }{
		{"whole read, latest versions (dispatch read today)", v1 + "?versions=latest"},
		{"whole read, all versions", v1},
		{"counts=only", v1 + "?counts=only"},
		{"in, 50 at 0", v1 + "?direction=in&limit=50"},
		{"in, 50 at 7000", v1 + "?direction=in&limit=50&offset=7000"},
		{"out, 50 at 0", v1 + "?direction=out&limit=50"},
		{"v2 linked_from, 50 at 0", v2 + "?relation=linked_from&limit=50"},
		{"v2 linked_from, 50 at 7000", v2 + "?relation=linked_from&limit=50&offset=7000"},
		{"v2 members, 50 at 0", v2 + "?relation=members&limit=50"},
		{"summary", v1 + "?versions=latest&form=summary"},
		{"newest mentions in, 200 at 0", v1 + "?versions=latest&direction=in&kind_class=mentions&order=newest&limit=200"},
		{"summary-lean prototype", "/lean?issue=" + issue},
	} {
		if strings.HasPrefix(form.target, "/lean") && leanSummary == nil {
			continue
		}
		if strings.Contains(form.target, "form=") || strings.Contains(form.target, "kind_class=") {
			if os.Getenv("MEASURE_SUMMARY") == "" {
				continue
			}
		}
		get := func(handler http.Handler) (*httptest.ResponseRecorder, float64) {
			begun := time.Now()
			response := dispatchRequest(t, handler, http.MethodGet, form.target, nil, "alice")
			return response, float64(time.Since(begun).Microseconds()) / 1000
		}
		for range 2 {
			get(plain)
			get(watched)
		}
		times.take()
		var server, base, allocated []float64
		var statements int
		var parts map[string]float64
		var response *httptest.ResponseRecorder
		var before, after runtime.MemStats
		for range runs {
			runtime.ReadMemStats(&before)
			var spent float64
			response, spent = get(plain)
			runtime.ReadMemStats(&after)
			server, allocated = append(server, spent), append(allocated, float64(after.TotalAlloc-before.TotalAlloc)/1e6)
			get(watched)
			var total float64
			total, statements, parts = times.take()
			base = append(base, total)
		}
		var packed bytes.Buffer
		zipper := gzip.NewWriter(&packed)
		_, _ = zipper.Write(response.Body.Bytes())
		_ = zipper.Close()
		t.Logf("| %s | %d | %.0f | %.0f | %d | %d | %d | %.0f |", form.name, response.Code, medianOf(server), medianOf(base), statements, response.Body.Len(), packed.Len(), medianOf(allocated))
		if response.Code != http.StatusOK {
			t.Logf("answer: %.300s", response.Body.String())
		}
		names := make([]string, 0, len(parts))
		for name := range parts {
			names = append(names, name)
		}
		slices.SortFunc(names, func(left, right string) int { return int(parts[right]*1000) - int(parts[left]*1000) })
		for _, name := range names[:min(5, len(names))] {
			t.Logf("    part %8.1f ms  %s", parts[name], name)
		}
		if isHub && (strings.HasPrefix(form.name, "summary") || strings.HasPrefix(form.name, "counts")) {
			path := os.Getenv("MEASURE_OUT") + "-" + strings.NewReplacer("=", "-", " ", "-").Replace(form.name)
			if err := os.WriteFile(path+".json", response.Body.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			file, err := os.Create(path + ".pprof")
			if err != nil {
				t.Fatal(err)
			}
			if err := pprof.StartCPUProfile(file); err != nil {
				t.Fatal(err)
			}
			for range runs * 2 {
				get(plain)
			}
			pprof.StopCPUProfile()
			_ = file.Close()
		}
	}
}
