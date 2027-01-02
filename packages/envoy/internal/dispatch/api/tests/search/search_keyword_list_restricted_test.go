//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	settingFullReader       = "full.reader@example.com"
	settingRestrictedReader = "restricted.reader@example.com"
)

type settingWorld struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	served   *api.ServerForTest
	recorder *storetest.StatementRecorder
	change   *accessChange
}

type accessChange struct {
	*storetest.StatementRecorder
	mu    sync.Mutex
	left  int
	write func()
}

func (c *accessChange) arm(at int, write func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.left, c.write = at, write
}

func (c *accessChange) disarm() (armed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	armed, c.write = c.write != nil, nil
	return armed
}

func (c *accessChange) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	var write func()
	if c.write != nil {
		if c.left--; c.left == 0 {
			write, c.write = c.write, nil
		}
	}
	c.mu.Unlock()
	if write != nil {
		write()
	}
	return c.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

type settingAnswer struct {
	path, body string
	sent       []string
}

func newSettingWorld(t *testing.T) *settingWorld {
	t.Helper()
	w := &settingWorld{recorder: &storetest.StatementRecorder{}}
	w.change = &accessChange{StatementRecorder: w.recorder}
	w.handler, w.database, w.deps, w.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Tracer: w.change, SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
	for _, project := range []string{"HOME", "SIDE", "OPEN"} {
		w.fill(t, project)
	}
	testserver.SeedMember(t, w.database, w.deps, settingFullReader, "full", "")
	testserver.SeedMember(t, w.database, w.deps, settingRestrictedReader, "restricted", "HOME")
	testserver.SeedMember(t, w.database, w.deps, settingRestrictedReader, "restricted", "SIDE")
	apitest.DrainSearchItems(t, t.Context(), w.database)
	return w
}

func (w *settingWorld) fill(t *testing.T, project string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.handler, project, "Aurora over the harbour of "+project, "")
	for n := range 3 {
		apitest.SearchComment(t, w.handler, issue.Key, "alice", fmt.Sprintf("The aurora stands over the harbour in run %d of %s.", 20260731+n, project))
	}
}

func (w *settingWorld) hide(t *testing.T, project string) {
	t.Helper()
	w.fill(t, project)
	testserver.MakeProjectPrivate(t, w.database, w.deps, project)
	apitest.DrainSearchItems(t, t.Context(), w.database)
}

func (w *settingWorld) search(t *testing.T, one, restricted bool, reader, query string) settingAnswer {
	t.Helper()
	w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, restricted
	what := fmt.Sprintf("%s for %s, one list %t, for restricted members %t", query, reader, one, restricted)
	mark := len(w.recorder.Statements())
	response := apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v2/search-results?"+query, reader, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("%s: the search answered %d %s, want 200", what, response.Code, response.Body)
	}
	answer := settingAnswer{path: searchReadPath(t, w.database, w.served, what, response)}
	for _, statement := range searchStatementsSince(w.recorder, mark) {
		if searchRowsRead.MatchString(statement) {
			answer.sent = append(answer.sent, statement)
		}
	}
	body := apitest.DecodeBody[map[string]any](t, response)
	delete(body, "search_id")
	delete(body, "took_ms")
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	answer.body = string(encoded)
	return answer
}

func (answer settingAnswer) keywordSent() []string {
	return slices.DeleteFunc(slices.Clone(answer.sent), meaningQueueItem)
}

func (answer settingAnswer) same(other settingAnswer) bool {
	return answer.path == other.path && answer.body == other.body && slices.Equal(answer.keywordSent(), other.keywordSent())
}

func (answer settingAnswer) difference(other settingAnswer) string {
	got, want := answer.keywordSent(), other.keywordSent()
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	first := func(sent []string) string {
		if at < len(sent) {
			return sent[at][:min(len(sent[at]), 400)]
		}
		return "nothing"
	}
	return fmt.Sprintf("path %s against %s, the same body %t, %d against %d keyword statements, apart from the %dth: %q against %q; %d against %d items of the meaning queue",
		answer.path, other.path, answer.body == other.body, len(got), len(want), at, first(got), first(want), len(answer.sent)-len(got), len(other.sent)-len(want))
}

