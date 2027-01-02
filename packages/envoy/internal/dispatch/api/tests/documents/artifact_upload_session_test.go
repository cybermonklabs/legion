//go:build testhooks

package documents_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sessionsRig struct {
	*testserver.BrokerTokenRig
	issue model.Issue
}

func newSessionsRig(t *testing.T) *sessionsRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	return &sessionsRig{rig, apitest.CreateArtifactIssue(t, rig.Handler)}
}

func (rig *sessionsRig) alice(t *testing.T, what, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
	if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
		t.Fatalf("%s: answered %d %s", what, answer.Code, answer.Body.String())
	}
	return answer
}

type provenSender struct {
	rig            *sessionsRig
	caller         *testserver.BrokerCaller
	token, session string
}

func (rig *sessionsRig) proven(t *testing.T) provenSender {
	t.Helper()
	return rig.holding(t, func(*ciphertoken.Introspection) {})
}

func (rig *sessionsRig) holding(t *testing.T, shape func(*ciphertoken.Introspection)) provenSender {
	t.Helper()
	sender := provenSender{rig, testserver.NewBrokerCaller(t), "token-" + uuid.NewString(), "ses-" + uuid.NewString()}
	says := apitest.PersonScopedTokenAnswer(sender.caller.Jkt)
	says.Session = sender.session
	shape(&says)
	rig.Broker.Says(sender.token, says)
	return sender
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
		Number int
		Token  *string
	}
}

func requireStored(t *testing.T, what string, answer *httptest.ResponseRecorder) uploaded {
	t.Helper()
	apitest.RequireTaken(t, what, answer, http.StatusCreated)
	return apitest.DecodeBody[uploaded](t, answer)
}

// A session that has proved which session it is replaces a file or a picture that it made itself without a
// token. Everybody else names one, and over a document that session does too.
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
				stored := requireStored(t, "the first upload", sender.first(t, file, one, file.contents[0], ""))
				second := sender.second(t, file, one, file.contents[1], "")
				if sender.taken && !file.document() {
					if written := requireStored(t, "the second upload", second).Version.Number; written != 2 {
						t.Errorf("the second upload wrote version %d, want 2", written)
					}
					return
				}
				requireCode(t, "the second upload", second, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
				requireStored(t, "the upload with the token", sender.second(t, file, one, file.contents[1], tokenAtTheReadNamedBy(t, rig.Handler, second.Body.String(), stored.Artifact.ID)))
				requireCode(t, "the first sender's upload over it", sender.first(t, file, one, file.contents[2], ""), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
				for _, old := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
					requireStored(t, "an upload with no token at "+old, sender.second(t, file, old+rig.issue.Key+"/artifacts", file.contents[2], file.tokenAtOldAddresses(t, rig.Handler, stored.Artifact.ID)))
				}
			})
		}
	}
}

