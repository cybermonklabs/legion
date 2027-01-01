//go:build testhooks

package going_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// TestEveryFixedReadOfTheChangePlannerIsAReadOfTheCatalogue: the agent's source of the change
// planner is called through each method of changeplan.Source, for a person who may list everyone and
// for a restricted member; the planner plans each write it offers and files an issue; and the agent
// plans a change on a page with selected text. Each read that leaves the agent is kept with the
// method of the source that made it, and each one is a GET of the catalogue, the served /api/v2
// table, with no query the route does not take: no file, no path of the repository and no other
// address. Each other call names no path and no address. A method of the source that the walk does
// not call, a kind of read in the code that the walk did not see, and a walk that read nothing fail.
func TestEveryFixedReadOfTheChangePlannerIsAReadOfTheCatalogue(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"/proc/self/environ", "/api/v1/people", "/api/v2/issues?bogus=1", "/api/v2/nothing-here"} {
		if _, why := servedRead(catalogue, wrong); why == "" {
			t.Fatalf("the check takes %s, which the catalogue does not serve", wrong)
		}
	}
	walk := &fixedReads{t: t, catalogue: catalogue, read: map[string]bool{}, offered: map[string]bool{}, faults: map[string]bool{}}
	walk.sourceMethods()
	walk.plans()
	walk.selection()
	for _, fault := range slices.Sorted(maps.Keys(walk.faults)) {
		t.Error(fault)
	}
	if len(walk.read) == 0 {
		t.Fatal("no walk read anything, so no path was checked")
	}
	t.Logf("the walks read %d kinds: %s", len(walk.read), strings.Join(slices.Sorted(maps.Keys(walk.read)), ", "))
	for _, want := range []string{
		"Issue GET /api/v2/issues/{key}",
		"Issues GET /api/v2/issues", "Issues GET /api/v2/projects/{key}/issues",
		"Labels GET /api/v2/projects/{key}/labels",
		"Closest GET /api/v2/search-results",
		"Text GET /api/v2/issues/{key}", "Text GET /api/v2/artifacts/{id}", "Text GET /api/v2/issues/{key}/comments",
		"People GET /api/v2/users", "People GET /api/v2/projects/{key}/access",
		"Projects GET /api/v2/projects", "Projects GET /api/v2/projects/{key}/access",
		"Read GET /api/v2/agents", "Read GET /api/v2/issues/{key}/asks",
		"Read GET /api/v2/issues/{key}", "Read GET /api/v2/artifacts/{id}", "Read GET /api/v2/asks/{id}",
		"Agent GET /api/v2/references",
	} {
		if !walk.read[want] {
			t.Errorf("no walk read %s, so the check never saw it", want)
		}
	}
}

type fixedReads struct {
	t         *testing.T
	catalogue goingapi.Catalogue

	mu      sync.Mutex
	read    map[string]bool
	offered map[string]bool
	faults  map[string]bool
	ends    []agentwire.EndRequest
}

func (w *fixedReads) fault(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.faults[fmt.Sprintf(format, args...)] = true
}

type fixedReadSite struct{}

func fixedReadAt(ctx context.Context, site string) context.Context {
	return context.WithValue(ctx, fixedReadSite{}, site)
}

func (w *fixedReads) agent(restricted bool, route string) *goingagent.Agent {
	return &goingagent.Agent{Wire: &fixedReadWire{walk: w, restricted: restricted, route: route},
		Writer: apitest.ScriptedTitles("The winter timetable"), Catalogue: &w.catalogue}
}

func fixedReadRun() agentwire.ClaimedRun {
	return agentwire.ClaimedRun{ID: "run-fixed-reads", LeaseToken: "lease-fixed-reads", Words: "label FERRY-7 winter", Line: agentwire.LineDo,
		Person: "ana@example.com", Page: &agentwire.RunPage{Path: "/issues/FERRY-7", Project: "FERRY", Issue: "FERRY-7"}}
}

