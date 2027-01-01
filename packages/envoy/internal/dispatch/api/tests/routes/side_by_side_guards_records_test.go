//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/generate"
)

const guardedText, guardedSince = "# A document that a guarded write names\n\nIts one passage.\n", "Its one passage, edited since it was read."

func (g *guarding) alice(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mustGuard(t, method+" "+target, apitest.DispatchRequest(t, g.w.handler, method, target, body, "alice"))
}

func (g *guarding) caller(t *testing.T, send callerSend) *httptest.ResponseRecorder {
	t.Helper()
	selected, _ := g.w.forCaller(t, g.mount, g.as)
	response := httptest.NewRecorder()
	selected.handler.ServeHTTP(response, g.as.present(t, selected, send.rekeyed(), g.built.target))
	return mustGuard(t, send.method+" "+send.target, response)
}

func mustGuard(t *testing.T, sent string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code/100 != 2 {
		t.Fatalf("make a guarded write ready: %s: status=%d body=%s", sent, response.Code, apitest.CutBody(response.Body.String()))
	}
	return response
}

func (g *guarding) changes(t *testing.T, change func(generate.Template) generate.Template) {
	t.Helper()
	changed := change(sideBySideTemplate(t, g.built.send))
	g.built.send.header, g.built.send.raw, g.built.send.contentType, g.built.send.body = changed.Header, changed.Body, changed.Type, nil
}

func guardedDocument(t *testing.T, g *guarding) {
	t.Helper()
	owner := g.w.artifactOwner(t, g.mount, g.built)
	if owner == "" {
		t.Fatalf("%s: %s", g.built.send.target, noDocument)
	}
	named, document := besideDocument(t, g.mount, g.built, g.alice(t, http.MethodPost, owner+"/artifacts",
		map[string]string{"name": "guarded-" + uuid.NewString()[:8] + ".md", "content": guardedText}))
	testserver.AwaitSettled(t, g.w.database, document.ID)
	g.built, g.record = named, document.ID
}

func guardedPassage(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.changes(t, func(valid generate.Template) generate.Template {
		return valid.WithMembers(map[string]any{"ops": []map[string]string{{"op": "insert", "after": "Its one passage", "markdown": "A line beside the passage."}}})
	})
}

type guardedUploadAnswer struct {
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
}

func guardedUpload(t *testing.T, g *guarding) {
	t.Helper()
	g.record = apitest.DecodeBody[guardedUploadAnswer](t, g.caller(t, g.built.send)).Artifact.ID
	testserver.AwaitSettled(t, g.w.database, g.record)
	g.changes(t, func(valid generate.Template) generate.Template {
		return valid.WithText("# Design\n\nThe text of the guarded write.\n")
	})
}

func guardedRebuild(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.body = map[string]any{"markdown": "The text the rebuild gives.\n"}
	g.last = func(t *testing.T) {
		t.Helper()
		g.w.Set(t, sidebyside.State{Evicted: g.record})
		apitest.BreakHistory(t, g.w.database, g.record)
	}
}

func guardedBlockAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = apitest.DecodeBody[guardedUploadAnswer](t, g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]string{"name": "asking-" + uuid.NewString()[:8] + ".md", "content": apitest.TourQuestionBlock})).Artifact.ID
	testserver.AwaitSettled(t, g.w.database, g.record)
	block, _, _ := strings.Cut(strings.TrimPrefix(apitest.TourQuestionBlock, ":::ask{#"), "}")
	asked := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, g.w.handler, key, "all"), block).ID
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = asked })
}

func (g *guarding) issueOfAsk(t *testing.T) string {
	t.Helper()
	id := g.mount.pathValues(g.built.send.target)["id"]
	keys := g.w.strings(t, `select issue_key from asks where id::text = $1 and issue_key is not null`, id)
	if len(keys) != 1 {
		t.Fatalf("the ask %s is no issue's", id)
	}
	return keys[0]
}

func guardedAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = testserver.IdOf(t, "ask that a guarded write answers", g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": "Which way does alice go?"}))
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = g.record })
	g.body = map[string]any{"text": "That way.", "expected_edited_at": nil}
	if g.mount.method == http.MethodPut {
		g.body["state"] = "answered"
	}
}

func rewordGuardedAsk(t *testing.T, g *guarding, question string) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/asks/"+g.record, map[string]any{"question": question})
}

type guardedAskRead struct {
	EditedAt *string `json:"edited_at"`
	Answer   *struct {
		At string `json:"at"`
	} `json:"answer"`
}

func readsAsk(t *testing.T, g *guarding) guardedAskRead {
	t.Helper()
	return apitest.DecodeBody[guardedAskRead](t, g.alice(t, http.MethodGet, "/api/v2/asks/"+g.record, nil))
}

func answerTimeRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	answer := readsAsk(t, g).Answer
	if answer == nil {
		t.Fatalf("the ask %s was answered and holds no answer", g.record)
	}
	return map[string]any{"expected_answer_at": answer.At}
}

func guardedIssue(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["key"]
}

func retitle(t *testing.T, g *guarding, issue string) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Renamed since it was read"})
}

func retitledSince(t *testing.T, g *guarding) {
	t.Helper()
	retitle(t, g, g.record)
}