// TestTheSettingOfRestrictedMembersDecidesOnlyTheirSearchWithoutAProject sends each search with the
// four combinations of DISPATCH_SEARCH_KEYWORD_LIST and DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED, for a
// restricted member and for another person, before and after a project becomes private to others. With
// `one` and `kinds`, the restricted member's search that names no project sends the same keyword
// statements, byte for byte, reads the same way and gets the same answer as with neither setting. Every
// other search is the one of a server with `one` for both. With the first setting at `kinds` the second
// one changes nothing. The items of the meaning queue, whose texts neither setting changes, run beside
// the search on helper connections, in an order that is not fixed, and the comparisons leave them out.
//
// The projects a search names are readable, not readable, or one of each: every one of these forms is
// sent with one word, and every other kind of search without a project. The statements for a restricted
// member who names projects are those for the other person.
//
// Control: with `one` for both, every search that reads sends other statements than with neither. The
// restricted member's search of the one project they may not read sends nothing but the reading of its
// words, and finds nothing, with each of the four combinations.
func TestTheSettingOfRestrictedMembersDecidesOnlyTheirSearchWithoutAProject(t *testing.T) {
	t.Parallel()
	var searches []struct{ words, projects string }
	for _, projects := range []string{"", "&project=HOME", "&project=OPEN", "&project=HOME&project=SIDE", "&project=HOME&project=OPEN"} {
		searches = append(searches, struct{ words, projects string }{"q=aurora", projects})
	}
	for _, words := range []string{"q=%22aurora+stands%22", "q=aurora+-ferry", "q=-ferry", "q=20260731", "q=aurora&author=alice", "q=aurora&kind=comment", "q=aurora&keywords_only=true"} {
		searches = append(searches, struct{ words, projects string }{words, ""})
	}
	for _, stage := range []string{"every project public", "a project private to others"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			w, sent := newSettingWorld(t), searches
			if stage != "every project public" {
				w.hide(t, "VAULT")
				sent = searches[:6]
			}
			for _, search := range sent {
				query := search.words + search.projects
				ones := map[string]settingAnswer{}
				for _, reader := range []string{settingFullReader, settingRestrictedReader} {
					what := fmt.Sprintf("%s: %s for %s", stage, query, reader)
					kinds, one := w.search(t, false, false, reader, query), w.search(t, true, true, reader, query)
					ones[reader] = one
					if reader == settingRestrictedReader && search.projects == "&project=OPEN" {
						if !slices.Equal(kinds.sent, []string{searchkit.SearchEngineReadingForTest}) || !strings.Contains(kinds.body, `"items":[]`) || !one.same(kinds) || !slices.Equal(one.sent, kinds.sent) {
							t.Errorf("%s: a search of a project they may not read sends %d statements on %s and answers %s, and %d on %s and %s with the one list, want nothing but the reading of its words and no item from both",
								what, len(kinds.sent), kinds.path, kinds.body, len(one.sent), one.path, one.body)
						}
					} else if slices.Equal(kinds.keywordSent(), one.keywordSent()) || len(kinds.keywordSent()) == 0 {
						t.Errorf("control: %s: the one list sends the %d statements of a list for each kind", what, len(kinds.sent))
					}
					if got := w.search(t, false, true, reader, query); !got.same(kinds) {
						t.Errorf("%s: with the second setting alone the search reads on %s and answers %s, want %s and %s of neither setting; %s", what, got.path, got.body, kinds.path, kinds.body, got.difference(kinds))
					}
					want, name := one, "both"
					if reader == settingRestrictedReader && search.projects == "" {
						want, name = kinds, "neither setting"
					}
					if got := w.search(t, true, false, reader, query); !got.same(want) {
						t.Errorf("%s: with the first setting alone the search sends %d statements, reads on %s and answers %s, want the %d statements, %s and %s of %s; %s",
							what, len(got.sent), got.path, got.body, len(want.sent), want.path, want.body, name, got.difference(want))
					}
				}
				if full, restricted := ones[settingFullReader], ones[settingRestrictedReader]; stage != "every project public" && search.projects == "&project=HOME" && !slices.Equal(full.sent, restricted.sent) {
					t.Errorf("%s: %s: a restricted member's search of a project they may read sends other statements than another person's", stage, query)
				}
			}
		})
	}
}

// TestAProjectThatIsHiddenChangesNoReadersListOrAnswer searches with DISPATCH_SEARCH_KEYWORD_LIST=one and
// the default for restricted members, before and after a project whose rows hold the same words is made
// private to others. Each reader's search reads the same way and finds the same items in the same order,
// with the same numbers. Only the scores may move, because the index weighs a word by all its rows. A
// member of the private project reads the same way too, and finds its items besides.
func TestAProjectThatIsHiddenChangesNoReadersListOrAnswer(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	type found struct {
		Total, Reachable int
		TotalCapped      bool `json:"total_capped"`
		Items            []struct{ Kind, ID string }
	}
	read := func(reader, query string) (path, rendering string) {
		t.Helper()
		answer := w.search(t, true, false, reader, query)
		var body found
		if err := json.Unmarshal([]byte(answer.body), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Items) == 0 {
			t.Fatalf("%s for %s finds nothing", query, reader)
		}
		return answer.path, fmt.Sprintf("%+v", body)
	}
	queries := []string{"q=aurora&keywords_only=true", "q=%22aurora+stands%22&keywords_only=true", "q=aurora&project=HOME&keywords_only=true", "q=aurora&author=alice&keywords_only=true"}
	readers := []string{settingFullReader, settingRestrictedReader, "alice"}
	before := map[string][2]string{}
	for _, reader := range readers {
		for _, query := range queries {
			path, answer := read(reader, query)
			if kinds := !strings.HasPrefix(path, "one-"); kinds != (reader == settingRestrictedReader && !strings.Contains(query, "project=")) {
				t.Errorf("%s for %s reads on %s, want the lists of each kind for the restricted member's search without a project alone", query, reader, path)
			}
			before[reader+query] = [2]string{path, answer}
		}
	}
	w.hide(t, "VAULT")
	for _, reader := range readers {
		for _, query := range queries {
			path, answer := read(reader, query)
			was := before[reader+query]
			if path != was[0] {
				t.Errorf("%s for %s reads on %s once a project is private, want %s", query, reader, path, was[0])
			}
			if reader != "alice" && answer != was[1] {
				t.Errorf("%s for %s finds %s once a project is private, want %s", query, reader, answer, was[1])
			}
		}
	}
	if _, answer := read("alice", queries[0]); answer == before["alice"+queries[0]][1] {
		t.Error("control: the owner of the private project finds none of its items")
	}
}

