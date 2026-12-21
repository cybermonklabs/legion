package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// No item a reader may see lies in a project he may not read, and a search that names a project
// answers no item of no project, so a search naming only projects its reader may not read can
// answer nothing (searchParameters.namesNoProjectItsReaderMayRead). Carol, a restricted member of
// HOME, searches with no project named, where every match she may see is counted: she finds HOME's
// issue and no item of OTHER, not its issue, nor a comment there reserved for her as its author,
// nor a comment of no project. Dave, a restricted member of OTHER, finds the comment reserved for
// him there, and bob, an open reader, finds OTHER's issue and the comment of no project, so each
// item is one a search finds. Bob's searches naming HOME and OTHER answer no item of no project.
func TestNoItemAReaderMaySeeLiesInAProjectHeMayNotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	home := createInteractionIssue(t, handler, "HOME", "Zebraquill home notes", "Notes on the home.")
	other := createInteractionIssue(t, handler, "OTHER", "Zebraquill other notes", "Notes on the other.")
	const carol, dave = "carol@example.com", "dave@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, dave, "restricted", "OTHER")
	seedMember(t, database, deps, "bob", "full", "")
	carols := seedAuthorOnlyComment(t, database, other.Key, model.Actor{Kind: "user", ID: carol}, "Zebraquill notes carol keeps.")
	daves := seedAuthorOnlyComment(t, database, other.Key, model.Actor{Kind: "user", ID: dave}, "Zebraquill notes dave keeps.")
	noProject := seedConversationFileComment(t, database)
	ids := func(answer displaymodel.SearchResponse) []string {
		found := make([]string, 0, len(answer.Results))
		for _, hit := range answer.Results {
			found = append(found, hit.ID)
		}
		return found
	}

	carolsAnswer := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, carol)
	if found := ids(carolsAnswer); !slices.Equal(found, []string{home.Key}) || carolsAnswer.Total != 1 || carolsAnswer.TotalCapped {
		t.Errorf("carol's search found %v, counted %d, capped %v, want HOME's issue %s alone, counted exactly: no item of OTHER (%s, her reserved comment %s) and no item of no project (%s)",
			found, carolsAnswer.Total, carolsAnswer.TotalCapped, home.Key, other.Key, carols, noProject)
	}
	if found := ids(keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, dave)); !slices.Contains(found, daves) || !slices.Contains(found, other.Key) {
		t.Errorf("dave's search found %v, want OTHER's issue %s and the comment reserved for him, %s", found, other.Key, daves)
	}
	bobs := ids(keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "bob"))
	if !slices.Contains(bobs, other.Key) || !slices.Contains(bobs, noProject) {
		t.Errorf("bob's search found %v, want OTHER's issue %s and the comment of no project %s", bobs, other.Key, noProject)
	}
	for _, project := range []string{"HOME", "OTHER"} {
		if found := ids(keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}, "project": {project}}, "bob")); slices.Contains(found, noProject) {
			t.Errorf("bob's search naming %s found %v, the comment of no project %s among them", project, found, noProject)
		}
	}
}

// searchStatementRecorder is statementRecorder that also keeps each statement of a batch the
// request sent, as pgx sends the batch: a search sends its page statement in one (queryWithin).
type searchStatementRecorder struct {
	statementRecorder
}

