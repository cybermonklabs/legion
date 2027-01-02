//go:build testhooks

package documents_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const hiddenProject = "HIDDEN"

func (rig *sessionsRig) hideAProject(t *testing.T) (issue string) {
	t.Helper()
	rig.alice(t, "another project", http.MethodPost, "/api/v1/projects", map[string]string{"key": hiddenProject, "name": "Hidden"})
	issue = apitest.DecodeBody[struct{ Key string }](t, rig.alice(t, "its issue", http.MethodPost, "/api/v2/issues", map[string]any{"project": hiddenProject, "title": "Hidden", "force": true})).Key
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hiddenProject)
	return issue
}

func (rig *sessionsRig) personOf(t *testing.T, kind string) provenSender {
	t.Helper()
	person := kind + "@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, person, kind, "TEST")
	return rig.holding(t, func(says *ciphertoken.Introspection) { says.Person, says.Projects = person, []string{"TEST"} })
}

// An upload that its sender may not make is refused before a byte of its file is read. The sender waits
// to be told to continue, since the server takes in the rest of any other body before it answers.
func TestAnUploadIsRefusedByItsOwnerBeforeItsFileIsRead(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	hidden := rig.hideAProject(t)
	closed := apitest.CreateIssue(t, rig.Handler, map[string]string{"project": "TEST", "title": "Closed"}, "alice").Key
	apitest.CloseArtifactIssue(t, rig.Handler, closed)
	full, restricted := rig.personOf(t, "full"), rig.personOf(t, "restricted")
	agent := rig.holding(t, func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{"TEST"}
	})
	before := storedRows(t, rig.Database)
	for _, refused := range []struct {
		what, query string
		sender      provenSender
		status      int
		code, says  string
	}{
		{"a closed issue", "issue=" + closed, full, http.StatusConflict, "ISSUE_CLOSED", "issue is closed"},
		{"an issue that is not there", "issue=TEST-99999", full, http.StatusNotFound, "ISSUE_NOT_FOUND", ""},
		{"an issue that the sender may not see", "issue=" + hidden, full, http.StatusNotFound, "ISSUE_NOT_FOUND", ""},
		{"a value that no issue can have", "issue=what", full, http.StatusNotFound, "ISSUE_NOT_FOUND", ""},
		{"a project that is not there", "project=NOSUCH", full, http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"a project that the sender may not see", "project=" + hiddenProject, full, http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"an issue outside the token's project", "issue=" + hidden, agent, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"a project outside the token's project", "project=" + hiddenProject, agent, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"another session's conversation", "agent=" + uploadsSession, full, http.StatusForbidden, "ACTOR_SESSION_MISMATCH", "POST /api/v2/artifacts writes into session " + uploadsSession},
		{"a conversation, by a restricted member", "agent=" + restricted.session, restricted, http.StatusForbidden, "RESTRICTED_MEMBER", ""},
		{"an id that no session can have", "agent=a%2Fb", full, http.StatusBadRequest, "INVALID_INPUT", `agent \"a/b\"`},
		{"no owner", "", full, http.StatusBadRequest, "INVALID_INPUT", "issue, project, agent"},
		{"two owners", "issue=" + rig.issue.Key + "&project=TEST", full, http.StatusBadRequest, "INVALID_INPUT", "issue, project, agent"},
		{"an owner with no value", "issue=", full, http.StatusBadRequest, "INVALID_INPUT", "issue"},
		{"an owner twice", "project=TEST&project=TEST", full, http.StatusBadRequest, "INVALID_INPUT", "project"},
	} {
		const size = 4 << 20
		file := apitest.EndlessBody(size)
		request := refused.sender.caller.Presenting(t, http.MethodPost, "/api/v2/artifacts?"+refused.query, refused.sender.token, nil)
		request.Body, request.ContentLength = io.NopCloser(file), size
		request.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		request.Header.Set("Expect", "100-continue")
		answer := rig.Serve(request)
		if answer.Code != refused.status || apitest.RefusalCode(answer.Body.Bytes()) != refused.code || !strings.Contains(answer.Body.String(), refused.says) {
			t.Errorf("an upload to %s: answered %d %s, want %d %s that says %q", refused.what, answer.Code, answer.Body.String(), refused.status, refused.code, refused.says)
		}
		if read := file.ReadField.Load(); read != 0 {
			t.Errorf("an upload to %s: %d bytes of its file were read, want none", refused.what, read)
		}
	}
	for _, pair := range [][2]string{{"issue=" + hidden, "issue=" + hiddenProject + "-99999"}, {"project=" + hiddenProject, "project=NOSUCH"}} {
		var said [2]string
		for at, query := range pair {
			_, value, _ := strings.Cut(query, "=")
			answer := full.send(t, heldUploads[0], "/api/v2/artifacts?"+query, "# Notes\n", "")
			said[at] = fmt.Sprint(answer.Code, strings.ReplaceAll(answer.Body.String(), value, "{it}"))
		}
		if said[0] != said[1] {
			t.Errorf("an upload by %s answered %s\none by %s answered %s", pair[0], said[0], pair[1], said[1])
		}
	}
	if after := storedRows(t, rig.Database); after != before {
		t.Errorf("the refusals took the store from %v to %v", before, after)
	}
}

