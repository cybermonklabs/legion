//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	issueKeySearchPath   = "/api/v1/search/results"
	issueKeySearchPathV2 = "/api/v2/search-results"
)

var searchStepsOfAFullSearch = []string{
	searchkit.SearchStepNumnodeForTest, searchkit.SearchStepMeaningSlotForTest, searchkit.SearchStepEmbedForTest, searchkit.SearchStepEmbedWaitForTest, searchkit.SearchStepBM25ReadForTest,
	searchkit.SearchStepStatementForTest, searchkit.SearchStepKeywordFallbackForTest,
}

type issueKeyAnswer struct {
	hits             []displaymodel.SearchResult
	total, reachable int
	capped           bool
	degraded         string
	whole            map[string]any
	record           testserver.StoredSearchRecord
}

func (a issueKeyAnswer) ids() []string {
	ids := make([]string, len(a.hits))
	for index, hit := range a.hits {
		ids[index] = hit.ID
	}
	return ids
}

func searchForIssueKey(t *testing.T, w *searchAtCutWorld, login, path string, query url.Values) issueKeyAnswer {
	t.Helper()
	target := path + "?" + query.Encode()
	response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, login)
	id := apitest.SearchIDOf(t, target+" as "+login, response)
	var answer issueKeyAnswer
	if path == issueKeySearchPathV2 {
		page := apitest.DecodeBody[search.SearchResultsV2ForTest](t, response)
		answer.hits, answer.total, answer.reachable = page.Items, page.Total, page.Reachable
		answer.capped, answer.degraded = page.TotalCapped, page.Degraded
	} else {
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		answer.hits, answer.total, answer.reachable = found.Results, found.Total, found.Reachable
		answer.capped, answer.degraded = found.TotalCapped, found.Degraded
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer.whole); err != nil {
		t.Fatalf("decode the whole answer of %s: %v", target, err)
	}
	delete(answer.whole, "search_id")
	delete(answer.whole, "took_ms")
	api.ServerDetachedForTest(w.served).Wait()
	answer.record = oneSearchRecord(t, w.database, "id = $1::uuid", id)
	return answer
}

func issuesAlone(q string, more ...string) url.Values {
	query := url.Values{"q": {q}, "kind": {"issue"}}
	for index := 0; index < len(more); index += 2 {
		query.Add(more[index], more[index+1])
	}
	return query
}

func issueKeyFormsOf(key string) []string {
	return []string{key, strings.ToLower(key), strings.Replace(key, "-", " ", 1), strings.Replace(key, "-", "", 1)}
}

func requireAnsweredByKeyAlone(t *testing.T, what string, answer issueKeyAnswer, total int, ids ...string) {
	t.Helper()
	if got := answer.ids(); !slices.Equal(got, ids) || answer.total != total || answer.reachable != total || answer.capped || answer.degraded != "" {
		t.Errorf("%s answers %v, total %d, reachable %d, capped %t, degraded %q; want %v of %d, with no mark",
			what, got, answer.total, answer.reachable, answer.capped, answer.degraded, ids, total)
	}
	query, ok := answer.whole["query"].(map[string]any)
	operators, valid := query["operators"].([]any)
	if !ok || !valid || len(operators) != 0 {
		t.Errorf("%s answers query %v, want no text operator for an accepted issue key", what, answer.whole["query"])
	}
	steps := searchStepNames(answer.record.Steps)
	if !slices.Contains(steps, searchkit.SearchStepKeysForTest) || slices.ContainsFunc(steps, func(step string) bool {
		return slices.Contains(searchStepsOfAFullSearch, step)
	}) {
		t.Errorf("%s records the steps %v, want the key's read and no step of the full search", what, steps)
	}
	recorded := -1
	if answer.record.Total != nil {
		recorded = *answer.record.Total
	}
	if answer.record.Shape != searchkit.SearchShapeIssueKey || answer.record.Status != core.SearchOutcomeOKForTest || recorded != total ||
		!slices.Equal(answer.record.ResultIDs, ids) {
		t.Errorf("%s records the shape %q, status %q, total %d and results %v; want %q, ok, %d and %v", what,
			answer.record.Shape, answer.record.Status, recorded, answer.record.ResultIDs, searchkit.SearchShapeIssueKey, total, ids)
	}
}