func (w *fixedReads) sourceMethods() {
	steps := map[string]func(context.Context, changeplan.Source) error{
		"Issue": func(ctx context.Context, source changeplan.Source) error {
			_, _, err := source.Issue(ctx, "FERRY-7")
			return err
		},
		"Issues": func(ctx context.Context, source changeplan.Source) error {
			filter := changeplan.Filter{Parent: "FERRY-1", Statuses: []string{"todo"}, Labels: []string{"winter"}, Priorities: []int{1}, Open: true}
			if _, _, err := source.Issues(ctx, filter); err != nil {
				return err
			}
			filter.Project = "FERRY"
			_, _, err := source.Issues(ctx, filter)
			return err
		},
		"Labels": func(ctx context.Context, source changeplan.Source) error {
			_, err := source.Labels(ctx, "FERRY")
			return err
		},
		"Closest": func(ctx context.Context, source changeplan.Source) error {
			_, err := source.Closest(ctx, "FERRY", "the winter timetable")
			return err
		},
		"Text": func(ctx context.Context, source changeplan.Source) error {
			_, err := source.Text(ctx, "FERRY-7")
			return err
		},
		"People": func(ctx context.Context, source changeplan.Source) error {
			_, _, err := source.People(ctx)
			return err
		},
		"Projects": func(ctx context.Context, source changeplan.Source) error {
			_, _, err := source.Projects(ctx)
			return err
		},
		"Decide": func(ctx context.Context, source changeplan.Source) error {
			_, err := source.Decide(ctx, json.RawMessage(`{}`), map[string]agentloop.Question{})
			return err
		},
		"Write": func(ctx context.Context, source changeplan.Source) error {
			_, err := source.Write(ctx, "Write a title.", "the winter timetable")
			return err
		},
		"Starts": func(ctx context.Context, source changeplan.Source) error {
			return source.Starts(ctx, "Reading FERRY-7")
		},
		"Note": func(ctx context.Context, source changeplan.Source) error {
			return source.Note(ctx, "Read FERRY-7")
		},
	}
	unwalked := map[string]string{"Read": "it reads the path that its caller gives, and the plans walk each caller"}
	methods := reflect.TypeFor[changeplan.Source]()
	for at := range methods.NumMethod() {
		name := methods.Method(at).Name
		step := steps[name]
		switch {
		case step == nil && unwalked[name] == "":
			w.t.Errorf("the walk does not call Source.%s, so its reads go unchecked: walk it, or name why it makes no read of its own", name)
			continue
		case step == nil:
			continue
		}
		for _, restricted := range []bool{false, true} {
			if err := step(fixedReadAt(w.t.Context(), name), goingagent.NewWork(w.agent(restricted, ""), fixedReadRun())); err != nil {
				w.fault("Source.%s, as a restricted member %t: %v", name, restricted, err)
			}
		}
	}
}

func (w *fixedReads) plans() {
	request := changeplan.Request{Words: "change FERRY-7", Page: going.Page{Path: "/issues/FERRY-7", Project: "FERRY", Issue: "FERRY-7"},
		Person: "ana@example.com", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)}
	plan := func(route string) {
		source := fixedReadSource{Source: goingagent.NewWork(w.agent(false, route), fixedReadRun()), walk: w}
		if _, err := changeplan.PlanChosen(fixedReadAt(w.t.Context(), "Plan"), source, request, w.catalogue); err != nil {
			w.fault("planning %q: %v", route, err)
		}
	}
	plan("")
	w.mu.Lock()
	offered := slices.Sorted(maps.Keys(w.offered))
	w.mu.Unlock()
	if len(offered) == 0 {
		w.t.Fatal("the planner offered no write, so the reads of no write were walked")
	}
	var plans sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, route := range offered {
		slots <- struct{}{}
		plans.Go(func() {
			defer func() { <-slots }()
			plan(route)
		})
	}
	source := fixedReadSource{Source: goingagent.NewWork(w.agent(false, ""), fixedReadRun()), walk: w}
	if _, err := changeplan.File(fixedReadAt(w.t.Context(), "Plan"), source, request); err != nil {
		w.fault("filing an issue: %v", err)
	}
	plans.Wait()
}

func (w *fixedReads) selection() {
	run := fixedReadRun()
	run.Page.Blocks, run.Page.Selection = []string{"b-1"}, "three sailings a day"
	w.agent(false, "").Work(w.t.Context(), run)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.ends) == 0 {
		w.t.Error("the run with selected text did not end")
	}
	for _, end := range w.ends {
		if end.State == agentwire.StateFailed || end.State == agentwire.StateStopped {
			w.t.Errorf("the run with selected text ended %s: %s", end.State, end.Reason)
		}
	}
}

func (w *fixedReads) check(site string, call goingapi.Call) (goingapi.Operation, bool) {
	asked := call.Path
	if len(call.Query) != 0 {
		query := url.Values{}
		for key, values := range call.Query {
			query[key] = values
		}
		asked += "?" + query.Encode()
	}
	operation, why := servedRead(w.catalogue, asked)
	if why == "" && (call.Method != http.MethodGet || len(call.Body) != 0) {
		why = "it is no read"
	}
	if why != "" {
		w.fault("%s read %s %s, which is no GET of the catalogue: %s", site, call.Method, asked, why)
		return operation, false
	}
	w.mu.Lock()
	w.read[site+" GET "+operation.Pattern] = true
	w.mu.Unlock()
	return operation, true
}

func (w *fixedReads) decide(questions map[string]agentloop.Question, route string) map[string]agentloop.Decision {
	answers := make(map[string]agentloop.Decision, len(questions))
	for id, asked := range questions {
		decision := agentloop.Decision{Type: asked.Type, Confidence: 1}
		if asked.Type != "choice" {
			if strings.HasPrefix(id, "beyond:") {
				decision.Noul = 1
			}
			answers[id] = decision
			continue
		}
		var options map[string]string
		_ = json.Unmarshal(asked.Criteria, &options)
		wanted := ""
		if id == "route" {
			wanted = route
			w.mu.Lock()
			for name := range options {
				w.offered[name] = true
			}
			w.mu.Unlock()
		}
		decision.Choice = fixedReadPick(options, wanted)
		decision.Probabilities = map[string]float64{decision.Choice: 1}
		answers[id] = decision
	}
	return answers
}

