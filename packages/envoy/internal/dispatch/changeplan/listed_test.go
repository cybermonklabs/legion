//go:build testhooks

package changeplan

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	editDocument      = "POST /api/v2/artifacts/{id}/edits"
	issueDocuments    = "GET /api/v2/issues/{key}/artifacts"
	projectDocuments  = "GET /api/v2/projects/{key}/artifacts"
	readDocument      = "GET /api/v2/artifacts/{id}"
	commentBody       = "PUT /api/v2/comments/{id}/body"
	issueCommentsList = "GET /api/v2/issues/{key}/comments"
	issueAsksList     = "GET /api/v2/issues/{key}/asks"
	documentPath      = "/api/v2/issues/DEMO-7/artifacts"
	specMarkdown      = "# Board columns\n\nThe board shows columns.\n\n## Goals\n\nFast to read.\n"
	columnSentence    = "Column order is saved for each person."
	specWords         = "In the spec of DEMO-7, add this sentence at its end: “" + columnSentence + "”"
	issueSuggestion   = "POST /api/v2/issues/{key}/comments"
	projectSuggestion = "POST /api/v2/artifacts/{id}/comments"
	columnSummary     = "Adds at the end of the spec that column order is saved for each person."
	columnWritten     = `{"insert":"` + columnSentence + `","summary":"` + columnSummary + `"}`
)

