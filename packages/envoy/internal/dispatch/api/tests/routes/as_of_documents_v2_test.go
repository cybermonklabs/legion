//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAPIV2DocumentListRefusesAtACutWhatNoRecordAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ASDF", "Documents listed at a cut", "The spec.\n").Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe notes.\n")
	handbook := apitest.UploadDocument(t, rig.Handler, "/api/v1/projects/ASDF", "handbook.md", "# Handbook\n").Artifact.ID
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	reader, token := rig.Callers(t)[1], rig.CutCaller(t, cut)
	ofIssue, ofProject := "/api/v2/issues/"+issue+"/artifacts", "/api/v2/projects/ASDF/artifacts"
	asks, ofAgent := "/api/v2/artifacts/"+handbook+"/asks", "/api/v2/agents/"+apitest.AsOfAgentSession+"/artifacts"
	for _, form := range []struct{ target, named string }{
		{ofIssue + "?include=text", "include=text"},
		{ofIssue + "?include=text,blocks", "include=text"},
		{ofIssue + "?slug=notes.md&include=blocks&include=text", "include=text"},
		{ofProject + "?include=text", "include=text"},
		{ofProject + "?issue=" + issue, "issue=<key>"},
		{ofProject + "?reference=notes.md", "reference"},
		{asks + "?include=mark", "include=mark"},
		{asks + "?include=thread,mark", "include=mark"},
		{ofAgent, "a list with no slug"},
		{ofAgent + "?slug=&limit=1", "a list with no slug"},
	} {
		if now := rig.Read(t, reader, form.target, false); now.Status != http.StatusOK {
			t.Errorf("GET %s now answers %d %s, want 200", form.target, now.Status, apitest.AbbreviateAnswer(now.Body))
		}
		for what, answer := range map[string]apitest.AsOfAnswer{
			"with as_of":       rig.Read(t, reader, testserver.WithAsOf(t, form.target, cut), false),
			"with a cut token": rig.Read(t, token, form.target, false),
		} {
			what = "GET " + form.target + " " + what
			requireRefusedAtCut(t, what, answer, http.StatusBadRequest, contracts.DispatchAsOfNotServed)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(answer.Body, &refusal)
			if !strings.HasPrefix(refusal.Error, form.named+": ") {
				t.Errorf("%s is refused with %q, want a refusal that names %s", what, refusal.Error, form.named)
			}
		}
	}
}

func TestAPrivateProjectsDocumentsAreMissingAtEveryCutToAPersonItDoesNotList(t *testing.T) {
	t.Parallel()
	rig := &testserver.PrivateDocumentRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})}
	rig.Private = rig.Place(t, apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	whilePublic := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePublic.Time())
	rig.MakePrivate(t)
	whilePrivate := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePrivate.Time())
	for when, cut := range map[string]asof.Cut{"while the project was public": whilePublic, "while the project was private": whilePrivate} {
		for _, pattern := range []string{
			"/api/v2/artifacts/{id}", "/api/v2/issues/{key}/artifacts", "/api/v2/projects/{key}/artifacts",
			"/api/v2/artifacts/{id}/asks", "/api/v2/artifacts/{id}/comments", "/api/v2/artifacts/{id}/events",
			"/api/v2/artifacts/{id}/versions", "/api/v2/artifacts/{id}/versions/{number}",
		} {
			target := testserver.WithAsOf(t, rig.Private.Path(pattern), cut)
			for person, want := range map[string]int{apitest.BrokerTestPerson: http.StatusOK, apitest.UnlistedPerson: http.StatusNotFound} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
				if answer.Code != want {
					t.Errorf("GET %s by %s at a cut %s answers %d %s, want %d", target, person, when, answer.Code, apitest.AbbreviateAnswer(answer.Body.Bytes()), want)
				}
			}
		}
	}
}

func onlyMembersOf(old, held any) {
	switch held := held.(type) {
	case map[string]any:
		members, _ := old.(map[string]any)
		maps.DeleteFunc(held, func(key string, _ any) bool { _, kept := members[key]; return !kept })
		for key, member := range held {
			onlyMembersOf(members[key], member)
		}
	case []any:
		elements, _ := old.([]any)
		for index := range min(len(elements), len(held)) {
			onlyMembersOf(elements[index], held[index])
		}
	}
}

