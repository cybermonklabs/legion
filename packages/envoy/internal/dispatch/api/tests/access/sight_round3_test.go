//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	sightWindowRepo  = "acme/hidden"
	sightUUIDSession = "01a0e090-4848-7473-acc5-0000000d15ea"
)

func (p sightPlanter) plantRound3(hub apitest.ProjectFixture) {
	p.t.Helper()
	p.plantExternalLinks(hub)
	reasoned := p.plantReasoned()
	p.plantLenses(hub, reasoned)
	p.plantQuestions(reasoned)
	p.plantStreamHistory()
	p.plantGuest()
	p.plantAdmission(hub)
	p.plantPod()
	p.plantDeploy()
	p.plantWindow()
	for _, kind := range []string{"", "issue", "ask", "decision_block"} {
		query := url.Values{"project": {apitest.SightHidden}}
		if kind != "" {
			query.Set("source_kind", kind)
		}
		p.call("GET /api/v1/related-checks", "/api/v1/related-checks", query)
		p.call("GET /api/v2/related-check-stats", "/api/v2/related-check-stats", query)
	}
	apitest.OpenCIPass(p.t, p.tour.Database, uuid.NewString(), time.Minute)
}

func (p sightPlanter) call(name, path string, query url.Values) {
	var sent []string
	for _, values := range query {
		sent = append(sent, values...)
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{Target: target, Sent: sent})
}

func (p sightPlanter) plantExternalLinks(hub apitest.ProjectFixture) {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) < 4 {
		p.t.Errorf("seed GitHub links: HIDDEN holds %d planted issues, want 4", len(planted))
		return
	}
	for link, issue := range map[string]string{
		"issues/41": planted[0], "issues/42": planted[1], "pull/42": planted[2], "issues/43": hub.Issue, "pull/43": planted[3],
	} {
		p.exec("the GitHub link "+link, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			issue, "https://github.com/"+sightWindowRepo+"/"+link)
	}
	for _, number := range []string{"41", "42", "43"} {
		p.call("GET /api/v1/issues/resolve", "/api/v1/issues/resolve", url.Values{"ref": {sightWindowRepo + "#" + number}})
	}
}

type sightReasoned struct {
	issue, spec, verification string
	document                  string
}

