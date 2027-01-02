//go:build testhooks

package search_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const measureSeenSQL = `select coalesce((select array_agg(p.key order by p.key) from public.projects p), '{}'::text[]),
       coalesce((select public.dispatch_viewer_parties()), '{}'::text[])`

var measureSearches = []string{
	"quillwortage", "quillwortage shed", "north quay arrival", "handbook current", `"quillwortage survey"`, "where is the quillwortage kept",
}

type measureRead struct {
	name, method, target string
	body                 map[string]any
}

func measureReads(text string) []measureRead {
	var reads []measureRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		for _, keywords := range []bool{false, true} {
			query := url.Values{"q": {text}}
			name := "GET " + route + " meaning"
			if keywords {
				query.Set("keywords_only", "true")
				name = "GET " + route + " keywords"
			}
			reads = append(reads, measureRead{name: name, method: http.MethodGet, target: route + "?" + query.Encode()})
		}
	}
	body := map[string]any{"title": text}
	return append(reads,
		measureRead{name: "POST /api/v1/projects/{key}/related", method: http.MethodPost, target: "/api/v1/projects/OPEN/related", body: body},
		measureRead{name: "POST /api/v2/projects/{key}/related-searches", method: http.MethodPost, target: "/api/v2/projects/OPEN/related-searches?include=other_projects", body: body})
}

type measuredStatement struct {
	Cell   string `json:"cell"`
	Read   string `json:"read"`
	Search int    `json:"search"`
	SQL    string `json:"sql"`
	Args   []any  `json:"args"`
}

func measureArgs(args []any) []any {
	out := make([]any, len(args))
	for index, arg := range args {
		if _, err := json.Marshal(arg); err == nil {
			out[index] = arg
		} else {
			out[index] = fmt.Sprintf("%v", arg)
		}
	}
	return out
}

