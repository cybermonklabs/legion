package changeplan_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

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
	request := changeplan.Request{Words: "ask the tester on DEMO-18 to rerun the page-break checks once DEMO-14 lands", Issue: "DEMO-18", Project: "DEMO", Path: "/issues/DEMO-18"}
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
