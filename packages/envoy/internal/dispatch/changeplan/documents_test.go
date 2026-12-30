package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func (s scripted) Documents(context.Context, string) ([]Document, error) { return nil, nil }

func (s scripted) FindDocuments(context.Context, string, string) ([]Document, error) {
	return nil, nil
}

func (s scripted) DocumentBlocks(context.Context, string) ([]DocumentBlock, error) { return nil, nil }

type papers struct {
	scripted
	closest []string
	owners  *string
	owned   map[string][]Document
	near    []Document
	blocks  map[string][]DocumentBlock
	written string
	asked   *string
	byText  string
	read    *int
}

func (s papers) Documents(_ context.Context, owner string) ([]Document, error) {
	return slices.Clone(s.owned[owner]), nil
}

func (s papers) FindDocuments(context.Context, string, string) ([]Document, error) {
	return slices.Clone(s.near), nil
}

func (s papers) DocumentBlocks(_ context.Context, document string) ([]DocumentBlock, error) {
	if s.read != nil {
		*s.read++
	}
	return slices.Clone(s.blocks[document]), nil
}

func (s papers) Closest(context.Context, string, string) ([]string, error) { return s.closest, nil }

func (s papers) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if owner, asked := questions["owner"]; asked && s.owners != nil {
		*s.owners = string(owner.Criteria)
	}
	found, err := s.scripted.Decide(ctx, state, questions)
	if _, asked := questions["document"]; asked && s.byText != "" && strings.Contains(string(state), `"document_texts"`) {
		found["document"] = agentloop.Decision{Choice: s.byText, Confidence: 1}
	}
	return found, err
}

func (s papers) Write(ctx context.Context, system, input string) (string, error) {
	if system != documentRules && system != newDocumentRules {
		return s.scripted.Write(ctx, system, input)
	}
	if s.asked != nil {
		*s.asked = input
	}
	return s.written, nil
}

var exportSpec = []DocumentBlock{
	{ID: "b0", Type: "heading", Markdown: "# CSV export"},
	{ID: "b1", Type: "paragraph", Markdown: "Exports keep 7 days."},
	{ID: "b2", Type: "heading", Markdown: "## Limits"},
	{ID: "b3", Type: "paragraph", Markdown: "A file holds at most 10,000 rows."},
	{ID: "b4", Type: "heading", Markdown: "## Rollout"},
	{ID: "b5", Type: "paragraph", Markdown: "Ship on Friday."},
}

func exportPapers() papers {
	return papers{
		scripted: scripted{
			issues:  map[string]Issue{"DEMO-16": {Key: "DEMO-16", Project: "DEMO", Title: "CSV export: times out"}},
			yes:     map[string]bool{"op:document": true},
			choices: map[string]string{"document": "spec-16"},
		},
		owned: map[string][]Document{
			"DEMO-16": {{ID: "spec-16", Name: "spec", Slug: "spec", Issue: "DEMO-16", Primary: true}},
			"DEMO":    {{ID: "runbook", Name: "Export runbook", Slug: "export-runbook", Project: "DEMO"}},
		},
		blocks: map[string][]DocumentBlock{"spec-16": exportSpec},
	}
}

func suggested(t *testing.T, source Source, request Request) []map[string]any {
	t.Helper()
	outcome, err := Plan(t.Context(), source, request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		t.Fatalf("no plan; asked %q", outcome.Question)
	}
	var rows []map[string]any
	for _, change := range outcome.Proposal.Changes {
		var arguments map[string]any
		if err := json.Unmarshal(change.Arguments, &arguments); err != nil {
			t.Fatal(err)
		}
		arguments["tool"] = change.Tool
		rows = append(rows, arguments)
	}
	return rows
}

