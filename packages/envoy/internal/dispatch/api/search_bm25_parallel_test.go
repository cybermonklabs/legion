package api

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func warmKindHelpers(t *testing.T, database *store.Store) {
	t.Helper()
	var connections []*pgxpool.Conn
	defer func() {
		for _, conn := range connections {
			conn.Release()
		}
	}()
	for range 8 {
		conn, err := database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, conn)
	}
}

func TestKeywordKindHelpersAnswerTheSingleStatementRowsAndTotals(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	f.served.detached.Wait()
	f.served.meaningArmsAcquire = armsAcquireForTest
	f.served.deps.SearchItemsWorkerRuns = true
	drainSearchItems(t, t.Context(), f.database)
	if _, err := f.database.Pool.Exec(t.Context(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	warmKindHelpers(t, f.database)
	for _, login := range []string{"alice", "bob"} {
		for _, row := range []struct {
			name, target string
			split        bool
		}{
			{"all projects", "/api/v1/search?q=" + projectAccessWord, true},
			{"one project", "/api/v1/search?q=" + projectAccessWord + "&project=OPEN", true},
			{"several projects", "/api/v2/search-results?q=" + projectAccessWord + "&project=OPEN&project=VAULT", true},
			{"empty group", "/api/v1/search/results?q=" + projectAccessWord + "&kind=comment&kind=ask", false},
			{"author", "/api/v1/search/results?q=" + projectAccessWord + "&author=alice", false},
			{"time filter", "/api/v1/search/results?q=" + projectAccessWord + "&updated_since=2020-01-01T00%3A00%3A00Z", false},
			{"phrase", "/api/v1/search?q=%22" + projectAccessWord + "%22", false},
			{"named key", "/api/v1/search?q=OPEN-1", false},
			{"past time", withAsOf(t, "/api/v1/search?q="+projectAccessWord, f.cut), false},
		} {
			for _, mode := range []string{"&keywords_only=true", ""} {
				t.Run(login+"/"+row.name+mode, func(t *testing.T) {
					target := row.target + mode + "&limit=50"
					f.served.deps.KeywordHelperConnections = 0
					want := f.search(t, target, login)
					f.served.deps.KeywordHelperConnections = 2
					client := "kind-oracle-" + t.Name()
					response := serveSearch(f.handler, searchAs(target, login, client))
					if response.Code != http.StatusOK {
						t.Fatalf("%s: %d %s", target, response.Code, response.Body)
					}
					got := f.search(t, target, login)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("rows, order or totals differ: got=%+v want=%+v", got, want)
					}
					f.served.detached.Wait()
					record := oneSearchRecord(t, f.database, "client = $1", client)
					at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == "bm25_helpers" })
					if !row.split {
						if at >= 0 {
							t.Fatalf("unchanged path asked for helpers: %+v", record.Steps)
						}
						return
					}
					if at < 0 || record.Steps[at].Helpers == nil || *record.Steps[at].Helpers != (searchHelpers{Asked: 2, Opened: 2}) || record.Steps[at].US <= 0 {
						t.Fatalf("wide path did not record two helper holds: %+v", record.Steps)
					}
				})
			}
		}
	}
}

func TestKeywordKindPartsKeepEveryScanUnchanged(t *testing.T) {
	t.Parallel()
	const head = "select list, kind, id, written_at\n  from ("
	const scoredHead = "select list, kind, id, written_at, first, second\n  from ("
	const candidates = "                  from ("
	const candidatesEnd = ") candidates\n                 group by kind, id) c"
	const listsSeparator = "\n        union all\n        "
	const scansSeparator = "\nunion all\n"
	for kinds := range searchNoKind {
		for _, scope := range []searchProjectScope{searchOneProject, searchSeveralProjects} {
			p := searchParameters{kinds: kinds}
			if scope == searchSeveralProjects {
				p.projects = []string{"OPEN", "VAULT"}
			}
			whole, names := p.bm25Read(searchBM25Wide)
			parts := searchWideKindParts(p)
			if len(parts) == 0 {
				continue
			}
			prefix, wholeLists, ok := strings.Cut(whole, head)
			if !ok {
				t.Fatal("whole statement has no list projection")
			}
			wholeLists, ok = strings.CutSuffix(wholeLists, ") lists\n "+searchBM25ReadOrder)
			if !ok {
				t.Fatal("whole statement has no final order")
			}
			decompose := func(sql string) (scans, rest []string) {
				t.Helper()
				for _, list := range strings.Split(sql, listsSeparator) {
					before, body, ranked := strings.Cut(list, candidates)
					if !ranked {
						rest = append(rest, strings.Split(list, scansSeparator)...)
						continue
					}
					body, after, ok := strings.Cut(body, candidatesEnd)
					if !ok {
						t.Fatal("candidate grouping changed")
					}
					if !strings.Contains(wholeLists, before+candidates) || !strings.Contains(wholeLists, candidatesEnd+after) {
						t.Fatal("candidate scoring or grouping changed")
					}
					scans = append(scans, strings.Split(body, scansSeparator)...)
				}
				return scans, rest
			}
			var scans, other []string
			for _, part := range parts {
				if part.names != names {
					t.Fatal("part binds different reader arguments")
				}
				before, lists, ok := strings.Cut(part.sql, scoredHead)
				if !ok || before != prefix {
					t.Fatal("part changed the shared word probe")
				}
				lists, ok = strings.CutSuffix(lists, ") lists")
				if !ok {
					t.Fatal("part changed the outer list projection")
				}
				partScans, partOther := decompose(lists)
				scans, other = append(scans, partScans...), append(other, partOther...)
			}
			wantScans, wantOther := decompose(wholeLists)
			for _, pair := range [][2][]string{{scans, wantScans}, {other, wantOther}} {
				slices.Sort(pair[0])
				slices.Sort(pair[1])
				if !slices.Equal(pair[0], pair[1]) {
					t.Fatalf("kind set %d, scope %d: split changed a scan, filter or depth", kinds, scope)
				}
			}
		}
	}
}

func TestKeywordHelperConnectionsAreOffByDefault(t *testing.T) {
	t.Parallel()
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	createInteractionIssue(t, handler, "OFFK", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, context.Background(), database)
	mark := len(trace.recorded())
	response := serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("default search: %d %s", response.Code, response.Body)
	}
	for _, event := range trace.recorded()[mark:] {
		if strings.Contains(event.sql, "set transaction snapshot ") {
			t.Fatal("default keyword search opened a helper")
		}
	}
	if served.deps.KeywordHelperConnections != 0 {
		t.Fatal("default server enables keyword helpers")
	}
}