func withoutSnippets(answer issueKeyAnswer) {
	results, _ := answer.whole["results"].([]any)
	for _, result := range results {
		if hit, ok := result.(map[string]any); ok {
			delete(hit, "snippet")
		}
	}
}

func requireFullSearch(t *testing.T, what string, answer issueKeyAnswer) {
	t.Helper()
	if steps := searchStepNames(answer.record.Steps); !slices.Contains(steps, searchkit.SearchStepStatementForTest) {
		t.Errorf("%s records the steps %v, want the full search's statement among them", what, steps)
	}
}

func newIssueKeyWorld(t *testing.T) (w *searchAtCutWorld, named, mention string) {
	t.Helper()
	w = newSearchAtCutWorld(t, "INFRA", "Quay lighting survey", "")
	apitest.SeedExec(t, w.database, "INFRA's next number", `update projects set next_number = 481 where key = 'INFRA'`)
	named = apitest.CreateSearchIssue(t, w.handler, "INFRA", "Harbour crane inspection", "")
	if named != "INFRA-481" {
		t.Fatalf("created %s, want INFRA-481", named)
	}
	return w, named, apitest.CreateSearchIssue(t, w.handler, "INFRA", "Repeat the work of INFRA-481", "")
}

func everyIssueKeyFormOf(key string) []string {
	forms := issueKeyFormsOf(key)
	for _, separator := range []string{" - ", " -", "- ", "\t -", "--", " --", " -- ", "- - "} {
		forms = append(forms, strings.Replace(key, "-", separator, 1))
	}
	return forms
}

func TestASearchOfIssuesForOneKeyAnswersThatIssueAlone(t *testing.T) {
	t.Parallel()
	w, named, _ := newIssueKeyWorld(t)
	for _, form := range issueKeyFormsOf(named) {
		for _, keywordsOnly := range []string{"false", "true"} {
			t.Run(form+"/keywords_only="+keywordsOnly, func(t *testing.T) {
				query := issuesAlone(form, "keywords_only", keywordsOnly)
				alone := searchForIssueKey(t, w, "alice", issueKeySearchPath, query)
				requireAnsweredByKeyAlone(t, form, alone, 1, named)

				query.Add("kind", "message")
				ranked := searchForIssueKey(t, w, "alice", issueKeySearchPath, query)
				requireFullSearch(t, form+" among issues and messages", ranked)
				if len(alone.hits) == 0 || len(ranked.hits) == 0 || !reflect.DeepEqual(alone.hits[0], ranked.hits[0]) {
					t.Errorf("%s among issues alone answers %+v, want the hit that heads the full search, %+v", form, alone.hits, ranked.hits)
				}
			})
		}
	}
	numbered := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Berth 483 inspection", "")
	if numbered != "INFRA-483" {
		t.Fatalf("created %s, want INFRA-483, whose number its title holds", numbered)
	}
	for _, form := range everyIssueKeyFormOf(numbered) {
		t.Run(form+" with its number in its title", func(t *testing.T) {
			requireAnsweredByKeyAlone(t, form, searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form)), 1, numbered)
		})
	}
}

func TestASearchOfEveryKindForOneKeyListsItsIssueThenItsMentions(t *testing.T) {
	t.Parallel()
	w, named, mention := newIssueKeyWorld(t)
	comment := w.Comment(t, "The crane of INFRA-481 is back in service.")
	for _, form := range []string{named, strings.ToLower(named)} {
		answer := searchForIssueKey(t, w, "alice", issueKeySearchPath, url.Values{"q": {form}})
		requireFullSearch(t, form+" among every kind", answer)
		ids := answer.ids()
		if len(ids) == 0 || ids[0] != named || !slices.Contains(ids, mention) || !slices.Contains(ids, comment) {
			t.Errorf("%s among every kind answers %v, want %s first and then its mentions %s and %s", form, ids, named, mention, comment)
		}
	}
}

func TestASearchOfIssuesForAKeyThatNamesNoIssueAnswersNothing(t *testing.T) {
	t.Parallel()
	w, _, _ := newIssueKeyWorld(t)
	const absent = "INFRA-999"
	mention := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Superseded by "+absent, "")
	for _, form := range everyIssueKeyFormOf(absent) {
		requireAnsweredByKeyAlone(t, form, searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form)), 0)
	}
	every := searchForIssueKey(t, w, "alice", issueKeySearchPath, url.Values{"q": {absent}})
	if !slices.Contains(every.ids(), mention) {
		t.Errorf("control: %s among every kind answers %v, want its mention %s, which the search of issues leaves out", absent, every.ids(), mention)
	}
}