// TestMeasureTheSearchRoutesInEachCell (scratch, never merged): the five search routes, with the same made-up searches, in
// four cells: nobody limited as a full member, one member limited as a full member and as that member, and row security on
// as a full member. It checks the role of a request first, prints each read's answer and median time, the time of the read
// of the seen projects apart, and the statements with their arguments that the request pool sent in the cells of the
// request role.
func TestMeasureTheSearchRoutesInEachCell(t *testing.T) {
	counter := &apitest.StatementCounter{}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	var requests *store.Store
	open := func(t testing.TB, database *store.Store) *store.Store {
		traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = counter })
		requests = storetest.RequestAsReleased(t, traced)
		return requests
	}
	f := testserver.SeedProjectAccessRegistered(t, true, apitest.SearchTestOptions{}, testserver.BesideRequests(t, roles.Load, open, api.RegisterForTest))
	deps := *api.ServerDepsForTest(f.Served)
	const rita = "rita@example.com"
	roleOf := func(viewer store.Viewer) string {
		var role string
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select current_user::text`).Scan(&role); err != nil {
			t.Fatalf("read the role of a request of %+v: %v", viewer, err)
		}
		return role
	}
	full, limited := store.Viewer{Person: "bob", Sees: []string{"OPEN"}, Open: true}, store.Viewer{Person: rita, Sees: []string{"OPEN"}}
	seenRead := func(cell string, viewer store.Viewer) {
		var took []time.Duration
		for range 50 {
			started := time.Now()
			var projects, parties []string
			if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), measureSeenSQL).Scan(&projects, &parties); err != nil {
				t.Fatalf("%s: read the seen projects: %v", cell, err)
			}
			took = append(took, time.Since(started))
		}
		slices.Sort(took)
		fmt.Printf("MEASURE-SEEN\t%s\tmedian_us=%d\tp90_us=%d\n", cell, took[len(took)/2].Microseconds(), took[len(took)*9/10].Microseconds())
	}
	var statements []measuredStatement
	answers := map[string]string{}
	cell := func(name, login, wantRole string, viewer store.Viewer, record bool) {
		if role := roleOf(viewer); role != wantRole {
			t.Fatalf("%s: a request runs as %s, want %s", name, role, wantRole)
		}
		fmt.Printf("MEASURE-ROLE\t%s\t%s\n", name, wantRole)
		for index, text := range measureSearches {
			for _, read := range measureReads(text) {
				var took []time.Duration
				var answer string
				for repeat := range 5 {
					mark := counter.Mark()
					started := time.Now()
					response := httptest.NewRecorder()
					f.Handler.ServeHTTP(response, f.Request(t, read.method, read.target, login, read.body))
					took = append(took, time.Since(started))
					if response.Code != http.StatusOK {
						t.Fatalf("%s: %s as %s: %d %.400s", name, read.target, login, response.Code, response.Body.String())
					}
					if repeat == 0 {
						answer = measureAnswer(t, read, response)
						if record {
							counter.Mu.Lock()
							seen := map[string]bool{}
							for _, sent := range counter.Sent[mark:] {
								args := measureArgs(sent.Args)
								key, _ := json.Marshal([]any{sent.Sql, args})
								if !seen[string(key)] {
									seen[string(key)] = true
									statements = append(statements, measuredStatement{Cell: name, Read: read.name, Search: index, SQL: sent.Sql, Args: args})
								}
							}
							counter.Mu.Unlock()
						}
					}
				}
				slices.Sort(took)
				key := fmt.Sprintf("%s\t%d\t%s", login, index, read.name)
				if was, ok := answers[key]; ok && was != answer {
					t.Errorf("%s: %s, search %d answers\n%s\nwant as in the cell before\n%s", name, read.name, index, answer, was)
				}
				answers[key] = answer
				if login == rita && strings.Contains(answer, "VAULT") {
					t.Errorf("%s: rita's answer names VAULT: %s", name, answer)
				}
				fmt.Printf("MEASURE-CELL\t%s\t%d\t%s\tmedian_ms=%.2f\tmin_ms=%.2f\tmax_ms=%.2f\t%s\n", name, index, read.name,
					float64(took[len(took)/2].Microseconds())/1000, float64(took[0].Microseconds())/1000, float64(took[len(took)-1].Microseconds())/1000, answer)
			}
		}
	}
	cell("1 nobody limited, full member", "bob", store.OpenRole, full, false)
	testserver.SeedMember(t, f.Database, deps, rita, "restricted", "OPEN")
	cell("2 one member limited, full member", "bob", store.RequestRole, full, true)
	seenRead("2 one member limited, full member", full)
	cell("3 one member limited, limited member", rita, store.RequestRole, limited, true)
	seenRead("3 one member limited, limited member", limited)
	storetest.TurnRowSecurityOn(t, f.Database)
	cell("4 row security on, full member", "bob", store.RequestRole, full, true)
	seenRead("4 row security on, full member", full)
	var lines bytes.Buffer
	for _, statement := range statements {
		line, err := json.Marshal(statement)
		if err != nil {
			t.Fatalf("write a statement: %v", err)
		}
		lines.Write(append(line, '\n'))
	}
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write(lines.Bytes())
	_ = writer.Close()
	encoded := base64.StdEncoding.EncodeToString(zipped.Bytes())
	const chunk = 4000
	parts := (len(encoded) + chunk - 1) / chunk
	for part := range parts {
		fmt.Printf("MEASURE-STATEMENTS\t%d/%d\t%s\n", part+1, parts, encoded[part*chunk:min(len(encoded), (part+1)*chunk)])
	}
	fmt.Printf("MEASURE-DONE\tstatements=%d\tbytes=%d\n", len(statements), lines.Len())
	t.Errorf("measure done: this scratch test fails on purpose, so that its log comes back")
}

func measureAnswer(t *testing.T, read measureRead, response *httptest.ResponseRecorder) string {
	t.Helper()
	if read.method == http.MethodGet {
		got := testserver.SearchAnswerOf(t, read.target, response)
		return fmt.Sprintf("total=%d hits=%v", got.Total, got.Hits)
	}
	var suggestions displaymodel.Suggestions
	if err := json.Unmarshal(response.Body.Bytes(), &suggestions); err != nil {
		t.Fatalf("read the suggestions of %s: %v", read.target, err)
	}
	return fmt.Sprintf("related=%v other=%v", apitest.CrossProjectItemIDs(suggestions.Related), apitest.CrossProjectItemIDs(suggestions.OtherProjects))
}