func (p sightPlanter) plantReasoned() sightReasoned {
	p.t.Helper()
	issue := p.inHidden("planted50reasoned", "a hidden issue with a requirement, a question block and checks", map[string]any{
		"spec": "An opening.\n\n:::requirement{#planted51requirement}\nA rule." + p.f.Plant("planted51rule", "the text of a requirement", "a HIDDEN spec") +
			"\n:::\n\n:::ask{#planted53question urgency=\"med\" multiple=\"false\"}\nWhich one?" + p.f.Plant("planted53asking", "the text of a question block", "a HIDDEN spec") + "\n:::\n",
	})
	if issue.Key == "" {
		return sightReasoned{}
	}
	p.f.Plant("planted51requirement", "the block id of a requirement", issue.Key+"/spec")
	p.f.Plant("planted53question", "the block id of a question block", issue.Key+"/spec")
	testserver.AwaitSettled(p.t, p.tour.Database, issue.Document)
	reasoned := sightReasoned{issue: issue.Key, spec: "dispatch://" + issue.Key + "/spec", document: issue.Document}
	requirement, question := refs.BlockRef(reasoned.spec, "planted51requirement"), refs.BlockRef(reasoned.spec, "planted53question")
	for name, content := range map[string]string{
		"verification.md": apitest.CheckServing("planted51check", requirement) +
			"\n:::callout{#planted51callout kind=\"note\" title=\"\"}\n[The rule](" + requirement + ") and [the question](" + question + ").\n:::\n",
		"plan.md": apitest.PlanTaskServing("planted51task", requirement),
	} {
		written, wrote := p.wrote(name+" of "+issue.Key, p.as("alice", http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": name, "content": content}), http.StatusCreated)
		if !wrote {
			continue
		}
		testserver.AwaitSettled(p.t, p.tour.Database, written.Artifact.ID)
		document := "dispatch://" + issue.Key + "/artifact/" + written.Artifact.Slug
		if name == "verification.md" {
			reasoned.verification = document
		}
		p.ask("/block-links", url.Values{"from": {document}, "to": {reasoned.spec}})
	}
	p.f.Plant("planted51check", "the block id of a check that serves the requirement", issue.Key+", verification.md")
	p.f.Plant("planted51callout", "the block id of a note that cites the requirement and the question", issue.Key+", verification.md")
	p.f.Plant("planted51task", "the block id of a plan task that serves the requirement", issue.Key+", plan.md")
	return reasoned
}

func (p sightPlanter) plantLenses(hub apitest.ProjectFixture, reasoned sightReasoned) {
	p.t.Helper()
	if reasoned.issue == "" {
		return
	}
	on := "/api/v1/issues/" + reasoned.issue
	first, wrote := p.wrote("a lens in HIDDEN", p.as("alice", http.MethodPost, on+"/lenses", map[string]any{
		"on": reasoned.spec, "kind": graphstore.LensKindPreMortem,
		"verdict":  "It holds." + p.f.Plant("planted52verdict", "the verdict of a lens", reasoned.issue),
		"findings": []string{"It takes an hour." + p.f.Plant("planted52finding", "a finding of that lens", reasoned.issue)},
	}), http.StatusCreated, "planted52verdict", "planted52finding")
	if !wrote {
		return
	}
	risk := map[string]any{
		"lens": first.Address, "heading": "It locks." + p.f.Plant("planted52riskheading", "the heading of a risk of that lens", reasoned.issue),
		"early_warning": "Writes queue." + p.f.Plant("planted52riskwarning", "the early warning of that risk", reasoned.issue),
		"prevention":    "Build it first." + p.f.Plant("planted52riskprevention", "the prevention of that risk", reasoned.issue),
	}
	if reasoned.verification != "" {
		risk["prevented_by"] = refs.BlockRef(reasoned.verification, "planted51check")
	}
	p.wrote("a risk of that lens", p.as("alice", http.MethodPost, on+"/risks", risk), http.StatusCreated,
		"planted52riskheading", "planted52riskwarning", "planted52riskprevention")
	second, _ := p.wrote("a lens that the first one led to", p.as("alice", http.MethodPost, on+"/lenses", map[string]any{
		"on": reasoned.spec, "kind": "trade-off", "triggered_by": first.Address,
		"verdict": "It fits." + p.f.Plant("planted52chained", "the verdict of a lens that the first one led to", reasoned.issue),
	}), http.StatusCreated, "planted52chained")
	for _, address := range []string{first.Address, second.Address} {
		if address != "" {
			p.ask("/lenses", url.Values{"chain": {address}})
			p.ask("/lenses", url.Values{"on": {address}})
		}
	}
	p.ask("/lenses", url.Values{"on": {reasoned.spec}})
	if crossed := p.as("alice", http.MethodPost, "/api/v1/issues/"+hub.Issue+"/lenses", map[string]any{
		"on": "dispatch://" + hub.Issue + "/spec", "kind": "botec", "triggered_by": first.Address, "verdict": "A visible verdict.",
	}); crossed.Code < http.StatusBadRequest || crossed.Code >= http.StatusInternalServerError {
		p.t.Errorf("a visible lens that a hidden one led to answered %d %.300s, want the API's refusal: a lens and its trigger stand under one issue", crossed.Code, crossed.Body.String())
	}
}

func (p sightPlanter) plantQuestions(reasoned sightReasoned) {
	p.t.Helper()
	asking, wrote := p.wrote("a hidden document with a question block", p.as("alice", http.MethodPost, "/api/v1/projects/"+apitest.SightHidden+"/artifacts", map[string]any{
		"name": "asking.md", "content": "# Asking\n\n:::ask{#planted53docquestion urgency=\"med\" multiple=\"false\"}\nWhich other one?\n:::\n",
	}), http.StatusCreated)
	const pattern = "/references/questions"
	source := func(kind, id string) {
		if id != "" {
			p.call("GET /api/v1"+pattern, "/api/v1"+pattern, url.Values{"kind": {kind}, "id": {id}})
		}
	}
	if wrote {
		p.f.Plant("planted53docquestion", "the block id of a question block of a project document", "HIDDEN's asking.md")
		testserver.AwaitSettled(p.t, p.tour.Database, asking.Artifact.ID)
		on := "/api/v1/artifacts/" + asking.Artifact.ID
		ask, _ := p.wrote("a question on that document", p.as("alice", http.MethodPost, on+"/asks",
			map[string]any{"question": "What of #planted53docquestion?"}), http.StatusCreated)
		comment, _ := p.wrote("a comment on that document", p.as("alice", http.MethodPost, on+"/comments",
			map[string]any{"body": "See #planted53docquestion."}), http.StatusCreated)
		source("artifact", asking.Artifact.ID)
		source("ask", ask.ID)
		source("comment", comment.ID)
	}
	if reasoned.issue == "" {
		return
	}
	message, _ := p.wrote("a message on the issue with a question block", p.as("alice", http.MethodPost, "/api/v1/issues/"+reasoned.issue+"/messages",
		map[string]any{"body": "See #planted53question."}), http.StatusCreated)
	comment, _ := p.wrote("a comment on the issue with a question block", p.as("alice", http.MethodPost, "/api/v1/issues/"+reasoned.issue+"/comments",
		map[string]any{"body": "See #planted53question."}), http.StatusCreated)
	source("artifact", reasoned.document)
	source("message", message.ID)
	source("comment", comment.ID)
}

func (p sightPlanter) plantStreamHistory() {
	p.t.Helper()
	if !p.exec("a hidden session whose id is a uuid", `insert into session_projects (session_id, project_key) values ($1, $2)`, sightUUIDSession, apitest.SightHidden) {
		return
	}
	if err := access.TieSession(p.t.Context(), p.f.Rig.Database.Pool, sightUUIDSession, apitest.SightControl); err != nil {
		p.t.Errorf("seed the member as the proven person of the hidden session: %v", err)
		return
	}
	p.f.Plant("planted54history", "a line of the open conversation of a hidden session with a uuid", "the agent stream's history page of "+sightUUIDSession)
	p.tour.AgentStream.SetHistory(sightUUIDSession, "probe", agentstream.Frame(
		`{"v":1,"kind":"history","session_id":"`+sightUUIDSession+`","frames":[{"v":1,"kind":"message","text":"Hidden words planted54history"}]}`))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := "GET " + version + "/agents/{session_id}/stream/history"
		p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{
			Target: version + "/agents/" + sightUUIDSession + "/stream/history?before=probe", Sent: []string{sightUUIDSession}, Held: sightUUIDSession})
	}
	p.keep("session", sightUUIDSession)
}

