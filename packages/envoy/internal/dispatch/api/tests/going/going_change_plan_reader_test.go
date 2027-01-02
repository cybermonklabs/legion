//go:build testhooks

package going_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

const (
	issueMessage = "POST /api/v2/issues/{key}/messages"
	rosterRead   = "/api/v2/agents"
	rerunWritten = `{"body":"Please rerun the page-break checks once DEMO-14 lands."}`
)

func TestAMessageOnAnIssueNamesTheSessionThatReadsItOrAsksWho(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	request := changeplan.Request{Words: "ask the tester on DEMO-18 to rerun the page-break checks once DEMO-14 lands", Page: going.Page{Issue: "DEMO-18", Project: "DEMO", Path: "/issues/DEMO-18"}}
	roster := `{"items":[{"session_id":"session-tester-01","title":"Tester of DEMO-18","roles":["tester"]},` +
		`{"session_id":"session-architect-01","title":"Architect of DEMO-3","roles":["architect"]}],"total":2}`
	tester := map[string]string{"path:key": "DEMO-18", "value:target": "session-tester-01"}
	want := `POST DEMO-18/messages {"body":"Please rerun the page-break checks once DEMO-14 lands.","delivery":"steer","target":"session:session-tester-01"}`
	got := changeplan.FilledForTest(t, catalogue, operation, request, map[string]string{rosterRead: roster}, tester, nil, rerunWritten)
	if !slices.Equal(got, []string{want}) {
		t.Errorf("the words name the tester of DEMO-18 and no way to deliver: plan = %s, want %s", got, want)
	}
	aside := maps.Clone(tester)
	aside["value:delivery"] = "btw"
	request.Words = "by the way, ask the tester on DEMO-18 whether the page-break checks rerun once DEMO-14 lands"
	want = `POST DEMO-18/messages {"body":"Please rerun the page-break checks once DEMO-14 lands.","delivery":"btw","target":"session:session-tester-01"}`
	got = changeplan.FilledForTest(t, catalogue, operation, request, map[string]string{rosterRead: roster}, aside, map[string]bool{"touch:delivery": true}, rerunWritten)
	if !slices.Equal(got, []string{want}) {
		t.Errorf("the words ask the tester by the way: plan = %s, want %s", got, want)
	}
	for name, reads := range map[string]map[string]string{
		"no session to read":     {rosterRead: `{"items":[],"total":0}`},
		"no session fits a word": {rosterRead: roster},
	} {
		got := changeplan.FilledForTest(t, catalogue, operation, request, reads, map[string]string{"path:key": "DEMO-18"}, nil, rerunWritten)
		if len(got) != 1 || strings.HasPrefix(got[0], "POST ") || !strings.Contains(got[0], "?") {
			t.Errorf("%s: plan = %s, want a question who reads the message and no row", name, got)
		}
	}
}