func TestASearchOfIssuesAnswersAReservedIssuesKeyAsAKeyThatNamesNoIssue(t *testing.T) {
	t.Parallel()
	w, named, _ := newIssueKeyWorld(t)
	testserver.SeedMember(t, w.database, w.served.Deps, "bob", "full", "")
	open := searchForIssueKey(t, w, "bob", issueKeySearchPath, issuesAlone(named))
	requireAnsweredByKeyAlone(t, "control: "+named+" before its author reserves it", open, 1, named)
	apitest.SeedExec(t, w.database, "the issue as its author's alone",
		`update graph_nodes set visibility = 'author' where kind = 'issue' and id = $1`, named)
	cut := w.Cut(t)
	w.Fill(t, cut)

	absentForms := everyIssueKeyFormOf("INFRA-999")
	for index, form := range everyIssueKeyFormOf(named) {
		for when, asOf := range map[string][]string{"now": nil, "at a past time": {core.AsOfParameterForTest, cut.String()}} {
			t.Run(form+" "+when, func(t *testing.T) {
				reserved := searchForIssueKey(t, w, "bob", issueKeySearchPath, issuesAlone(form, asOf...))
				absent := searchForIssueKey(t, w, "bob", issueKeySearchPath, issuesAlone(absentForms[index], asOf...))
				requireAnsweredByKeyAlone(t, "the reserved "+form, reserved, 0)
				requireAnsweredByKeyAlone(t, "the absent "+absentForms[index], absent, 0)
				if !reflect.DeepEqual(reserved.whole, absent.whole) {
					t.Errorf("the reserved %s answers %v, want what the absent %s answers, %v", form, reserved.whole, absentForms[index], absent.whole)
				}
				author := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, asOf...))
				requireAnsweredByKeyAlone(t, form+" as its author", author, 1, named)
			})
		}
	}
}

func TestASearchOfIssuesForOneKeyAppliesTheRequestsFilters(t *testing.T) {
	t.Parallel()
	w, named, _ := newIssueKeyWorld(t)
	apitest.CreateInteractionIssue(t, w.handler, "DOCK", "Slipway winch", "")
	spaced := strings.Replace(named, "-", " - ", 1)
	requireAnsweredByKeyAlone(t, spaced+" through /api/v2",
		searchForIssueKey(t, w, "alice", issueKeySearchPathV2, issuesAlone(spaced)), 1, named)
	unfiltered := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(named))
	if len(unfiltered.hits) != 1 || unfiltered.hits[0].Issue == nil || unfiltered.hits[0].Issue.Status == "done" {
		t.Fatalf("%s answers %+v, want the issue alone, in a status that is not done", named, unfiltered.hits)
	}
	status := unfiltered.hits[0].Issue.Status
	earlier, later := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, row := range []struct {
		name, path string
		filters    []string
		found      bool
	}{
		{"a status it has", issueKeySearchPath, []string{"status", status}, true},
		{"a status it does not have", issueKeySearchPath, []string{"status", "done"}, false},
		{"its project", issueKeySearchPath, []string{"project", "INFRA"}, true},
		{"another project", issueKeySearchPath, []string{"project", "DOCK"}, false},
		{"its author", issueKeySearchPath, []string{"author", "alice"}, true},
		{"another author", issueKeySearchPath, []string{"author", "bob"}, false},
		{"updated since before it", issueKeySearchPath, []string{"updated_since", earlier}, true},
		{"updated since after it", issueKeySearchPath, []string{"updated_since", later}, false},
		{"several projects, its own among them", issueKeySearchPathV2, []string{"project", "DOCK", "project", "INFRA"}, true},
		{"several other projects", issueKeySearchPathV2, []string{"project", "DOCK", "project", "QUAY"}, false},
		{"updated until after it", issueKeySearchPathV2, []string{"to", later}, true},
		{"updated until before it", issueKeySearchPathV2, []string{"to", earlier}, false},
		{"several projects until after it", issueKeySearchPathV2, []string{"project", "DOCK", "project", "INFRA", "to", later}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := searchForIssueKey(t, w, "alice", row.path, issuesAlone(named, row.filters...))
			if row.found {
				requireAnsweredByKeyAlone(t, named, answer, 1, named)
			} else {
				requireAnsweredByKeyAlone(t, named, answer, 0)
			}
		})
	}
}