// TestAPIV2GivesAtACutEachFactOfAnOldDocumentRead: a program that reads an old document route at a
// past time finds each member of that answer on /api/v2 at the same time, with the same value, and
// each member that the old answer names absent is named absent there too.
func TestAPIV2GivesAtACutEachFactOfAnOldDocumentRead(t *testing.T) {
	t.Parallel()
	const project = "ASDO"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	issue, inProject := "/api/v1/issues/"+world.Issue, "/api/v1/projects/"+project
	apitest.AsOfUpload(t, handler, issue, "notes.md", notesAtTheCut)
	notes := apitest.AsOfUpload(t, handler, issue, "notes.md", notesAtTheCut+"\nThe second version.\n")
	handbook := apitest.AsOfUpload(t, handler, inProject, "handbook.md", "# Handbook\n\n"+apitest.WaveAsk)
	apitest.AwaitIndexedAskBlock(t, handler, handbook.ID, "wave", "How many regions take the first wave?")
	agent := "/api/v1/agents/" + apitest.AsOfAgentSession + "/artifacts"
	sendBrief := func(content string) model.Artifact {
		t.Helper()
		sent := apitest.MultipartRequest(t, handler, agent, map[string]string{"name": "brief.txt"}, "brief.txt", "text/plain", []byte(content), "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the agent's brief: status=%d body=%s", sent.Code, sent.Body.String())
		}
		return apitest.DecodeBody[apitest.UploadedArtifact](t, sent).Artifact
	}
	sendBrief("The brief as first sent.")
	brief := sendBrief("The brief as sent again before the cut.")
	remark := func(body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/comments", body, "alice")).ID
	}
	ask := func(question string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/asks",
			map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})).ID
	}
	answer := func(id string) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	}
	stands := remark(map[string]any{"body": "A remark that stands."})
	remark(map[string]any{"body": "An answer to it.", "reply_to": stands})
	withdrawn := remark(map[string]any{"body": "A remark its author withdraws later: walrus."})
	open, answered := ask("Is the handbook current?"), ask("Does the handbook name the cut?")
	remark(map[string]any{"body": "It is, on one of its parts.", "ask_id": open, "reply_to_block": "b1"})
	withdrawnReply := remark(map[string]any{"body": "A reply its author withdraws later: ocelot.", "ask_id": open})
	answer(answered)
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())

	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+stands, map[string]any{"body": "A remark corrected after the cut."}, "alice")
	for _, id := range []string{withdrawn, withdrawnReply} {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}
	remark(map[string]any{"body": "A remark made after the cut."})
	answer(open)
	ask("Is an ask made after the cut seen at it?")
	apitest.AsOfUpload(t, handler, issue, "notes.md", "# Notes\n\nThe notes after the cut.\n")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "The handbook after the cut.\n"}},
	}, "alice")
	sendBrief("The brief as sent after the cut.")
	world.Settle(t)

	words := testserver.AsOfComparison{World: &testserver.AsOfWorld{Deleted: map[string]string{withdrawn: "walrus", withdrawnReply: "ocelot"}}}
	read := func(t *testing.T, target string) (any, []string) {
		t.Helper()
		doc, absent := world.ReadAt(t, target, cut)
		for _, problem := range slices.Concat(words.DeletedBodies(doc), apitest.AbsentButGiven(doc, absent)) {
			t.Errorf("GET %s as of the cut: %s", target, problem)
		}
		return doc, absent
	}
	items := func(t *testing.T, target string) ([]any, []string) {
		t.Helper()
		doc, absent := read(t, target)
		page, _ := doc.(map[string]any)
		listed, _ := page["items"].([]any)
		if len(listed) == 0 || page["total"] != json.Number(fmt.Sprint(len(listed))) {
			t.Fatalf("GET %s as of the cut answers %s, want a whole page and the count of it", target, apitest.AbbreviateValue(doc))
		}
		return listed, absent
	}
	list := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) { return items(t, target) }
	}
	one := func(t *testing.T, target string) (map[string]any, []string) {
		t.Helper()
		listed, absent := items(t, target)
		if len(listed) != 1 {
			t.Fatalf("GET %s as of the cut lists %d documents, want the one of that slug", target, len(listed))
		}
		return listed[0].(map[string]any), absent
	}
	withVersions := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) {
			document, absent := one(t, target)
			versions, _ := items(t, fmt.Sprintf("/api/v2/artifacts/%s/versions", document["id"]))
			document["versions"] = versions
			return document, absent
		}
	}
	blocks := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) {
			document, absent := one(t, target)
			return document["blocks"], absent
		}
	}
	v2 := func(path string) string { return strings.Replace(path, "/api/v1/", "/api/v2/", 1) }
	of := func(document model.Artifact) string { return "/api/v2/artifacts/" + document.ID }
	for _, old := range []struct {
		target string
		under  string
		facts  func(t *testing.T) (any, []string)
	}{
		{"/api/v1/artifacts/" + handbook.ID + "/asks", "/items", list(of(handbook) + "/asks")},
		{"/api/v1/artifacts/" + handbook.ID + "/asks?state=open", "/items", list(of(handbook) + "/asks?state=open")},
		{"/api/v1/artifacts/" + handbook.ID + "/comments", "/items", list(of(handbook) + "/comments")},
		{"/api/v1/artifacts/" + handbook.ID + "/events", "/items", list(of(handbook) + "/events")},
		{"/api/v1/artifacts/" + handbook.ID + "/events?after=2", "/items", list(of(handbook) + "/events?after=2")},
		{"/api/v1/artifacts/" + handbook.ID + "/events?before=5", "/items", list(of(handbook) + "/events?before=5&sort=-seq")},
		{"/api/v1/artifacts/" + handbook.ID + "/text?blocks=true", "", func(t *testing.T) (any, []string) { return read(t, of(handbook)+"?include=text,blocks") }},
		{"/api/v1/artifacts/" + notes.ID + "/versions/2?blocks=true", "", func(t *testing.T) (any, []string) { return read(t, of(notes)+"/versions/2?include=blocks") }},
		{agent + "/" + brief.Slug, "/items/*", withVersions(v2(agent) + "?slug=" + brief.Slug)},
		{issue + "/artifacts/" + notes.Slug, "/items/*", withVersions(v2(issue) + "/artifacts?slug=" + notes.Slug)},
		{inProject + "/artifacts/" + handbook.Slug, "/items/*", withVersions(v2(inProject) + "/artifacts?slug=" + handbook.Slug)},
		{issue + "/artifacts/" + notes.Slug + "/blocks", "/items/*/blocks", blocks(v2(issue) + "/artifacts?include=blocks&slug=" + notes.Slug)},
		{inProject + "/artifacts/" + handbook.Slug + "/blocks", "/items/*/blocks", blocks(v2(inProject) + "/artifacts?include=blocks&slug=" + handbook.Slug)},
	} {
		t.Run(old.target, func(t *testing.T) {
			then, thenAbsent := world.ReadAt(t, old.target, cut)
			if listed, isList := then.([]any); isList && len(listed) == 0 {
				t.Fatalf("GET %s as of the cut lists nothing, so this row proves nothing", old.target)
			}
			held, absent := old.facts(t)
			onlyMembersOf(then, held)
			if difference, found := apitest.FirstDifference("", then, held); found {
				t.Errorf("/api/v2 at the cut lacks a fact of GET %s: %s", old.target, difference)
			}
			for _, pointer := range thenAbsent {
				if !slices.Contains(absent, old.under+pointer) {
					t.Errorf("GET %s at the cut names %s absent, and /api/v2 names %v, want %s among them", old.target, pointer, absent, old.under+pointer)
				}
			}
		})
	}
	t.Run("the threads of the document's asks", func(t *testing.T) {
		listed, absent := items(t, of(handbook)+"/asks?include=thread")
		threads := 0
		for index, element := range listed {
			item := element.(map[string]any)
			then, thenAbsent := world.ReadAt(t, fmt.Sprintf("/api/v1/asks/%s", item["id"]), cut)
			held, _ := item["thread"].(map[string]any)
			if held == nil {
				t.Fatalf("/items/%d of the asks with their threads at the cut holds no thread: %s", index, apitest.AbbreviateValue(item))
			}
			if replies, _ := held["replies"].([]any); len(replies) > 0 {
				threads++
			}
			held = maps.Clone(held)
			held["ask"] = item
			onlyMembersOf(then, held)
			if difference, found := apitest.FirstDifference("", then, any(held)); found {
				t.Errorf("/items/%d of the asks with their threads at the cut lacks a fact of the ask's own read: %s", index, difference)
			}
			for _, pointer := range thenAbsent {
				under := "/items/*/thread" + pointer
				if of, isAsk := strings.CutPrefix(pointer, "/ask"); isAsk {
					under = "/items/*" + of
				}
				if !slices.Contains(absent, under) {
					t.Errorf("the ask's own read at the cut names %s absent, and the list with the threads names %v, want %s among them", pointer, absent, under)
				}
			}
		}
		if threads == 0 {
			t.Error("no thread at the cut holds a reply, so this test proves nothing of one")
		}
	})
}

