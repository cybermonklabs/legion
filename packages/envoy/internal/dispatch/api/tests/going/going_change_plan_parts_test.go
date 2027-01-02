//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

const (
	rosterCount  = question.ListedRows + 100
	rosterHolder = "ses-3050"
	rosterWanted = "ses-0100"
	rosterTwin   = "ses-0400"
)

func rosterTitle(n int) string {
	switch n {
	case 100:
		return "Ferry planner of DEMO-18"
	case 400:
		return "Ferry planner of DEMO-81"
	}
	return "Harbour crew " + strconv.Itoa(n)
}

func rosterPage(path string, query url.Values) (json.RawMessage, bool) {
	switch path {
	case "/api/v2/issues/DEMO-18":
		return json.RawMessage(`{"key":"DEMO-18","claim":{"actor":{"kind":"session","id":"` + rosterHolder + `"},"at":"2027-01-01T00:00:00Z"}}`), true
	case rosterRead:
	default:
		return nil, false
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil {
		limit = 50
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	var rows []string
	for n := range rosterCount {
		id := fmt.Sprintf("ses-%04d", n)
		if query.Has("after") && id <= query.Get("after") {
			continue
		}
		rows = append(rows, fmt.Sprintf(`{"session_id":%q,"title":%q,"state":"live"}`, id, rosterTitle(n)))
	}
	rows = rows[min(offset, len(rows)):]
	rows = rows[:min(limit, len(rows))]
	return json.RawMessage(`{"items":[` + strings.Join(rows, ",") + `],"total":` + strconv.Itoa(rosterCount) + `}`), true
}

func TestALongRosterIsAskedInOneDecisionWithTheOptionsThatEachPartKeeps(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	request := changeplan.Request{Words: "ask the ferry planner of DEMO-18 to rerun the page-break checks once DEMO-14 lands",
		Page: going.Page{Issue: "DEMO-18", Project: "DEMO", Path: "/issues/DEMO-18"}}
	var (
		guard sync.Mutex
		asked []agentloop.Question
	)
	decide := func(questions map[string]agentloop.Question) map[string]agentloop.Decision {
		found := map[string]agentloop.Decision{}
		for id, question := range questions {
			switch {
			case id == "path:key":
				found[id] = agentloop.Decision{Type: "choice", Choice: "DEMO-18", Confidence: 1}
			case strings.HasPrefix(id, "value:target"):
				guard.Lock()
				asked = append(asked, question)
				guard.Unlock()
				found[id] = agentloop.Decision{Type: "choice", Choice: rosterWanted, Confidence: 0.6, Probabilities: map[string]float64{rosterWanted: 0.6, "none": 0.4}}
			}
		}
		return found
	}
	got := changeplan.FilledThroughForTest(t, catalogue, operation, request, rosterPage, decide, nil, rerunWritten)
	want := `POST DEMO-18/messages {"body":"Please rerun the page-break checks once DEMO-14 lands.","delivery":"steer","target":"session:` + rosterWanted + `"}`
	if !slices.Equal(got, []string{want}) {
		t.Errorf("plan = %s, want %s", got, want)
	}
	guard.Lock()
	defer guard.Unlock()
	if len(asked) != 1 {
		t.Fatalf("the roster was asked in %d decisions, want one", len(asked))
	}
	var options map[string]string
	if err := json.Unmarshal(asked[0].Criteria, &options); err != nil {
		t.Fatal(err)
	}
	if len(options) < question.ListedRows {
		t.Errorf("the choice offers %d options, want each of the %d sessions read", len(options), question.ListedRows)
	}
	if asked[0].None != "none" {
		t.Errorf("the choice names %q as its None, want none", asked[0].None)
	}
	for _, id := range []string{"none", rosterHolder} {
		if !slices.Contains(asked[0].Kept, id) || options[id] == "" {
			t.Errorf("the choice does not keep %s in each part: kept %v", id, asked[0].Kept)
		}
	}
	if !strings.Contains(options[rosterHolder], "which holds the claim of DEMO-18") {
		t.Errorf("the choice offers the holder as %q, want it marked as the holder of DEMO-18's claim", options[rosterHolder])
	}
}

func TestALongRosterThatTheWordsNameNoSessionOfIsAskedOnceAndThePlanAsksWhichOne(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	request := changeplan.Request{Words: "ask the night shift on DEMO-18 to rerun the page-break checks once DEMO-14 lands",
		Page: going.Page{Issue: "DEMO-18", Project: "DEMO", Path: "/issues/DEMO-18"}}
	var (
		guard     sync.Mutex
		decisions [][]string
	)
	decide := func(questions map[string]agentloop.Question) map[string]agentloop.Decision {
		found := map[string]agentloop.Decision{}
		guard.Lock()
		defer guard.Unlock()
		decisions = append(decisions, slices.Sorted(maps.Keys(questions)))
		for id := range questions {
			switch {
			case id == "path:key":
				found[id] = agentloop.Decision{Type: "choice", Choice: "DEMO-18", Confidence: 1}
			case id == "value:target":
				found[id] = agentloop.Decision{Type: "choice", Choice: "none", Confidence: 0.9, Probabilities: map[string]float64{"none": 0.9}}
			}
		}
		return found
	}
	got := changeplan.FilledThroughForTest(t, catalogue, operation, request, rosterPage, decide, nil, rerunWritten)
	wantAsk := "I read the first " + strconv.Itoa(question.ListedRows) + ", and there are more."
	if len(got) != 1 || strings.HasPrefix(got[0], "POST ") || !strings.Contains(got[0], wantAsk) {
		t.Errorf("plan = %s, want a question which session, which says %q", got, wantAsk)
	}
	guard.Lock()
	defer guard.Unlock()
	roster := 0
	for _, ids := range decisions {
		if slices.Contains(ids, "value:target") {
			roster++
		}
		if slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, "names:") }) {
			t.Errorf("a decision asks whether the words name a session, a call of its own before the roster: %v", ids)
		}
	}
	if roster != 1 {
		t.Errorf("the roster was asked in %d decisions, want one", roster)
	}
}

