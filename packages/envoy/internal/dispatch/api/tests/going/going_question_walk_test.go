//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const walkRecord = "0b6f0e2c-1d1e-4c47-9a39-3d8f1f5b8a10"

var questionReadsLeftOut = map[string]string{
	"GET /api/v2/ci-verification": "it checks one pull request's commit: only words that give the pull request's number, its repository as owner/name and the commit's sha fill it, " +
		"and the walk's words give none (changeplan TestAReadItsWordsCannotFillAsksForTheValueAndNeverSpeaksOfAChange)",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": repositoryLeftOut,
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    repositoryLeftOut,
	"GET /api/v2/repositories/{owner}/{repo}/snippet":          repositoryLeftOut,
	"GET /api/v2/snippets": "it reads lines of one file of a repository: only words that give the repository as owner/name, the file's ref and path " +
		"and its first line fill it, and the walk's words give none",
}

const repositoryLeftOut = "no read lists repositories, so only words that name the repository as owner/name fill it, and the walk's words name none " +
	"(changeplan TestARepositoryTheWordsNameAsOwnerAndNameFillsBothPartsOfItsPath)"

func TestEveryReadOfTheCatalogueIsReachableFromWordsOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	reached, walked := 0, 0
	for _, operation := range catalogue.Operations() {
		if operation.Writes() {
			continue
		}
		walked++
		reads := changeplan.QuestionReads(catalogue, changeplan.Request{Words: "what does Dispatch hold on " + operation.Says(),
			Page: going.Page{Issue: "FERRY-7", Project: "FERRY", Session: "s-1"}, Person: "ana@example.com", Now: now})
		source := &walkSource{route: operation.Name}
		why := walkWhy(t, catalogue, reads, source, operation)
		reason, declared := questionReadsLeftOut[operation.Name]
		switch {
		case why == "" && declared:
			t.Errorf("%s is reached from words now; take it out of questionReadsLeftOut (%q)", operation.Name, reason)
		case why == "":
			reached++
		case !declared:
			t.Errorf("%s is not reached from words, and questionReadsLeftOut does not say why: %s", operation.Name, why)
		}
	}
	if walked == 0 {
		t.Fatal("the catalogue holds no read, so the walk checked nothing")
	}
	for name := range questionReadsLeftOut {
		if operation, held := catalogue.Named(name); !held || operation.Writes() {
			t.Errorf("questionReadsLeftOut names %s, which is no read of the catalogue", name)
		}
	}
	t.Logf("%d of the catalogue's %d reads are reached from words; %d say why not", reached, walked, len(questionReadsLeftOut))
}

func walkWhy(t *testing.T, catalogue goingapi.Catalogue, reads question.Reads, source *walkSource, operation goingapi.Operation) string {
	t.Helper()
	group := operation.Group
	if group == "" {
		group = "index"
	}
	chosen, err := reads.Choose(t.Context(), source, agentloop.Decision{Type: "choice", Choice: group, Confidence: 1}, "", nil)
	switch {
	case err != nil:
		return "choosing it failed: " + err.Error()
	case chosen != operation.Name:
		return "the choice of its group " + group + " gave " + chosen
	}
	calls, unsettled, _, err := reads.Fill(t.Context(), source, operation.Name, true)
	switch {
	case err != nil:
		return "filling it failed: " + err.Error()
	case unsettled != "":
		return unsettled
	case len(calls) == 0:
		return "it was filled with no call"
	}
	for _, call := range calls {
		if mismatch := walkServed(catalogue, operation, call.Target(operation)); mismatch != "" {
			return mismatch
		}
	}
	return ""
}

func walkServed(catalogue goingapi.Catalogue, operation goingapi.Operation, target string) string {
	asked, err := url.Parse(target)
	if err != nil {
		return "its call names no path: " + target
	}
	matched, _, held := catalogue.Match(http.MethodGet, asked.Path, nil)
	if !held || matched.Name != operation.Name {
		return "its call " + target + " is a read of " + matched.Name
	}
	for key := range asked.Query() {
		if !slices.ContainsFunc(operation.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == key }) {
			return "its call " + target + " gives the query key " + key + ", which the route does not take"
		}
	}
	return ""
}

type walkSource struct{ route string }

func (s *walkSource) Read(context.Context, string, url.Values) (json.RawMessage, bool, error) {
	return json.RawMessage(`{"items":[{"id":"` + walkRecord + `","key":"FERRY-7","name":"A record","title":"A record","slug":"a-record","login":"ana@example.com","session_id":"s-1"}],"total":1}`), true, nil
}

func (s *walkSource) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	answers := map[string]agentloop.Decision{}
	for id, asked := range questions {
		decision := agentloop.Decision{Type: asked.Type, Confidence: 1}
		if asked.Type == "choice" {
			var options map[string]string
			_ = json.Unmarshal(asked.Criteria, &options)
			decision.Choice = s.pick(id, options)
		}
		answers[id] = decision
	}
	return answers, nil
}

func (s *walkSource) pick(id string, options map[string]string) string {
	if _, offered := options[s.route]; id == "route" && offered {
		return s.route
	}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		if option != "none" && option != "each of these" && option != "other" {
			return option
		}
	}
	return "none"
}

func (s *walkSource) Known(string, string) map[string]string {
	return map[string]string{walkRecord: "A record"}
}

func (s *walkSource) Issue(context.Context, string) (string, bool, error) {
	return "Ferry timetable for winter", true, nil
}

func (s *walkSource) Projects() ([]string, bool) { return []string{"FERRY Ferry"}, true }

var _ question.ReadSource = (*walkSource)(nil)