func TestADocumentChangeIsASuggestionOfTheChosenBlocksOnly(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"do:1": "change"})
	var input string
	source.asked = &input
	source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."},{"id":"b3","markdown":"A file holds 5 rows."}]}]}`
	rows := suggested(t, source, Request{Words: "in the spec, say exports keep 30 days, not 7", Issue: "DEMO-16", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["tool"] != "dispatch_suggest" || rows[0]["issue"] != "DEMO-16" || rows[0]["artifact"] != "spec-16" {
		t.Fatalf("want one suggestion on the spec of DEMO-16, got %+v", rows)
	}
	edits, _ := json.Marshal(rows[0]["edits"])
	if want := `[{"after":"Exports keep 30 days.","before":"Exports keep 7 days.","block":"b1"}]`; string(edits) != want {
		t.Fatalf("edits = %s, want %s", edits, want)
	}
	if strings.Contains(input, "10,000") {
		t.Fatalf("the writer saw a block nobody chose: %s", input)
	}
}

func TestADocumentRequestWithTwoLikelyDocumentsAsksWhichOne(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"document": unclear})
	outcome, err := Plan(t.Context(), source, Request{Words: "fix the typo in the doc", Issue: "DEMO-16", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal != nil || !strings.Contains(outcome.Question, "spec on DEMO-16 and Export runbook") {
		t.Fatalf("want a question naming both documents, got %+v", outcome)
	}
}

func TestANewSectionGoesAfterTheBlockItFollows(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.yes["adds"] = true
	maps.Copy(source.choices, map[string]string{"where": "3"})
	source.written = `{"parts":[{"id":"1","summary":"Add a rollback section.","blocks":[{"id":"b3","markdown":"A file holds 5 rows."}],"insert":"## Rollback\n\nTurn the export off."}]}`
	rows := suggested(t, source, Request{Words: "add a section on rollback after the limits", Issue: "DEMO-16", Project: "DEMO"})
	edits, _ := json.Marshal(rows[0]["edits"])
	if want := `[{"after":"A file holds at most 10,000 rows.\n\n## Rollback\n\nTurn the export off.","before":"A file holds at most 10,000 rows.","block":"b3"}]`; len(rows) != 1 || string(edits) != want {
		t.Fatalf("edits = %s, want %s", edits, want)
	}
}

func TestBlocksApartAreSeparateSuggestions(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"do:1": "change", "do:4": "remove", "do:5": "remove"})
	source.written = `{"parts":[{"id":"1","summary":"Keep exports 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]},{"id":"2","summary":"Drop the rollout."}]}`
	rows := suggested(t, source, Request{Words: "say 30 days and drop the rollout section", Issue: "DEMO-16", Project: "DEMO"})
	if len(rows) != 2 {
		t.Fatalf("want two suggestions, got %+v", rows)
	}
	edits, _ := json.Marshal(rows[1]["edits"])
	if want := `[{"after":"","before":"## Rollout","block":"b4"},{"after":"","before":"Ship on Friday.","block":"b5"}]`; string(edits) != want || rows[1]["body"] != "Drop the rollout." {
		t.Fatalf("second suggestion = %s %v, want %s", edits, rows[1]["body"], want)
	}
}

func TestTheDocumentOnThePageIsShownAsThisPage(t *testing.T) {
	t.Parallel()
	found := []Document{
		{ID: "spec-16", Name: "spec", Issue: "DEMO-16", Primary: true},
		{ID: "notes", Name: "notes", Slug: "notes", Issue: "DEMO-16"},
		{ID: "runbook", Name: "Export runbook", Slug: "export-runbook", Project: "DEMO"},
	}
	for path, want := range map[string]string{
		"/issues/DEMO-16/spec":                    "spec-16",
		"/issues/DEMO-16/artifacts/notes":         "notes",
		"/projects/DEMO/documents/export-runbook": "runbook",
		"/issues/DEMO-16":                         "",
	} {
		if got := pageDocument(path, found); got != want {
			t.Errorf("page %s: document %q, want %q", path, got, want)
		}
	}
}

