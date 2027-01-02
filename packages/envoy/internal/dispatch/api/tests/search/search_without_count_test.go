//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func (w *searchAtCutWorld) wholeSearch(t *testing.T, path string, query url.Values) (answer map[string]any, record testserver.StoredSearchRecord) {
	t.Helper()
	target := path + "?" + query.Encode()
	response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
	apitest.Succeeded(t, "GET "+target, response)
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer of %s: %v", target, err)
	}
	testserver.AwaitBackgroundWrites(t, w.served)
	record = oneSearchRecord(t, w.database, "id = $1::uuid", answer["search_id"])
	delete(answer, "search_id")
	delete(answer, "took_ms")
	return answer, record
}

func (w *searchAtCutWorld) requireTheSameWithoutCount(t *testing.T, path string, query url.Values) (counts bool) {
	t.Helper()
	counted, countedRecord := w.wholeSearch(t, path, query)
	query = maps.Clone(query)
	query.Set("count", "none")
	uncounted, record := w.wholeSearch(t, path, query)
	for _, name := range []string{"total", "reachable"} {
		if value, named := uncounted[name]; !named || value != nil {
			t.Errorf("without its count the search answers %s %v, named %t; want null", name, value, named)
		}
		if value, number := counted[name].(float64); !number || value < 1 {
			t.Errorf("control: with its count the search answers %s %v, want a number", name, counted[name])
		}
		delete(counted, name)
		delete(uncounted, name)
	}
	if !reflect.DeepEqual(counted, uncounted) {
		t.Errorf("without its count the search answers\n\t%v\nwant\n\t%v", uncounted, counted)
	}
	if steps := searchStepNames(record.Steps); record.Total != nil || slices.Contains(steps, searchkit.SearchStepCountForTest) {
		t.Errorf("without its count the search records a total of %v and the steps %v, want no total and no count", record.Total, steps)
	}
	return slices.Contains(searchStepNames(countedRecord.Steps), searchkit.SearchStepCountForTest)
}

func TestASearchWithoutItsCountAnswersTheSameHitsInTheSameOrder(t *testing.T) {
	t.Parallel()
	for _, oneList := range []bool{false, true} {
		t.Run("one keyword list "+strconv.FormatBool(oneList), func(t *testing.T) {
			t.Parallel()
			w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{SearchOneKeywordList: oneList}, "CAPA", "Chart the "+searchAtCutQuery, "The harbour chart.")
			for reading := range 25 {
				w.Message(t, fmt.Sprintf("The %s reads %d.", searchAtCutQuery, reading))
			}
			apitest.DrainThenAnalyze(t, t.Context(), w.database, "analyze search_items")
			cut := w.Cut(t)
			w.Fill(t, cut)
			counts := 0
			for _, search := range []url.Values{
				{"q": {searchAtCutQuery}},
				{"q": {searchAtCutQuery}, "project": {"CAPA"}, "offset": {"20"}},
				{"q": {searchAtCutQuery}, "kind": {"message"}, "limit": {"7"}},
				{"q": {searchAtCutQuery}, "author": {"alice"}},
				{"q": {searchAtCutQuery + " -harbour"}},
				{"q": {`"` + searchAtCutQuery + ` reads"`}},
				{"q": {searchAtCutQuery}, core.AsOfParameter: {cut.String()}},
			} {
				for _, keywordsOnly := range []string{"true", "false"} {
					query := maps.Clone(search)
					query.Set("keywords_only", keywordsOnly)
					for _, path := range []string{issueKeySearchPath, issueKeySearchPathV2} {
						if path == issueKeySearchPathV2 && query.Has(core.AsOfParameter) {
							continue
						}
						t.Run(path+"?"+query.Encode(), func(t *testing.T) {
							if w.requireTheSameWithoutCount(t, path, query) {
								counts++
							}
						})
					}
				}
			}
			if counts == 0 {
				t.Error("control: no search with its count ran a count of its own")
			}
			for _, path := range []string{issueKeySearchPath, issueKeySearchPathV2} {
				target := path + "?q=" + searchAtCutQuery + "&count=all"
				if response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusBadRequest {
					t.Errorf("GET %s answers %d %s, want 400", target, response.Code, response.Body)
				}
			}
		})
	}
}

func TestAKeyAloneWithoutItsCountAnswersTheSameIssue(t *testing.T) {
	t.Parallel()
	w, named, _ := newIssueKeyWorld(t)
	for _, path := range []string{issueKeySearchPath, issueKeySearchPathV2} {
		for _, query := range []url.Values{issuesAlone(named), {"q": {named}}} {
			t.Run(path+"?"+query.Encode(), func(t *testing.T) {
				w.requireTheSameWithoutCount(t, path, query)
			})
		}
	}
}