func TestASearchOfIssuesForOneKeyAtAPastTimeAnswersTheIssueAsItStoodThen(t *testing.T) {
	t.Parallel()
	const inALaterProject, inNoProject = "DOCK-1", "GHOST-1"
	w := newSearchAtCutWorld(t, "INFRA", "Quay lighting survey of "+inALaterProject+" and "+inNoProject, "")
	before := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, before.Time())
	const titleThen, titleNow = "Harbour crane inspection", "Harbour gantry repair"
	named := apitest.CreateSearchIssue(t, w.handler, "INFRA", titleThen, "")
	apitest.CreateSearchIssue(t, w.handler, "INFRA", "Repeat the work of "+named, "")
	numbered := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Berth 4 survey", "")
	if numbered != "INFRA-4" {
		t.Fatalf("created %s, want INFRA-4, whose number its title holds", numbered)
	}
	if created := apitest.CreateInteractionIssue(t, w.handler, "DOCK", "Slipway winch", "").Key; created != inALaterProject {
		t.Fatalf("created %s, want %s", created, inALaterProject)
	}
	after := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, after.Time())
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+named, map[string]any{"title": titleNow}, "alice")
	w.Fill(t, after)

	requireTitle := func(t *testing.T, what string, answer issueKeyAnswer, title string) {
		t.Helper()
		requireAnsweredByKeyAlone(t, what, answer, 1, named)
		if len(answer.hits) == 1 && (answer.hits[0].Owner.Title != title || !strings.Contains(answer.hits[0].Snippet, title)) {
			t.Errorf("%s answers the title %q and the snippet %q, want %q", what, answer.hits[0].Owner.Title, answer.hits[0].Snippet, title)
		}
	}
	for _, form := range issueKeyFormsOf(named) {
		t.Run(form, func(t *testing.T) {
			then := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, core.AsOfParameterForTest, after.String()))
			requireTitle(t, form+" after the issue's creation", then, titleThen)
			requireTitle(t, form+" now", searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form)), titleNow)
			requireAnsweredByKeyAlone(t, form+" before the issue's creation",
				searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, core.AsOfParameterForTest, before.String())), 0)

			ranked := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, "kind", "message", core.AsOfParameterForTest, after.String()))
			requireFullSearch(t, form+" among issues and messages", ranked)
			if len(then.hits) == 0 || len(ranked.hits) == 0 || !reflect.DeepEqual(then.hits[0], ranked.hits[0]) {
				t.Errorf("%s among issues alone answers %+v, want the hit that heads the full search, %+v", form, then.hits, ranked.hits)
			}
		})
	}
	for _, form := range everyIssueKeyFormOf(numbered) {
		t.Run(form+" with its number in its title", func(t *testing.T) {
			then := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, core.AsOfParameterForTest, after.String()))
			requireAnsweredByKeyAlone(t, form+" after the issue's creation", then, 1, numbered)
			requireAnsweredByKeyAlone(t, form+" before the issue's creation",
				searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(form, core.AsOfParameterForTest, before.String())), 0)
		})
	}
	t.Run("a filter at the past time", func(t *testing.T) {
		filtered := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(named, "status", "done", core.AsOfParameterForTest, after.String()))
		requireAnsweredByKeyAlone(t, named+" in a status it did not have", filtered, 0)
	})
	t.Run("a project created after the past time", func(t *testing.T) {
		requireAnsweredByKeyAlone(t, inALaterProject+" after its project's creation",
			searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(inALaterProject, core.AsOfParameterForTest, after.String())), 1, inALaterProject)
		early := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(inALaterProject, core.AsOfParameterForTest, before.String()))
		missing := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(inNoProject, core.AsOfParameterForTest, before.String()))
		requireFullSearch(t, inALaterProject+" before its project's creation", early)
		requireFullSearch(t, inNoProject+" of a project never created", missing)
		if !slices.Equal(missing.ids(), []string{w.issue}) || missing.total != 1 {
			t.Errorf("control: %s answers %v, total %d; want its mention %s alone", inNoProject, missing.ids(), missing.total, w.issue)
		}
		withoutSnippets(early)
		withoutSnippets(missing)
		if !reflect.DeepEqual(early.whole, missing.whole) || early.record.Shape != missing.record.Shape {
			t.Errorf("%s before its project's creation answers %v and records the shape %q, want what %s of a project never created answers but for the marks of its snippet, %v and %q",
				inALaterProject, early.whole, early.record.Shape, inNoProject, missing.whole, missing.record.Shape)
		}
	})
}

