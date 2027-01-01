//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
}

type settingAnswer struct {
	path, body string
	sent       []string
}

func newSettingWorld(t *testing.T) *settingWorld {
	t.Helper()
	w := &settingWorld{recorder: &storetest.StatementRecorder{}}
	w.handler, w.database, w.deps, w.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Tracer: w.recorder, SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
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

func (answer settingAnswer) same(other settingAnswer) bool {
	return answer.path == other.path && answer.body == other.body && slices.Equal(answer.sent, other.sent)
}

// TestTheSettingOfRestrictedMembersDecidesOnlyTheirSearchWithoutAProject sends each search with the
// four combinations of DISPATCH_SEARCH_KEYWORD_LIST and DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED, for a
// restricted member and for another person, before and after a project becomes private to others. With
// `one` and `kinds`, the restricted member's search that names no project sends the same statements,
// byte for byte, reads the same way and gets the same answer as with neither setting. Every other
// search is the one of a server with `one` for both. With the first setting at `kinds` the second one
// changes nothing.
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
						if !slices.Equal(kinds.sent, []string{searchkit.SearchEngineReadingForTest}) || !strings.Contains(kinds.body, `"items":[]`) || !one.same(kinds) {
							t.Errorf("%s: a search of a project they may not read sends %d statements on %s and answers %s, and %d on %s and %s with the one list, want nothing but the reading of its words and no item from both",
								what, len(kinds.sent), kinds.path, kinds.body, len(one.sent), one.path, one.body)
						}
					} else if slices.Equal(kinds.sent, one.sent) || len(kinds.sent) == 0 {
						t.Errorf("control: %s: the one list sends the %d statements of a list for each kind", what, len(kinds.sent))
					}
					if got := w.search(t, false, true, reader, query); !got.same(kinds) {
						t.Errorf("%s: with the second setting alone the search reads on %s and answers %s, want %s and %s of neither setting", what, got.path, got.body, kinds.path, kinds.body)
					}
					want, name := one, "both"
					if reader == settingRestrictedReader && search.projects == "" {
						want, name = kinds, "neither setting"
					}
					if got := w.search(t, true, false, reader, query); !got.same(want) {
						t.Errorf("%s: with the first setting alone the search sends %d statements, reads on %s and answers %s, want the %d statements, %s and %s of %s",
							what, len(got.sent), got.path, got.body, len(want.sent), want.path, want.body, name)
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
