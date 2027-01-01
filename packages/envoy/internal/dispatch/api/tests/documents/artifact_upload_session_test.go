//go:build testhooks

package documents_test

import (
	"cmp"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sessionsRig struct {
	*testserver.BrokerTokenRig
	issue     model.Issue
	documents *docs.Service
	broken    *apitest.InvalidLoadOnceStore
}

func newSessionsRig(t *testing.T) *sessionsRig {
	t.Helper()
	rig := &sessionsRig{}
	rig.BrokerTokenRig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Settle: time.Hour, Files: filestest.NewMemory(), Rooms: roombus.None(), BrowserPeers: true,
		Persistence: func(database *store.Store) docs.VersionedStore {
			rig.broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: map[string]bool{}}
			return rig.broken
		},
	})
	rig.documents = testserver.DocumentServiceIn(t, rig.Deps.Docs)
	rig.issue = apitest.CreateArtifactIssue(t, rig.Handler)
	return rig
}

func (rig *sessionsRig) settle(t *testing.T, document string) {
	t.Helper()
	apitest.SettleNow(t, rig.documents, rig.Database, document)
}

func (rig *sessionsRig) alice(t *testing.T, what, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
	if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
		t.Fatalf("%s: answered %d %s", what, answer.Code, answer.Body.String())
	}
	return answer
}

func (rig *sessionsRig) newestAuthors(t *testing.T, document string) []model.Actor {
	t.Helper()
	var authors []model.Actor
	if err := rig.Database.Pool.QueryRow(t.Context(), `select authors from artifact_versions where artifact_id = $1 order by number desc limit 1`, document).Scan(&authors); err != nil {
		t.Fatalf("read whom the newest version names: %v", err)
	}
	return authors
}

type provenSender struct {
	rig            *sessionsRig
	caller         *testserver.BrokerCaller
	token, session string
}

func (rig *sessionsRig) proven(t *testing.T) provenSender {
	t.Helper()
	sender := provenSender{rig, testserver.NewBrokerCaller(t), "token-" + uuid.NewString(), "ses-" + uuid.NewString()}
	says := apitest.PersonScopedTokenAnswer(sender.caller.Jkt)
	says.Session = sender.session
	rig.Broker.Says(sender.token, says)
	return sender
}

func (sender provenSender) ask(t *testing.T, what, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	answer := sender.rig.Serve(sender.caller.Presenting(t, method, target, sender.token, body))
	if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
		t.Fatalf("%s: answered %d %s", what, answer.Code, answer.Body.String())
	}
	return answer
}

func (sender provenSender) send(t *testing.T, file heldUpload, target, content, token string) *httptest.ResponseRecorder {
	t.Helper()
	return sender.rig.Serve(sender.request(t, file, target, content, token))
}

func (sender provenSender) request(t *testing.T, file heldUpload, target, content, token string) *http.Request {
	t.Helper()
	if file.contentType == "" {
		return sender.caller.Presenting(t, http.MethodPost, target, sender.token, file.body(content, token))
	}
	body, bodyType, err := apitest.MultipartUpload(file.fields(t, token), file.name, file.contentType, []byte(content))
	if err != nil {
		t.Fatalf("build the upload: %v", err)
	}
	request := sender.caller.Presenting(t, http.MethodPost, target, sender.token, nil)
	request.Body, request.ContentLength = io.NopCloser(body), int64(body.Len())
	request.Header.Set("Content-Type", bodyType)
	return request
}

type uploaded struct {
	Artifact struct{ ID, Name, Slug string }
	Version  struct {
		Number  int
		Authors []model.Actor
		Token   *string
	}
}

func requireStored(t *testing.T, what string, answer *httptest.ResponseRecorder) uploaded {
	t.Helper()
	apitest.RequireTaken(t, what, answer, http.StatusCreated)
	return apitest.DecodeBody[uploaded](t, answer)
}

const ownText = "# Steps\n\nFirst.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n"