func TestTheSessionThatHoldsTheClaimOfTheMessagesIssueIsOfferedAsItsHolder(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	roster := `{"items":[{"session_id":"session-impl-02","title":"Implementer of OPS-4"},{"session_id":"session-oncall-01","title":"On-call agent of OPS"}],"total":2}`
	claimed := `{"key":"OPS-4","claim":{"actor":{"kind":"session","id":"session-impl-02"},"at":"2027-01-01T00:00:00Z"}}`
	onPage := changeplan.Request{Words: `tell the agent on this: "are you stuck on the bucket list?"`, Page: going.Page{Issue: "OPS-4", Project: "OPS", Path: "/issues/OPS-4"}}
	named := changeplan.Request{Words: `tell the agent on OPS-4: "are you stuck on the bucket list?"`, Page: going.Page{Project: "OPS", Path: "/projects/OPS"}}
	for name, tc := range map[string]struct {
		request changeplan.Request
		issue   string
		want    string
	}{
		"the holder of the page's issue":             {onPage, claimed, "session-impl-02: Implementer of OPS-4, which holds the claim of OPS-4, the issue on this page"},
		"the holder of the issue the words name":     {named, claimed, "session-impl-02: Implementer of OPS-4, which holds the claim of OPS-4"},
		"a claim the asker cannot see says nothing":  {onPage, `{"key":"OPS-4","claim":null}`, "session-impl-02: Implementer of OPS-4"},
		"a claim that no session holds says nothing": {onPage, `{"key":"OPS-4","claim":{"actor":{"kind":"person","id":"dana@example.com"}}}`, "session-impl-02: Implementer of OPS-4"},
	} {
		reads := map[string]string{rosterRead: roster, "/api/v2/issues/OPS-4": tc.issue}
		criteria := changeplan.CriteriaForTest(t, catalogue, operation, tc.request, reads, map[string]string{"path:key": "OPS-4"}, `{"body":"Are you stuck on the bucket list?"}`)
		var options map[string]string
		if err := json.Unmarshal([]byte(criteria["value:target"]), &options); err != nil {
			t.Fatalf("%s: the target's options %q: %v", name, criteria["value:target"], err)
		}
		if options["session-impl-02"] != tc.want || options["session-oncall-01"] != "session-oncall-01: On-call agent of OPS" {
			t.Errorf("%s: the target's options are %q; want session-impl-02 as %q", name, options, tc.want)
		}
		if !strings.Contains(options["none"], "nor as the one who works on the issue that `request` or `page` names") {
			t.Errorf("%s: none reads %q; want it to exclude the one who works on the issue named", name, options["none"])
		}
	}
}

func TestAMessageThatTheWordsSendToSeveralSessionsAsksWhichOne(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	roster := `{"items":[{"session_id":"session-impl-02","title":"Implementer of OPS-4"},{"session_id":"session-reviewer-01","title":"Reviewer of OPS-4"}],"total":2}`
	claimed := `{"key":"OPS-4","claim":{"actor":{"kind":"session","id":"session-impl-02"},"at":"2027-01-01T00:00:00Z"}}`
	reads := map[string]string{rosterRead: roster, "/api/v2/issues/OPS-4": claimed}
	request := changeplan.Request{Words: `tell the agents on this: "are you stuck on the bucket list?"`, Page: going.Page{Issue: "OPS-4", Project: "OPS", Path: "/issues/OPS-4"}}
	written := `{"body":"Are you stuck on the bucket list?"}`
	for name, tc := range map[string]struct {
		many string
		want string
	}{
		"several sessions": {"several", "It goes to one agent session: ask once for each."},
		"one of them":      {"one", `POST OPS-4/messages {"body":"Are you stuck on the bucket list?","delivery":"steer","target":"session:session-impl-02"}`},
	} {
		choices := map[string]string{"path:key": "OPS-4", "value:target": "session-impl-02", "several:value:target": tc.many}
		got := changeplan.FilledForTest(t, catalogue, operation, request, reads, choices, nil, written)
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: plan = %s, want %s", name, got, tc.want)
		}
	}
}