func TestANewDocumentGoesOnTheIssueThePersonNames(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "DEMO-16"}
	source.written = `{"name":"CSV fix plan","summary":"A plan for the fix.","body":"# CSV fix plan\n\nSplit the export."}`
	rows := suggested(t, source, Request{Words: "write a one-page plan for the CSV fix", Issue: "DEMO-16", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["tool"] != "dispatch_artifact" || rows[0]["issue"] != "DEMO-16" || rows[0]["name"] != "csv-fix-plan.md" ||
		rows[0]["content"] != "# CSV fix plan\n\nSplit the export.\n" || rows[0]["project"] != nil {
		t.Fatalf("want one new document on DEMO-16, got %+v", rows)
	}
}

func TestANewDocumentOfTheProjectGoesOnTheProject(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "project"}
	source.written = `{"name":"Release checklist","summary":"The steps of a release.","body":"# Release checklist\n\nTag the build."}`
	rows := suggested(t, source, Request{Words: "write a release checklist for the project", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["project"] != "DEMO" || rows[0]["issue"] != nil || rows[0]["name"] != "release-checklist.md" {
		t.Fatalf("want one new document on project DEMO, got %+v", rows)
	}
}

type twoProjects struct{ papers }

func (twoProjects) Projects(context.Context) ([]string, error) {
	return []string{"DEMO Demo", "OTHER Other work", "QUIET Quiet things"}, nil
}

func TestANewDocumentGoesOnAnotherProjectThePersonNames(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.owners = new(string)
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "OTHER"}
	source.written = `{"name":"Release checklist","summary":"The steps of a release.","body":"# Release checklist\n\nTag the build."}`
	rows := suggested(t, twoProjects{source}, Request{Words: "write a release checklist on project OTHER", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["project"] != "OTHER" || rows[0]["issue"] != nil {
		t.Fatalf("want one new document on project OTHER, got %+v", rows)
	}
	if !strings.Contains(*source.owners, "OTHER") || strings.Contains(*source.owners, "QUIET") {
		t.Fatalf("want the project the request names offered, and no project it does not name, got %s", *source.owners)
	}
}

func TestASuggestionAndAMessageToTheArchitectGoInOnePlan(t *testing.T) {
	t.Parallel()
	architect := Agent{ID: "session-architect-01", Title: "Architect of DEMO-16", Role: "architect", Issues: []string{"DEMO-16"}}
	const tells = "tells:send:session-architect-01:0"
	for name, tc := range map[string]struct {
		words  string
		create bool
		direct bool
		likely float64
		body   string
		first  string
		needs  []int
	}{
		"a message that tells of the suggestion": {words: "in the spec, say exports keep 30 days, and tell the architect", likely: 1,
			body: "I suggested in the spec that exports keep 30 days.", first: "dispatch_suggest", needs: []int{0}},
		"a message that stands apart": {words: "in the spec, say exports keep 30 days, and tell the architect to finish the review today",
			body: "Please finish the review today.", first: "dispatch_suggest"},
		"a message that may tell of it": {words: "in the spec, say exports keep 30 days, and let the architect know", likely: 0.4,
			body: "Exports keep 30 days.", first: "dispatch_suggest", needs: []int{0}},
		"a message that tells of a direct edit": {words: "edit the spec directly so exports keep 30 days, and tell the architect", direct: true, likely: 1,
			body: "I changed the spec so exports keep 30 days.", first: "dispatch_doc_edit", needs: []int{0}},
		"a message that tells of a new document": {words: "write a one-page plan for the CSV fix and tell the architect it is there", create: true, likely: 1,
			body: "I wrote a one-page plan for the CSV fix.", first: "dispatch_artifact", needs: []int{0}},
	} {
		source := exportPapers()
		source.agents = map[string][]Agent{"DEMO-16": {architect}}
		source.yes = map[string]bool{"op:document": !tc.create, "op:new_document": tc.create, "op:send": true, "pick:send:session-architect-01": true, "direct": tc.direct}
		source.scores = map[string]float64{tells: tc.likely}
		maps.Copy(source.choices, map[string]string{"do:1": "change", "owner": "DEMO-16", "val:send:session-architect-01:delivery": "aside"})
		source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
		if tc.create {
			source.written = `{"name":"CSV fix plan","summary":"A plan for the CSV fix.","body":"# CSV fix plan\n\nQuote every field."}`
		}
		source.bodies = `{"items":[{"id":"send:session-architect-01","body":"` + tc.body + `"}]}`
		outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: "DEMO-16", Project: "DEMO"})
		if err != nil || outcome.Proposal == nil {
			t.Fatalf("%s: no plan: %v, asked %q", name, err, outcome.Question)
		}
		rows := outcome.Proposal.Changes
		if len(rows) != 2 || rows[0].Tool != tc.first || rows[1].Tool != "dispatch_send_to_agent" || !strings.Contains(string(rows[1].Arguments), tc.body) {
			t.Fatalf("%s: want the %s and then the message to the architect in one plan, got %+v", name, tc.first, rows)
		}
		if !slices.Equal(rows[1].Needs, tc.needs) || len(rows[0].Needs) != 0 {
			t.Errorf("%s: the message needs rows %v, want %v; a person who unticks what the message tells of must not send it", name, rows[1].Needs, tc.needs)
		}
	}
	for name, tc := range map[string]struct {
		words  string
		likely float64
		want   []string
	}{
		"a message that tells of it": {words: "in the spec, say exports keep 30 days, and tell the architect", likely: 1,
			want: []string{"spec has no words yet. Should I write it as a new document?"}},
		"a message that stands apart": {words: "in the spec, say exports keep 30 days, and tell the architect to finish the review today",
			want: []string{`dispatch_send_to_agent {"body":"Please finish the review today.","delivery":"aside","issue":"DEMO-16","session":"session-architect-01"}`}},
	} {
		var notes []string
		source := exportPapers()
		source.notes = &notes
		source.agents = map[string][]Agent{"DEMO-16": {architect}}
		source.yes = map[string]bool{"op:document": true, "op:send": true, "pick:send:session-architect-01": true}
		source.scores = map[string]float64{tells: tc.likely}
		maps.Copy(source.choices, map[string]string{"val:send:session-architect-01:delivery": "aside"})
		source.blocks = map[string][]DocumentBlock{}
		source.bodies = `{"items":[{"id":"send:session-architect-01","body":"Please finish the review today."}]}`
		if got := calls(t, source, Request{Words: tc.words, Issue: "DEMO-16", Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s, with no suggestion to make: got %q, want %q; words that tell of a change the bar cannot make need a question, and words that stand apart need none", name, got, tc.want)
		}
		if left := "Left out: spec has no words yet. Should I write it as a new document?"; tc.likely == 0 && !slices.Contains(notes, left) {
			t.Errorf("%s: want the step %q, got %q", name, left, notes)
		}
	}
}

func TestADocumentQuestionComesBeforeWordsWithNoTarget(t *testing.T) {
	t.Parallel()
	architect := Agent{ID: "session-architect-01", Title: "Architect of DEMO-16", Role: "architect", Issues: []string{"DEMO-16"}}
	const message = "in the spec, say exports keep 30 days, and tell the architect"
	for name, tc := range map[string]struct {
		agents []Agent
		op     string
		words  string
	}{
		"no agent to message":                {op: "op:send", words: message},
		"an agent the request does not pick": {agents: []Agent{architect}, op: "op:send", words: message},
		"an issue the comment does not pick": {op: "op:comment", words: "in the spec, say exports keep 30 days, and comment that it changed"},
	} {
		source := exportPapers()
		source.agents = map[string][]Agent{"DEMO-16": tc.agents}
		source.yes = map[string]bool{"op:document": true, tc.op: true}
		source.blocks = map[string][]DocumentBlock{}
		if got := calls(t, source, Request{Words: tc.words, Issue: "DEMO-16", Project: "DEMO"}); !slices.Equal(got, []string{"spec has no words yet. Should I write it as a new document?"}) {
			t.Errorf("%s: got %q; want the question about the spec, which the bar cannot change, before the question about the words", name, got)
		}
	}
}

func TestANewDocumentGoesOnNoClosedIssue(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.issues["DEMO-35"] = Issue{Key: "DEMO-35", Project: "DEMO", Title: "Docs: refresh the onboarding guide", Status: "done"}
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "DEMO-35"}
	source.written = `{"name":"Onboarding notes","summary":"Notes.","body":"# Onboarding notes\n\nRead the guide."}`
	outcome, err := Plan(t.Context(), source, Request{Words: "write onboarding notes for this issue", Issue: "DEMO-35", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "DEMO-35 is closed, so it takes no new document. Where should the new document go?"; outcome.Proposal != nil || outcome.Question != want {
		t.Fatalf("want the question %q, got %+v", want, outcome)
	}
}

func TestADocumentRowComesBeforeTheRowThatClosesItsIssue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, words, tool string
		yes, written      string
	}{
		{"a new document", "write a retro on DEMO-16 and close it", "dispatch_artifact", "op:new_document",
			`{"name":"CSV retro","summary":"What we learned.","body":"# CSV retro\n\nPage the export."}`},
		{"a suggestion", "in the spec of DEMO-16, say exports keep 30 days, and close it", "dispatch_suggest", "op:document",
			`{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			source := exportPapers()
			source.yes = map[string]bool{"op:status": true, "only:status": true, test.yes: true}
			maps.Copy(source.choices, map[string]string{"status:DEMO-16": "done", "owner": "DEMO-16", "do:1": "change"})
			source.written = test.written
			rows := suggested(t, source, Request{Words: test.words, Issue: "DEMO-16", Project: "DEMO"})
			document, closing := -1, -1
			for at, row := range rows {
				switch {
				case row["tool"] == test.tool:
					document = at
				case row["tool"] == "dispatch_issue_update" && row["status"] == "done":
					closing = at
				}
			}
			if document < 0 || closing < 0 || document > closing {
				t.Fatalf("want the %s row before the row that closes DEMO-16, got %+v", test.tool, rows)
			}
		})
	}
}

func TestANewDocumentIsNotOfferedAClosedIssueNearItsWords(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.issues["DEMO-35"] = Issue{Key: "DEMO-35", Project: "DEMO", Title: "Docs: refresh the onboarding guide", Status: "done"}
	source.closest = []string{"DEMO-35", "DEMO-16"}
	source.owners = new(string)
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "project"}
	source.written = `{"name":"Branch names","summary":"How we name branches.","body":"# Branch names\n\nStart with feat/."}`
	rows := suggested(t, source, Request{Words: "write a short guide on how we name branches", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["project"] != "DEMO" {
		t.Fatalf("want one new document on project DEMO, got %+v", rows)
	}
	if strings.Contains(*source.owners, "DEMO-35") || !strings.Contains(*source.owners, "DEMO-16") {
		t.Fatalf("want the open issue near the words offered and the closed one left out, got %s", *source.owners)
	}
}

func TestANewDocumentNeverTakesTheNameOfOneThatExists(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.yes = map[string]bool{"op:new_document": true}
	source.choices = map[string]string{"owner": "project"}
	source.written = `{"name":"Export runbook","summary":"How to export.","body":"# Export runbook\n\nRun it."}`
	outcome, err := Plan(t.Context(), source, Request{Words: "write an export runbook for the project", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "DEMO already has a document named Export runbook. What should the new document be called?"; outcome.Proposal != nil || outcome.Question != want {
		t.Fatalf("want the question %q, got %+v", want, outcome)
	}
}

var restoreRunbook = []DocumentBlock{
	{ID: "r0", Type: "heading", Markdown: "# Restore runbook"},
	{ID: "r1", Type: "list", Markdown: "1. Pick the snapshot.\n2. Restore it from the internal store."},
}

func runbooks() papers {
	source := exportPapers()
	source.near = []Document{
		{ID: "runbook", Name: "Export runbook", Slug: "export-runbook", Project: "DEMO"},
		{ID: "restore", Name: "Restore runbook", Slug: "restore-runbook", Project: "DEMO"},
	}
	source.blocks["runbook"] = exportSpec
	source.blocks["restore"] = restoreRunbook
	source.choices = map[string]string{"document": unclear}
	source.read = new(int)
	return source
}

func TestAKindOfDocumentIsToldApartByWhatTheDocumentsSay(t *testing.T) {
	t.Parallel()
	source := runbooks()
	source.byText = "restore"
	source.choices["do:1"] = "change"
	source.written = `{"parts":[{"id":"1","summary":"Restore from the external store.","blocks":[{"id":"r1","markdown":"1. Pick the snapshot.\n2. Restore it from the external store."}]}]}`
	rows := suggested(t, source, Request{Words: "in the runbook, step 2 restores from the external store", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["artifact"] != "restore" {
		t.Fatalf("want the suggestion on the runbook whose step 2 restores, got %+v", rows)
	}
}

func TestTheSpecWithNoIssueToTellItIsAskedAbout(t *testing.T) {
	t.Parallel()
	source := runbooks()
	source.byText = "restore"
	outcome, err := Plan(t.Context(), source, Request{Words: "in the spec, set the limit to 5,000 rows", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal != nil || !strings.HasPrefix(outcome.Question, "Which document do you mean?") || *source.read != 0 {
		t.Fatalf("want a question and no document read, got %+v after %d reads", outcome, *source.read)
	}
}

func TestAChosenBlockTheWriterLeavesAloneIsLeftOut(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"do:0": "change", "do:1": "change"})
	source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b0","markdown":"# CSV export"},{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
	rows := suggested(t, source, Request{Words: "in the spec, say exports keep 30 days, not 7", Issue: "DEMO-16", Project: "DEMO"})
	edits, _ := json.Marshal(rows[0]["edits"])
	if want := `[{"after":"Exports keep 30 days.","before":"Exports keep 7 days.","block":"b1"}]`; len(rows) != 1 || string(edits) != want {
		t.Fatalf("edits = %s, want %s", edits, want)
	}
}

func TestADoubtedBlockIsAskedAboutAgain(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.shares = map[string]float64{"do:1": 0.3}
	source.yes["holds:1"] = true
	source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
	rows := suggested(t, source, Request{Words: "the retention should say 30 days", Issue: "DEMO-16", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["edits"].([]any)[0].(map[string]any)["block"] != "b1" {
		t.Fatalf("want the doubted block changed, got %+v", rows)
	}
}

func TestAPlanNamesTheSpecByItsIssue(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	source.owned["DEMO-16"][0].Name = "spec.md"
	source.choices["do:1"] = "change"
	source.written = `{"parts":[{"id":"1","summary":"This keeps exports for 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
	outcome, err := Plan(t.Context(), source, Request{Words: "in the spec, say exports keep 30 days, not 7", Issue: "DEMO-16", Project: "DEMO"})
	if err != nil || outcome.Proposal == nil {
		t.Fatalf("no plan: %+v, %v", outcome, err)
	}
	if want := "Suggest changes to the spec of DEMO-16"; outcome.Proposal.Summary != want {
		t.Fatalf("summary = %q, want %q", outcome.Proposal.Summary, want)
	}
}

func TestABlockInAQuestionIsNamedByItsPlaceNotItsText(t *testing.T) {
	t.Parallel()
	blocks := append(slices.Clone(exportSpec), DocumentBlock{ID: "b6", Type: "paragraph", Markdown: "Tell support first."},
		DocumentBlock{ID: "b7", Type: "bullet_list", Markdown: "- one\n- two"})
	for index, want := range map[int]string{
		0: "its first heading",
		1: "its first paragraph under the heading “CSV export”",
		3: "its first paragraph under the heading “Limits”",
		6: "its second paragraph under the heading “Rollout”",
		7: "its first list under the heading “Rollout”",
	} {
		if got := blockPlace(blocks, index); got != want {
			t.Errorf("block %d is %q, want %q", index, got, want)
		}
	}
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"do:1": "change"})
	source.written = `{"parts":[{"id":"1","summary":"Nothing.","blocks":[]}]}`
	outcome, err := Plan(t.Context(), source, Request{Words: "in the spec, say exports keep 30 days, not 7", Issue: "DEMO-16", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "What should spec say in place of its first paragraph under the heading “CSV export”?"; outcome.Question != want ||
		strings.Contains(outcome.Question, "7 days") {
		t.Fatalf("want the question %q, got %+v", want, outcome)
	}
}

func TestAPlanningStepSaysWhatIsPlannedNotWhatIsWritten(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source func() papers
		words  string
		want   string
	}{
		"a new document": {words: "write a one-page plan for the CSV fix", want: "Planned a new document csv-fix-plan.md", source: func() papers {
			source := exportPapers()
			source.yes = map[string]bool{"op:new_document": true}
			source.choices = map[string]string{"owner": "DEMO-16"}
			source.written = `{"name":"CSV fix plan","summary":"A plan for the fix.","body":"# CSV fix plan\n\nSplit the export."}`
			return source
		}},
		"a change to a document": {words: "in the spec, say exports keep 30 days, not 7", want: "Planned 1 change to the spec of DEMO-16", source: func() papers {
			source := exportPapers()
			maps.Copy(source.choices, map[string]string{"do:1": "change"})
			source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
			return source
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var notes []string
			source := tc.source()
			source.notes = &notes
			suggested(t, source, Request{Words: tc.words, Issue: "DEMO-16", Project: "DEMO"})
			if !slices.Contains(notes, tc.want) || slices.ContainsFunc(notes, func(note string) bool { return strings.HasPrefix(note, "Wrote") }) {
				t.Fatalf("want the step %q and no step that says it wrote what is only planned, got %q", tc.want, notes)
			}
		})
	}
}

func TestADirectEditIsPlannedOnlyWhenTheWordsAskForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		direct float64
		tool   string
	}{
		"the words ask for an edit":      {direct: 1, tool: "dispatch_doc_edit"},
		"the words ask for no edit":      {direct: 0, tool: "dispatch_suggest"},
		"the planner is in doubt":        {direct: 0.8, tool: "dispatch_suggest"},
		"the planner is almost sure":     {direct: 0.9, tool: "dispatch_suggest"},
		"the planner is sure of an edit": {direct: 0.95, tool: "dispatch_doc_edit"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := exportPapers()
			maps.Copy(source.choices, map[string]string{"do:1": "change"})
			source.scores = map[string]float64{"direct": tc.direct}
			source.written = `{"parts":[{"id":"1","summary":"Exports keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]}]}`
			rows := suggested(t, source, Request{Words: "edit the spec directly: exports keep 30 days, not 7", Issue: "DEMO-16", Project: "DEMO"})
			if len(rows) != 1 || rows[0]["tool"] != tc.tool || rows[0]["artifact"] != "spec-16" || rows[0]["issue"] != "DEMO-16" {
				t.Fatalf("want one %s row on the spec of DEMO-16, got %+v", tc.tool, rows)
			}
			text := "body"
			if tc.tool == "dispatch_doc_edit" {
				text = "summary"
			}
			if rows[0][text] != "Exports keep 30 days." {
				t.Fatalf("want the summary in %q, got %+v", text, rows[0])
			}
		})
	}
}

func TestADirectEditOfSeveralPlacesIsOneRow(t *testing.T) {
	t.Parallel()
	source := exportPapers()
	maps.Copy(source.choices, map[string]string{"do:1": "change", "do:5": "change"})
	source.scores = map[string]float64{"direct": 1}
	source.written = `{"parts":[{"id":"1","summary":"Keep 30 days.","blocks":[{"id":"b1","markdown":"Exports keep 30 days."}]},{"id":"2","summary":"Ship Monday.","blocks":[{"id":"b5","markdown":"Ship on Monday."}]}]}`
	rows := suggested(t, source, Request{Words: "edit the spec: 30 days, and ship on Monday", Issue: "DEMO-16", Project: "DEMO"})
	if len(rows) != 1 || rows[0]["tool"] != "dispatch_doc_edit" || rows[0]["summary"] != "Keep 30 days. Ship Monday." {
		t.Fatalf("want one direct edit row that says both changes, got %+v", rows)
	}
	edits, _ := json.Marshal(rows[0]["edits"])
	var got []map[string]string
	if err := json.Unmarshal(edits, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["block"] != "b1" || got[0]["after"] != "Exports keep 30 days." || got[1]["block"] != "b5" || got[1]["after"] != "Ship on Monday." {
		t.Fatalf("want the edits of b1 and b5 in document order, got %+v", got)
	}
}
