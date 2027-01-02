//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	listProjects   = "GET /api/v2/projects"
	projectAccess  = "GET /api/v2/projects/{key}/access"
	listBroadcasts = "GET /api/v2/broadcasts"
	listSettings   = "GET /api/v2/settings"
)

func readsCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	projects := json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","required":["key","name"],"properties":{"key":{"type":"string"},"name":{"type":"string"}}}},"total":{"type":"integer"}}}`)
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: listProjects, Method: "GET", Pattern: "/api/v2/projects", Group: "projects", Description: "The projects the caller may read.", Answer: projects,
			Query: []goingapi.Parameter{{Name: "limit", Schema: json.RawMessage(`{"type":"integer","minimum":1,"maximum":200}`)}}},
		{Name: projectAccess, Method: "GET", Pattern: "/api/v2/projects/{key}/access", Group: "projects", Description: "Who may see the project and who changes that."},
		{Name: listBroadcasts, Method: "GET", Pattern: "/api/v2/broadcasts", Group: "broadcasts", Description: "The broadcasts sent.",
			Query: []goingapi.Parameter{{Name: "limit", Schema: json.RawMessage(`{"type":"integer","minimum":1,"maximum":20}`)}, {Name: "offset", Schema: json.RawMessage(`{"type":"integer","minimum":0}`)}}},
		{Name: listSettings, Method: "GET", Pattern: "/api/v2/settings", Group: "settings", Description: "The caller's settings."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

type readsSource struct {
	picks  map[string]string
	known  map[string]map[string]string
	reads  []string
	bodies map[string]string
	asked  map[string]agentloop.Question
}

func (s *readsSource) Read(_ context.Context, path string, values url.Values) (json.RawMessage, bool, error) {
	target := path
	if len(values) != 0 {
		target += "?" + values.Encode()
	}
	s.reads = append(s.reads, target)
	body, held := s.bodies[target]
	return json.RawMessage(body), held, nil
}

func (s *readsSource) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if s.asked == nil {
		s.asked = map[string]agentloop.Question{}
	}
	maps.Copy(s.asked, questions)
	answers := map[string]agentloop.Decision{}
	for id, asked := range questions {
		decision := agentloop.Decision{Type: asked.Type, Confidence: 1}
		if asked.Type == "choice" {
			var options map[string]string
			_ = json.Unmarshal(asked.Criteria, &options)
			decision.Choice = none
			if _, offered := options[s.picks[id]]; offered {
				decision.Choice = s.picks[id]
			}
		}
		answers[id] = decision
	}
	return answers, nil
}

func (s *readsSource) Known(collection, member string) map[string]string {
	return s.known[collection+"."+member]
}

func (s *readsSource) Issue(context.Context, string) (string, bool, error) { return "", false, nil }

func (s *readsSource) Projects() ([]string, bool) {
	return []string{"DEMO Demo app", "OPS Operations"}, true
}

var _ question.ReadSource = (*readsSource)(nil)

func targets(catalogue goingapi.Catalogue, operation string, calls []goingapi.Call) []string {
	read, _ := catalogue.Named(operation)
	var made []string
	for _, call := range calls {
		made = append(made, call.Target(read))
	}
	return made
}

func TestAQuestionAboutEachOfTheRecordsReadsEachOfThem(t *testing.T) {
	t.Parallel()
	catalogue := readsCatalogue(t)
	known := map[string]map[string]string{"projects.key": {"DEMO": "Demo app", "OPS": "Operations"}}
	for _, c := range []struct {
		name, pick string
		want       []string
	}{
		{name: "each of them", pick: eachOne, want: []string{"/api/v2/projects/DEMO/access", "/api/v2/projects/OPS/access"}},
		{name: "one of them", pick: "OPS", want: []string{"/api/v2/projects/OPS/access"}},
	} {
		source := &readsSource{picks: map[string]string{"path:key": c.pick}, known: known}
		reads := QuestionReads(catalogue, Request{Words: "who may see and change each project"})
		calls, why, _, err := reads.Fill(t.Context(), source, projectAccess, true)
		if err != nil || why != "" {
			t.Fatalf("%s: the read was filled with %v, %q", c.name, err, why)
		}
		if got := targets(catalogue, projectAccess, calls); !slices.Equal(got, c.want) {
			t.Errorf("%s: the calls are %v, want %v", c.name, got, c.want)
		}
		var options map[string]string
		_ = json.Unmarshal(source.asked["path:key"].Criteria, &options)
		if _, offered := options[eachOne]; !offered || options["DEMO"] == "" || options["OPS"] == "" {
			t.Errorf("%s: the key was offered %v, want each project the reads hold and each of them", c.name, options)
		}
	}
	source := &readsSource{picks: map[string]string{"path:key": eachOne}, known: map[string]map[string]string{"projects.key": {"OPS": "Operations"}}}
	calls, why, _, err := QuestionReads(catalogue, Request{Words: "who may see and change each project"}).Fill(t.Context(), source, projectAccess, true)
	if err != nil {
		t.Fatal(err)
	}
	var options map[string]string
	_ = json.Unmarshal(source.asked["path:key"].Criteria, &options)
	if _, offered := options[eachOne]; offered || why == "" || len(calls) != 0 {
		t.Errorf("one known project offered %v and answered %v, %q, want no \"each\" for one record, so nothing settled", options, calls, why)
	}
}

