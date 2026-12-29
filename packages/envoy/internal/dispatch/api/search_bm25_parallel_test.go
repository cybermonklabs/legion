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
	drainSearchItems(t, t.Context(), f.database)
	if _, err := f.database.Pool.Exec(t.Context(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	warmKindHelpers(t, f.database)
	for _, login := range []string{"alice", "bob"} {
		for _, query := range []string{
			"q=" + projectAccessWord,
			"q=" + projectAccessWord + "&project=OPEN",
			"q=" + projectAccessWord + "&kind=comment&kind=ask",
			"q=" + projectAccessWord + "&author=alice",
			"q=%22" + projectAccessWord + "%22",
			"q=OPEN-1",
		} {
			target := "/api/v1/search?" + query + "&keywords_only=true&limit=100"
			f.served.deps.KeywordHelperConnections = 0
			want := f.search(t, target, login)
			f.served.deps.KeywordHelperConnections = 2
			got := f.search(t, target, login)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s as %s: helpers answered %+v; single statement %+v", target, login, got, want)
			}
		}
	}
	client := "kind-helpers-oracle"
	response := serveSearch(f.handler, searchAs("/api/v1/search?q="+projectAccessWord+"&keywords_only=true", "alice", client))
	if response.Code != http.StatusOK {
		t.Fatalf("split search: %d %s", response.Code, response.Body)
	}
	f.served.detached.Wait()
	record := oneSearchRecord(t, f.database, "client = $1", client)
	at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == "bm25_helpers" })
	if at < 0 || record.Steps[at].Helpers == nil || record.Steps[at].Helpers.Opened != 2 || record.Steps[at].US <= 0 {
		t.Fatalf("the wide search did not record its two helpers and their hold: %+v", record.Steps)
	}
}

func TestKeywordKindPartsKeepEveryScanUnchanged(t *testing.T) {
	t.Parallel()
	const head = "select list, kind, id, written_at\n  from ("
	const scoredHead = "select list, kind, id, written_at, first, second\n  from ("
	const candidatesEnd = ") candidates\n                 group by kind, id) c"
	for kinds := range searchNoKind {
		for _, scope := range []searchProjectScope{searchOneProject, searchSeveralProjects} {
			parameters := searchParameters{kinds: kinds}
			if scope == searchSeveralProjects {
				parameters.projects = []string{"OPEN", "VAULT"}
			}
			whole, names := parameters.bm25Read(searchBM25Wide)
			parts := searchWideKindParts(parameters)
			if len(parts) == 0 {
				continue
			}
			var scans []string
			for _, part := range parts {
				if part.names != names {
					t.Fatal("a part binds a different set of reader arguments")
				}
				before, rest, ok := strings.Cut(part.sql, scoredHead)
				if !ok || !strings.HasPrefix(whole, before+head) {
					t.Fatal("a part changed the shared word probe")
				}
				_, rest, ok = strings.Cut(rest, "                  from (")
				if !ok {
					t.Fatal("a part has no candidate grouping")
				}
				body, _, ok := strings.Cut(rest, candidatesEnd)
				if !ok {
					t.Fatal("a part changed the candidate grouping")
				}
				scans = append(scans, strings.Split(body, "\nunion all\n")...)
			}
			_, rest, _ := strings.Cut(whole, head)
			_, rest, _ = strings.Cut(rest, "                  from (")
			body, _, _ := strings.Cut(rest, candidatesEnd)
			want := strings.Split(body, "\nunion all\n")
			slices.Sort(scans)
			slices.Sort(want)
			if !slices.Equal(scans, want) {
				t.Fatalf("kind set %d, scope %d: split changed a scan, filter or depth", kinds, scope)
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
	warmKindHelpers(t, database)
	mark := len(trace.recorded())
	response := serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("default search: %d %s", response.Code, response.Body)
	}
	for _, event := range trace.recorded()[mark:] {
		if strings.Contains(event.sql, "set transaction snapshot ") {
			t.Fatal("the default keyword search opened a helper")
		}
	}
	if served.deps.KeywordHelperConnections != 0 {
		t.Fatal("the default server enables keyword helpers")
	}
}