// TestAnAPIV2ListAtACutPagesAtOneInstant: the pages of a document's list at a cut, each read after
// more of what it lists was written, make up the list as one page answers it at that cut, each with
// the same total.
func TestAnAPIV2ListAtACutPagesAtOneInstant(t *testing.T) {
	t.Parallel()
	const project = "ASDG"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	handbook := "/artifacts/" + apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID
	written := 0
	write := func() {
		t.Helper()
		written++
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/comments", map[string]any{"body": fmt.Sprintf("Remark %d.", written)}, "alice")
		apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/asks", map[string]any{"question": fmt.Sprintf("Question %d?", written)})
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": fmt.Sprintf("Paragraph %d.\n", written)}},
		}, "alice")
	}
	for range 3 {
		write()
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	type pageAt struct {
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}
	page := func(target string) pageAt {
		t.Helper()
		answer := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var read pageAt
		if err := json.Unmarshal(answer.Body, &read); err != nil || answer.Status != http.StatusOK {
			t.Fatalf("GET %s as of the cut answers %d %s (%v), want 200 with a page", target, answer.Status, apitest.AbbreviateAnswer(answer.Body), err)
		}
		return read
	}
	lists := []string{"/asks?", "/asks?include=thread&", "/comments?", "/events?", "/events?sort=-seq&", "/versions?", "/versions?sort=-number&"}
	whole := map[string]pageAt{}
	for _, list := range lists {
		whole[list] = page("/api/v2" + handbook + strings.TrimRight(list, "?&"))
		if held := whole[list]; len(held.Items) < 3 || held.Total != len(held.Items) {
			t.Fatalf("GET %s as of the cut holds %d of %d elements, want all of three or more", list, len(held.Items), held.Total)
		}
	}
	const limit = 2
	for offset, longest := 0, len(whole["/events?"].Items); offset <= longest; offset += limit {
		write()
		for _, list := range lists {
			held := whole[list]
			got := page(fmt.Sprintf("/api/v2%s%slimit=%d&offset=%d", handbook, list, limit, offset))
			want := held.Items[min(offset, len(held.Items)):min(offset+limit, len(held.Items))]
			if got.Total != held.Total || got.Limit != limit || got.Offset != offset || !slices.EqualFunc(got.Items, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Errorf("GET %s limit=%d&offset=%d as of the cut holds %d of %d elements at limit %d and offset %d; want the %d that stand there in the whole list of %d",
					list, limit, offset, len(got.Items), got.Total, got.Limit, got.Offset, len(want), held.Total)
			}
		}
	}
	last := len(whole["/events?"].Items)
	after := fmt.Sprintf("/api/v2%s/events?after=%d", handbook, last+1)
	if now := apitest.DocumentRead(t, handler, after); now.Status != http.StatusOK {
		t.Errorf("GET %s now answers %d %s, want 200", after, now.Status, apitest.AbbreviateAnswer(now.Body))
	}
	requireRefusedAtCut(t, "GET "+after+", past the last event at the cut,", apitest.DocumentRead(t, handler, testserver.WithAsOf(t, after, cut)),
		http.StatusBadRequest, "POSITION_INVALID")
}

