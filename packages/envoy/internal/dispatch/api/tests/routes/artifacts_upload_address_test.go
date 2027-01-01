//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const openConversation = "01a1058e-f14f-7684-87eb-3dc885955553"

func (rig *artifactsRig) stored(t *testing.T) string {
	t.Helper()
	var artifacts, versions, events int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from artifacts), (select count(*) from artifact_versions), (select count(*) from events)`).
		Scan(&artifacts, &versions, &events); err != nil {
		t.Fatalf("count what the store holds: %v", err)
	}
	return fmt.Sprintf("%d artifacts, %d versions, %d events", artifacts, versions, events)
}

func (sender artifactSender) write(t *testing.T, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := sender.caller.Presenting(t, http.MethodPost, target, sender.token, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return sender.rig.Serve(request)
}

func (sender artifactSender) offer(t *testing.T, target string) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	request := sender.caller.Presenting(t, http.MethodPost, target, sender.token, nil)
	return offered(t, sender.rig.Serve, request)
}

func offered(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, request *http.Request) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	const size = 4 << 20
	body := apitest.EndlessBody(size)
	request.Body, request.ContentLength = io.NopCloser(body), size
	request.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	request.Header.Set("Expect", "100-continue")
	return serve(request), body.ReadField.Load()
}

func namingTheOneAddress(old *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	named := httptest.NewRecorder()
	named.Code = old.Code
	named.Body.WriteString(strings.ReplaceAll(old.Body.String(), "POST /api/v2/agents/{session_id}/artifacts writes", "POST /api/v2/artifacts writes"))
	return named
}

// A token of one project writes nothing to another through the query of the one address. Its uploads are
// refused before a byte of the file is asked for, as at the old addresses.
func TestATokenOfOneProjectUploadsNothingToAnother(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	agent := rig.holding(t, func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsOpen}
	})
	before := rig.stored(t)
	for _, owner := range rig.hiddenOwners() {
		old, _ := agent.offer(t, owner.old)
		one, read := agent.offer(t, owner.one)
		if owner.name == "agent" {
			old = namingTheOneAddress(old)
		}
		requireAnsweredAlike(t, "an upload by "+owner.name, old, one)
		if one.Code != http.StatusForbidden || read != 0 {
			t.Errorf("an upload by %s: answered %d after %d bytes of the file were read, want 403 after none", owner.name, one.Code, read)
		}
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the refused uploads took the store from %s to %s", before, after)
	}
	if own := agent.write(t, ownerOfArtifacts("issue", rig.issue).one, map[string]any{"name": "own.md", "content": "Own."}); own.Code != http.StatusCreated {
		t.Errorf("an upload to the token's own project: answered %d %s, want 201", own.Code, own.Body.String())
	}
}

func TestTheRefusalOfAnUploadIntoAnotherSessionNamesTheAddressThatWasCalled(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	agent := rig.holding(t, func(says *ciphertoken.Introspection) { says.Session = "session-of-its-own" })
	requireRefused(t, "an upload into another session's conversation", agent.write(t, ownerOfArtifacts("agent", openConversation).one, map[string]any{"name": "log.txt", "content": "log"}),
		http.StatusForbidden, "SESSION_SCOPE", "POST /api/v2/artifacts writes into session "+openConversation)
}

func TestAnUploadAnswersAHiddenOwnerAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	stranger := rig.stranger(t)
	document := map[string]any{"name": "notes.md", "content": "# Notes"}
	for _, owner := range []struct{ name, hidden, missing, code string }{
		{"issue", rig.other, "HIDDEN-99999", "ISSUE_NOT_FOUND"}, {"project", repeatsHidden, "NOSUCH", "PROJECT_NOT_FOUND"},
	} {
		for _, query := range []string{"", "&free_name=true"} {
			what := "an upload" + query + " to one " + owner.name
			hidden := stranger.write(t, ownerOfArtifacts(owner.name, owner.hidden).one+query, document)
			requireRefused(t, what+" that is hidden", hidden, http.StatusNotFound, owner.code)
			requireHiddenAsMissing(t, what, hidden, stranger.write(t, ownerOfArtifacts(owner.name, owner.missing).one+query, document), owner.hidden, owner.missing)
		}
	}
}

func (rig *artifactsRig) upload(t *testing.T, target, key, name, contentType, content string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.uploadNaming(t, target, key, name, contentType, content, nil)
}

func (rig *artifactsRig) uploadNaming(t *testing.T, target, key, name, contentType, content string, named map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, bodyType := &bytes.Buffer{}, "application/json"
	if contentType == "" {
		sent := map[string]any{"name": name, "content": content}
		maps.Copy(sent, named)
		if err := json.NewEncoder(body).Encode(sent); err != nil {
			t.Fatal(err)
		}
	} else {
		var err error
		fields := map[string]string{}
		if name != "" {
			fields["name"] = name
		}
		for field, value := range named {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			fields[field] = string(encoded)
		}
		if body, bodyType, err = apitest.MultipartUpload(fields, cmp.Or(name, "unnamed"), contentType, []byte(content)); err != nil {
			t.Fatal(err)
		}
		written := body.Bytes()
		boundary := bodyType[strings.Index(bodyType, "boundary=")+len("boundary="):]
		body, bodyType = bytes.NewBuffer(bytes.ReplaceAll(written, []byte(boundary), []byte("one-boundary"))), strings.ReplaceAll(bodyType, boundary, "one-boundary")
	}
	request := httptest.NewRequest(http.MethodPost, target, body)
	request.Header.Set("Content-Type", bodyType)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson))
}

// A retry that moves between an old address and the one address is the same write, in both orders.
func TestAnUploadUnderOneKeyIsOneWriteAtTheOldAndTheOneAddress(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	issue, project := ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("project", repeatsOpen)
	for _, owner := range []artifactOwner{issue, project, ownerOfArtifacts("agent", openConversation)} {
		for order, pair := range [][2]string{{owner.old, owner.one}, {owner.one, owner.old}, {owner.one, owner.one}} {
			for form, contentType := range []string{"", "text/plain"} {
				if owner.name == "agent" && contentType == "" {
					continue
				}
				what := fmt.Sprintf("%s, order %d, form %d", owner.name, order, form)
				key, name := uuid.NewString(), fmt.Sprintf("kept-%d-%d.txt", order, form)
				first := rig.upload(t, pair[0], key, name, contentType, "Kept.")
				requireWritten(t, what, first, http.StatusCreated)
				before := rig.stored(t)
				repeat := rig.upload(t, pair[1], key, name, contentType, "Kept.")
				if !isKeptAnswer(repeat, http.StatusCreated) || repeat.Body.String() != first.Body.String() {
					t.Errorf("%s: the repeat answered %d %s, want the kept answer %s", what, repeat.Code, repeat.Body.String(), first.Body.String())
				}
				if after := rig.stored(t); after != before {
					t.Errorf("%s: the repeat took the store from %s to %s", what, before, after)
				}
			}
		}
	}
	key := uuid.NewString()
	requireWritten(t, "the first write", rig.upload(t, issue.one, key, "moved.md", "", "Moved."), http.StatusCreated)
	requireRefused(t, "the same key at another owner", rig.upload(t, project.one, key, "moved.md", "", "Moved."), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
}

// An upload that the old address stored over a file, sent again under its key at the one address, answers what
// was stored and is asked for no token. One that stored nothing is a new upload there.
func TestARepeatAtTheOneAddressIsAskedForATokenOnlyWhereNothingWasStored(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	for _, owner := range []artifactOwner{ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("project", repeatsOpen), ownerOfArtifacts("agent", openConversation)} {
		requireWritten(t, "the file of "+owner.name, rig.upload(t, owner.old, "", "log.txt", "text/plain", "one"), http.StatusCreated)
		key := uuid.NewString()
		second := rig.upload(t, owner.old, key, "log.txt", "text/plain", "two")
		requireWritten(t, "the next version by "+owner.name, second, http.StatusCreated)
		before := rig.stored(t)
		if repeat := rig.upload(t, owner.one, key, "log.txt", "text/plain", "two"); !isKeptAnswer(repeat, http.StatusCreated) || repeat.Body.String() != second.Body.String() {
			t.Errorf("by %s: the repeat answered %d %s, want the kept answer %s", owner.name, repeat.Code, repeat.Body.String(), second.Body.String())
		}
		requireRefused(t, "by "+owner.name+" the same key with a free name", rig.upload(t, owner.one+"&free_name=true", key, "log.txt", "text/plain", "two"), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
		requireRefused(t, "by "+owner.name+" under a new key", rig.upload(t, owner.one, uuid.NewString(), "log.txt", "text/plain", "two"), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
		if after := rig.stored(t); after != before {
			t.Errorf("by %s: the repeats took the store from %s to %s", owner.name, before, after)
		}
	}
	issue, key := ownerOfArtifacts("issue", rig.issue), uuid.NewString()
	apitest.CloseArtifactIssue(t, rig.Handler, rig.issue)
	requireRefused(t, "the first try", rig.upload(t, issue.old, key, "log.txt", "text/plain", "three"), http.StatusConflict, "ISSUE_CLOSED")
	apitest.ChangeIssue(t, rig.Handler, rig.issue, map[string]string{"status": "todo"}, "alice")
	requireRefused(t, "the next try", rig.upload(t, issue.one, key, "log.txt", "text/plain", "three"), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
}

func TestAnUploadToAClosedIssueIsRefusedBeforeItsFileIsRead(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.CloseArtifactIssue(t, rig.Handler, rig.issue)
	for _, query := range []string{"", "&free_name=true"} {
		request := httptest.NewRequest(http.MethodPost, ownerOfArtifacts("issue", rig.issue).one+query, nil)
		answer, read := offered(t, rig.Serve, apitest.WithPerson(request, apitest.BrokerTestPerson))
		requireRefused(t, "an upload to a closed issue"+query, answer, http.StatusConflict, "ISSUE_CLOSED")
		if read != 0 {
			t.Errorf("an upload to a closed issue%s: %d bytes of the file were read, want none", query, read)
		}
	}
}

// The query names exactly one owner, and nothing else of the request names one.
func TestAnUploadNamesItsOneOwnerInTheQueryAlone(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	issue := "issue=" + rig.issue
	before := rig.stored(t)
	for _, refused := range []struct {
		what, query, code string
		words             []string
	}{
		{"no owner", "", "INVALID_QUERY", []string{"issue", "project", "agent"}},
		{"two owners", "?" + issue + "&project=" + repeatsOpen, "INVALID_QUERY", []string{"issue and project"}},
		{"an empty owner", "?issue=", "INVALID_QUERY", []string{"issue"}},
		{"an owner twice", "?" + issue + "&" + issue, "INVALID_QUERY", []string{"issue"}},
		{"no issue, which the list takes", "?issue=none&project=" + repeatsOpen, "INVALID_QUERY", []string{"issue and project"}},
		{"a free name that is neither true nor false", "?free_name=perhaps&" + issue, "INVALID_QUERY", []string{"free_name"}},
		{"ids", "?ids=" + rig.openDocument, "QUERY_KEY_UNKNOWN", []string{"ids"}},
	} {
		requireRefused(t, refused.what, rig.upload(t, "/api/v2/artifacts"+refused.query, "", "new.md", "", "Text."), http.StatusBadRequest, refused.code, refused.words...)
	}
	values := map[string]string{"issue": rig.other, "project": repeatsHidden, "agent": openConversation}
	for _, owner := range []artifactOwner{ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("project", repeatsOpen), ownerOfArtifacts("agent", openConversation)} {
		for field, value := range values {
			for _, contentType := range []string{"", "text/plain"} {
				what := fmt.Sprintf("%s in the body (%q) of an upload by %s", field, contentType, owner.name)
				requireRefused(t, what, rig.uploadNaming(t, owner.one, "", "new.txt", contentType, "Text.", map[string]any{field: value}), http.StatusBadRequest, "INVALID_BODY", field)
			}
		}
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the refusals took the store from %s to %s", before, after)
	}
}

// A file has no count of deletes. An upload of one to a conversation that names a count is answered as one to
// an issue is, at the old address and at the one address.
func TestAFileToAConversationThatNamesACountOfDeletesIsAnsweredAsOneToAnIssue(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	issue, agent := ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("agent", openConversation)
	for index, count := range []struct {
		value  any
		status int
	}{{0, http.StatusCreated}, {5, http.StatusCreated}, {"five", http.StatusBadRequest}, {1.5, http.StatusBadRequest}} {
		for at, addresses := range [][2]string{{issue.old, agent.old}, {issue.one, agent.one}} {
			name, named := fmt.Sprintf("log-%d-%d.txt", index, at), map[string]any{"delete_count": count.value}
			ofIssue, ofAgent := rig.uploadNaming(t, addresses[0], "", name, "text/plain", "log", named), rig.uploadNaming(t, addresses[1], "", name, "text/plain", "log", named)
			if ofIssue.Code != count.status || ofAgent.Code != count.status {
				t.Errorf("a count of deletes of %v: answered %d %s at %s\nand %d %s at %s, want %d", count.value,
					ofIssue.Code, ofIssue.Body.String(), addresses[0], ofAgent.Code, ofAgent.Body.String(), addresses[1], count.status)
			}
			if count.status != http.StatusCreated {
				requireAnsweredAlike(t, fmt.Sprintf("a count of deletes of %v", count.value), ofIssue, ofAgent)
			}
		}
	}
}