func TestTheRefusalWithoutATokenNamesWhatStands(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	one := "/api/v2/artifacts?issue=" + rig.issue.Key
	const session = "01a1058e-f14f-7684-87eb-3dc885955553"
	rig.alice(t, "another project", http.MethodPost, "/api/v1/projects", map[string]string{"key": "SECRET", "name": "Secret"})
	apitest.SeedSession(t, rig.Database, session, "SECRET")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "SECRET")
	for _, file := range heldUploads {
		stored := requireStored(t, "the upload of "+file.name, file.send(t, rig.Handler, one, file.contents[0], ""))
		var at time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select created_at from artifact_versions where artifact_id = $1`, stored.Artifact.ID).Scan(&at); err != nil {
			t.Fatalf("read when %s was written: %v", file.name, err)
		}
		for _, stands := range []struct{ authors, sender, want string }{
			{`[{"kind":"user","id":"alice"}]`, "bob", "version 1, written by user:alice at "},
			{`[{"kind":"user","id":"alice"},{"kind":"user","id":"carol"}]`, "alice", "version 1, written by user:alice and user:carol at "},
			{`[{"kind":"session","id":"` + session + `","project":"SECRET"}]`, "bob", "version 1, written at "},
		} {
			if _, err := rig.Database.Pool.Exec(t.Context(), `update artifact_versions set authors = $2::jsonb where artifact_id = $1`, stored.Artifact.ID, stands.authors); err != nil {
				t.Fatalf("write the authors of %s: %v", file.name, err)
			}
			refused := file.sendBy(t, rig.Handler, one, file.contents[1], "", stands.sender)
			requireCode(t, file.name+" by "+stands.sender, refused, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
			if text, want := refused.Body.String(), stands.want+at.UTC().Format(time.RFC3339); !strings.Contains(text, want) || strings.Contains(text, session) {
				t.Errorf("the refusal over %s by %s says %s, want %q", file.name, stands.authors, text, want)
			}
		}
	}
}

// An upload answers the token of exactly what it stored. At the addresses that it replaces, a document's upload
// answers none.
func TestAnUploadAnswersTheTokenOfWhatItStored(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	commented := heldUpload{"commented.md", "", [3]string{"# Notes\n\nKept.\n\nOne.\n", "# Notes\n\nKept.\n\nTwo.\n", "# Notes\n\nKept.\n\nThree.\n"}}
	for _, owner := range uploadAddresses(rig.issue.Key) {
		files := owner.files()
		if owner.name == "an issue" {
			files = append(files, commented)
		}
		for _, file := range files {
			t.Run(file.name+" of "+owner.name, func(t *testing.T) {
				artifact := ""
				next := func(what, content, token string) string {
					t.Helper()
					stored := requireStored(t, what, file.send(t, rig.Handler, owner.one, content, token))
					artifact = stored.Artifact.ID
					if stands := file.token(t, rig.Handler, artifact); stored.Version.Token == nil || *stored.Version.Token != stands {
						t.Fatalf("%s answered the token %v, want %s, the one that the read answers", what, stored.Version.Token, stands)
					}
					return *stored.Version.Token
				}
				token := next("the first upload", file.contents[0], "")
				if file.name == commented.name {
					rig.alice(t, "the comment", http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/comments", map[string]any{"body": "Why?", "anchor": map[string]string{"artifact": model.ArtifactSlug(file.name), "quote": "Kept."}})
					token = file.token(t, rig.Handler, artifact)
				}
				token = next("the upload with the token of the first answer", file.contents[1], token)
				token = next("an upload of the same content", file.contents[1], token)
				next("the upload after it", file.contents[2], token)
				if !file.document() {
					return
				}
				for _, old := range []string{owner.old, strings.Replace(owner.old, "/v2/", "/v1/", 1)} {
					if answered := requireStored(t, "an upload at "+old, file.send(t, rig.Handler, old, file.contents[0], file.token(t, rig.Handler, artifact))); answered.Version.Token != nil {
						t.Errorf("an upload at %s answered the token %s, want none", old, *answered.Version.Token)
					}
				}
			})
		}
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
			first := requireStored(t, "the first upload", sender.send(t, file, one, file.contents[0], ""))
			if first.Version.Token == nil {
				t.Fatal("the first upload answered no token")
			}
			artifact := first.Artifact.ID
			var own, others string
			answer := &answerThatWaits{ResponseRecorder: httptest.NewRecorder(), before: func() {
				own = file.token(t, rig.Handler, artifact)
				requireStored(t, "the upload that lands first", file.send(t, rig.Handler, one, file.contents[2], own))
				others = file.token(t, rig.Handler, artifact)
			}}
			rig.Handler.ServeHTTP(answer, sender.request(t, file, one, file.contents[1], *first.Version.Token))
			stored := requireStored(t, "the second upload", answer.ResponseRecorder)
			if stored.Version.Token == nil || *stored.Version.Token != own || own == others {
				t.Fatalf("the upload answered the token %v, want its own %q and not %q of the write after it", stored.Version.Token, own, others)
			}
			requireCode(t, "an upload with the answered token", sender.send(t, file, one, file.contents[1], *stored.Version.Token), http.StatusConflict, "PRECONDITION_FAILED")
		})
	}
}

// The answer that is kept of an upload under its Idempotency-Key is given again to the session that the
// upload names, and to no other session of that person. The gate reads the name as the operation reads it: a
// member in another case is no actor.
func TestAKeptUploadIsGivenAgainToTheSessionThatItNames(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	named, another := rig.proven(t), rig.proven(t)
	actor := func(sender provenSender) string { return `{"kind":"session","id":"` + sender.session + `"}` }
	one := "issue=" + rig.issue.Key
	form := func(fields map[string]string) (contentType, body string) {
		written, contentType, err := apitest.MultipartUpload(fields, "run.txt", "text/plain", []byte("one"))
		if err != nil {
			t.Fatalf("build the upload: %v", err)
		}
		return contentType, written.String()
	}
	const inJSON = "application/json"
	formType, inAForm := form(map[string]string{"name": "form.txt", "actor": actor(named)})
	fileType, unnamed := form(map[string]string{"name": "conversation.txt"})
	for _, upload := range []struct {
		what, query, contentType, body string
		code                           apicode.Code
	}{
		{"to an issue", one, inJSON, `{"name":"issue.md","content":"# One\n","actor":` + actor(named) + `}`, apicode.ActorSessionMismatch},
		{"to a project", "project=TEST", inJSON, `{"name":"project.md","content":"# One\n","actor":` + actor(named) + `}`, apicode.ActorSessionMismatch},
		{"with a member that only looks like the actor", one, inJSON, `{"name":"case.md","content":"# One\n","actor":` + actor(named) + `,"Actor":` + actor(another) + `}`, apicode.ActorSessionMismatch},
		{"as a form", one, formType, inAForm, apicode.ActorSessionMismatch},
		{"to a conversation, which the query alone names", "agent=" + named.session, fileType, unnamed, apicode.SessionScope},
	} {
		t.Run(upload.what, func(t *testing.T) {
			key := uuid.NewString()
			sent := func(sender provenSender) *httptest.ResponseRecorder {
				request := sender.caller.Presenting(t, http.MethodPost, "/api/v2/artifacts?"+upload.query, sender.token, nil)
				request.Body, request.ContentLength = io.NopCloser(strings.NewReader(upload.body)), int64(len(upload.body))
				request.Header.Set("Content-Type", upload.contentType)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			stored := requireStored(t, "the upload", sent(named))
			again := requireStored(t, "the same request again", sent(named))
			if again.Artifact.ID != stored.Artifact.ID || again.Version.Number != stored.Version.Number {
				t.Errorf("sent again, the upload answers %+v, want the answer that was kept, %+v", again, stored)
			}
			apitest.RequireRefused(t, sent(another), http.StatusForbidden, upload.code.Name())
		})
	}
}
