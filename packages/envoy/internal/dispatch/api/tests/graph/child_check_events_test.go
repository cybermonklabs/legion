//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func decodeLogged(t *testing.T, body string) loggedEvents {
	t.Helper()
	var logged loggedEvents
	if err := json.Unmarshal([]byte(body), &logged); err != nil {
		t.Fatalf("decode the events %s: %v", apitest.CutBody(body), err)
	}
	return logged
}

func (r nodeOperationsRig) eventsBody(issue, login string, changes int) string {
	r.t.Helper()
	path := "/api/v2/issues/" + issue + "/events?limit=100"
	what := "GET " + path + " as " + login
	return apitest.AwaitHorizonRead(r.t, r.database, what, func() string {
		return apitest.WantStatus(r.t, what, apitest.DispatchRequest(r.t, r.handler, http.MethodGet, path, nil, login), http.StatusOK).Body.String()
	}, func(body string) bool {
		held := 0
		for _, event := range decodeLogged(r.t, body).Items {
			if event.Type == model.NodeChangedEventType {
				held++
			}
		}
		return held == changes
	}, apitest.CutBody)
}

func servedInEvents(t *testing.T, body string) map[string]*[]string {
	t.Helper()
	served := map[string]*[]string{}
	for _, event := range decodeLogged(t, body).Items {
		if event.Type != model.NodeChangedEventType {
			continue
		}
		var payload struct {
			Nodes []struct {
				Address string    `json:"address"`
				Serves  *[]string `json:"serves"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode a node.changed payload %s: %v", event.Payload, err)
		}
		for _, node := range payload.Nodes {
			served[node.Address] = node.Serves
		}
	}
	return served
}

func servesOf(served map[string]*[]string, address string) []string {
	if serves := served[address]; serves != nil {
		return *serves
	}
	return nil
}

// A node.changed of a check of an issue below names in serves only the requirements of its own
// issue that the check serves, in the store and in each reader's list of the issue's events, and
// no requirement of an issue above, whose project a reader of the issue below may not read: a
// check that serves only such a requirement serves [] in the event. The list cuts from each
// reader's read an address that reader may not see in an event another build stored with it, and
// keeps in stored order each one the reader sees.
// If this test fails because it is brittle, delete it.
func TestAnEventOfACheckBelowNamesOnlyTheRequirementsOfItsOwnIssueItServes(t *testing.T) {
	t.Parallel()
	rig := newChildServesRig(t)
	above := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n")
	private := rig.requirementIn(above.Key, "The other project keeps its own statements.")
	child := rig.newIssue("an issue under one of another project", map[string]string{
		"project": "TREE", "title": "A tree under another project's", "spec": "Its spec.\n", "parent": above.Key})
	again := rig.newIssue("another issue under one of another project", map[string]string{
		"project": "TREE", "title": "Nightly backup rotation schedule", "spec": "Its spec.\n", "parent": above.Key})
	apitest.SeedExec(t, rig.database, "make the other project alice's own",
		`update projects set owner = 'alice', visibility = 'private' where key = 'ELSE'`)
	own := rig.requirementIn(child, "The child's **own** statement.")
	source := rig.sourceIn(child)
	both := rig.checkMade("a check of the issue below serving the requirement above and one of its own", child, "alice",
		"It runs.", source, private, own)
	aboveOnly := rig.checkMade("a check of the issue below serving the requirement above alone", child, "alice",
		"It runs above.", source, private)
	hidden := addressedNode(private).ID

	for _, event := range nodeChangedEvents(t, rig.database, child) {
		if strings.Contains(event.raw, hidden) {
			t.Errorf("the stored node.changed of %s names the requirement of the issue above: %s", child, event.raw)
		}
		for _, node := range event.payload.Nodes {
			if node.Address == aboveOnly.Address && (node.Serves == nil || len(node.Serves) != 0) {
				t.Errorf("the stored node.changed names the check serving the requirement above alone with serves %#v, want []", node.Serves)
			}
		}
	}
	for _, login := range []string{"bob", "alice"} {
		body := rig.eventsBody(child, login, 3)
		if strings.Contains(body, hidden) {
			t.Errorf("%s's read of the events of %s names the requirement of the issue above: %s", login, child, apitest.CutBody(body))
		}
		served := servedInEvents(t, body)
		if got := servesOf(served, both.Address); !slices.Equal(got, []string{own}) {
			t.Errorf("%s's read names the check serving both requirements with serves %v, want the requirement of its own issue, %s", login, got, own)
		}
		if got := served[aboveOnly.Address]; got == nil || len(*got) != 0 {
			t.Errorf("%s's read names the check serving the requirement above alone with serves %v, want []", login, got)
		}
	}

	againOwn := rig.requirementIn(again, "The other child's **own** statement.")
	seeded := rig.checkMade("a check of the other issue below serving its own requirement", again, "alice",
		"It runs below.", rig.sourceIn(again), againOwn)
	apitest.SeedExec(t, rig.database, "store the requirement above among what the check serves, as another build could",
		`update events set payload = jsonb_set(payload, '{nodes,0,serves}', jsonb_build_array($2::text, $3::text))
		 where issue_key = $1 and type = 'node.changed' and payload->'nodes'->0->>'address' = $4`,
		again, private, againOwn, seeded.Address)
	for _, reader := range []struct {
		login  string
		serves []string
	}{
		{"bob", []string{againOwn}},
		{"alice", []string{private, againOwn}},
	} {
		body := rig.eventsBody(again, reader.login, 2)
		if got := servesOf(servedInEvents(t, body), seeded.Address); !slices.Equal(got, reader.serves) {
			t.Errorf("%s's read names the seeded check with serves %v, want %v", reader.login, got, reader.serves)
		}
		if !strings.Contains(body, "It runs below.") {
			t.Errorf("%s's read of the events of %s lost the words of the seeded check: %s", reader.login, again, apitest.CutBody(body))
		}
		if reader.login == "bob" && strings.Contains(body, hidden) {
			t.Errorf("bob's read of the events of %s names the requirement of the issue above: %s", again, apitest.CutBody(body))
		}
	}
}
