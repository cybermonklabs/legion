package main

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	formsTestIssueRead = "GET /api/v1/issues/{key}"
	formsTestDocuments = "GET /api/v2/issues/{key}/artifacts"
	formsTestNodes     = "GET /api/v1/references"
	formsTestNoCount   = "referenced_by_count=none"
)

func linesInForm(t *testing.T, n int, name, form string, from time.Time, userAgent string) []loggingEntry {
	t.Helper()
	_, route, _ := strings.Cut(name, " ")
	values := map[string]string{"route": route, "path": strings.ReplaceAll(route, "{key}", "FIXT-1"), "user_agent": userAgent, "caller_kind": "token"}
	if userAgent == agentsTestBrowser {
		values["caller_kind"] = "user"
	}
	var lines []loggingEntry
	for i := range n {
		e := lineWith(t, "issue-read", from.Add(time.Duration(i)*35*time.Second), values)
		if form != "" {
			e.TextPayload += fmt.Sprintf(" read_shape=%q", form)
		}
		if i%2 == 1 {
			e = asJSONLine(t, e)
		}
		lines = append(lines, e)
	}
	return lines
}

func issueReadsInForms(t *testing.T, without int) []loggingEntry {
	t.Helper()
	var lines []loggingEntry
	add := func(n int, form string, after time.Duration, userAgent string) {
		lines = append(lines, linesInForm(t, n, formsTestIssueRead, form, agentsTestHour.Add(after), userAgent)...)
	}
	add(without, formsTestNoCount, 0, agentsTestCLI)
	add(6, "", 11*time.Second, agentsTestCLI)
	return lines
}

func heldRoute(t *testing.T, path, name string) map[string]any {
	t.Helper()
	for _, r := range readTestJSON[struct {
		Routes []map[string]any `json:"routes"`
	}](t, path).Routes {
		if fmt.Sprintf("%v %v", r["method"], r["route"]) == name {
			return r
		}
	}
	t.Fatalf("%s holds no route %s", path, name)
	return nil
}

func heldForms(t *testing.T, path, name string) string {
	t.Helper()
	held, ok := heldRoute(t, path, name)["read_forms"].(map[string]any)
	if !ok {
		return "none"
	}
	text := fmt.Sprintf("%v of %v:", held["span"], held["lines"])
	forms, _ := held["forms"].([]any)
	for _, form := range forms {
		of, _ := form.(map[string]any)
		share, _ := of["share"].(float64)
		text += fmt.Sprintf(" %v %.4f", of["form"], share)
	}
	return text
}

func editedRoutes(t *testing.T, path string, edit func(route map[string]any)) string {
	t.Helper()
	doc := readTestJSON[map[string]any](t, path)
	routes, _ := doc["routes"].([]any)
	if len(routes) == 0 {
		t.Fatalf("%s holds no routes", path)
	}
	for _, r := range routes {
		route, _ := r.(map[string]any)
		edit(route)
	}
	return writeTestJSON(t, "mix.json", doc)
}