// TestAPersonWhoseAccessChangesDuringASearchGetsTheListsOfOneAccess makes a person a restricted member,
// and a restricted member a full one, just before each statement of a search that names no project, with
// DISPATCH_SEARCH_KEYWORD_LIST=one and the default for restricted members. Whenever the change falls, the
// search sends the statements of a full member or those of a restricted one.
//
// Control: the change falls early enough for the later access and late enough for the earlier one.
func TestAPersonWhoseAccessChangesDuringASearchGetsTheListsOfOneAccess(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	const query = "q=aurora&keywords_only=true"
	become := func(kind string) error {
		_, err := w.database.Pool.Exec(context.Background(), `update people set member_kind = $2 where email = $1`, settingRestrictedReader, kind)
		return err
	}
	of := map[string]settingAnswer{}
	for _, kind := range []string{"full", "restricted"} {
		if err := become(kind); err != nil {
			t.Fatal(err)
		}
		of[kind] = w.search(t, true, false, settingRestrictedReader, query)
	}
	if of["full"].path == of["restricted"].path {
		t.Fatalf("a full and a restricted member both read on %s, so this compares nothing", of["full"].path)
	}
	for _, change := range [][2]string{{"full", "restricted"}, {"restricted", "full"}} {
		found := map[string]int{}
		for at := 1; ; at++ {
			if err := become(change[0]); err != nil {
				t.Fatal(err)
			}
			var failed error
			w.change.arm(at, func() { failed = become(change[1]) })
			got := w.search(t, true, false, settingRestrictedReader, query)
			if w.change.disarm() {
				break
			}
			if failed != nil {
				t.Fatal(failed)
			}
			kind := ""
			for name, answer := range of {
				if got.path == answer.path && slices.Equal(got.sent, answer.sent) {
					kind = name
				}
			}
			if found[kind]++; kind == "" {
				t.Errorf("a %s member who becomes %s before statement %d reads on %s with %d statements, want all of %s or all of %s",
					change[0], change[1], at, got.path, len(got.sent), of["full"].path, of["restricted"].path)
			}
		}
		if found["full"] == 0 || found["restricted"] == 0 {
			t.Errorf("control: from %s to %s the searches got the lists %v, want some of each access", change[0], change[1], found)
		}
	}
}

// TestHiddenRowsAtTheLimitOfTheLookupChangeNoStatementOfASearch searches for a quote. The read looks up
// the rows that hold it, and past a limit it takes the scans instead. A row that the reader may not read
// takes the number of those rows from the limit to one more. The search of a restricted member, and of
// another person beside a private project, sends the same statements and gives the same answer before and
// after it.
func TestHiddenRowsAtTheLimitOfTheLookupChangeNoStatementOfASearch(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	const words, quote = "The aurora stands over the harbour once more.", "q=%22aurora+stands%22&keywords_only=true"
	add := func(project string) (rows int) {
		t.Helper()
		apitest.SearchComment(t, w.handler, project+"-1", "alice", words)
		apitest.DrainSearchItems(t, t.Context(), w.database)
		if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from search_items where search @@ phraseto_tsquery('english', 'aurora stands')`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	cross := func(hidden string, readers ...string) {
		t.Helper()
		limit := add(hidden)
		for limit%searchkit.SearchConditionMetShareForTest != 0 {
			limit = add(hidden)
		}
		w.served.KeywordListLookedRows = limit / searchkit.SearchConditionMetShareForTest
		type search struct{ reader, query string }
		before := map[search]settingAnswer{}
		for _, reader := range readers {
			for _, query := range []string{quote, quote + "&project=HOME"} {
				before[search{reader, query}] = w.search(t, true, true, reader, query)
			}
		}
		if rows := add(hidden); rows != limit+1 {
			t.Fatalf("%d rows hold the quote, want one past the limit of %d", rows, limit)
		}
		for of, was := range before {
			got := w.search(t, true, true, of.reader, of.query)
			if !slices.Equal(got.sent, was.sent) || got.body != was.body {
				t.Errorf("%s for %s: one row of %s past the limit of %d changes the search, which sends %d statements and then %d\nit answers %s\nand then   %s",
					of.query, of.reader, hidden, limit, len(was.sent), len(got.sent), was.body, got.body)
			}
		}
	}
	cross("OPEN", settingRestrictedReader)
	w.hide(t, "VAULT")
	cross("VAULT", settingRestrictedReader, settingFullReader)
}
