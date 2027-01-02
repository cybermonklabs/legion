//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	listLenses    = "GET /api/v2/lenses"
	listNodes     = "GET /api/v2/issues/{key}/nodes"
	postFinding   = "POST /api/v2/issues/{key}/nodes/{id}/findings"
	postRisk      = "POST /api/v2/issues/{key}/risks"
	postPointer   = "POST /api/v2/issues/{key}/nodes/{id}/pointers"
	putNodeState  = "PUT /api/v2/issues/{key}/nodes/{id}/state"
	putSpecSource = "PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}"
	lensesOnIssue = listLenses + "?on=dispatch://{key}"
	threatLens    = "dispatch://lens/7c1e0000-0000-4000-8000-000000000001"
	premortemLens = "dispatch://lens/7c1e0000-0000-4000-8000-000000000002"
	boardFinding  = threatLens + "#b-f1"
	columnRisk    = "dispatch://risk/7c1e0000-0000-4000-8000-000000000003"
	findingSaid   = "A person who cannot edit the board can still reorder its columns."
)

const issueLenses = `{"on":{"address":"dispatch://DEMO-7"},"lens":null,"lenses":[
	{"address":"` + threatLens + `","kind":{"id":"threat-model","words":"Who could abuse this, and how"},"verdict":null,"state":"live",
	 "findings":[{"address":"` + boardFinding + `","text":"` + findingSaid + `","rank":1,"state":"live","visibility":"project"}],"risks":[]},
	{"address":"` + premortemLens + `","kind":{"id":"pre-mortem","words":"How this could fail"},"verdict":null,"state":"live",
	 "findings":[],"risks":[{"address":"` + columnRisk + `","heading":"The column order is lost on a reload","state":"live"}]}],
	"chains":[]}`

func lensCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	text := func(names ...string) string {
		members := make([]string, len(names))
		for at, name := range names {
			members[at] = `"` + name + `":{"type":"string"}`
		}
		return strings.Join(members, ",")
	}
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: listLenses, Method: "GET", Pattern: "/api/v2/lenses", Group: "lenses", Label: "kind.id",
			Description: "The lenses on one part of an issue, on=<address> naming it, with their findings and risks.",
			Query:       []goingapi.Parameter{{Name: "on"}, {Name: "chain"}}},
		{Name: listNodes, Method: "GET", Pattern: "/api/v2/issues/{key}/nodes", Group: "issues",
			Description: "The issue's proposals that the caller may see, the nodes under the issue at the node state ?state= names.",
			Query:       []goingapi.Parameter{{Name: "state", Required: true}, {Name: "limit"}, {Name: "offset"}}},
		{Name: postFinding, Method: "POST", Pattern: "/api/v2/issues/{key}/nodes/{id}/findings", Group: "issues",
			Description: "Add one finding to the lens {id} names.", Row: "Add a finding to", Records: map[string]string{"id": lensesOnIssue},
			Words: map[string]string{"id": "lens", "text": "finding"},
			Body:  json.RawMessage(`{"type":"object","required":["text"],"properties":{` + text("text") + `}}`)},
		{Name: postRisk, Method: "POST", Pattern: "/api/v2/issues/{key}/risks", Group: "issues",
			Description: "Write one risk under a pre-mortem lens of the issue.", Row: "Record a pre-mortem risk on",
			Records: map[string]string{"lens": lensesOnIssue},
			Words:   map[string]string{"lens": "pre-mortem lens", "heading": "risk", "early_warning": "early warning sign"},
			Body: json.RawMessage(`{"type":"object","required":["lens","heading","early_warning","prevention"],"properties":{` +
				text("lens", "heading", "early_warning", "prevention") + `}}`)},
		{Name: postPointer, Method: "POST", Pattern: "/api/v2/issues/{key}/nodes/{id}/pointers", Group: "issues",
			Description: "Change one pointer out of the node {id} names.", Row: "Change the links of",
			Records: map[string]string{"id": lensesOnIssue, "to": lensesOnIssue, "from": lensesOnIssue},
			Words:   map[string]string{"id": "part", "to": "target", "from": "earlier target"},
			Body: json.RawMessage(`{"type":"object","required":["kind","action","to"],"properties":{` +
				`"kind":{"type":"string","enum":["has_kind","triggered_by","constrained_by","prevented_by"]},` +
				`"action":{"type":"string","enum":["append","retract","retarget"]},` + text("to", "from") + `}}`)},
		{Name: putNodeState, Method: "PUT", Pattern: "/api/v2/issues/{key}/nodes/{id}/state", Group: "issues",
			Description: "Write the node state of the node {id} names.", Row: "Change the state of",
			Records: map[string]string{"id": lensesOnIssue}, Words: map[string]string{"id": "part", "state": "state"},
			Body: json.RawMessage(`{"type":"object","required":["state"],"properties":{` +
				`"state":{"type":"string","enum":["live","gone","proposed","settled","overtaken"]}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

type lensReads struct {
	heard
	lenses string
	asked  *[]string
}

func (r lensReads) Read(_ context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	*r.asked = append(*r.asked, path+"?"+query.Encode())
	if path == "/api/v2/lenses" && query.Get("on") == "dispatch://DEMO-7" {
		return json.RawMessage(r.lenses), true, nil
	}
	return nil, false, nil
}

func lensSource(route, prose string, choices map[string]string) lensReads {
	said := map[string]string{"route": route, "path:key": "DEMO-7"}
	for id, choice := range choices {
		said[id] = choice
	}
	source := scripted{
		issues:  map[string]Issue{"DEMO-7": {Key: "DEMO-7", Project: "DEMO", Title: "Reorder the board's columns"}},
		yes:     map[string]bool{},
		choices: said,
		notes:   &[]string{},
	}
	return lensReads{heard: hearing(source, prose), lenses: issueLenses, asked: &[]string{}}
}

func plannedOnLenses(t *testing.T, source lensReads, words string) (Outcome, []string) {
	t.Helper()
	outcome, err := PlanChosen(t.Context(), source, Request{Words: words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}, lensCatalogue(t))
	switch {
	case err != nil:
		return outcome, []string{"error: " + err.Error()}
	case outcome.Proposal == nil:
		return outcome, []string{outcome.Question}
	}
	var changes []string
	for _, change := range outcome.Proposal.Changes {
		changes = append(changes, shownCall(t, change))
	}
	return outcome, changes
}

func TestAFindingGoesToTheLensTheLensesOfItsIssueName(t *testing.T) {
	t.Parallel()
	source := lensSource(postFinding, `{"text":"`+findingSaid+`"}`, map[string]string{"path:id": threatLens})
	outcome, got := plannedOnLenses(t, source, "Add a finding to the threat-model lens on DEMO-7: "+findingSaid)
	want := []string{"POST DEMO-7/nodes/" + url.PathEscape(threatLens) + `/findings {"text":"` + findingSaid + `"}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s; reads %v", got, want, *source.asked)
	}
	if !slices.Contains(*source.asked, "/api/v2/lenses?on=dispatch%3A%2F%2FDEMO-7") {
		t.Errorf("reads %v, want the lenses on DEMO-7", *source.asked)
	}
	if outcome.Proposal.Summary != "Add a finding to DEMO-7 and the threat-model lens" {
		t.Errorf("summary = %q, want the lens by its kind", outcome.Proposal.Summary)
	}
}

func TestAPreMortemRiskNamesThePreMortemLensOfItsIssue(t *testing.T) {
	t.Parallel()
	source := lensSource(postRisk, `{"heading":"The saved column order is lost on a reload","early_warning":"Columns jump back",`+
		`"prevention":"Save the order on each drop"}`, map[string]string{"value:lens": premortemLens})
	_, got := plannedOnLenses(t, source, "Add a pre-mortem risk on DEMO-7: the saved column order could be lost on a reload, "+
		"seen coming by reports of columns that jump back, kept off by saving the order on each drop.")
	if len(got) != 1 || !strings.HasPrefix(got[0], "POST DEMO-7/risks ") || !strings.Contains(got[0], `"lens":"`+premortemLens+`"`) {
		t.Fatalf("plan = %s, want the risk under the pre-mortem lens %s; reads %v", got, premortemLens, *source.asked)
	}
}