func listedCatalogue(t *testing.T, more ...goingapi.Operation) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New(append([]goingapi.Operation{
		{Name: editDocument, Method: "POST", Pattern: "/api/v2/artifacts/{id}/edits", Group: "artifacts", Edits: goingapi.EditOps, Row: "Edit",
			Description: "Apply a batch of quote- and block-anchored edit ops to a document, a bearer naming its session in actor.",
			Body: json.RawMessage(`{"type":"object","properties":{"ops":{"type":["array","null"],"items":{"$ref":"#/components/schemas/EditOp"}},` +
				`"precondition":{"anyOf":[{"$ref":"#/components/schemas/EditPrecondition"},{"type":"null"}]},"delete_count":{"type":["null","integer"]}}}`)},
		{Name: issueDocuments, Method: "GET", Pattern: "/api/v2/issues/{key}/artifacts", Group: "issues", Description: "List an issue's documents.",
			Of: "/api/v2/artifacts/{id}", Noun: "document", Label: "name", Query: []goingapi.Parameter{{Name: "limit"}}},
		{Name: projectDocuments, Method: "GET", Pattern: "/api/v2/projects/{key}/artifacts", Group: "projects", Description: "List a project's documents.",
			Of: "/api/v2/artifacts/{id}", Noun: "document", Label: "name"},
		{Name: "POST /api/v2/artifacts/{id}/block-edits", Method: "POST", Pattern: "/api/v2/artifacts/{id}/block-edits", Group: "artifacts", Edits: goingapi.EditBlocks, Row: "Edit",
			Description: "Replace top-level blocks of a document by id.", Undo: goingapi.Undo{Method: "POST", Pattern: "/api/v2/artifacts/{id}/block-edits", Answer: "undo"},
			Body: json.RawMessage(`{"type":"object","required":["version","edits"],"properties":{"version":{"type":"integer"},"delete_count":{"type":["null","integer"]},` +
				`"edits":{"type":"array","items":{"type":"object","properties":{"block":{"type":"string"},"markdown":{"type":"string"}}}}}}`)},
		{Name: readDocument, Method: "GET", Pattern: "/api/v2/artifacts/{id}", Group: "artifacts", Description: "Read one artifact.",
			Query: []goingapi.Parameter{{Name: "include"}}},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: commentBody, Method: "PUT", Pattern: "/api/v2/comments/{id}/body", Group: "comments", Description: "Replace a comment's body with {body}.",
			Words: map[string]string{"body": "comment"},
			Body:  json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`)},
		{Name: issueCommentsList, Method: "GET", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "List an issue's comments.",
			Of: "/api/v2/comments/{id}", Noun: "comment", Label: "body"},
		{Name: resolveAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Move an ask to a state.", Picks: map[string]any{"state": "resolved"},
			Body: json.RawMessage(`{"type":"object","required":["state"],"properties":{"state":{"type":"string","enum":["resolved"]}}}`)},
		{Name: issueAsksList, Method: "GET", Pattern: "/api/v2/issues/{key}/asks", Group: "issues", Description: "List an issue's asks.",
			Of: "/api/v2/asks/{id}", Noun: "ask", Label: "question"},
		{Name: issueSuggestion, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Row: "Comment on", Words: map[string]string{"body": "comment"},
			Description: "Comment on an issue, a quote of one of its documents, or an ask.", Body: json.RawMessage(`{"$ref":"#/components/schemas/CommentInput"}`)},
		{Name: projectSuggestion, Method: "POST", Pattern: "/api/v2/artifacts/{id}/comments", Group: "artifacts", Row: "Comment on", Words: map[string]string{"body": "comment"},
			Description: "Comment on a project document or one of its quotes.", Body: json.RawMessage(`{"$ref":"#/components/schemas/CommentInput"}`)},
	}, more...), nil, map[string]json.RawMessage{
		"EditOp":           json.RawMessage(`{"type":"object","properties":{"op":{"type":"string"},"find":{"type":"string"},"with":{"type":"string"},"markdown":{"type":"string"},"after":{"type":"string"},"before":{"type":"string"},"occurrence":{"type":["integer","null"]}}}`),
		"EditPrecondition": json.RawMessage(`{"type":"object","properties":{"document":{"type":"string"},"blocks":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"token":{"type":"string"}}}}}}`),
		"CommentInput": json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"anchor":{"anyOf":[{"$ref":"#/components/schemas/AnchorInput"},{"type":"null"}]},` +
			`"suggestion":{"type":["object","null"],"properties":{"replace_with":{"type":"string"}}}}}`),
		"AnchorInput": json.RawMessage(`{"type":"object","required":["artifact"],"properties":{"artifact":{"type":"string"},"quote":{"type":["string","null"]},"occurrence":{"type":["integer","null"]}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

const (
	specEntry = `{"id":"a-spec","issue_key":"DEMO-7","slug":"spec","name":"spec.md","kind":"doc","created_by":{"kind":"person","id":"ana@example.com"}}`
	planEntry = `{"id":"a-plan","issue_key":"DEMO-7","slug":"plan","name":"plan.md","kind":"doc","created_by":{"kind":"person","id":"bo@example.com"}}`
)

func documented(entries ...string) scripted {
	return documentedAs(specMarkdown, entries...)
}

func documentedAs(markdown string, entries ...string) scripted {
	return scripted{
		issues:  map[string]Issue{"DEMO-7": {Key: "DEMO-7", Project: "DEMO", Title: "Board columns"}},
		choices: map[string]string{"route": documentText, "edit:where": "end"},
		titles:  columnWritten,
		reads: map[string]string{
			documentPath: `{"items":[` + strings.Join(entries, ",") + `]}`,
			"/api/v2/artifacts/a-spec": `{"id":"a-spec","issue_key":"DEMO-7","slug":"spec","name":"spec.md","kind":"doc","markdown":` + quotedJSON(markdown) +
				`,"version":3,"blocks":` + rangesOf(markdown) + `}`,
			"/api/v2/artifacts/a-plan": `{"id":"a-plan","issue_key":"DEMO-7","slug":"plan","name":"plan.md","kind":"doc","markdown":"# Plan\n","version":1}`,
		},
		notes: &[]string{},
	}
}

func rangesOf(markdown string) string {
	var ranges []map[string]any
	from := 0
	for n, chunk := range strings.Split(markdown, "\n\n") {
		text := strings.TrimRight(chunk, "\n")
		ranges = append(ranges, map[string]any{"id": "b-" + strconv.Itoa(n+1), "from": from, "to": from + len(text)})
		from += len(chunk) + 2
	}
	raw, _ := json.Marshal(ranges)
	return string(raw)
}

func quotedJSON(text string) string {
	raw, _ := json.Marshal(text)
	return string(raw)
}

func plannedListed(t *testing.T, source Source, request Request) (Outcome, []string) {
	t.Helper()
	outcome, err := PlanChosen(t.Context(), source, request, listedCatalogue(t))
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

const specAtEnd = `POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Fast to read."},"body":"` + columnSummary +
	`","suggestion":{"replace_with":"Fast to read.\n\n` + columnSentence + `"}}`

func TestTheDocumentTheWordsNameIsFoundAmongTheDocumentsOfTheirIssue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entries []string
		page    string
	}{
		"its one document, on its page":           {[]string{specEntry}, "DEMO-7"},
		"the spec beside the plan, on its page":   {[]string{planEntry, specEntry}, "DEMO-7"},
		"the spec beside the plan, from anywhere": {[]string{planEntry, specEntry}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documented(tc.entries...), "")
			outcome, got := plannedListed(t, source, Request{Words: specWords, Page: going.Page{Issue: tc.page, Project: "DEMO"}})
			if want := []string{specAtEnd}; !slices.Equal(got, want) {
				t.Fatalf("plan = %s, want %s", got, want)
			}
			if !slices.Contains(*source.notes, "Read the documents of DEMO-7") {
				t.Errorf("notes = %q; want the read of the issue's documents", *source.notes)
			}
			if !slices.Contains(*source.notes, "Read the spec of DEMO-7") || slices.ContainsFunc(*source.notes, func(note string) bool { return strings.Contains(note, "a-spec") }) {
				t.Errorf("notes = %q; want the read of the spec in the words the plan shows for it, with no id", *source.notes)
			}
			if strings.Contains(outcome.Proposal.Summary, "a-spec") || strings.Contains(outcome.Proposal.Summary, "batch") {
				t.Errorf("summary = %q; want words a person reads, with no id and no route words", outcome.Proposal.Summary)
			}
		})
	}
}