func TestAValueTheQuestionDoesNotSettleLeavesTheReadOutAndSaysWhy(t *testing.T) {
	t.Parallel()
	catalogue := readsCatalogue(t)
	source := &readsSource{picks: map[string]string{"path:key": "DEMO"}}
	calls, why, _, err := QuestionReads(catalogue, Request{Words: "who may see the project"}).Fill(t.Context(), source, projectAccess, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 || !strings.Contains(why, "project") {
		t.Errorf("a key nobody named, on no page and in no read, answered %v and %q, want no call and a question that asks which project", calls, why)
	}
	for _, read := range source.reads {
		if !strings.HasPrefix(read, "/api/v2/projects") {
			t.Errorf("settling the key read %s", read)
		}
	}
	paged := &readsSource{picks: map[string]string{"path:key": "DEMO"}}
	calls, why, _, err = QuestionReads(catalogue, Request{Words: "who may see the project", Page: going.Page{Project: "DEMO"}}).Fill(t.Context(), paged, projectAccess, true)
	if err != nil || why != "" {
		t.Fatalf("the read on the DEMO page was filled with %v, %q", err, why)
	}
	if got := targets(catalogue, projectAccess, calls); !slices.Equal(got, []string{"/api/v2/projects/DEMO/access"}) {
		t.Errorf("the read on the DEMO page is %v, want the access of DEMO", got)
	}
}

func TestAReadItsWordsCannotFillAsksForTheValueAndNeverSpeaksOfAChange(t *testing.T) {
	t.Parallel()
	text, number := json.RawMessage(`{"type":"string","minLength":1}`), json.RawMessage(`{"type":"integer","minimum":1}`)
	const verification = "GET /api/v2/ci-verification"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: verification, Method: "GET", Pattern: "/api/v2/ci-verification", Group: "checks", Description: "Whether CI verified a pull request's commit.",
			Query: []goingapi.Parameter{{Name: "issue", Required: true, Schema: text}, {Name: "owner", Required: true, Schema: text},
				{Name: "repo", Required: true, Schema: text}, {Name: "number", Required: true, Schema: number}, {Name: "sha", Required: true, Schema: text}}},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls, why, _, err := QuestionReads(catalogue, Request{Words: "did CI verify the pull request of DEMO-1", Page: going.Page{Issue: "DEMO-1"}}).Fill(t.Context(), &readsSource{}, verification, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 || why == "" || strings.Contains(why, "change") || strings.Contains(why, "should") || !strings.HasSuffix(why, "do you mean?") {
		t.Errorf("a read whose words give no commit answered %v and %q, want no call and a question that asks which value the person means", calls, why)
	}
}

func TestARepositoryTheWordsNameAsOwnerAndNameFillsBothPartsOfItsPath(t *testing.T) {
	t.Parallel()
	const installation = "GET /api/v2/repositories/{owner}/{repo}/app-installation"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: installation, Method: "GET", Pattern: "/api/v2/repositories/{owner}/{repo}/app-installation", Group: "repositories", Description: "Whether the GitHub app is installed on the repository."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := &readsSource{picks: map[string]string{"path:owner": "acme", "path:repo": "widgets"}}
	calls, why, _, err := QuestionReads(catalogue, Request{Words: "is the GitHub app installed on acme/widgets"}).Fill(t.Context(), source, installation, true)
	if err != nil || why != "" {
		t.Fatalf("a read of the repository the words name was filled with %v, %q", err, why)
	}
	if got := targets(catalogue, installation, calls); !slices.Equal(got, []string{"/api/v2/repositories/acme/widgets/app-installation"}) {
		t.Errorf("the read is %v, want the installation of acme/widgets", got)
	}
	for id, want := range map[string]string{"path:owner": "acme", "path:repo": "widgets"} {
		var options map[string]string
		_ = json.Unmarshal(source.asked[id].Criteria, &options)
		if _, offered := options[want]; !offered {
			t.Errorf("%s was offered %v, want %s, which the words name", id, options, want)
		}
	}
}

func TestAListReadTakesTheRoutesOwnLargestPageUpToFifty(t *testing.T) {
	t.Parallel()
	catalogue := readsCatalogue(t)
	for operation, want := range map[string]string{
		listBroadcasts: "/api/v2/broadcasts?limit=20",
		listProjects:   "/api/v2/projects?limit=50",
		listSettings:   "/api/v2/settings",
	} {
		calls, why, _, err := QuestionReads(catalogue, Request{Words: "what is there"}).Fill(t.Context(), &readsSource{}, operation, false)
		if err != nil || why != "" {
			t.Fatalf("%s was filled with %v, %q", operation, err, why)
		}
		if got := targets(catalogue, operation, calls); len(got) != 1 || got[0] != want {
			t.Errorf("%s is read as %v, want %s", operation, got, want)
		}
	}
}

func TestTheGroupsOfReadsAreTheCataloguesOwnAndAReadIsChosenOnlyInItsGroup(t *testing.T) {
	t.Parallel()
	catalogue := readsCatalogue(t)
	reads := QuestionReads(catalogue, Request{Words: "what broadcasts were sent"})
	groups := reads.Groups("Nothing more.")
	if got := slices.Sorted(maps.Keys(groups)); !slices.Equal(got, []string{"broadcasts", question.NoRead, "projects", "settings"}) {
		t.Fatalf("the groups offered are %v", got)
	}
	for _, c := range []struct {
		group, pick, want string
		left              []string
	}{
		{group: "broadcasts", pick: listBroadcasts, want: listBroadcasts},
		{group: "broadcasts", pick: projectAccess, want: ""},
		{group: "broadcasts", pick: listBroadcasts, want: "", left: []string{listBroadcasts}},
		{group: "nothing such", pick: listBroadcasts, want: ""},
	} {
		source := &readsSource{picks: map[string]string{"route": c.pick}}
		chosen, err := reads.Choose(t.Context(), source, agentloop.Decision{Type: "choice", Choice: c.group, Confidence: 1}, "", c.left)
		if err != nil {
			t.Fatal(err)
		}
		if chosen != c.want {
			t.Errorf("in group %q, with %q picked and %v read, the read chosen is %q, want %q", c.group, c.pick, c.left, chosen, c.want)
		}
	}
}

// TestADateKeyOfAReadTakesTheYearOfTheNextDayThatStatesOne: in "from 26 October to 22 November
// 2025" the first day takes the year that the second states, as a question reads it, and not the
// year of the request.
func TestADateKeyOfAReadTakesTheYearOfTheNextDayThatStatesOne(t *testing.T) {
	t.Parallel()
	const asks = "GET /api/v2/asks"
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: asks, Method: "GET", Pattern: "/api/v2/asks", Group: "asks", Description: "The asks, filtered.",
		Query: []goingapi.Parameter{{Name: "since", Schema: json.RawMessage(`{"type":"string","format":"date-time"}`)}}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := &readsSource{}
	request := Request{Words: "the asks answered from 26 October to 22 November 2025", Now: time.Date(2026, time.December, 29, 9, 0, 0, 0, time.UTC)}
	if _, _, _, err := QuestionReads(catalogue, request).Fill(t.Context(), source, asks, true); err != nil {
		t.Fatal(err)
	}
	question, asked := source.asked["value:query:since"]
	if !asked {
		t.Fatalf("the read's date key since was not asked of; the questions were %v", slices.Sorted(maps.Keys(source.asked)))
	}
	since := offered(t, question)
	if !slices.Contains(since, "2025-10-26T00:00:00Z") || !slices.Contains(since, "2025-11-22T00:00:00Z") || slices.Contains(since, "2026-10-26T00:00:00Z") {
		t.Errorf("the key since is offered %v; want 26 October and 22 November of 2025, and not 26 October 2026", since)
	}
}

// TestADateKeyOfAReadIsOfferedTheDayTheWordsNameByItsMonth: words that name a day by its day and
// month, as "since 3 March", offer a read's date key that day, in the last year that holds it on or
// before the day of the request, as a question looks back.
func TestADateKeyOfAReadIsOfferedTheDayTheWordsNameByItsMonth(t *testing.T) {
	t.Parallel()
	const asks = "GET /api/v2/asks"
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: asks, Method: "GET", Pattern: "/api/v2/asks", Group: "asks", Description: "The asks, filtered.",
		Query: []goingapi.Parameter{{Name: "since", Schema: json.RawMessage(`{"type":"string","format":"date-time"}`)}}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := &readsSource{}
	request := Request{Words: "the asks answered since 3 March", Now: time.Date(2027, time.January, 1, 9, 0, 0, 0, time.UTC)}
	if _, _, _, err := QuestionReads(catalogue, request).Fill(t.Context(), source, asks, true); err != nil {
		t.Fatal(err)
	}
	question, asked := source.asked["value:query:since"]
	if !asked {
		t.Fatalf("the read's date key since was not asked of; the questions were %v", slices.Sorted(maps.Keys(source.asked)))
	}
	if since := offered(t, question); !slices.Contains(since, "2026-03-03T00:00:00Z") {
		t.Errorf("the key since is offered %v; want 2026-03-03T00:00:00Z, the last 3 March on or before the request", since)
	}
}