func TestTheRosterOfASessionThatTheWriteNeedsIsAskedInTheDecisionOfItsIssue(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	operation, held := catalogue.Named(issueMessage)
	if !held {
		t.Fatalf("the catalogue holds no %s", issueMessage)
	}
	request := changeplan.Request{Words: "ask the ferry planner of DEMO-18 to rerun the page-break checks once it lands",
		Page: going.Page{Issue: "DEMO-18", Project: "DEMO", Path: "/issues/DEMO-18"}}
	var (
		guard     sync.Mutex
		decisions [][]string
	)
	decide := func(questions map[string]agentloop.Question) map[string]agentloop.Decision {
		found := map[string]agentloop.Decision{}
		guard.Lock()
		defer guard.Unlock()
		decisions = append(decisions, slices.Sorted(maps.Keys(questions)))
		for id := range questions {
			switch id {
			case "path:key":
				found[id] = agentloop.Decision{Type: "choice", Choice: "DEMO-18", Confidence: 1}
			case "value:target":
				found[id] = agentloop.Decision{Type: "choice", Choice: rosterWanted, Confidence: 0.95, Probabilities: map[string]float64{rosterWanted: 0.95}}
			}
		}
		return found
	}
	got := changeplan.FilledThroughForTest(t, catalogue, operation, request, rosterPage, decide, nil, rerunWritten)
	if len(got) != 1 || !strings.Contains(got[0], `"target":"session:`+rosterWanted+`"`) {
		t.Errorf("plan = %s, want a message to session:%s", got, rosterWanted)
	}
	guard.Lock()
	defer guard.Unlock()
	asked := map[string]bool{}
	together := false
	for _, ids := range decisions {
		for _, id := range ids {
			asked[id] = true
		}
		together = together || slices.Contains(ids, "path:key") && slices.Contains(ids, "value:target")
	}
	if !together {
		t.Errorf("the roster is asked in a decision after the one that asks the issue, a call more: %v", decisions)
	}
	want := []string{"path:key", "several:value:target", "touch:actor", "touch:delivery", "touch:in_reply_to", "touch:in_reply_to_block", "touch:occurrence",
		"touch:quote", "touch:urgency", "value:delivery", "value:target", "value:urgency"}
	if got := slices.Sorted(maps.Keys(asked)); !slices.Equal(got, want) {
		t.Errorf("the decisions ask %v, want %v, the questions asked when the roster had a decision of its own", got, want)
	}
}