func questionBlock(id string) string {
	return "\n:::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\nWhich way for " + id + "?\n\n- Left: Go left.\n- Right: Go right.\n:::\n"
}

type sessionDocument struct {
	rig    *sessionsRig
	sender provenSender
	file   heldUpload
	id     string
	slug   string
	block  string
}

func (document sessionDocument) asks(t *testing.T) map[string]string {
	t.Helper()
	listed := apitest.DecodeBody[struct {
		Items []struct {
			ID      string
			BlockID *string `json:"block_id"`
		}
	}](t, document.rig.alice(t, "the asks of the issue", http.MethodGet, "/api/v2/issues/"+document.rig.issue.Key+"/asks?limit=200", nil))
	asks := map[string]string{}
	for _, ask := range listed.Items {
		if ask.BlockID != nil {
			asks[*ask.BlockID] = ask.ID
		}
	}
	return asks
}

func (document sessionDocument) answer(t *testing.T, ask string) {
	t.Helper()
	document.rig.alice(t, "the answer", http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"Left"}})
}

func (document sessionDocument) quoting(quote string, more map[string]any) map[string]any {
	body := map[string]any{"anchor": map[string]string{"artifact": document.slug, "quote": quote}}
	for name, value := range more {
		body[name] = value
	}
	return body
}

func (document sessionDocument) editedBlock(t *testing.T, holding, with string) map[string]any {
	t.Helper()
	read := apitest.DecodeBody[struct {
		Markdown string
		Blocks   []struct {
			ID, Token string
			From, To  int
		}
	}](t, document.rig.alice(t, "the blocks", http.MethodGet, "/api/v2/artifacts/"+document.id+"?include=text,blocks", nil))
	for _, block := range read.Blocks {
		if strings.Contains(read.Markdown[block.From:block.To], holding) {
			return map[string]any{
				"ops":          []map[string]string{{"op": "replace", "find": holding, "with": with}},
				"precondition": map[string]any{"blocks": []map[string]string{{"id": block.ID, "token": block.Token}}},
			}
		}
	}
	t.Fatalf("no block of %s holds %q", read.Markdown, holding)
	return nil
}

type actOnADocument struct {
	what  string
	name  string
	text  func(t *testing.T, rig *sessionsRig, block string) string
	act   func(t *testing.T, document sessionDocument)
	asked bool
}

func withTheQuestion(_ *testing.T, _ *sessionsRig, block string) string {
	return ownText + questionBlock(block)
}

func withACopiedQuestion(t *testing.T, rig *sessionsRig, block string) string {
	t.Helper()
	source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.issue.Key, "source-"+block+".md", questionBlock(block)).Artifact.ID
	rig.settle(t, source)
	return ownText + questionBlock(block)
}

func withAVerification(*testing.T, *sessionsRig, string) string {
	return ownText + "\n" + apitest.TwoChecks
}

func withADecision(_ *testing.T, _ *sessionsRig, block string) string {
	return ownText + "\n:::decision{#" + block + "}\nThe server keeps one store.\n:::\n"
}

