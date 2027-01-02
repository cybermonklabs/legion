//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func TestEveryReadAQuestionMakesIsAReadOfTheCatalogue(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"/api/v1/people", "/api/v1/agents", "/api/v2/issues?bogus=1", "/api/v2/nothing-here"} {
		if _, why := servedRead(catalogue, wrong); why == "" {
			t.Fatalf("the check takes %s, which the agent's read mux does not serve", wrong)
		}
	}
	allAspects := map[string]bool{"this": true, "children": true, "discussion": true, "document": true, "asks": true, "work": true, "history": true, "blockers": true}
	read := map[string]bool{}
	for _, c := range []struct {
		words, issue, project, group string
		yes                          map[string]bool
	}{
		{words: "what is the agent doing on FERRY-7, and what is assigned to me", issue: "FERRY-7", group: "agents", yes: allAspects},
		{words: "how many of my open issues in FERRY are there, by status", project: "FERRY", group: "me", yes: map[string]bool{"listing": true, "count": true, "table": true}},
		{words: "which asks are open in FERRY", project: "FERRY", group: "asks", yes: map[string]bool{"ask_listing": true, "asks_named": true}},
		{words: "what blocks FERRY-7 and what is its history", group: "issues", yes: map[string]bool{"this": true, "blockers": true, "history": true}},
		{words: "who are the members of FERRY", project: "FERRY", group: "members", yes: map[string]bool{}},
		{words: "what broadcasts were sent this week", group: "broadcasts", yes: map[string]bool{}},
	} {
		run := &pathsRun{catalogue: catalogue, yes: c.yes, picks: map[string]string{"read_group": c.group}}
		now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
		request := question.Request{Words: c.words, Issue: c.issue, Project: c.project, Now: now, Level: "deep",
			Reads: changeplan.QuestionReads(catalogue, changeplan.Request{Words: c.words, Page: going.Page{Issue: c.issue, Project: c.project}, Person: "ana@example.com", Now: now})}
		if _, err := question.Answer(t.Context(), run, request); err != nil {
			t.Errorf("%q: the answer ended with %v", c.words, err)
		}
		for _, path := range run.unserved {
			t.Errorf("%q: the answer read %s", c.words, path)
		}
		grouped := 0
		for _, operation := range run.read {
			read[operation.Method+" "+operation.Pattern] = true
			if operation.Group == c.group {
				grouped++
			}
		}
		t.Logf("%q read %d paths, %d of group %q: %s", c.words, len(run.paths), grouped, c.group, strings.Join(run.paths, ", "))
		if grouped == 0 {
			t.Errorf("%q: no read of the group %q was made", c.words, c.group)
		}
	}
	if len(read) == 0 {
		t.Fatal("no answer read anything, so no path was checked")
	}
	for _, want := range []string{
		"GET /api/v2/me", "GET /api/v2/users", "GET /api/v2/agents", "GET /api/v2/projects",
		"GET /api/v2/issues/{key}", "GET /api/v2/issues", "GET /api/v2/asks", "GET /api/v2/search-results",
	} {
		if !read[want] {
			t.Errorf("no answer read %s, so the check never saw it: %v", want, slices.Sorted(maps.Keys(read)))
		}
	}
}

func servedRead(catalogue goingapi.Catalogue, path string) (goingapi.Operation, string) {
	asked, err := url.Parse(path)
	if err != nil {
		return goingapi.Operation{}, "not a path"
	}
	operation, _, held := catalogue.Match(http.MethodGet, asked.Path, nil)
	if !held {
		return goingapi.Operation{}, "no GET of the catalogue"
	}
	for key := range asked.Query() {
		if !slices.ContainsFunc(operation.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == key }) {
			return operation, fmt.Sprintf("%s takes no %q", operation.Pattern, key)
		}
	}
	return operation, ""
}

type pathsRun struct {
	catalogue goingapi.Catalogue
	yes       map[string]bool
	picks     map[string]string
	paths     []string
	read      []goingapi.Operation
	unserved  []string
	step      int
}

