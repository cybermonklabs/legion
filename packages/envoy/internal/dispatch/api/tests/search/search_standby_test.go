//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const standbyReader = "rita@example.com"

type standbyWorld struct {
	handler                   http.Handler
	served                    *api.ServerForTest
	primary, standby, limited *store.Store
	sent                      *storetest.StatementRecorder
}

type standbyAnswer struct {
	response *httptest.ResponseRecorder
	err      error
}

type standbyCase struct {
	name, words   string
	write         func(t *testing.T) string
	before, after func(written string) []string
}

func newStandbyWorld(t *testing.T) *standbyWorld {
	t.Helper()
	options := testserver.TestServerOptions{Store: flushedStore(t)}
	options.SearchItemsWorkerRuns = true
	w := &standbyWorld{sent: &storetest.StatementRecorder{}}
	w.handler, w.primary, _, w.served = testserver.NewRegisteredTestServer(t, options)
	apitest.CreateSuggestionProject(t, w.handler, "HOME")
	testserver.SeedMember(t, w.primary, w.served.Deps, standbyReader, "full", "")
	return w
}

func (w *standbyWorld) cases(t *testing.T, lists core.SearchKeywordListsForTest) []standbyCase {
	t.Helper()
	mark := map[core.SearchKeywordListsForTest]string{kindLists: "kinds", oneList: "one"}[lists]
	project := "VAULT" + strings.ToUpper(mark)
	apitest.CreateSuggestionProject(t, w.handler, project)
	hidden := apitest.CreateSearchIssue(t, w.handler, "HOME", "Quillwort"+mark+" ledger", "")
	private := apitest.CreateSearchIssue(t, w.handler, project, "Saltmarsh"+mark+" ledger", "")
	thread := apitest.CreateSearchIssue(t, w.handler, "HOME", "Harbour rota "+mark, "")
	testserver.MakeProjectPrivate(t, w.primary, w.served.Deps, project)
	testserver.SeedMember(t, w.primary, w.served.Deps, standbyReader, "full", project)
	only := func(id string) func(string) []string { return func(string) []string { return []string{id} } }
	none := func(string) []string { return nil }
	return []standbyCase{
		{"a row is hidden", "quillwort" + mark, func(t *testing.T) string {
			apitest.SeedExec(t, w.primary, "the issue as its author's alone",
				`update graph_nodes set visibility = 'author' where kind = 'issue' and id = $1`, hidden)
			return ""
		}, only(hidden), none},
		{"a right is taken away", "saltmarsh" + mark, func(t *testing.T) string {
			apitest.AccessWrite(t, w.primary, "take the reader off "+project, func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, w.served.Deps.Events, project, access.PrincipalPerson, standbyReader, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
			return ""
		}, only(private), none},
		{"a text is written", "samphire" + mark, func(t *testing.T) string {
			return apitest.SearchComment(t, w.handler, thread, "alice", "The samphire"+mark+" grows by the slipway.")
		}, none, func(written string) []string { return []string{written} }},
	}
}

func (w *standbyWorld) serveFrom(database *store.Store) {
	api.ServerDetachedForTest(w.served).Wait()
	w.served.Deps.Store = database
}

func standbyTarget(words string) string {
	return "/api/v1/search?keywords_only=true&q=" + url.QueryEscape(words)
}

func (w *standbyWorld) serve(words string) *httptest.ResponseRecorder {
	return apitest.ServeSearch(w.handler, apitest.SearchAs(standbyTarget(words), standbyReader, ""))
}

func foundIn(t *testing.T, words string, response *httptest.ResponseRecorder) []string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status=%d body=%s", words, response.Code, response.Body)
	}
	_, ids := answeredResults(t, standbyTarget(words), response)
	return ids
}

func (w *standbyWorld) found(t *testing.T, database *store.Store, words string) []string {
	t.Helper()
	w.serveFrom(database)
	defer w.serveFrom(w.primary)
	return foundIn(t, words, w.serve(words))
}