func TestASearchOfIssuesForOneKeyPagesAndCountsTheIssuesItNames(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	w := &searchAtCutWorld{handler: handler, database: database, served: served}
	first := apitest.CreateInteractionIssue(t, handler, "ZULU2", "Harbour roster", "").Key
	apitest.CreateInteractionIssue(t, handler, "ZULU", "Dock roster", "")
	apitest.SeedExec(t, database, "ZULU's next number", `update projects set next_number = 21 where key = 'ZULU'`)
	second := apitest.CreateSearchIssue(t, handler, "ZULU", "Numbered roster", "")
	if first != "ZULU2-1" || second != "ZULU-21" {
		t.Fatalf("created %s and %s, want ZULU2-1 and ZULU-21, which zulu21 both spells", first, second)
	}
	apitest.CreateSearchIssue(t, handler, "ZULU", "Notes on zulu21", "")
	for _, page := range []struct {
		limit, offset string
		ids           []string
	}{
		{"20", "0", []string{first, second}},
		{"1", "0", []string{first}},
		{"1", "1", []string{second}},
		{"1", "2", nil},
	} {
		t.Run("limit="+page.limit+"/offset="+page.offset, func(t *testing.T) {
			answer := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone("zulu21", "limit", page.limit, "offset", page.offset))
			requireAnsweredByKeyAlone(t, "zulu21", answer, 2, page.ids...)
		})
	}
}

func TestASearchOfIssuesForAWordShapedLikeAKeyRunsTheFullSearch(t *testing.T) {
	t.Parallel()
	w, _, mention := newIssueKeyWorld(t)
	encoding := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Store every title as utf-8 text", "")
	comparison := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Compare gpt-4 with the older reader", "")
	for _, row := range []struct{ q, found string }{
		{"utf-8", encoding},
		{"gpt-4", comparison},
		{`"INFRA-481"`, mention},
	} {
		t.Run(row.q, func(t *testing.T) {
			answer := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(row.q))
			requireFullSearch(t, row.q, answer)
			if !slices.Contains(answer.ids(), row.found) {
				t.Errorf("%s answers %v, want the issue %s, which holds it", row.q, answer.ids(), row.found)
			}
		})
	}
}

func TestASearchOfIssuesAnswersAHiddenProjectsKeyAsAMissingProjects(t *testing.T) {
	t.Parallel()
	w, _, _ := newIssueKeyWorld(t)
	apitest.CreateInteractionIssue(t, w.handler, "VAULT", "Strongroom roster", "")
	apitest.SeedExec(t, w.database, "VAULT's next number", `update projects set next_number = 77 where key = 'VAULT'`)
	hidden := apitest.CreateSearchIssue(t, w.handler, "VAULT", "Strongroom door", "")
	const missing = "GHOST-77"
	if hidden != "VAULT-77" {
		t.Fatalf("created %s, want VAULT-77", hidden)
	}
	mention := apitest.CreateSearchIssue(t, w.handler, "INFRA", "Compare "+hidden+" with "+missing, "")
	testserver.SeedMember(t, w.database, w.served.Deps, "bob", "full", "")
	apitest.AccessWrite(t, w.database, "make VAULT alice's private project", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, w.served.Deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, w.served.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})

	answers := map[string]issueKeyAnswer{}
	for _, key := range []string{hidden, missing} {
		answer := searchForIssueKey(t, w, "bob", issueKeySearchPath, issuesAlone(key))
		requireFullSearch(t, key, answer)
		if !slices.Equal(answer.ids(), []string{mention}) || answer.total != 1 {
			t.Errorf("%s answers %v, total %d; want its mention %s alone", key, answer.ids(), answer.total, mention)
		}
		withoutSnippets(answer)
		answers[key] = answer
	}
	if !reflect.DeepEqual(answers[hidden].whole, answers[missing].whole) {
		t.Errorf("the hidden project's %s answers %v, want what the missing project's %s answers but for the marks of its snippet, %v",
			hidden, answers[hidden].whole, missing, answers[missing].whole)
	}
	owner := searchForIssueKey(t, w, "alice", issueKeySearchPath, issuesAlone(hidden))
	requireAnsweredByKeyAlone(t, hidden+" as the project's owner", owner, 1, hidden)
}