var actsOnADocument = []actOnADocument{
	{what: "a person's edit in the browser that no version holds", asked: true, act: func(t *testing.T, document sessionDocument) {
		apitest.ReplaceTextAsABrowserDoes(t, document.rig.documents, document.id, "First.", "First, by hand.")
	}},
	{what: "a person's edit in the browser that a version holds", asked: true, act: func(t *testing.T, document sessionDocument) {
		apitest.ReplaceTextAsABrowserDoes(t, document.rig.documents, document.id, "First.", "First, by hand.")
		document.rig.settle(t, document.id)
	}},
	{what: "a person's edit of the first paragraph, and the session's own of the fifth", asked: true, act: func(t *testing.T, document sessionDocument) {
		apitest.ReplaceTextAsABrowserDoes(t, document.rig.documents, document.id, "First.", "First, by hand.")
		document.rig.settle(t, document.id)
		document.sender.ask(t, "the edit of the fifth paragraph", http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits", document.editedBlock(t, "Fifth.", "Fifth, by the session."))
		document.rig.settle(t, document.id)
		if authors := document.rig.newestAuthors(t, document.id); len(authors) != 1 || authors[0].ID != document.sender.session {
			t.Fatalf("the newest version names %v, want the session alone", authors)
		}
	}},
	{what: "a person's edit that the session's own upload took in", asked: true, act: func(t *testing.T, document sessionDocument) {
		apitest.ReplaceTextAsABrowserDoes(t, document.rig.documents, document.id, "First.", "First, by hand.")
		took := requireStored(t, "the upload with the token", document.sender.send(t, document.file, document.one(), ownText+"\nA line.\n", document.file.token(t, document.rig.Handler, document.id)))
		if names := actorIDs(took.Version.Authors); !slices.Equal(names, []string{document.sender.session, "alice"}) {
			t.Errorf("the version over the edit names %q, want the session and the person", names)
		}
	}},
	{what: "an edit of a block by a person", asked: true, act: func(t *testing.T, document sessionDocument) {
		document.rig.alice(t, "the edit", http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits", document.editedBlock(t, "Third.", "Third, by alice."))
	}},
	{what: "an edit of a block by another session", asked: true, act: func(t *testing.T, document sessionDocument) {
		document.rig.proven(t).ask(t, "the edit", http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits", document.editedBlock(t, "Third.", "Third, by another."))
	}},
	{what: "an upload by a person", asked: true, act: func(t *testing.T, document sessionDocument) {
		requireStored(t, "the person's upload", document.file.send(t, document.rig.Handler, document.one(), ownText+"\nBy alice.\n", document.file.token(t, document.rig.Handler, document.id)))
	}},
	{what: "a person's answer to its question", asked: true, text: withTheQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		document.answer(t, document.asks(t)[document.block])
	}},
	{what: "a person's answer to the question that it copied", asked: true, text: withACopiedQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		document.answer(t, document.asks(t)[document.block])
		document.rig.settle(t, document.id)
		if authors := document.rig.newestAuthors(t, document.id); len(authors) != 0 {
			t.Fatalf("the version that holds the copied answer names %v, want nobody", authors)
		}
	}},
	{what: "a suggestion that a person accepted", asked: true, act: func(t *testing.T, document sessionDocument) {
		made := document.sender.ask(t, "the suggestion", http.MethodPost, "/api/v1/issues/"+document.rig.issue.Key+"/comments",
			document.quoting("Second.", map[string]any{"body": "Better.", "suggestion": map[string]string{"replace_with": "Second, better."}}))
		document.rig.alice(t, "the acceptance", http.MethodPost, "/api/v1/comments/"+apitest.DecodeBody[struct{ ID string }](t, made).ID+"/accept", map[string]any{})
	}},
	{what: "a rebuild from a text", asked: true, act: func(t *testing.T, document sessionDocument) {
		document.rig.broken.FailNextLoad(document.id)
		document.rig.alice(t, "the rebuild", http.MethodPost, "/api/v2/artifacts/"+document.id+"/rebuilds", map[string]any{"markdown": "Rebuilt.\n"})
	}},
	{what: "a rebuild from the newest version", asked: true, act: func(t *testing.T, document sessionDocument) {
		document.rig.broken.FailNextLoad(document.id)
		document.rig.alice(t, "the rebuild", http.MethodPost, "/api/v2/artifacts/"+document.id+"/rebuilds", map[string]any{})
	}},

	{what: "nothing at all", act: func(*testing.T, sessionDocument) {}},
	{what: "its settlement", act: func(t *testing.T, document sessionDocument) { document.rig.settle(t, document.id) }},
	{what: "the settlement of its open question", text: withTheQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
	}},
	{what: "a version that Dispatch wrote by itself", text: withACopiedQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		if authors := document.rig.newestAuthors(t, document.id); len(authors) != 0 {
			t.Fatalf("the version that marks the copied question names %v, want nobody", authors)
		}
	}},
	{what: "the session's own edit of a block", act: func(t *testing.T, document sessionDocument) {
		document.sender.ask(t, "the edit", http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits", document.editedBlock(t, "Third.", "Third, again."))
	}},
	{what: "the session's own end of its question", text: withTheQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		document.sender.ask(t, "the end of the question", http.MethodPut, "/api/v2/asks/"+document.asks(t)[document.block]+"/state", map[string]any{"state": "resolved", "reason": "Found it."})
	}},
	{what: "a person's comment on a quote", act: func(t *testing.T, document sessionDocument) {
		document.rig.alice(t, "the comment", http.MethodPost, "/api/v1/issues/"+document.rig.issue.Key+"/comments", document.quoting("Second.", map[string]any{"body": "Why?"}))
	}},
	{what: "a person's suggestion on a quote", act: func(t *testing.T, document sessionDocument) {
		document.rig.alice(t, "the suggestion", http.MethodPost, "/api/v1/issues/"+document.rig.issue.Key+"/comments",
			document.quoting("Second.", map[string]any{"body": "Better.", "suggestion": map[string]string{"replace_with": "Second, better."}}))
	}},
	{what: "a person's question on a quote", act: func(t *testing.T, document sessionDocument) {
		document.rig.alice(t, "the question", http.MethodPost, "/api/v2/issues/"+document.rig.issue.Key+"/asks", document.quoting("Second.", map[string]any{"question": "Why the second?"}))
	}},
	{what: "a result for one of its checks", name: "verification.md", text: withAVerification, act: func(t *testing.T, document sessionDocument) {
		apitest.RequireTaken(t, "the result", testserver.RecordResult(t, document.rig.Handler, document.rig.issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)), http.StatusCreated)
		document.rig.settle(t, document.id)
	}},
	{what: "the session's own comment on a quote", act: func(t *testing.T, document sessionDocument) {
		document.sender.ask(t, "the comment", http.MethodPost, "/api/v1/issues/"+document.rig.issue.Key+"/comments", document.quoting("Second.", map[string]any{"body": "Note."}))
	}},
	{what: "the session's own question on a quote", act: func(t *testing.T, document sessionDocument) {
		document.sender.ask(t, "the question", http.MethodPost, "/api/v2/issues/"+document.rig.issue.Key+"/asks", document.quoting("Second.", map[string]any{"question": "Is the second right?"}))
	}},
	{what: "a person's decision to keep what it decided", text: withADecision, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		listed := apitest.DecodeBody[struct {
			Decisions []struct {
				BlockID    string `json:"block_id"`
				TextSHA256 string `json:"text_sha256"`
			}
		}](t, document.rig.alice(t, "the decisions", http.MethodGet, "/api/v1/issues/"+document.rig.issue.Key+"/decisions", nil))
		for _, decision := range listed.Decisions {
			if decision.BlockID == document.block {
				document.rig.alice(t, "the keep", http.MethodPut, "/api/v2/issues/"+document.rig.issue.Key+"/decisions/"+document.block+"/state", map[string]any{"state": "kept", "text_sha256": decision.TextSHA256})
				return
			}
		}
		t.Fatalf("the issue lists the decisions %+v, want %s", listed.Decisions, document.block)
	}},
	{what: "the end and the return of its issue", text: withTheQuestion, act: func(t *testing.T, document sessionDocument) {
		document.rig.settle(t, document.id)
		apitest.CloseIssue(t, document.rig.Handler, document.rig.issue.Key)
		closed := document.sender.send(t, document.file, document.one(), ownText, "")
		requireCode(t, "an upload to the closed issue", closed, http.StatusConflict, "ISSUE_CLOSED")
		document.rig.alice(t, "the return of the issue", http.MethodPatch, "/api/v2/issues/"+document.rig.issue.Key, map[string]string{"status": "todo"})
		document.rig.settle(t, document.id)
	}},
}