func TestTheOnlyRecordIsNotTakenWhenTheWordsMeanAnother(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	const (
		deleteComment  = "DELETE /api/v2/comments/{id}"
		resolveComment = "PUT /api/v2/comments/{id}/state state=resolved"
		withdrawAsk    = "PUT /api/v2/asks/{id}/state state=retracted"
		resolveAsk     = "PUT /api/v2/asks/{id}/state state=resolved"
	)
	reads := map[string]string{
		"/api/v2/issues/DEMO-9/comments": `{"items":[{"id":"c1","author":"ben@example.com","created_at":"2026-12-30T10:02:00Z",` +
			`"body":"The spec is ready for review. I moved the limits into their own section."}],"total":1}`,
		"/api/v2/issues/DEMO-9/asks": `{"items":[{"id":"a1","question":"May we drop the legacy export in the next release?","state":"open"}],"total":1}`,
	}
	for _, tc := range []struct {
		words         string
		chosen        map[string]float64
		fits          float64
		named         bool
		deletesTheOne bool
		operation     string
	}{
		{"remove the comment about the login timeout", map[string]float64{"unnamed": 0.64, "none": 0.35, "c1": 0.01}, 0.10, true, false, ""},
		{"delete ana's comment", map[string]float64{"none": 0.56, "unnamed": 0.40, "c1": 0.04}, 0.06, true, false, ""},
		{"delete the reviewer's comment", map[string]float64{"none": 0.79, "c1": 0.21}, 0.62, true, false, ""},
		{"delete the reviewer's comment", map[string]float64{"c1": 0.90, "none": 0.10}, 0.62, true, false, ""},
		{"delete the comment that ana wrote", map[string]float64{"none": 0.70, "c1": 0.30}, 0.03, true, false, ""},
		{"delete the comment", map[string]float64{"none": 0.87, "c1": 0.13}, 0.10, false, true, ""},
		{"delete it", map[string]float64{"none": 0.87, "c1": 0.13}, 0.20, false, true, ""},
		{"delete ben's comment", map[string]float64{"none": 0.89, "c1": 0.11}, 0.77, true, true, ""},
		{"delete the comment saying the spec is ready", map[string]float64{"c1": 0.96, "none": 0.04}, 0.89, true, true, ""},
		{"delete the comment, the one about the login timeout", map[string]float64{"none": 0.90, "c1": 0.10}, 0.10, true, false, ""},
		{"delete the comment - the one ana wrote", map[string]float64{"none": 0.90, "c1": 0.10}, 0.05, true, false, ""},
		{"delete the comment: the one about the budget", map[string]float64{"none": 0.90, "c1": 0.10}, 0.08, true, false, ""},
		{"tell the planner we ship Friday, and delete the comment, the one about the login timeout", map[string]float64{"none": 0.90, "c1": 0.10}, 0.10, true, false, ""},
		{"add that we ship Friday to the plan, and delete the comment: the one about the login timeout", map[string]float64{"none": 0.90, "c1": 0.10}, 0.10, true, false, ""},
		{"tell the planner we ship Friday, and delete the comment", map[string]float64{"none": 0.87, "c1": 0.13}, 0.10, false, true, ""},
		{"tell the planner we ship Friday, and withdraw the ask, the one about the launch date", map[string]float64{"none": 0.90, "a1": 0.10}, 0.10, true, false, withdrawAsk},
		{"tell the planner we ship Friday, and resolve the comment, the one about the login timeout", map[string]float64{"none": 0.90, "c1": 0.10}, 0.10, true, false, resolveComment},
		{"tell the planner we ship Friday, and resolve the ask, the one about the launch date", map[string]float64{"none": 0.90, "a1": 0.10}, 0.10, true, false, resolveAsk},
	} {
		name := cmp.Or(tc.operation, deleteComment)
		operation, held := catalogue.Named(name)
		if !held {
			t.Fatalf("the catalogue holds no %s", name)
		}
		request := changeplan.Request{Words: tc.words, Page: going.Page{Issue: "DEMO-9", Project: "DEMO", Path: "/issues/DEMO-9"}}
		got, asked := changeplan.FilledAnsweredForTest(t, catalogue, operation, request, reads, map[string]map[string]float64{"path:id": tc.chosen},
			map[string]float64{"fits:path:id": tc.fits})
		switch {
		case tc.deletesTheOne && !slices.Equal(got, []string{"DELETE comments/c1"}):
			t.Errorf("%q: plan = %s, want the only comment, DELETE comments/c1", tc.words, got)
		case !tc.deletesTheOne && (len(got) != 1 || strings.HasPrefix(got[0], operation.Method) || !strings.Contains(got[0], "?")):
			t.Errorf("%q describes another record than the only one: plan = %s, want a question and no %s row", tc.words, got, name)
		}
		if fits := slices.Contains(asked, "fits:path:id"); fits != tc.named {
			t.Errorf("%q: asked the fits question %v, want it only where the words name something of the record", tc.words, fits)
		}
	}
}
