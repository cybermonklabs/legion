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

	formsTestReferences = "GET /api/v1/issues/{key}/references"
	formsTestSuccessor  = "GET /api/v2/issues/{key}/references"
	formsTestMove       = "move 1.0 " + formsTestReferences + " -> " + formsTestSuccessor + " without=counts,direction"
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

func mixOfReferencesInForms(t *testing.T) string {
	t.Helper()
	return editedRoutes(t, mixFixtureFile, func(route map[string]any) {
		if fmt.Sprintf("%v %v", route["method"], route["route"]) != formsTestReferences {
			return
		}
		route["requests_per_day"] = 1000000
		route["caller_kinds"] = map[string]any{"session": 600000, "user": 400000}
		route["user_agents"] = []any{map[string]any{"product": userAgentBrowser, "requests": 200000}}
		route["read_forms"] = map[string]any{"span": "hour", "lines": 1000, "forms": []any{
			map[string]any{"form": "counts=only;versions=latest", "share": 0.4},
			map[string]any{"form": "plain", "share": 0.3},
			map[string]any{"form": "versions=latest", "share": 0.2},
			map[string]any{"form": "direction=in;limit=50;offset=0", "share": 0.1},
		}}
	})
}

func setupOfReferences(t *testing.T, mix string, changes ...string) *mixSetup {
	t.Helper()
	s, err := newMixSetup(mixReplayOptions{mixPath: mix, copyPath: copyFixtureFile, rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 1, changes: changes}, dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A line that moves a route's requests by the fields of their query takes those that name none of the
// fields, whoever sends them, and leaves the others and each browser's as they are. The moved ones keep
// the callers and the issues of the route that they leave, and no other entry changes its rate.
func TestAMoveByQueryFieldsTakesTheOldFormAlone(t *testing.T) {
	t.Parallel()
	const counts, pages = "?counts=only&versions=latest", "?direction=in&limit=50&offset=0"
	mix := mixOfReferencesInForms(t)
	type tally struct {
		sent, callers, issues map[string]int
		moved                 int
	}
	drawn := func(s *mixSetup) tally {
		got := tally{sent: map[string]int{}, callers: map[string]int{}, issues: map[string]int{}}
		d := newMixDrawer(s, s.sessionIDs(), 0, func() int64 { return 1 })
		r := rand.New(rand.NewPCG(3, 9))
		for range 40000 {
			req, _ := d.draw(r)
			mount := req.entry.Method + " " + req.entry.Route
			if mount != formsTestReferences && mount != formsTestSuccessor {
				continue
			}
			_, query, _ := strings.Cut(req.path, "?")
			name := mount + "?" + query
			if req.browser {
				name += " in a browser"
			}
			got.sent[name]++
			if !req.browser && !strings.Contains(query, "counts=") && !strings.Contains(query, "direction=") {
				got.moved++
				got.callers[req.caller]++
				got.issues[req.sources[0]]++
			}
		}
		return got
	}
	plain := setupOfReferences(t, mix)
	before := drawn(plain)
	if want := map[string]float64{
		formsTestReferences + counts: 0.32, formsTestReferences + counts + " in a browser": 0.2, formsTestReferences + pages: 0.08,
		formsTestReferences + "?": 0.24, formsTestReferences + "?versions=latest": 0.16,
	}; !sentInShares(before.sent, want) {
		t.Fatalf("with no line the replay sent %v, want the shares %v", before.sent, want)
	}
	for _, c := range []struct {
		line string
		want map[string]float64
	}{
		{formsTestMove, map[string]float64{
			formsTestReferences + counts: 0.32, formsTestReferences + counts + " in a browser": 0.2, formsTestReferences + pages: 0.08,
			formsTestSuccessor + "?": 0.4,
		}},
		{strings.Replace(formsTestMove, "1.0", "0.5", 1), map[string]float64{
			formsTestReferences + counts: 0.32, formsTestReferences + counts + " in a browser": 0.2, formsTestReferences + pages: 0.08,
			formsTestReferences + "?": 0.12, formsTestReferences + "?versions=latest": 0.08, formsTestSuccessor + "?": 0.2,
		}},
	} {
		s := setupOfReferences(t, mix, c.line)
		after := drawn(s)
		if !sentInShares(after.sent, c.want) {
			t.Errorf("%s: the replay sent %v, want the shares %v", c.line, after.sent, c.want)
		}
		for of, pair := range map[string][2]map[string]int{"callers": {before.callers, after.callers}, "issues": {before.issues, after.issues}} {
			for _, name := range []string{"session", "user", "FIXT-1"} {
				was, is := float64(pair[0][name])/float64(before.moved), float64(pair[1][name])/float64(max(1, after.moved))
				if !within(is, was, 0.03) {
					t.Errorf("%s: %s has %.3f of the moved requests' %s, and had %.3f of the old ones'", c.line, name, is, of, was)
				}
			}
		}
		rates := map[string]float64{}
		for _, e := range s.entries {
			name := e.Name
			if e.Method+" "+e.Route == formsTestSuccessor {
				name = formsTestReferences
			}
			rates[name] += e.total
		}
		for _, e := range plain.entries {
			if !within(rates[e.Name], e.total, 1e-9) {
				t.Errorf("%s: %s is planned at %g requests/s with what left it, want %g", c.line, e.Name, rates[e.Name], e.total)
			}
		}
	}
}

// The report says how many requests a line moved, from which forms and to which route.
func TestTheReportCountsTheRequestsThatAMoveByQueryFieldsSent(t *testing.T) {
	t.Parallel()
	s := setupOfReferences(t, mixOfReferencesInForms(t), formsTestMove)
	mr := newMixRun(s, newLogger("test", io.Discard))
	for _, e := range s.entries {
		if e.Method+" "+e.Route == formsTestSuccessor {
			mr.counts[e.Name].offered.Add(41)
			mr.counts[e.Name].sent.Add(40)
		}
	}
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: mr.record(nil, nil, nil, mixSocketCounts{})})
	readAssembledInput(t, dir)
	report := reportOfStep(t, dir)
	for _, want := range []string{
		"40 requests sent to " + formsTestSuccessor + " in place of " + formsTestReferences + ", of 41 offered",
		"none of counts, direction", "plain 60%, versions=latest 40%",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("REPORT.md does not say %q of the line %s", want, formsTestMove)
		}
	}
}