func (w *standbyWorld) holdReplay(t *testing.T) (resume func()) {
	t.Helper()
	if _, err := w.standby.Pool.Exec(t.Context(), `select pg_wal_replay_pause()`); err != nil {
		t.Fatalf("hold the standby's replay: %v", err)
	}
	testwait.Until(t, "the standby to hold its replay", func() (string, bool) {
		var state string
		if err := w.standby.Pool.QueryRow(t.Context(), `select pg_get_wal_replay_pause_state()`).Scan(&state); err != nil {
			t.Fatalf("read the state of the standby's replay: %v", err)
		}
		return state, state == "paused"
	})
	return func() {
		t.Helper()
		if _, err := w.standby.Pool.Exec(t.Context(), `select pg_wal_replay_resume()`); err != nil {
			t.Fatalf("let the standby replay again: %v", err)
		}
	}
}

func (w *standbyWorld) position(t *testing.T) string {
	t.Helper()
	position, err := flushedPosition(t.Context(), w.primary.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return position
}

func (w *standbyWorld) asked(from int) int {
	asked := 0
	for _, sql := range w.sent.Statements()[from:] {
		if strings.Contains(sql, "pg_last_wal_replay_lsn") {
			asked++
		}
	}
	return asked
}

func (w *standbyWorld) run(t *testing.T, c standbyCase) {
	t.Helper()
	if err := awaitReplay(testwait.Context(t), w.standby.Pool, w.position(t)); err != nil {
		t.Fatal(err)
	}
	resume := w.holdReplay(t)
	held := true
	defer func() {
		if held {
			resume()
		}
	}()
	written := c.write(t)
	apitest.DrainSearchItems(t, t.Context(), w.primary)
	position, before, after := w.position(t), c.before(written), c.after(written)
	if got := w.found(t, w.primary, c.words); !slices.Equal(got, after) {
		t.Fatalf("control: the primary answers %v after the write, want %v", got, after)
	}
	if got := w.found(t, w.limited, c.words); !slices.Equal(got, before) {
		t.Fatalf("control: the standby, whose replay is held, answers %v, want %v as before the write", got, before)
	}
	w.serveFrom(w.limited)
	defer w.serveFrom(w.primary)
	from, answered := len(w.sent.Statements()), make(chan standbyAnswer, 1)
	ctx := testwait.Context(t)
	go func() {
		err := awaitReplay(ctx, w.standby.Pool, position)
		answered <- standbyAnswer{response: w.serve(c.words), err: err}
	}()
	testwait.Until(t, "the search to wait for the replay, or to answer", func() (int, bool) {
		asked := w.asked(from)
		return asked, asked > 1 || len(answered) > 0
	})
	resume()
	held = false
	answer := testwait.Receive(t, "the search on the standby", answered)
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	if got := foundIn(t, c.words, answer.response); !slices.Equal(got, after) {
		t.Errorf("a search on the standby, asked after the write, answers %v, want %v as the primary", got, after)
	}
}

// TestASearchOnAStandbyAnswersAsItsPrimaryDoesAfterAWrite holds a search on a streaming standby to
// what the primary answers when the search is asked: a row hidden, a right taken away or a text
// written just before is in the answer, though the standby has replayed none of it yet. The search
// waits until the standby has replayed the primary's position (awaitReplay), and then reads the
// rights and the rows there, in one transaction, as the role that row security binds.
func TestASearchOnAStandbyAnswersAsItsPrimaryDoesAfterAWrite(t *testing.T) {
	t.Parallel()
	w := newStandbyWorld(t)
	settings := []core.SearchKeywordListsForTest{kindLists, oneList}
	cases := map[core.SearchKeywordListsForTest][]standbyCase{}
	for _, lists := range settings {
		cases[lists] = w.cases(t, lists)
	}
	apitest.DrainSearchItems(t, t.Context(), w.primary)
	server := startStandby(t, w.primary)
	w.standby = server.open(t, w.sent)
	w.limited = storetest.Request(t, w.standby)
	for _, lists := range settings {
		w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = lists == oneList, lists == oneList
		for _, c := range cases[lists] {
			t.Run(fmt.Sprintf("%s, one keyword list %t", c.name, lists == oneList), func(t *testing.T) { w.run(t, c) })
		}
	}
}