func (p sightPlanter) plantGuest() {
	p.t.Helper()
	const email = "planted55guest@example.com"
	testserver.SeedMember(p.t, p.tour.Database, p.f.Rig.Deps, email, "restricted", apitest.SightHidden)
	p.f.Plant("planted55guest", "the address of a limited member whose one project is HIDDEN", "people")
	if p.exec("the guest's name", `update people set name = $2 where email = $1`, email, "Hidden words planted55name") {
		p.f.Plant("planted55name", "the name of that member", "people")
	}
}

func (p sightPlanter) plantAdmission(hub apitest.ProjectFixture) {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) < 3 {
		p.t.Errorf("seed an admission block: HIDDEN holds %d planted issues, want 3", len(planted))
		return
	}
	apitest.NameLegionDaemon(p.t, p.tour.Handler, apitest.SightSeen, sightHiddenDaemon(p.t))
	now := time.Now().UTC()
	apitest.SeedLegionObservation(p.t, p.tour.Database, apitest.SightHidden, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(
		`{"cap":2,"active":[%q],"waiting":[%q],"trees":[%q],"blocked":[{"issue":%q,"blockedBy":[%q]}],"held":[{"issue":%q,"reason":%q}]}`,
		planted[0], planted[1], planted[0], planted[1], planted[0], planted[2],
		"Not yet."+p.f.Plant("planted56held", "why HIDDEN's Legion daemon holds an issue", "HIDDEN's admission block")), now)
	apitest.SeedLegionObservation(p.t, p.tour.Database, apitest.SightSeen, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(
		`{"cap":2,"active":[%q],"waiting":[],"trees":[%q],"blocked":[{"issue":%q,"blockedBy":[%q]}]}`,
		p.f.Seen.Issue, planted[0], hub.Issue, planted[0]), now)
}