func (document sessionDocument) one() string {
	return "/api/v2/artifacts?issue=" + document.rig.issue.Key
}

func actorIDs(actors []model.Actor) []string {
	ids := make([]string, 0, len(actors))
	for _, actor := range actors {
		ids = append(ids, actor.ID)
	}
	return ids
}

// A session that has proved which session it is replaces the document that it wrote alone without a token.
// An act of anybody else that changes the text ends that, whomever the version that holds it names. A mark on
// a quote and what Dispatch writes by itself do not. The dry run answers as the upload does, and a refusal leaves the text.
func TestASessionNamesNoTokenOverADocumentThatItWroteAlone(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	for index, act := range actsOnADocument {
		t.Run(act.what, func(t *testing.T) {
			name := cmp.Or(act.name, "steps-"+strconv.Itoa(index)+".md")
			document := sessionDocument{rig: rig, sender: rig.proven(t), file: heldUpload{name: name}, block: "way-" + strconv.Itoa(index)}
			content := ownText
			if act.text != nil {
				content = act.text(t, rig, document.block)
			}
			first := requireStored(t, "the first upload", document.sender.send(t, document.file, document.one(), content, ""))
			document.id, document.slug = first.Artifact.ID, first.Artifact.Slug
			act.act(t, document)
			next, rows := strings.Replace(content, "Fifth.", "Fifth, in the file.", 1), storedRows(t, rig.Database)
			tried := document.sender.send(t, document.file, document.one()+"&dry_run=true", next, "")
			if after := storedRows(t, rig.Database); after != rows {
				t.Errorf("the dry run took the store from %v to %v", rows, after)
			}
			if !act.asked {
				apitest.RequireTaken(t, "a dry run with no token", tried, http.StatusOK)
				requireStored(t, "an upload with no token", document.sender.send(t, document.file, document.one(), next, ""))
				return
			}
			before, _ := testserver.DocumentTexts(t, rig.Handler, document.id)
			refused := document.sender.send(t, document.file, document.one(), next, "")
			requireCode(t, "an upload with no token", refused, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
			if tried.Code != refused.Code || tried.Body.String() != refused.Body.String() {
				t.Errorf("the dry run answered %d %s\nthe upload %d %s", tried.Code, tried.Body.String(), refused.Code, refused.Body.String())
			}
			if after, _ := testserver.DocumentTexts(t, rig.Handler, document.id); after != before {
				t.Errorf("the refusal took the text from\n%s\nto\n%s", before, after)
			}
			if after := storedRows(t, rig.Database); after != rows {
				t.Errorf("the refusal took the store from %v to %v", rows, after)
			}
			read := tokenAtTheReadNamedBy(t, rig.Handler, refused.Body.String())
			requireStored(t, "the upload with the token", document.sender.send(t, document.file, document.one(), next, read))
		})
	}
}

func TestOnlyAProvenSessionReplacesItsOwnWithoutAToken(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	one := "/api/v2/artifacts?issue=" + rig.issue.Key
	proven, another := rig.proven(t), rig.proven(t)
	naming := func(session string) func(*testing.T, heldUpload, string, string, string) *httptest.ResponseRecorder {
		return func(t *testing.T, file heldUpload, target, content, token string) *httptest.ResponseRecorder {
			t.Helper()
			if file.contentType == "" {
				body := file.body(content, token)
				body["actor"] = map[string]string{"kind": "session", "id": session}
				return apitest.SessionRequest(t, rig.Handler, http.MethodPost, target, body)
			}
			fields := file.fields(t, token)
			fields["actor"] = `{"kind":"session","id":"` + session + `"}`
			body, bodyType, err := apitest.MultipartUpload(fields, file.name, file.contentType, []byte(content))
			if err != nil {
				t.Fatalf("build the upload: %v", err)
			}
			request := httptest.NewRequest(http.MethodPost, target, body)
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("Authorization", "Bearer agent-token")
			return rig.Serve(request)
		}
	}
	named := naming("session-0123456789abcdef")
	alice := func(t *testing.T, file heldUpload, target, content, token string) *httptest.ResponseRecorder {
		t.Helper()
		return file.send(t, rig.Handler, target, content, token)
	}
	for index, sender := range []struct {
		what          string
		first, second func(*testing.T, heldUpload, string, string, string) *httptest.ResponseRecorder
		taken         bool
	}{
		{"a session that proved itself", proven.send, proven.send, true},
		{"another session that proved itself", proven.send, another.send, false},
		{"a session that only names itself", named, named, false},
		{"one that only names the session that proved itself", proven.send, naming(proven.session), false},
		{"a session that proved itself, over what one that only names it wrote", naming(proven.session), proven.send, false},
		{"a person", alice, alice, false},
		{"a session that proved itself, over what a person wrote", alice, proven.send, false},
	} {
		for _, file := range heldUploads {
			t.Run(file.name+" by "+sender.what, func(t *testing.T) {
				file.name = strconv.Itoa(index) + "-" + file.name
				requireStored(t, "the first upload", sender.first(t, file, one, file.contents[0], ""))
				tried, second := sender.second(t, file, one+"&dry_run=true", file.contents[1], ""), sender.second(t, file, one, file.contents[1], "")
				if sender.taken {
					apitest.RequireTaken(t, "the dry run", tried, http.StatusOK)
					if written := requireStored(t, "the second upload", second).Version.Number; written != 2 {
						t.Errorf("the second upload wrote version %d, want 2", written)
					}
					return
				}
				requireCode(t, "the second upload", second, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
				if tried.Code != second.Code || tried.Body.String() != second.Body.String() {
					t.Errorf("the dry run answered %d %s\nthe upload %d %s", tried.Code, tried.Body.String(), second.Code, second.Body.String())
				}
				requireStored(t, "the upload with the token", sender.second(t, file, one, file.contents[1], tokenAtTheReadNamedBy(t, rig.Handler, second.Body.String())))
				requireCode(t, "the first sender's upload over it", sender.first(t, file, one, file.contents[2], ""), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
				for _, old := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
					requireStored(t, "an upload with no token at "+old, sender.second(t, file, old+rig.issue.Key+"/artifacts", file.contents[2], ""))
				}
			})
		}
	}
}

func TestTheRefusalWithoutATokenNamesWhatStands(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	one, sender := "/api/v2/artifacts?issue="+rig.issue.Key, rig.proven(t)
	hidden := "01a1058e-f14f-7684-87eb-3dc885955553"
	rig.alice(t, "another project", http.MethodPost, "/api/v1/projects", map[string]string{"key": "SECRET", "name": "Secret"})
	apitest.SeedSession(t, rig.Database, hidden, "SECRET")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "SECRET")
	for _, file := range heldUploads {
		stored := requireStored(t, "the upload of "+file.name, file.send(t, rig.Handler, one, file.contents[0], ""))
		var at time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select created_at from artifact_versions where artifact_id = $1`, stored.Artifact.ID).Scan(&at); err != nil {
			t.Fatalf("read when %s was written: %v", file.name, err)
		}
		refused := sender.send(t, file, one, file.contents[1], "")
		requireCode(t, file.name, refused, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
		if want := "version 1, written by user:alice at " + at.UTC().Format(time.RFC3339); !strings.Contains(refused.Body.String(), want) {
			t.Errorf("the refusal over %s says %s, want %q", file.name, refused.Body.String(), want)
		}
		if _, err := rig.Database.Pool.Exec(t.Context(), `update artifact_versions set authors = jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text, 'project', 'SECRET')) where artifact_id = $1`, stored.Artifact.ID, hidden); err != nil {
			t.Fatalf("give %s an author of the private project: %v", file.name, err)
		}
		unseen := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, one, file.body(file.contents[1], ""), "bob")
		if file.contentType != "" {
			unseen = apitest.MultipartRequest(t, rig.Handler, one, file.fields(t, ""), file.name, file.contentType, []byte(file.contents[1]), "bob")
		}
		requireCode(t, file.name+" for one who may not see its author", unseen, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
		if text := unseen.Body.String(); strings.Contains(text, hidden) || !strings.Contains(text, "version 1, written at "+at.UTC().Format(time.RFC3339)) {
			t.Errorf("the refusal over %s says %s, want the version and its time, and not its hidden author", file.name, text)
		}
	}
}

func TestAnUploadAnswersTheTokenOfWhatItStored(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	one := "/api/v2/artifacts?issue=" + rig.issue.Key
	commented := heldUpload{"commented.md", "", [3]string{"# Notes\n\nKept.\n\nOne.\n", "# Notes\n\nKept.\n\nTwo.\n", "# Notes\n\nKept.\n\nThree.\n"}}
	for _, file := range append(slices.Clone(heldUploads), commented) {
		t.Run(file.name, func(t *testing.T) {
			next := func(what, content, token string) string {
				t.Helper()
				stored := requireStored(t, what, file.send(t, rig.Handler, one, content, token))
				if stands := file.token(t, rig.Handler, stored.Artifact.ID); stored.Version.Token == nil || *stored.Version.Token != stands {
					t.Fatalf("%s answered the token %v, want %s, the one that the read answers", what, stored.Version.Token, stands)
				}
				return *stored.Version.Token
			}
			token := next("the first upload", file.contents[0], "")
			if file.name == commented.name {
				rig.alice(t, "the comment", http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/comments", map[string]any{"body": "Why?", "anchor": map[string]string{"artifact": "commented-md", "quote": "Kept."}})
				artifact := apitest.DecodeBody[artifactsListed](t, rig.alice(t, "the document", http.MethodGet, "/api/v2/artifacts?issue="+rig.issue.Key+"&slug=commented-md", nil)).Items[0].ID
				token = file.token(t, rig.Handler, artifact)
			}
			token = next("the upload with the token of the first answer", file.contents[1], token)
			token = next("an upload of the same content", file.contents[1], token)
			next("the upload after it", file.contents[2], token)
			if !strings.HasSuffix(file.name, ".md") {
				return
			}
			for _, old := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
				if answered := requireStored(t, "an upload at "+old, file.send(t, rig.Handler, old+rig.issue.Key+"/artifacts", file.contents[0], "")); answered.Version.Token != nil {
					t.Errorf("an upload at %s answered the token %s, want none, as before", old, *answered.Version.Token)
				}
			}
		})
	}
}

type answerThatWaits struct {
	*httptest.ResponseRecorder
	before func()
}

func (answer *answerThatWaits) WriteHeader(status int) {
	if before := answer.before; before != nil && status == http.StatusCreated {
		answer.before = nil
		before()
	}
	answer.ResponseRecorder.WriteHeader(status)
}

// A write that lands after an upload is stored and before its answer leaves does not get its token into the
// answer: the next upload that names the answered token is refused.
func TestAnUploadAnswersItsOwnTokenWhereAnotherWriteLandsFirst(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	one := "/api/v2/artifacts?issue=" + rig.issue.Key
	sender := rig.proven(t)
	for _, file := range []heldUpload{heldUploads[0], heldUploads[3]} {
		t.Run(file.name, func(t *testing.T) {
			artifact := requireStored(t, "the first upload", sender.send(t, file, one, file.contents[0], "")).Artifact.ID
			var own, others string
			answer := &answerThatWaits{ResponseRecorder: httptest.NewRecorder(), before: func() {
				own = file.token(t, rig.Handler, artifact)
				requireStored(t, "the upload that lands first", file.send(t, rig.Handler, one, file.contents[2], own))
				others = file.token(t, rig.Handler, artifact)
			}}
			rig.Handler.ServeHTTP(answer, sender.request(t, file, one, file.contents[1], ""))
			stored := requireStored(t, "the second upload", answer.ResponseRecorder)
			if stored.Version.Token == nil || *stored.Version.Token != own || own == others {
				t.Fatalf("the upload answered the token %v, want its own %q and not %q of the write after it", stored.Version.Token, own, others)
			}
			requireCode(t, "an upload with the answered token", sender.send(t, file, one, file.contents[1], *stored.Version.Token), http.StatusConflict, "PRECONDITION_FAILED")
		})
	}
}