func TestADocumentTheWordsDoNotSettleIsAskedForByTheDocumentsOfItsIssue(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry, planEntry), "")
	words := "add this sentence at the end of the document: “" + columnSentence + "”"
	_, got := plannedListed(t, source, Request{Words: words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if want := []string{"Which document of DEMO-7: the spec or the plan?"}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	var judged bool
	for _, questions := range *source.asked {
		if question, held := questions["path:id"]; held && same(offered(t, question), "a-spec", "a-plan", none) {
			judged = true
		}
	}
	if !judged {
		t.Errorf("no typed judgment chose among the documents of DEMO-7; asked %v", *source.asked)
	}

	answered := hearing(documented(specEntry, planEntry), "")
	request := Request{Words: "the spec", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"},
		Earlier: []Turn{{Words: words, Reply: "Which document of DEMO-7: the spec or the plan?"}}}
	if _, got := plannedListed(t, answered, request); !slices.Equal(got, []string{specAtEnd}) {
		t.Fatalf("after the answer, plan = %s, want %s", got, specAtEnd)
	}
}

// TestALongerDocumentNameThatBeginsWithTheRequestsVerbDoesNotWinWithoutAChoice: words that begin
// "Edit plan" name the plan as well as the document called edit plan, so the plan asks which one;
// where "edit plan" stands after other words it names that document alone, and it is chosen.
func TestALongerDocumentNameThatBeginsWithTheRequestsVerbDoesNotWinWithoutAChoice(t *testing.T) {
	t.Parallel()
	const editPlanEntry = `{"id":"a-edit-plan","issue_key":"DEMO-7","slug":"edit-plan","name":"edit-plan.md","kind":"doc","created_by":{"kind":"person","id":"bo@example.com"}}`
	for words, want := range map[string]string{
		"Edit plan of DEMO-7: add this sentence at its end: “" + columnSentence + "”":        "Which document of DEMO-7",
		"In the edit plan of DEMO-7, add this sentence at its end: “" + columnSentence + "”": `"artifact":"a-edit-plan"`,
	} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			documents := documented(planEntry, editPlanEntry)
			documents.reads["/api/v2/artifacts/a-edit-plan"] = `{"id":"a-edit-plan","issue_key":"DEMO-7","slug":"edit-plan","name":"edit-plan.md","kind":"doc","markdown":` +
				quotedJSON(specMarkdown) + `,"version":3,"blocks":` + rangesOf(specMarkdown) + `}`
			_, got := plannedListed(t, hearing(documents, ""), Request{Words: words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
			if len(got) != 1 || !strings.Contains(got[0], want) {
				t.Fatalf("plan = %s, want one line holding %s", got, want)
			}
		})
	}
}