func fixedReadPick(options map[string]string, wanted string) string {
	for _, pick := range []string{wanted, "FERRY-7", "FERRY", "x-1", "a-1", "s-1", "ana@example.com", "same", "unchanged", "none", "nobody", "any", "open"} {
		if _, offered := options[pick]; offered && pick != "" {
			return pick
		}
	}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		if option != question.NoRead && option != "other" {
			return option
		}
	}
	return ""
}

func fixedReadAnswer(pattern string, restricted bool) (int, string) {
	switch pattern {
	case "/api/v2/users", "/api/v2/projects":
		if restricted {
			return http.StatusForbidden, `{"code":"` + apicode.RestrictedMember.Name() + `"}`
		}
	case "/api/v2/projects/{key}/issues":
		pattern = "/api/v2/issues"
	case "/api/v2/projects/{key}/access":
		return http.StatusOK, `{"owner":"ana@example.com","people":["ben@example.com"]}`
	case "/api/v2/projects/{key}/labels":
		return http.StatusOK, `{"labels":["winter"]}`
	case "/api/v2/search-results":
		return http.StatusOK, `{"items":[{"issue":{"key":"FERRY-7"}}],"total":1}`
	case "/api/v2/issues/{key}/comments":
		return http.StatusOK, `{"items":[{"id":"x-1","author":{"id":"ana@example.com"},"body":"The timetable is ready."}],"total":51}`
	}
	if answer := pathsAnswer(pattern); answer != pathsAnswer("") {
		return http.StatusOK, answer
	}
	const item = `"key":"FERRY-7","session_id":"s-1","email":"ana@example.com","title":"Ferry timetable for winter","name":"Winter","state":"open"`
	return http.StatusOK, `{"id":"x-1",` + item + `,"items":[{"id":"x-1",` + item + `},{"id":"x-2",` + item + `}],"total":2}`
}

type fixedReadSource struct {
	changeplan.Source
	walk *fixedReads
}

func (s fixedReadSource) Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	call := goingapi.Call{Method: http.MethodGet, Path: path}
	for key, values := range query {
		if call.Query == nil {
			call.Query = map[string]goingapi.QueryValues{}
		}
		call.Query[key] = values
	}
	s.walk.check("Read", call)
	return s.Source.Read(fixedReadAt(ctx, "Read"), path, query)
}

type fixedReadWire struct {
	walk       *fixedReads
	restricted bool
	route      string
}

func (f *fixedReadWire) Hello(context.Context, agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	return agentwire.HelloAnswer{}, nil
}

func (f *fixedReadWire) Claim(context.Context, agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	return agentwire.ClaimAnswer{}, nil
}

func (f *fixedReadWire) Renew(context.Context, agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	return agentwire.RenewAnswer{}, nil
}

func (f *fixedReadWire) Step(context.Context, agentwire.StepRequest) (agentwire.StepAnswer, error) {
	return agentwire.StepAnswer{}, nil
}

func (f *fixedReadWire) Frames(context.Context, agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	return agentwire.FramesAnswer{}, nil
}

func (f *fixedReadWire) End(_ context.Context, end agentwire.EndRequest) error {
	f.walk.mu.Lock()
	defer f.walk.mu.Unlock()
	f.walk.ends = append(f.walk.ends, end)
	return nil
}

func (f *fixedReadWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	site, _ := ctx.Value(fixedReadSite{}).(string)
	site = cmp.Or(site, "Agent")
	if request.Kind != agentwire.KindRoute && (request.Path != "" || request.URL != "") {
		f.walk.fault("%s sent a %s call that names the path %q and the address %q; only a dispatch call names a path", site, request.Kind, request.Path, request.URL)
	}
	switch request.Kind {
	case agentwire.KindRoute:
		var call goingapi.Call
		if request.Tool != agentwire.ToolDispatch || json.Unmarshal(request.Arguments, &call) != nil {
			f.walk.fault("%s sent the tool %q with %s, which is no dispatch call", site, request.Tool, request.Arguments)
			return agentwire.CallAnswer{Status: http.StatusBadRequest}, nil
		}
		operation, served := f.walk.check(site, call)
		if !served {
			return agentwire.CallAnswer{Status: http.StatusNotFound}, nil
		}
		status, body := fixedReadAnswer(operation.Pattern, f.restricted)
		return agentwire.CallAnswer{Status: status, Body: []byte(body)}, nil
	case agentwire.KindDecision:
		return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: f.walk.decide(request.Decision.Questions, f.route)}}, nil
	case agentwire.KindGrant:
		return agentwire.CallAnswer{Status: http.StatusOK, Bound: &agentwire.ProseBound{OutputTokens: 400, Effort: "low"}}, nil
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(`{}`)}, nil
}