func (p sightPlanter) plantPod() {
	p.t.Helper()
	pods, held := api.ServerDepsForTest(p.tour.Served).PodView.(*apitest.FakePodReader)
	if !held {
		p.t.Errorf("seed the hidden agent's pod: the tour's pod view is %T, want the fake one", api.ServerDepsForTest(p.tour.Served).PodView)
		return
	}
	pods.BindingsField = map[string]podview.Binding{p.f.HiddenSession: {Pod: "planted57pod", Owner: "alice"}}
	p.f.Plant("planted57pod", "the name of the pod the hidden agent runs in", "the pod view")
	p.ask("/agents/pods", url.Values{"id": {p.f.HiddenSession}})
}

func (p sightPlanter) plantDeploy() {
	p.t.Helper()
	if p.exec("a deploy of HIDDEN's repository", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		values ($1, 'planted58program', $2, now(), 'route', 'https://deploys.example/planted58url', '{"kind":"user","id":"alice"}')`, sightWindowRepo, apitest.HeadCommit) {
		p.f.Plant("planted58program", "the program of a deploy of "+sightWindowRepo+", the repository of HIDDEN-1's pull request", "deploys")
		p.f.Plant("planted58url", "the address of that deploy", "deploys")
	}
}

func (p sightPlanter) plantWindow() {
	p.t.Helper()
	if p.exec("a merge window decision on HIDDEN's pull request", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
		values ($1, 17, 'planted59head', 'issue_link', 'dispatch', 'planted59source', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z',
			'held', true, '[{"number": 18, "head": "planted59holder"}]', 'MERGEABLE')`, sightWindowRepo) {
		p.f.Plant("planted59head", "the head of HIDDEN-1's pull request in a merge window decision", "merge_window_events")
		p.f.Plant("planted59source", "the event that the decision answers", "merge_window_events")
		p.f.Plant("planted59holder", "the head of the pull request that holds it", "merge_window_events")
	}
	p.call("GET /api/v2/merge-window/decisions", "/api/v2/merge-window/decisions", url.Values{"repo": {sightWindowRepo}, "day": {"2026-12-07"}})
	p.exec("the merge queue of HIDDEN's repository", `insert into merge_window_queues (repo, read_at, entries) values ($1, now(), $2::jsonb)`, sightWindowRepo,
		`[{"number":17,"position":1,"head":"planted60head","group":"planted60group","state":"AWAITING_CHECKS"}]`)
	p.call("GET /api/v1/merge-window/repos/{owner}/{name}/tail", "/api/v1/merge-window/repos/"+sightWindowRepo+"/tail", nil)
}

func openSightWindow(tour *testserver.RouteTour) {
	api.ServerDepsForTest(tour.Served).MergeWindowRepos = []string{sightWindowRepo}
}

var sightAsOfPrinted sync.Once

func printSightAsOf(routes []core.ApiRouteForTest) {
	sightAsOfPrinted.Do(func() {
		var served []string
		for _, route := range routes {
			if route.Method == http.MethodGet && slices.Contains(testserver.SightQueryKeys(route), "as_of") {
				served = append(served, route.Pattern)
			}
		}
		fmt.Printf("AS_OF %d GET rows take as_of, each asked at a moment while HIDDEN was public and at one after: %s\n", len(served), strings.Join(served, " "))
	})
}

var sightTimes = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

func (s *sightSightings) hear(who string, serve func(apitest.SightCall) *httptest.ResponseRecorder, f *testserver.SightFixture,
	route core.ApiRouteForTest, call apitest.SightCall, response *httptest.ResponseRecorder,
) {
	short := func(body string) string {
		return fmt.Sprintf("%.200s", strings.TrimSpace(strings.ReplaceAll(body, "\n", " ")))
	}
	if response.Code == http.StatusOK || s.outsider == "" {
		s.outsider = fmt.Sprintf("%s: %d %s", call.Target, response.Code, short(response.Body.String()))
	}
	nobodys := f.NobodysCall(call)
	if nobodys.Target == call.Target || s.told >= 3 {
		return
	}
	other := serve(nobodys)
	bare := func(body string) string { return sightTimes.ReplaceAllString(f.NobodysText(body), "<time>") }
	if response.Code == other.Code && bare(response.Body.String()) == bare(other.Body.String()) {
		return
	}
	s.told++
	fmt.Printf("TELLS %s %s %s | %s | %d %s | at a row nobody holds: %d %s\n", who, route.Method, route.Pattern, call.Target,
		response.Code, short(response.Body.String()), other.Code, short(other.Body.String()))
}