func TestAnExactKeySearchKeepsItsRemainingDeadline(t *testing.T) {
	t.Parallel()
	const whole = time.Hour
	for _, row := range []struct {
		name                 string
		left, access, passed time.Duration
		project, page        time.Duration
	}{
		{"the deadline is sooner", 5 * time.Minute, time.Minute, 2 * time.Minute, 4 * time.Minute, 2 * time.Minute},
		{"the statement bound is sooner", 2 * time.Hour, 10 * time.Minute, 10 * time.Minute, 50 * time.Minute, 40 * time.Minute},
	} {
		for _, name := range []string{"current text", "past text"} {
			t.Run(row.name+"/"+name, func(t *testing.T) {
				fake := clocktest.New(time.Now())
				trace := &observedSearchBounds{StatementTrace: &apitest.StatementTrace{}, targets: map[string]string{}}
				w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Clock: fake, Tracer: trace},
					"KBND", "Harbour crane inspection", "")
				testserver.EndSearchStatementsAt(t, w.served, whole)
				apitest.DrainSearchItems(t, t.Context(), w.database)
				alice := model.BrowserActor("alice")
				ctx := core.WithRequestViewerForTest(t.Context(), alice)
				parameters := searchkit.SearchParameters{Text: w.issue, Kinds: searchkit.SearchIssuesAloneForTest, Limit: searchkit.SearchDefaultLimitForTest,
					Viewer: apitest.EveryProjectViewer, Who: alice, Clock: fake, Deadline: fake.Now().Add(row.left)}
				sent := func(sql string) string { return sql }
				if name == "past text" {
					cut := w.Cut(t)
					w.Fill(t, cut)
					ctx = asof.WithCut(ctx, cut)
					versions, err := w.database.TextVersionsAt(asof.WithoutCut(ctx), cut.Time(), whole)
					if err != nil {
						t.Fatal(err)
					}
					parameters.Versions = &versions
					sent = func(sql string) string {
						bound, err := asof.Bind(sql, cut)
						if err != nil {
							t.Fatal(err)
						}
						return bound
					}
				}
				page, _ := searchkit.SearchParametersIssueKeyStatementForTest(parameters, ctx)
				projectStatement := sent(searchkit.SearchKeyProjectReadableSQLForTest)
				trace.observe(projectStatement, "project access")
				trace.observe(sent(page), "key page")
				accessHeld := trace.HoldStart(t, sent(access.VisibleProjectsSQL))
				projectHeld := trace.HoldStart(t, projectStatement)
				type searchAnswer struct {
					response displaymodel.SearchResponse
					err      error
				}
				answered := make(chan searchAnswer, 1)
				go func() {
					response, err := api.ServerRunSearchForTest(w.served, ctx, directSearchOrigin(), parameters)
					answered <- searchAnswer{response: response, err: err}
				}()
				testwait.Receive(t, "the exact key's read of what its caller sees to start", accessHeld.Reached())
				fake.Advance(row.access)
				accessHeld.Release()
				testwait.Receive(t, "the exact key's project read to start", projectHeld.Reached())
				fake.Advance(row.passed)
				projectHeld.Release()
				answer := testwait.Receive(t, "the exact-key search to answer", answered)
				if answer.err != nil || !answerHoldsHit(answer.response, "issue", w.issue) || answer.response.Degraded != "" {
					t.Errorf("the exact-key search answered %+v (%v), want the named issue %s", answer.response, answer.err, w.issue)
				}
				trace.require(t, map[string]time.Duration{"project access": row.project, "key page": row.page})
				api.ServerDetachedForTest(w.served).Wait()
			})
		}
	}
}