// The judge requires a moved request of the route that it goes to, not of the one that it left.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAMoveByQueryFieldsMovesWhatTheJudgeRequires(t *testing.T) {
	doc := readTestJSON[mixDocument](t, agentsMixFile(t))
	planned := func(changes ...string) map[string]mixPlannedRoute {
		routes, err := doc.plannedRoutes(changes, 1)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]mixPlannedRoute{}
		for _, r := range routes {
			out[r.Method+" "+r.Route] = r
		}
		return out
	}
	before, after := planned()[formsTestReferences], planned(formsTestMove)
	if before.RequiredPerSecond <= 0 || before.PerSecond <= 0 {
		t.Fatalf("UNKNOWN: with no line the route is planned as %+v, which requires nothing", before)
	}
	if left := after[formsTestReferences]; left.PerSecond != 0 || left.RequiredPerSecond != 0 {
		t.Errorf("the route whose requests all moved is planned as %+v, want nothing of it", left)
	}
	if to := after[formsTestSuccessor]; !within(to.PerSecond, before.PerSecond, 1e-9) || !within(to.RequiredPerSecond, before.RequiredPerSecond, 1e-9) {
		t.Errorf("the new route is planned as %+v, want the rates of %+v", to, before)
	}
}

func TestAMoveByQueryFieldsIsRefusedWhereItCannotKeepTheRequest(t *testing.T) {
	t.Parallel()
	const from = "move 1.0 " + formsTestReferences + " -> "
	for line, want := range map[string]string{
		formsTestMove + " callers=session":                                                       "every caller kind",
		from + formsTestSuccessor + " without=count":                                             `names the query field "count"`,
		from + formsTestSuccessor + " without=":                                                  `names the query field ""`,
		from + formsTestReferences + "?versions=latest without=counts,direction":                 "has the form that the line moves",
		from + "GET /api/v2/references without=counts,direction":                                 "does not have the placeholders",
		from + "POST /api/v1/issues/{key}/comments without=counts":                               "moves reads",
		"add " + formsTestSuccessor + " like " + formsTestReferences + " share=1 without=counts": "is not callers=<kind>",
	} {
		if got, err := parseMixChange(line); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q gave %+v (%v), want a refusal that says %q", line, got, err, want)
		}
	}
	_, err := newMixSetup(mixReplayOptions{mixPath: mixFixtureFile, copyPath: copyFixtureFile, rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 1,
		changes: []string{formsTestMove, formsTestMove}}, dryMixPools(16))
	if err == nil || !strings.Contains(err.Error(), "another line moves requests to "+formsTestSuccessor) {
		t.Errorf("two lines to one route gave %v, want a refusal that names it", err)
	}
}