func (r *searchStatementRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

func (r *searchStatementRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (r *searchStatementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A search naming a project its reader may not read answers as one naming a project that does not
// exist, with the same status, body and headers, and neither runs a search statement, so neither
// the answer nor its speed tells the two apart; both answer the page of no hit that a search of a
// project the reader may read answers when nothing matches, whose statements run. Carol, a
// restricted member of HOME, searches for a word only OTHER's issue holds, naming OTHER, NOSUCH and
// HOME, by every search route, and with several projects named through the second version's.
func TestASearchOfAProjectItsReaderMayNotReadAnswersAsOneOfAProjectThatDoesNotExist(t *testing.T) {
	t.Parallel()
	statements := &searchStatementRecorder{}
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{tracer: statements})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	createInteractionIssue(t, handler, "OTHER", "Zebraquill other notes", "Notes on the other.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	search := func(target string) (*httptest.ResponseRecorder, []recordedStatement) {
		var response *httptest.ResponseRecorder
		ran := statements.record(func() {
			request := httptest.NewRequestWithContext(context.WithValue(t.Context(), recordingKey{}, true), http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", carol)
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request)
		})
		return response, ran
	}
	ranASearchStatement := func(ran []recordedStatement) bool {
		return slices.ContainsFunc(ran, func(statement recordedStatement) bool {
			sql := strings.TrimSpace(statement.SQL)
			return strings.HasPrefix(sql, "select list, kind, id, written_at") || strings.HasPrefix(sql, "with q as ")
		})
	}
	// body is the answer with what names the project or this one search made the same in every
	// answer: the project's key, the search's record and its time.
	body := func(response *httptest.ResponseRecorder, projects ...string) map[string]any {
		text := response.Body.String()
		for _, project := range projects {
			text = strings.ReplaceAll(text, `"`+project+`"`, `"PROJECT"`)
		}
		var answer map[string]any
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatalf("decode the answer %s: %v", text, err)
		}
		delete(answer, "search_id")
		delete(answer, "took_ms")
		return answer
	}
	for _, route := range []struct{ name, path string }{
		{"keywords alone", "/api/v1/search/results?keywords_only=true&q=zebraquill"},
		{"the first version", "/api/v1/search?q=zebraquill"},
		{"the second version", "/api/v2/search-results?q=zebraquill"},
	} {
		t.Run(route.name, func(t *testing.T) {
			nosuch, nosuchRan := search(route.path + "&project=NOSUCH")
			again, _ := search(route.path + "&project=NOSUCH")
			hidden, hiddenRan := search(route.path + "&project=OTHER")
			visible, visibleRan := search(route.path + "&project=HOME")
			if hidden.Code != http.StatusOK || nosuch.Code != http.StatusOK || visible.Code != http.StatusOK {
				t.Fatalf("the searches naming OTHER, NOSUCH and HOME answered %d, %d and %d, want 200 each: %s / %s / %s",
					hidden.Code, nosuch.Code, visible.Code, hidden.Body.String(), nosuch.Body.String(), visible.Body.String())
			}
			if ranASearchStatement(hiddenRan) || ranASearchStatement(nosuchRan) {
				t.Errorf("the search naming OTHER ran a search statement (%v), or the one naming NOSUCH did (%v): want neither, so the two take one path",
					ranASearchStatement(hiddenRan), ranASearchStatement(nosuchRan))
			}
			if !ranASearchStatement(visibleRan) {
				t.Fatalf("the search naming HOME ran no search statement, so the record of statements proves nothing")
			}
			if hiddenBody, nosuchBody := body(hidden, "OTHER"), body(nosuch, "NOSUCH"); !maps.EqualFunc(hiddenBody, nosuchBody, decodedEqual) {
				t.Errorf("the search naming OTHER answered %s, and the one naming NOSUCH %s: want the same answer", hidden.Body.String(), nosuch.Body.String())
			}
			if hiddenBody, visibleBody := body(hidden, "OTHER"), body(visible, "HOME"); !maps.EqualFunc(hiddenBody, visibleBody, decodedEqual) {
				t.Errorf("the search naming OTHER answered %s, and the one naming HOME, where nothing matches, %s: want every page of no hit alike",
					hidden.Body.String(), visible.Body.String())
			}
			for name := range maps.Keys(nosuch.Header()) {
				if !slices.Equal(nosuch.Header().Values(name), again.Header().Values(name)) {
					continue
				}
				if !slices.Equal(hidden.Header().Values(name), nosuch.Header().Values(name)) {
					t.Errorf("the header %s is %q naming OTHER and %q naming NOSUCH, want the same", name, hidden.Header().Values(name), nosuch.Header().Values(name))
				}
			}
			for name := range maps.Keys(hidden.Header()) {
				if _, both := nosuch.Header()[name]; !both {
					t.Errorf("the search naming OTHER answered the header %s, which the one naming NOSUCH did not", name)
				}
			}
		})
	}
	t.Run("several projects", func(t *testing.T) {
		hidden, hiddenRan := search("/api/v2/search-results?q=zebraquill&project=OTHER&project=NOSUCH")
		if hidden.Code != http.StatusOK || ranASearchStatement(hiddenRan) {
			t.Errorf("the search naming OTHER and NOSUCH answered %d %s, ran a search statement %v: want the page of no hit, with no statement",
				hidden.Code, hidden.Body.String(), ranASearchStatement(hiddenRan))
		}
	})
}

// decodedEqual compares two values json.Unmarshal decoded.
func decodedEqual(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}