func TestAPointerJoinsTwoLensesOfItsIssue(t *testing.T) {
	t.Parallel()
	source := lensSource(postPointer, "{}", map[string]string{
		"path:id": premortemLens, "value:to": threatLens, "value:kind": "triggered_by", "value:action": "append",
	})
	_, got := plannedOnLenses(t, source, "On DEMO-7, mark the pre-mortem lens as triggered by the threat-model lens.")
	want := []string{"POST DEMO-7/nodes/" + url.PathEscape(premortemLens) + `/pointers {"action":"append","kind":"triggered_by","to":"` + threatLens + `"}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s; reads %v", got, want, *source.asked)
	}
}

func TestANodeStateWriteFindsAFindingByItsOwnText(t *testing.T) {
	t.Parallel()
	source := lensSource(putNodeState, "{}", map[string]string{"path:id": boardFinding, "value:state": "settled"})
	outcome, got := plannedOnLenses(t, source, "Settle the finding on DEMO-7 about reordering columns without the right to edit the board.")
	want := []string{"PUT DEMO-7/nodes/" + url.PathEscape(boardFinding) + `/state {"state":"settled"}`}
	if !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s; reads %v", got, want, *source.asked)
	}
	if !strings.Contains(outcome.Proposal.Summary, "the finding “"+findingSaid+"” of the threat-model lens") {
		t.Errorf("summary = %q, want the finding by its own words", outcome.Proposal.Summary)
	}
}

func TestAPartOfALensIsOfferedByItsKindItsWordsAndItsLens(t *testing.T) {
	t.Parallel()
	source := lensSource(putNodeState, "{}", map[string]string{"path:id": boardFinding, "value:state": "overtaken"})
	plannedOnLenses(t, source, "Mark the finding on DEMO-7 about reordering columns without the right to edit the board as overtaken.")
	var offered map[string]string
	for _, questions := range *source.heard.asked {
		if question, held := questions["path:id"]; held {
			offered = optionsOf(t, question)
		}
	}
	for value, said := range map[string]string{
		threatLens:    threatLens + ": the threat-model lens",
		boardFinding:  boardFinding + ": the finding “" + findingSaid + "” of the threat-model lens",
		premortemLens: premortemLens + ": the pre-mortem lens",
		columnRisk:    columnRisk + ": the risk “The column order is lost on a reload” of the pre-mortem lens",
	} {
		if offered[value] != said {
			t.Errorf("the choice %s says %q, want %q", value, offered[value], said)
		}
	}
}

func TestALensTheIssueItselfDoesNotHoldIsAskedForAndNotSaidToBeMissing(t *testing.T) {
	t.Parallel()
	source := lensSource(postFinding, `{"text":"`+findingSaid+`"}`, nil)
	source.lenses = `{"on":{"address":"dispatch://DEMO-7"},"lens":null,"lenses":[],"chains":[]}`
	_, got := plannedOnLenses(t, source, "Add a finding to the threat-model lens on DEMO-7: "+findingSaid)
	if len(got) != 1 || !strings.Contains(got[0], "Which lens") || strings.Contains(got[0], "no lens") {
		t.Fatalf("the bar says %s, want it to ask which lens and not say there is none", got)
	}
}

func TestASpecSourceRowNamesItsRepositoryAsOwnerAndName(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: putSpecSource, Method: "PUT", Pattern: "/api/v2/projects/{key}/spec-sources/{owner}/{repo}",
		Group: "checks", Description: "Take the approved specs of the project from a repository.", Row: "Take approved specs from",
		Heading: "Take approved specs from {owner}/{repo} for {key}", Words: map[string]string{"owner": "repository owner", "repo": "repository"}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := lensSource(putSpecSource, "{}", map[string]string{"path:key": "DEMO", "path:owner": "acme", "path:repo": "specs"})
	outcome, err := PlanChosen(t.Context(), source, Request{Words: "Take the approved specs of DEMO from acme/specs.", Page: going.Page{Project: "DEMO"}}, catalogue)
	if err != nil || outcome.Proposal == nil || len(outcome.Proposal.Changes) != 1 {
		t.Fatalf("the bar answers %+v (%v), want one change", outcome, err)
	}
	if got := shownCall(t, outcome.Proposal.Changes[0]); got != "PUT projects/DEMO/spec-sources/acme/specs" {
		t.Fatalf("plan = %s, want the spec source acme/specs of DEMO", got)
	}
	if outcome.Proposal.Summary != "Take approved specs from acme/specs for DEMO" {
		t.Errorf("summary = %q, want the repository named as acme/specs", outcome.Proposal.Summary)
	}
}