func formsTestSetup(t *testing.T, mix, only string, changes ...string) *mixSetup {
	t.Helper()
	s, err := newMixSetup(mixReplayOptions{mixPath: mix, copyPath: copyFixtureFile, rate: agentsTestMultiple, sessions: agentsTestMultiple,
		hour: "22", rngSeed: 1, meanRate: true, only: only, changes: changes}, dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func drawnReads(s *mixSetup) (paths []string, agents, browsers map[string]int) {
	const draws = 20000
	d := newMixDrawer(s, s.sessionIDs(), 0, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 9))
	agents, browsers = map[string]int{}, map[string]int{}
	for range draws {
		req, _ := d.draw(r)
		paths = append(paths, req.path)
		_, query, _ := strings.Cut(req.path, "?")
		if req.browser {
			browsers[query]++
		} else {
			agents[query]++
		}
	}
	return paths, agents, browsers
}

func sentInShares(sent map[string]int, want map[string]float64) bool {
	total := 0
	for _, n := range sent {
		total += n
	}
	for query, share := range want {
		if !within(float64(sent[query])/float64(max(1, total)), share, 0.02) {
			return false
		}
	}
	return len(sent) == len(want)
}

func reportOfReplay(t *testing.T, s *mixSetup) string {
	t.Helper()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: newMixRun(s, newLogger("test", io.Discard)).record(nil, nil, nil, mixSocketCounts{})})
	readAssembledInput(t, dir)
	return reportOfStep(t, dir)
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheMixKeepsTheSharesOfItsReadsForms(t *testing.T) {
	for _, c := range []struct {
		name    string
		without int
		want    string
	}{
		{"100 lines in the hour", 90, "hour of 100: referenced_by_count=none 0.9000 plain 0.1000"},
		{"99 lines in the hour", 89, "day of 149: referenced_by_count=none 0.5973 versions=latest 0.3356 plain 0.0671"},
	} {
		lines := issueReadsInForms(t, c.without)
		add := func(n int, name, form string, after time.Duration, userAgent string) {
			lines = append(lines, linesInForm(t, n, name, form, agentsTestHour.Add(after), userAgent)...)
		}
		add(3, formsTestIssueRead, "artifacts=documents;referenced_by_count=none;versions=latest", 17*time.Second, agentsTestBrowser)
		add(3, formsTestIssueRead, formsTestNoCount, 23*time.Second, agentsTestPoller+"/1.0")
		add(50, formsTestIssueRead, "versions=latest", -5*time.Hour, agentsTestCLI)
		add(4, formsTestIssueRead, "artifacts=documents;versions=latest", -5*time.Hour, agentsTestBrowser)
		add(5, formsTestIssueRead, "artifacts=documents", 150*time.Minute, agentsTestCLI)
		add(4, formsTestNodes, "view=node", -4*time.Hour, agentsTestCLI)
		path, err := newAgentsTestInputs(t, lines...).derive(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := heldForms(t, path, formsTestIssueRead); got != c.want {
			t.Errorf("with %s the issue read's forms are %q, want %q", c.name, got, c.want)
		}
		if got, want := heldForms(t, path, formsTestNodes), "day of 4: view=node 1.0000"; got != want {
			t.Errorf("with %s a read with no line in the hour has the forms %q, want %q", c.name, got, want)
		}
		if got := heldForms(t, path, "GET /api/v1/priorities"); got != "none" {
			t.Errorf("with %s a read of one form alone has the forms %q, want none", c.name, got)
		}
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheReplaySendsAgentsReadsInTheirForms(t *testing.T) {
	path, err := newAgentsTestInputs(t, issueReadsInForms(t, 90)...).derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	paths, agents, browsers := drawnReads(formsTestSetup(t, path, formsTestIssueRead))
	if !sentInShares(agents, map[string]float64{formsTestNoCount: 0.9, "": 0.1}) {
		t.Errorf("the agents' issue reads went out as %v, want 90%% with %s and 10%% plain", agents, formsTestNoCount)
	}
	if !sentInShares(browsers, map[string]float64{"artifacts=documents&versions=latest": 1}) {
		t.Errorf("the browsers' issue reads went out as %v, want each in the browser's own form", browsers)
	}
	if again, _, _ := drawnReads(formsTestSetup(t, path, formsTestIssueRead)); !reflect.DeepEqual(paths, again) {
		t.Error("two replays of one seed sent different requests")
	}
	const added = "GET /api/v2/issues/{key}?exclude=artifacts"
	if _, agents, _ = drawnReads(formsTestSetup(t, path, added, "add "+added+" like "+formsTestIssueRead+" share=0.5")); !sentInShares(agents, map[string]float64{"exclude=artifacts": 1}) {
		t.Errorf("the reads that a change of the mix adds went out as %v, want each with the change's own query", agents)
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAFormThatTheReplayCannotSendGoesPlainAndIsNamed(t *testing.T) {
	lines := issueReadsInForms(t, 80)
	lines = append(lines, linesInForm(t, 10, formsTestIssueRead, "future_field=1", agentsTestHour.Add(7*time.Second), agentsTestCLI)...)
	lines = append(lines, linesInForm(t, 90, formsTestDocuments, "limit=50", agentsTestHour.Add(3*time.Second), agentsTestCLI)...)
	lines = append(lines, linesInForm(t, 30, formsTestDocuments, "limit=50;slug=set", agentsTestHour.Add(9*time.Second), agentsTestCLI)...)
	path, err := newAgentsTestInputs(t, lines...).derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, agents, _ := drawnReads(formsTestSetup(t, path, formsTestDocuments)); !sentInShares(agents, map[string]float64{"limit=50": 0.75, "": 0.25}) {
		t.Errorf("the agents' reads of an issue's documents went out as %v, want 75%% with limit=50 and the rest plain", agents)
	}
	if _, agents, _ := drawnReads(formsTestSetup(t, path, formsTestIssueRead)); !sentInShares(agents, map[string]float64{formsTestNoCount: 0.8, "": 0.2}) {
		t.Errorf("the agents' issue reads went out as %v, want 80%% with %s and the rest plain", agents, formsTestNoCount)
	}
	got := reportOfReplay(t, formsTestSetup(t, path, ""))
	for _, want := range []string{
		"- `" + formsTestDocuments + "`: the form `limit=50;slug=set` has 25% of the agents' 120 log lines of the hour, and the replay sends it as the plain form, since the log does not hold the value of `slug`.\n",
		"- `" + formsTestIssueRead + "`: the form `future_field=1` has 10% of the agents' 100 log lines of the hour, and the replay sends it as the plain form, since the replay knows no query field `future_field` of this read.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the run's results do not say %q", want)
		}
	}
	for _, sent := range []string{"the form `" + formsTestNoCount + "`", "the form `limit=50` ", "the form `plain`"} {
		if strings.Contains(got, sent) {
			t.Errorf("the run's results name %s, which the replay sends", sent)
		}
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheResultsNameACallerOfMoreThanHalfOfARoute(t *testing.T) {
	const busy, half, person, unnamed = "/api/v1/projects", "/api/v1/lenses", "/api/v1/words", "/api/v1/me/asks/waiting-count"
	const session, login = "ses-busy-example", "casey@example.com"
	var lines []loggingEntry
	add := func(n int, route, kind, caller, userAgent string, after time.Duration) {
		for i := range n {
			lines = append(lines, lineWith(t, "priorities-summary", agentsTestHour.Add(after+time.Duration(i)*20*time.Second),
				map[string]string{"route": route, "path": route, "caller_kind": kind, "caller": caller, "user_agent": userAgent}))
		}
	}
	add(3, busy, "session", session, "pi-envoy/21.41.1", 15*time.Minute)
	add(1, busy, "session", "ses-other-1", "pi-envoy/21.41.1", 17*time.Minute)
	add(1, busy, "session", "ses-other-2", agentsTestCLI, 18*time.Minute)
	add(2, half, "session", session, "pi-envoy/21.41.1", 20*time.Minute)
	add(1, half, "session", "ses-other-1", "pi-envoy/21.41.1", 22*time.Minute)
	add(1, half, "session", "ses-other-2", "pi-envoy/21.41.1", 23*time.Minute)
	add(9, half, "session", session, "pi-envoy/21.41.1", -5*time.Hour)
	add(3, person, "token", login, agentsTestCLI, 25*time.Minute)
	add(1, person, "token", "drew@example.com", agentsTestCLI, 27*time.Minute)
	add(3, unnamed, "shared-token", "", "pi-envoy/21.41.1", 30*time.Minute)
	add(1, unnamed, "shared-token", "", agentsTestCLI, 32*time.Minute)
	in := newAgentsTestInputs(t, lines...)
	path, err := in.derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		route string
		want  any
	}{
		{busy, map[string]any{"kind": "session", "client": "pi-envoy", "requests": 3.0, "share": 0.6}},
		{half, nil},
		{person, map[string]any{"kind": "token", "client": "dispatch (@sjawhar/pi-envoy)", "requests": 3.0, "share": 0.75}},
		{unnamed, map[string]any{"kind": "shared-token", "client": "pi-envoy", "unnamed": true, "requests": 3.0, "share": 0.75}},
	} {
		if got := heldRoute(t, path, "GET "+c.route)["top_caller"]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("the mix names the caller %v for GET %s, want %v", got, c.route, c.want)
		}
	}
	got := reportOfReplay(t, formsTestSetup(t, path, ""))
	for _, want := range []string{
		"- `GET " + busy + "`: a caller of kind `session` with the client `pi-envoy` sent 3 requests, 60% of the route's.\n",
		"- `GET " + person + "`: a caller of kind `token` with the client `dispatch (@sjawhar/pi-envoy)` sent 3 requests, 75% of the route's.\n",
		"- `GET " + unnamed + "`: the callers of kind `shared-token` with the client `pi-envoy`, which the log does not tell apart, sent 3 requests, 75% of the route's.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the run's results do not say %q", want)
		}
	}
	for _, route := range []string{"GET " + half, formsTestIssueRead} {
		if strings.Contains(got, "`"+route+"`: a caller of kind") || strings.Contains(got, "`"+route+"`: the callers of kind") {
			t.Errorf("the run's results name a caller of %s, of which no caller sent more than half", route)
		}
	}
	hour, err := os.ReadFile(in.hourPath)
	if err != nil {
		t.Fatal(err)
	}
	mix, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"the hour's count": string(hour), "the mix": string(mix), "the run's results": got} {
		for _, name := range []string{session, login, "ses-other", "drew@example.com"} {
			if strings.Contains(text, name) {
				t.Errorf("%s holds the caller's own name %s", what, name)
			}
		}
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAMixWithoutFormsIsReplayedPlainAndSaysSo(t *testing.T) {
	const says = "the mix holds no forms, so each read of an agent goes in the plain form"
	in := newAgentsTestInputs(t, issueReadsInForms(t, 90)...)
	with, err := in.derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	without := editedRoutes(t, with, func(route map[string]any) { delete(route, "read_forms") })
	hour := readTestJSON[map[string]any](t, in.hourPath)
	delete(hour, "read_forms_day")
	in.hourPath = writeTestJSON(t, "mix-hour.json", hour)
	older, err := in.derive(t, nil)
	if err != nil {
		t.Fatalf("mix-agents refuses an hour's count without forms: %v", err)
	}
	for name, mix := range map[string]string{"a mix without forms": without, "the mix of an hour's count without forms": older} {
		if got := heldForms(t, mix, formsTestIssueRead); got != "none" {
			t.Errorf("%s holds the forms %q", name, got)
		}
		if _, agents, _ := drawnReads(formsTestSetup(t, mix, formsTestIssueRead)); !sentInShares(agents, map[string]float64{"": 1}) {
			t.Errorf("of %s the agents' issue reads went out as %v, want each plain", name, agents)
		}
		if got := reportOfReplay(t, formsTestSetup(t, mix, "")); !strings.Contains(got, says) {
			t.Errorf("the results of a run of %s do not say that %s", name, says)
		}
	}
	if got := reportOfReplay(t, formsTestSetup(t, with, "")); strings.Contains(got, says) {
		t.Errorf("the results of a run of a mix with forms say that %s", says)
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAMixWhoseFormsDoNotAddUpIsRefused(t *testing.T) {
	path := agentsMixFile(t)
	for _, c := range []struct {
		span   string
		share  float64
		refuse string
	}{
		{"hour", 0.5, ""},
		{"hour", 0.4, "the shares of read_forms add up to 0.9, not to 1"},
		{"week", 0.5, `read_forms.span "week" is not hour or day`},
	} {
		mix := editedRoutes(t, path, func(route map[string]any) {
			route["read_forms"] = map[string]any{"span": c.span, "lines": 100, "forms": []map[string]any{{"form": formsTestNoCount, "share": 0.5}, {"form": "plain", "share": c.share}}}
		})
		_, _, err := readMixFile(mix)
		if c.refuse == "" && err != nil || c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse)) {
			t.Errorf("a mix whose forms are of the %s with the shares 0.5 and %g: got %v, want %q", c.span, c.share, err, c.refuse)
		}
	}
}