func TestAnIssueWithNoDocumentIsSaidSo(t *testing.T) {
	t.Parallel()
	source := hearing(documented(), "")
	_, got := plannedListed(t, source, Request{Words: specWords, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if want := []string{"I found no document of DEMO-7. Which document do you mean?"}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestACommentAndAnAskAreFoundAmongThoseOfTheirIssue(t *testing.T) {
	t.Parallel()
	comments := `{"items":[{"id":"c-1","body":"Is the login done?","author":{"kind":"person","id":"ana@example.com"}},` +
		`{"id":"c-2","body":"Ship it","author":{"kind":"person","id":"bo@example.com"}}]}`
	source := hearing(scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		yes:     map[string]bool{"instructs": true},
		choices: map[string]string{"route": commentBody, "path:id": "c-2"},
		reads:   map[string]string{"/api/v2/issues/DEMO-1/comments": comments},
		notes:   &[]string{},
	}, `{"body":"Ship it on Monday"}`)
	_, got := plannedListed(t, source, Request{Words: "change the comment that says ship it to ship it on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
	if want := []string{`PUT comments/c-2/body {"body":"Ship it on Monday"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}

	asks := `{"items":[{"id":"q-1","question":"Ship on Tuesday?","state":"open"},{"id":"q-2","question":"Which login provider?","state":"open"}]}`
	resolve := hearing(scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		yes:     map[string]bool{"instructs": true},
		choices: map[string]string{"route": resolveAsk, "path:id": "q-2"},
		reads:   map[string]string{"/api/v2/issues/DEMO-1/asks": asks},
		notes:   &[]string{},
	}, "")
	if _, got := plannedListed(t, resolve, Request{Words: "resolve the ask about the login provider on DEMO-1", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, []string{`PUT asks/q-2/state {"state":"resolved"}`}) {
		t.Fatalf("plan = %s, want the ask the judgment chose", got)
	}
	unsure := hearing(scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		yes:     map[string]bool{"instructs": true},
		choices: map[string]string{"route": resolveAsk},
		reads:   map[string]string{"/api/v2/issues/DEMO-1/asks": asks},
		notes:   &[]string{},
	}, "")
	if _, got := plannedListed(t, unsure, Request{Words: "resolve the ask on DEMO-1", Page: going.Page{Project: "DEMO"}}); !slices.Equal(got, []string{"Which ask of DEMO-1: “Ship on Tuesday?” or “Which login provider?”"}) {
		t.Fatalf("plan = %s, want a question that names the two asks", got)
	}
}

func TestAnAgentSessionTheWordsNameIsFoundAmongTheSessionsThoughItsPathHasNoListOfItsOwn(t *testing.T) {
	t.Parallel()
	const follow = "PUT /api/v2/asks/{id}/followers/{session_id}"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: follow, Method: "PUT", Pattern: "/api/v2/asks/{id}/followers/{session_id}", Group: "asks", Description: "Follow an ask.",
			Row: "Make an agent session follow", Words: map[string]string{"session_id": "agent session"}},
		{Name: issueAsksList, Method: "GET", Pattern: "/api/v2/issues/{key}/asks", Group: "issues", Description: "List an issue's asks.",
			Of: "/api/v2/asks/{id}", Noun: "ask", Label: "question"},
		{Name: "GET /api/v2/agents", Method: "GET", Pattern: "/api/v2/agents", Group: "agents", Description: "List agent sessions.",
			Of: "/api/v2/agents/{session_id}", Noun: "agent session", Label: "title"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	following := func(choices map[string]string) heard {
		return hearing(scripted{
			issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
			yes:     map[string]bool{"instructs": true},
			choices: choices,
			reads: map[string]string{
				"/api/v2/issues/DEMO-1/asks": `{"items":[{"id":"q-1","question":"Ship on Tuesday?","state":"open"},{"id":"q-2","question":"Which login provider?","state":"open"}]}`,
				"/api/v2/agents":             `{"items":[{"session_id":"s-7","title":"Login worker"},{"session_id":"s-8","title":"Docs writer"}]}`,
			},
			notes: &[]string{},
		}, "")
	}
	for words, want := range map[string]string{
		"make the login worker follow the ask about the login provider on DEMO-1":           "PUT asks/q-2/followers/s-7",
		"make the agent that writes docs follow the ask about the login provider on DEMO-1": "PUT asks/q-2/followers/s-8",
	} {
		source := following(map[string]string{"route": follow, "path:id": "q-2", "path:session_id": "s-8"})
		outcome, err := PlanChosen(t.Context(), source, Request{Words: words, Page: going.Page{Project: "DEMO"}}, catalogue)
		if err != nil || outcome.Proposal == nil {
			t.Fatalf("%q: plan = %+v (%v), want the follow", words, outcome, err)
		}
		if got := shownCall(t, outcome.Proposal.Changes[0]); got != want {
			t.Errorf("%q: plan = %s, want %s", words, got, want)
		}
		if !slices.Contains(*source.notes, "Listed agent sessions") || slices.ContainsFunc(*source.notes, func(note string) bool { return strings.Contains(note, "/api/") }) {
			t.Errorf("%q: notes = %q; want the read of the agent sessions, the list its declared word names, in words and with no path", words, *source.notes)
		}
		if strings.Contains(outcome.Proposal.Summary, "s-7") || strings.Contains(outcome.Proposal.Summary, "s-8") {
			t.Errorf("%q: summary = %q; want the session's title, not its id", words, outcome.Proposal.Summary)
		}
		judged := false
		for _, questions := range *source.asked {
			if question, held := questions["path:session_id"]; held && same(offered(t, question), "s-7", "s-8", none) {
				judged = true
			}
		}
		if named := strings.Contains(words, "login worker"); judged == named {
			t.Errorf("%q: a typed judgment chose among the agent sessions %t; want it only where the words do not name one by its title", words, judged)
		}
	}
	unsure := following(map[string]string{"route": follow, "path:id": "q-2"})
	outcome, err := PlanChosen(t.Context(), unsure, Request{Words: "make an agent follow the ask about the login provider on DEMO-1", Page: going.Page{Project: "DEMO"}}, catalogue)
	if want := "Which agent session: “Login worker” or “Docs writer”?"; err != nil || outcome.Question != want {
		t.Errorf("plan = %+v (%v), want the question %q", outcome, err, want)
	}
}

func servedRows(total, limit, from, to int, row func(n int) string) string {
	rows := make([]string, 0, to-from)
	for n := from; n < to; n++ {
		rows = append(rows, row(n))
	}
	return `{"items":[` + strings.Join(rows, ",") + `],"total":` + strconv.Itoa(total) + `,"limit":` + strconv.Itoa(limit) + `,"offset":` + strconv.Itoa(from) + `}`
}

func TestAnAnswerReadsEveryPageOfThePeople(t *testing.T) {
	t.Parallel()
	person := func(n int) string {
		return `{"login":"person-` + strconv.Itoa(1000+n) + `@example.test","name":"Reader ` + strconv.Itoa(n) + `"}`
	}
	first := servedRows(230, 200, 0, 200, person)
	source := &readsSource{bodies: map[string]string{
		"/api/v2/users?limit=200":            first,
		"/api/v2/users?limit=200&offset=0":   first,
		"/api/v2/users?limit=200&offset=199": servedRows(230, 200, 199, 230, person),
	}}
	people, everyone, err := answerSource{source}.People(t.Context())
	if err != nil || !everyone || len(people) != 230 || people[229].Email != "person-1229@example.test" {
		t.Fatalf("an answer reads %d people, every one %t, %v; want all 230 of two pages", len(people), everyone, err)
	}
}

func TestAListOfMoreRecordsThanOnePageHoldsIsReadPageByPage(t *testing.T) {
	t.Parallel()
	comment := func(n int) string {
		return `{"id":"c-` + strconv.Itoa(n) + `","body":"Remark ` + strconv.Itoa(n) + `"}`
	}
	page := question.ListedPage
	first := servedRows(page+60, page, 0, page, comment)
	source := &readsSource{bodies: map[string]string{
		"/api/v2/issues/DEMO-7/comments?limit=" + strconv.Itoa(page) + "&offset=0":                       first,
		"/api/v2/issues/DEMO-7/comments?limit=" + strconv.Itoa(page) + "&offset=" + strconv.Itoa(page-1): servedRows(page+60, page, page-1, page+60, comment),
	}}
	f := &filler{ctx: t.Context(), source: answerSource{source}}
	found := &finding{noun: "comment"}
	list := goingapi.Operation{Name: issueCommentsList, Method: "GET", Pattern: "/api/v2/issues/{key}/comments", Of: "/api/v2/comments/{id}", Noun: "comment",
		Label: "body", Query: []goingapi.Parameter{{Name: "limit"}, {Name: "offset"}}}
	if err := f.readList(found, listRead{list: list, values: map[string]string{"key": "DEMO-7"}}); err != nil {
		t.Fatal(err)
	}
	if len(found.entries) != page+60 || found.entries[page+59].id != "c-"+strconv.Itoa(page+59) || found.more {
		t.Fatalf("the list read gives %d of the %d comments, more %t; want every one of its two pages", len(found.entries), page+60, found.more)
	}
	long := &readsSource{bodies: map[string]string{}}
	for n := range question.ListedRows / page {
		from := n * (page - 1)
		long.bodies["/api/v2/issues/DEMO-7/comments?limit="+strconv.Itoa(page)+"&offset="+strconv.Itoa(from)] = servedRows(question.ListedRows+300, page, from, from+page, comment)
	}
	bounded := &filler{ctx: t.Context(), source: answerSource{long}}
	cut := &finding{noun: "comment"}
	if err := bounded.readList(cut, listRead{list: list, values: map[string]string{"key": "DEMO-7"}}); err != nil {
		t.Fatal(err)
	}
	bounded.found = map[string]*finding{"path:id": cut}
	ask := bounded.slotAsk(slot{id: "path:id", noun: "comment"})
	if read := page + (question.ListedRows/page-1)*(page-1); len(cut.entries) != read || !cut.more || !strings.Contains(ask, "I read the first "+strconv.Itoa(read)+",") || !strings.Contains(ask, "there are more") {
		t.Errorf("a list of %d comments gives %d, more %t, and asks %q; want the first %d and a question that says there are more", question.ListedRows+300, len(cut.entries), cut.more, ask, read)
	}
}