func (g *guarding) member(t *testing.T, name string) string {
	t.Helper()
	named, _ := g.members(t)[name].(string)
	if named == "" {
		t.Fatalf("%s %s names no %s", g.built.send.method, g.built.send.target, name)
	}
	return named
}

func (g *guarding) members(t *testing.T) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(sideBySideTemplate(t, g.built.send).Body, &body); err != nil {
		t.Fatalf("read the body of %s %s: %v", g.built.send.method, g.built.send.target, err)
	}
	return body
}

func newestVersionOf(t *testing.T, g *guarding, document string) int {
	t.Helper()
	latest := apitest.DecodeBody[struct {
		LatestVersion *int `json:"latest_version"`
	}](t, g.alice(t, http.MethodGet, "/api/v2/artifacts/"+document, nil)).LatestVersion
	if latest == nil {
		t.Fatalf("the document %s has no version", document)
	}
	return *latest
}

func latestVersionRead(name string) func(t *testing.T, g *guarding) map[string]any {
	return func(t *testing.T, g *guarding) map[string]any {
		t.Helper()
		return map[string]any{name: newestVersionOf(t, g, g.record)}
	}
}

func lengthenedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A line since it was read."}}})
	testserver.AwaitSettled(t, g.w.database, g.record)
}

func guardedAssignment(t *testing.T, g *guarding) {
	t.Helper()
	g.record = "session-guarded-" + uuid.NewString()
	apitest.SeedExec(t, g.w.database, "the assignment that a guarded one follows", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, 'alice', 'box', $2::uuid, $3, $3, $3)`, g.record, uuid.NewString(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	g.body = map[string]any{"session_id": g.record, "person": "alice", "sandbox_uid": uuid.NewString()}
}

func readsIssue(t *testing.T, g *guarding) model.Issue {
	t.Helper()
	return apitest.DecodeBody[model.Issue](t, g.alice(t, http.MethodGet, "/api/v1/issues/"+g.record, nil))
}

func guardedComment(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["id"]
}

func commentedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/comments/"+g.record, map[string]any{"body": "Edited since it was read."})
}

type guardedTextRead struct {
	Token       string `json:"token"`
	DeleteCount int64  `json:"delete_count"`
}

func readsText(t *testing.T, g *guarding) guardedTextRead {
	t.Helper()
	return apitest.DecodeBody[guardedTextRead](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/text", nil))
}

func documentTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	token := readsText(t, g).Token
	if token == "" {
		t.Fatalf("the text of %s names no token", g.record)
	}
	return map[string]any{"precondition": map[string]any{"document": token}}
}

func uploadTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	if kinds := g.w.strings(t, `select kind from artifacts where id = $1::uuid`, g.record); slices.Equal(kinds, []string{"doc"}) {
		return documentTokenRead(t, g)
	}
	versions := apitest.DecodeBody[struct {
		Items []struct {
			Token string `json:"token"`
		} `json:"items"`
	}](t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/artifacts/" + g.record + "/versions?sort=-number&limit=1"})).Items
	if len(versions) != 1 || versions[0].Token == "" {
		t.Fatalf("the newest version of the file %s names no token: %+v", g.record, versions)
	}
	return map[string]any{"precondition": map[string]any{"document": versions[0].Token}}
}

func blockTokensRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	type guard struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	blocks := apitest.DecodeBody[[]guard](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/blocks", nil))
	if len(blocks) == 0 {
		t.Fatalf("the document %s lists no block", g.record)
	}
	return map[string]any{"precondition": map[string]any{"blocks": blocks}}
}

func editedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Its one passage.", "with": guardedSince}}})
}

func uploadedSince(t *testing.T, g *guarding) {
	t.Helper()
	later := sideBySideTemplate(t, g.built.send).WithText("# Design\n\nThe text of another upload, since it was read.\n").WithMembers(uploadTokenRead(t, g))
	sent := g.built.send
	sent.raw, sent.contentType, sent.body = later.Body, later.Type, nil
	g.caller(t, sent)
}

func deletedOnce(ready func(t *testing.T, g *guarding)) func(t *testing.T, g *guarding) {
	return func(t *testing.T, g *guarding) {
		t.Helper()
		ready(t, g)
		deletedSince(t, g)
	}
}

func deletedSince(t *testing.T, g *guarding) {
	t.Helper()
	apitest.MarkDeleted(t, g.w.database, g.record, 1)
	apitest.UnmarkDeleted(t, g.w.database, g.record)
}

func deleteCountRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	count := readsText(t, g).DeleteCount
	if count < 1 {
		t.Fatalf("the text of %s names %d deletes, want the one it has had", g.record, count)
	}
	return map[string]any{"delete_count": count}
}

func uploadDeleteCountRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	return apitest.WithFields(uploadTokenRead(t, g), deleteCountRead(t, g))
}

func publishController(t *testing.T, g *guarding, revision int) {
	t.Helper()
	g.caller(t, callerSend{method: http.MethodPut, target: "/api/v2/projects/" + g.record + "/controller",
		body: map[string]any{"session": g.w.session, "status_session": g.w.session, "revision": revision}})
}

func revisionOf(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	revision := apitest.DecodeBody[struct {
		Revision *int64 `json:"revision"`
	}](t, response).Revision
	if revision == nil {
		t.Fatalf("the read names no revision: %s", apitest.CutBody(response.Body.String()))
	}
	return map[string]any{"revision": *revision}
}