func (r *pathsRun) Get(_ context.Context, _, path string) (question.Read, error) {
	r.paths = append(r.paths, path)
	operation, why := servedRead(r.catalogue, path)
	if why != "" {
		r.unserved = append(r.unserved, path+": "+why)
		return question.Read{Unread: "Dispatch does not serve this read"}, nil
	}
	r.read = append(r.read, operation)
	r.step++
	return question.Read{Step: r.step, Status: http.StatusOK, Body: []byte(pathsAnswer(operation.Pattern))}, nil
}

func (r *pathsRun) GetEach(ctx context.Context, labels, paths []string) ([]question.Read, error) {
	reads := make([]question.Read, len(paths))
	for at, path := range paths {
		read, err := r.Get(ctx, labels[at], path)
		if err != nil {
			return nil, err
		}
		reads[at] = read
	}
	return reads, nil
}

func pathsAnswer(pattern string) string {
	const issue = `{"key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress","priority":1,"labels":["winter"],"parent":"FERRY-1","blocked_by":["FERRY-3"],` +
		`"assignee":"ana@example.com","claim":{"actor":{"kind":"session","id":"s-1"},"at":"2026-12-30T09:00:00Z"},"created_at":"2026-11-01T09:00:00Z","open_asks":1,` +
		`"primary_artifact_id":"a-1","artifacts":[{"id":"a-1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"Spec","kind":"spec","primary":true,"latest_version":2,"latest_version_size":120}]}`
	switch pattern {
	case "/api/v2/me":
		return `{"kind":"user","person":"ana@example.com","scopes":["person"]}`
	case "/api/v2/users":
		return `{"items":[{"login":"ana@example.com","name":"Ana Example"}],"total":1}`
	case "/api/v2/agents":
		return `{"items":[{"session_id":"s-1","title":"Planner of FERRY-7","state":"live","last_seen":1767171600000}],"total":1}`
	case "/api/v2/projects":
		return `{"items":[{"key":"FERRY","name":"Ferry"}],"total":1}`
	case "/api/v2/issues/{key}":
		return issue
	case "/api/v2/issues":
		return `{"items":[` + issue + `],"total":1}`
	case "/api/v2/artifacts/{id}":
		return `{"id":"a-1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"Spec","kind":"spec","latest_version":2,"markdown":"The winter timetable has 3 sailings a day."}`
	}
	return `{"items":[],"total":0}`
}

func (r *pathsRun) Hold() {}

func (r *pathsRun) Release(context.Context, bool) error { return nil }

func (r *pathsRun) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	answers := map[string]agentloop.Decision{}
	for id, asked := range questions {
		decision := agentloop.Decision{Type: asked.Type}
		switch asked.Type {
		case "noul":
			if r.yes[id] {
				decision.Noul = 1
			}
		case "choice":
			var options map[string]string
			_ = json.Unmarshal(asked.Criteria, &options)
			decision.Choice, decision.Confidence = pathsPick(options, r.picks[id]), 1
		}
		answers[id] = decision
	}
	return answers, nil
}

func pathsPick(options map[string]string, wanted string) string {
	if _, offered := options[wanted]; offered {
		return wanted
	}
	if _, offered := options["same"]; offered {
		return "same"
	}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		if option != question.NoRead && option != "other" {
			return option
		}
	}
	for option := range options {
		return option
	}
	return ""
}

func (r *pathsRun) Write(_ context.Context, _, _ string, onText func(string) error) (string, error) {
	const words = "Dispatch holds these records."
	return words, onText(words)
}

func (r *pathsRun) Draw(context.Context, going.RunBlock) (going.BlockData, error) {
	return going.BlockData{}, question.BlockRefusal{Reason: "no block in this test"}
}

func (r *pathsRun) Outside(context.Context, string, question.OutsideRead) (question.Read, error) {
	return question.Read{}, question.OutsideUnread{Reason: "no outside read in this test"}
}

func (r *pathsRun) Show(context.Context, string, any) error { return nil }

func (r *pathsRun) CallsLeft() (int, bool) { return 0, false }