func TestAnUploadNamesItsOwnerInTheQueryAlone(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	document, file := heldUploads[0], heldUploads[2]
	before := storedRows(t, rig.Database)
	for _, owner := range uploadAddresses(rig.issue.Key) {
		for _, key := range []string{"issue", "project", "agent"} {
			body := document.body(document.contents[0], "")
			body[key] = "TEST"
			fields := file.fields(t, "")
			fields[key] = "TEST"
			for form, answer := range map[string]*httptest.ResponseRecorder{
				"JSON":      apitest.DispatchRequest(t, rig.Handler, http.MethodPost, owner.one, body, "alice"),
				"multipart": apitest.MultipartRequest(t, rig.Handler, owner.one, fields, file.name, file.contentType, []byte(file.contents[0]), "alice"),
			} {
				if answer.Code != http.StatusBadRequest || apitest.RefusalCode(answer.Body.Bytes()) != "INVALID_INPUT" || !strings.Contains(answer.Body.String(), key+" stands in the body") {
					t.Errorf("%s in the %s body of an upload to %s: answered %d %s, want 400 INVALID_INPUT that names %s", key, form, owner.name, answer.Code, answer.Body.String(), key)
				}
			}
		}
	}
	requireCode(t, "a key that the upload does not take", file.send(t, rig.Handler, "/api/v2/artifacts?issue="+rig.issue.Key+"&ids=x", file.contents[0], ""), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	if after := storedRows(t, rig.Database); after != before {
		t.Errorf("the refusals took the store from %v to %v", before, after)
	}
}

func TestAnUploadSentAgainUnderItsKeyIsOneUpload(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	sender := rig.proven(t)
	send := func(target, key string, file heldUpload, content string) *httptest.ResponseRecorder {
		t.Helper()
		body, bodyType, err := apitest.MultipartUpload(file.fields(t, ""), file.name, "text/plain", []byte(content))
		if err != nil {
			t.Fatalf("build the upload: %v", err)
		}
		_, boundary, _ := strings.Cut(bodyType, "boundary=")
		sent := strings.ReplaceAll(body.String(), boundary, "one-boundary")
		request := sender.caller.Presenting(t, http.MethodPost, target, sender.token, nil)
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader(sent)), int64(len(sent))
		request.Header.Set("Content-Type", "multipart/form-data; boundary=one-boundary")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	file := heldUploads[2]
	targets := []string{"/api/v2/artifacts?issue=" + rig.issue.Key, "/api/v2/artifacts?project=TEST", "/api/v2/artifacts?agent=" + sender.session}
	for index, target := range targets {
		key := uuid.NewString()
		first := send(target, key, file, "one")
		requireStored(t, "the upload to "+target, first)
		before := storedRows(t, rig.Database)
		if again := send(target, key, file, "one"); again.Code != http.StatusCreated || again.Body.String() != first.Body.String() || !apitest.Replayed(again) {
			t.Errorf("the upload to %s sent again answered %d %s, want the kept answer %s", target, again.Code, again.Body.String(), first.Body.String())
		}
		requireCode(t, "the same key for another owner", send(targets[(index+1)%len(targets)], key, file, "one"), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
		requireCode(t, "the same key for another file", send(target, key, file, "two"), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
		apitest.LoseAnswer(t, rig.Database, key)
		lost := send(target, key, file, "one")
		want, got := apitest.DecodeBody[uploaded](t, first), requireStored(t, "the repeat of a lost answer of the upload to "+target, lost)
		if got.Artifact.ID != want.Artifact.ID || got.Version.Number != want.Version.Number || !apitest.Replayed(lost) {
			t.Errorf("the repeat of a lost answer of the upload to %s answered %s, want the artifact and version of %s", target, lost.Body.String(), first.Body.String())
		}
		requireCode(t, "another file under the key of a lost answer", send(target, key, file, "two"), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
		if after := storedRows(t, rig.Database); after != before {
			t.Errorf("the repeats of the upload to %s took the store from %v to %v", target, before, after)
		}
	}
}