func TestAFileThatAnUploadMadeThePlanReadsAsThatFileAtACutBefore(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateInteractionIssue(t, handler, "ASFK", "A plan stored as a file", apitest.RoleDocumentSpec).Key
	apitest.SeedRoleDocumentAsFile(t, database.Pool, issue, "plan.md", "file", "text/plain; charset=utf-8", []byte("The plan.\n"))
	type artifact struct {
		Slug string  `json:"slug"`
		Kind string  `json:"kind"`
		Role *string `json:"role"`
	}
	facts := func(target string) string {
		t.Helper()
		answer := apitest.DocumentRead(t, handler, target)
		if answer.Status != http.StatusOK {
			return fmt.Sprint(answer.Status)
		}
		var read struct {
			artifact
			Items []artifact `json:"items"`
		}
		if err := json.Unmarshal(answer.Body, &read); err != nil {
			t.Fatalf("GET %s answers %s: %v", target, apitest.AbbreviateAnswer(answer.Body), err)
		}
		said := []string{}
		for _, each := range append(read.Items, read.artifact) {
			if each.Slug != "" {
				said = append(said, fmt.Sprintf("%s is a %s with the role %q", each.Slug, each.Kind, core.Deref(each.Role)))
			}
		}
		return strings.Join(said, ", ")
	}
	const file, plan = `plan-md is a file with the role ""`, `plan-md is a doc with the role "plan"`
	targets := map[string]string{
		"/api/v1/issues/" + issue + "/artifacts/plan-md":      file,
		"/api/v1/issues/" + issue + "/artifacts/plan.md":      "404",
		"/api/v2/issues/" + issue + "/artifacts?slug=plan-md": file,
		"/api/v2/issues/" + issue + "/artifacts?slug=plan.md": "",
	}
	for target, want := range targets {
		if got := facts(target); got != want {
			t.Fatalf("GET %s before the upload: %q, want %q", target, got, want)
		}
	}
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	apitest.WantStatus(t, "the upload that makes the file the plan", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": "plan.md", "content": "# Plan\n\n" + apitest.PlanTaskServing("t1", "dispatch://"+issue+"/spec#b-r1")}, "alice"), http.StatusCreated)
	for target, want := range targets {
		if got := facts(target); got != plan {
			t.Errorf("GET %s after the upload: %q, want %q", target, got, plan)
		}
		if got := facts(testserver.WithAsOf(t, target, cut)); got != want {
			t.Errorf("GET %s at the cut before the upload: %q, want the answer from then, %q", target, got, want)
		}
	}
}

func TestADocumentsCommentsAtACutGoOutUnderAnETagOfTheirOwn(t *testing.T) {
	t.Parallel()
	const project = "ASDE"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	target := "/api/v2/artifacts/" + apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID + "/comments"
	withdrawn := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, target, map[string]any{"body": "A remark its author withdraws later: walrus."}, "alice")).ID
	present := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	presentETag := apitest.ListETagOf(t, present, "the document's comments before the cut")
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	past := testserver.WithAsOf(t, target, cut)

	then := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: presentETag})
	pastETag := then.Header().Get("ETag")
	if then.Code != http.StatusOK || !strings.Contains(then.Body.String(), "walrus") || pastETag == "" || pastETag == presentETag {
		t.Fatalf("the comments as of the cut, holding the present's ETag %q: status=%d ETag=%q body=%s, want 200 with the comment under an ETag of its own",
			presentETag, then.Code, pastETag, apitest.AbbreviateAnswer(then.Body.Bytes()))
	}
	if again := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: pastETag}); again.Code != http.StatusNotModified {
		t.Errorf("the comments as of the cut, holding their own ETag: status=%d, want 304", again.Code)
	}

	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+withdrawn, nil, "alice")
	after := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: pastETag})
	if after.Code != http.StatusOK || strings.Contains(after.Body.String(), "walrus") {
		t.Errorf("the comments as of the cut, holding the ETag from before their withdrawal: status=%d body=%s, want 200 without the withdrawn words",
			after.Code, apitest.AbbreviateAnswer(after.Body.Bytes()))
	}
}
