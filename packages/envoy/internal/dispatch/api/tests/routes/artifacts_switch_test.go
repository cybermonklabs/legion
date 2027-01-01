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
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const hiddenConversation, openConversation = "01a1058e-f14f-7684-87eb-3dc885955552", "01a1058e-f14f-7684-87eb-3dc885955553"

type artifactOwner struct{ name, old, one string }

func ownerOfArtifacts(name, value string) artifactOwner {
	old := map[string]string{"issue": "issues", "project": "projects", "agent": "agents"}[name]
	return artifactOwner{name, "/api/v2/" + old + "/" + value + "/artifacts", "/api/v2/artifacts?" + name + "=" + value}
}

type artifactsRig struct {
	*switchRig
	hiddenDocument, openDocument string
}

func newArtifactsRig(t *testing.T) *artifactsRig {
	t.Helper()
	rig := &artifactsRig{switchRig: newSwitchRigOn(t, apptest.RegisterModules)}
	document := func(project string) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where project_key = $1 and issue_key is null`, project).Scan(&id); err != nil {
			t.Fatalf("read the document of the project %s: %v", project, err)
		}
		return id
	}
	rig.hiddenDocument, rig.openDocument = document(repeatsHidden), document(repeatsOpen)
	apitest.SeedSession(t, rig.Database, hiddenConversation, repeatsHidden)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	return rig
}

func (rig *artifactsRig) stored(t *testing.T) string {
	t.Helper()
	var artifacts, versions, events int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from artifacts), (select count(*) from artifact_versions), (select count(*) from events)`).
		Scan(&artifacts, &versions, &events); err != nil {
		t.Fatalf("count what the store holds: %v", err)
	}
	return fmt.Sprintf("%d artifacts, %d versions, %d events", artifacts, versions, events)
}

type artifactSender struct {
	rig    *artifactsRig
	caller *testserver.BrokerCaller
	token  string
}

func (rig *artifactsRig) holding(t *testing.T, shape func(*ciphertoken.Introspection)) artifactSender {
	t.Helper()
	sender := artifactSender{rig, testserver.NewBrokerCaller(t), "token-" + uuid.NewString()}
	says := apitest.PersonScopedTokenAnswer(sender.caller.Jkt)
	says.Session = "ses-" + uuid.NewString()
	shape(&says)
	rig.Broker.Says(sender.token, says)
	return sender
}

func (sender artifactSender) read(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	return sender.rig.Serve(sender.caller.Presenting(t, http.MethodGet, target, sender.token, nil))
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

type artifactsPage struct {
	Items json.RawMessage
	Total int
}

func requireAnsweredAlike(t *testing.T, what string, old, one *httptest.ResponseRecorder) {
	t.Helper()
	same := old.Code == one.Code && old.Body.String() == one.Body.String()
	if old.Code == http.StatusOK && one.Code == http.StatusOK {
		before, after := apitest.DecodeBody[artifactsPage](t, old), apitest.DecodeBody[artifactsPage](t, one)
		same = before.Total == after.Total && bytes.Equal(before.Items, after.Items)
	}
	if !same {
		t.Errorf("%s: the one address answered %d %s\nthe old one answered %d %s", what, one.Code, one.Body.String(), old.Code, old.Body.String())
	}
}

func namingTheOneAddress(old *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	named := httptest.NewRecorder()
	named.Code = old.Code
	named.Body.WriteString(strings.ReplaceAll(old.Body.String(), "POST /api/v2/agents/{session_id}/artifacts writes", "POST /api/v2/artifacts writes"))
	return named
}

// A token of one project reads and writes nothing of another through the query of the one address. Its
// uploads are refused before a byte of the file is asked for, as at the old addresses.
func TestATokenOfOneProjectReachesNoOtherAtTheOneAddressOfArtifacts(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	agent := rig.holding(t, func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsOpen}
	})
	before := rig.stored(t)
	for _, owner := range []artifactOwner{
		ownerOfArtifacts("issue", rig.other), ownerOfArtifacts("project", repeatsHidden), ownerOfArtifacts("agent", hiddenConversation),
	} {
		for _, query := range []string{"", "&slug=notes-md"} {
			old, one := agent.read(t, owner.old+"?limit=10"+query), agent.read(t, owner.one+"&limit=10"+query)
			requireAnsweredAlike(t, "a list by "+owner.name+query, old, one)
			if one.Code == http.StatusOK && apitest.DecodeBody[artifactsPage](t, one).Total != 0 {
				t.Errorf("a list by %s%s holds what the token may not read: %s", owner.name, query, one.Body.String())
			}
		}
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
	named := agent.read(t, "/api/v2/artifacts?ids="+rig.hiddenDocument+","+rig.openDocument)
	if page := apitest.DecodeBody[artifactsPage](t, named); named.Code != http.StatusOK || page.Total != 1 ||
		strings.Contains(named.Body.String(), rig.hiddenDocument) || !strings.Contains(named.Body.String(), rig.openDocument) {
		t.Errorf("ids= of both projects answered %d %s, want the one document of the token's own project", named.Code, named.Body.String())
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

func TestTheOneAddressOfArtifactsAnswersAHiddenOwnerAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "stranger@example.com", "full", "")
	stranger := rig.holding(t, func(says *ciphertoken.Introspection) {
		says.Person, says.Projects = "stranger@example.com", []string{repeatsOpen}
	})
	document := map[string]any{"name": "notes.md", "content": "# Notes"}
	absent, past := uuid.NewString(), "as_of="+url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))+"&"
	for _, target := range []struct {
		name, hidden, missing string
		status                int
		code                  string
	}{
		{"an issue", "issue=" + rig.other, "issue=HIDDEN-99999", http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"a project", "project=" + repeatsHidden, "project=NOSUCH", http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"a project's own artifacts", "issue=none&project=" + repeatsHidden, "issue=none&project=NOSUCH", http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"a conversation", "agent=" + hiddenConversation, "agent=" + absent, http.StatusOK, ""},
		{"an artifact", "ids=" + rig.hiddenDocument, "ids=" + absent, http.StatusOK, ""},
		{"an issue at a past time", past + "issue=" + rig.other, past + "issue=HIDDEN-99999", http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"a project at a past time", past + "project=" + repeatsHidden, past + "project=NOSUCH", http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"a conversation at a past time", past + "slug=notes-md&agent=" + hiddenConversation, past + "slug=notes-md&agent=" + absent, http.StatusOK, ""},
		{"an artifact at a past time", past + "ids=" + rig.hiddenDocument, past + "ids=" + absent, http.StatusOK, ""},
	} {
		named := func(answer *httptest.ResponseRecorder, query string) string {
			value := query[strings.LastIndex(query, "=")+1:]
			return fmt.Sprintln(answer.Code, withoutRequestID(answer.Header()), strings.ReplaceAll(answer.Body.String(), value, "{it}"))
		}
		hidden, missing := stranger.read(t, "/api/v2/artifacts?"+target.hidden), stranger.read(t, "/api/v2/artifacts?"+target.missing)
		if hidden.Code != target.status || apitest.RefusalCode(hidden.Body.Bytes()) != target.code {
			t.Errorf("the list of %s that is hidden: answered %d %s, want %d %s", target.name, hidden.Code, hidden.Body.String(), target.status, target.code)
		}
		if at, of := named(hidden, target.hidden), named(missing, target.missing); at != of {
			t.Errorf("the list of %s that is hidden: %s\none that is not there: %s", target.name, at, of)
		}
		if target.status == http.StatusOK || strings.HasPrefix(target.hidden, "issue=none") || strings.HasPrefix(target.hidden, past) {
			continue
		}
		for _, dry := range []string{"", "&dry_run=true"} {
			hidden, missing := stranger.write(t, "/api/v2/artifacts?"+target.hidden+dry, document), stranger.write(t, "/api/v2/artifacts?"+target.missing+dry, document)
			requireRefused(t, "an upload to "+target.name+" that is hidden"+dry, hidden, target.status, target.code)
			if at, of := named(hidden, target.hidden), named(missing, target.missing); at != of {
				t.Errorf("an upload%s to %s that is hidden: %s\nto one that is not there: %s", dry, target.name, at, of)
			}
		}
	}
}

func (rig *artifactsRig) upload(t *testing.T, target, key, name, contentType, content string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.uploadNaming(t, target, key, name, contentType, content, nil)
}

func documentToken(token string) map[string]any {
	return map[string]any{"precondition": map[string]any{"document": token}}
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

// A retry that moves between an old address and the one address is the same write, in both orders. A
// conversation's old address is another route than its case, so there the moved retry is refused.
func TestAnUploadUnderOneKeyIsOneWriteAtTheOldAndTheOneAddress(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	issue, project := ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("project", repeatsOpen)
	for _, owner := range []artifactOwner{issue, project} {
		for order, pair := range [][2]string{{owner.old, owner.one}, {owner.one, owner.old}, {owner.one, owner.one}} {
			for form, contentType := range []string{"", "text/plain"} {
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

	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	agent, moved := ownerOfArtifacts("agent", openConversation), uuid.NewString()
	requireWritten(t, "a conversation's file", rig.upload(t, agent.old, moved, "log.txt", "text/plain", "Kept."), http.StatusCreated)
	before := rig.stored(t)
	requireRefused(t, "the same key at the one address", rig.upload(t, agent.one, moved, "log.txt", "text/plain", "Kept."), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	if after := rig.stored(t); after != before {
		t.Errorf("a conversation's moved retry took the store from %s to %s", before, after)
	}
}

func TestAnUploadUnderANameThatTheOwnerHoldsIsItsNextVersion(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	type uploaded struct {
		Artifact struct {
			ID, Kind      string
			VersionCount  int `json:"version_count"`
			LatestVersion int `json:"latest_version"`
		}
	}
	for _, owner := range []artifactOwner{
		ownerOfArtifacts("issue", rig.issue), ownerOfArtifacts("project", repeatsOpen), ownerOfArtifacts("agent", openConversation),
	} {
		first := rig.upload(t, owner.one, "", "log.txt", "text/plain", "one")
		second := rig.upload(t, owner.one, "", "log.txt", "text/plain", "two")
		requireWritten(t, "the first upload by "+owner.name, first, http.StatusCreated)
		requireWritten(t, "the second upload by "+owner.name, second, http.StatusCreated)
		was, is := apitest.DecodeBody[uploaded](t, first).Artifact, apitest.DecodeBody[uploaded](t, second).Artifact
		if was.ID == "" || is.ID != was.ID || is.Kind != "file" || is.VersionCount != 2 {
			t.Errorf("by %s: the second upload answered %+v after %+v, want the same file with two versions", owner.name, is, was)
		}
	}
}

func TestAnUploadToAClosedIssueIsRefusedBeforeItsFileIsRead(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.CloseArtifactIssue(t, rig.Handler, rig.issue)
	for _, dry := range []string{"", "&dry_run=true"} {
		request := httptest.NewRequest(http.MethodPost, ownerOfArtifacts("issue", rig.issue).one+dry, nil)
		answer, read := offered(t, rig.Serve, apitest.WithPerson(request, apitest.BrokerTestPerson))
		requireRefused(t, "an upload to a closed issue"+dry, answer, http.StatusConflict, "ISSUE_CLOSED")
		if read != 0 {
			t.Errorf("an upload to a closed issue%s: %d bytes of the file were read, want none", dry, read)
		}
	}
}

// A delegated token, which may read and compute and write almost nothing, asks for a dry run of each
// form of upload, to no owner and to each owner, and the store holds afterwards what it held before.
func TestADryRunOfAnUploadWritesNothingAndATokenThatMayOnlyComputeMayAskIt(t *testing.T) {
	t.Parallel()
	delegation := testserver.NewDelegationAPIRig(t)
	project := testserver.SeedProject(t, delegation.BrokerTokenRig, "ACME", "Dry runs")
	rig := &artifactsRig{switchRig: &switchRig{BrokerTokenRig: delegation.BrokerTokenRig, issue: project.Issue}}
	for _, conversation := range []string{delegation.Subject, openConversation} {
		apitest.SeedSession(t, rig.Database, conversation, project.Key)
	}
	document := map[string]any{"name": "tried.md", "content": "1. one\n1. two\n"}
	issue := ownerOfArtifacts("issue", rig.issue)
	old, one := delegation.Send(t, http.MethodPost, issue.old, document, uuid.NewString()), delegation.Send(t, http.MethodPost, issue.one, document, uuid.NewString())
	requireAnsweredAlike(t, "the upload itself by a delegated token", old, one)
	if one.Code != http.StatusForbidden {
		t.Errorf("the upload itself by a delegated token: answered %d %s, want 403", one.Code, one.Body.String())
	}
	type stored struct{ Kind, MIME, Markdown string }
	before := rig.stored(t)
	for name, query := range map[string]string{
		"no owner": "", "an issue": "&issue=" + rig.issue, "a project": "&project=" + project.Key,
		"its own conversation": "&agent=" + delegation.Subject, "the conversation of another session": "&agent=" + openConversation,
	} {
		target := "/api/v2/artifacts?dry_run=true" + query
		conversation := strings.HasPrefix(query, "&agent=")
		if !conversation {
			answer := delegation.Send(t, http.MethodPost, target, document, "")
			if got := apitest.DecodeBody[stored](t, answer); answer.Code != http.StatusOK || got != (stored{Kind: "doc", Markdown: "1. one\n2. two\n"}) {
				t.Errorf("a document in JSON to %s: answered %d %s", name, answer.Code, answer.Body.String())
			}
		}
		for _, file := range []struct {
			name, contentType, content string
			want                       stored
		}{
			{"tried-too.md", "text/markdown", "* one\n", stored{Kind: "doc", Markdown: "- one\n"}},
			{"tried.txt", "text/plain", "plain", stored{Kind: "file", MIME: "text/plain"}},
			{"tried.png", "image/png", string(apitest.PngBytes("pixels")), stored{Kind: "image", MIME: "image/png"}},
		} {
			answer := rig.Serve(delegation.Caller.PresentingUpload(t, target, delegation.Token, file.name, file.contentType, []byte(file.content)))
			if file.want.Kind == "doc" && conversation {
				requireRefused(t, "a document to "+name, answer, http.StatusBadRequest, "ARTIFACT_INPUT")
				continue
			}
			if got := apitest.DecodeBody[stored](t, answer); answer.Code != http.StatusOK || got != file.want {
				t.Errorf("%s to %s: answered %d %s, want %+v", file.name, name, answer.Code, answer.Body.String(), file.want)
			}
		}
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the dry runs took the store from %s to %s", before, after)
	}
}

// A token that may only read is refused a dry run as it is each round trip that a dry run replaces.
func TestADryRunRefusesATokenThatMayOnlyReadAsTheRoundTripsDo(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	reader := rig.holding(t, readsAlone)
	trip := reader.write(t, "/api/v2/markdown-round-trips", map[string]any{"markdown": "one"})
	for _, query := range []string{"", "&issue=" + rig.issue, "&project=" + repeatsOpen} {
		tried := reader.write(t, "/api/v2/artifacts?dry_run=true"+query, map[string]any{"name": "tried.md", "content": "one"})
		requireRefused(t, "a dry run"+query, tried, http.StatusForbidden, "READ_ONLY_TOKEN")
		requireAnsweredAlike(t, "a dry run"+query, trip, tried)
	}
}

func (rig *artifactsRig) dryRun(t *testing.T, query, kind, name, text string) *httptest.ResponseRecorder {
	t.Helper()
	contentType := ""
	if kind == "file" {
		contentType = "text/markdown"
	}
	return rig.upload(t, "/api/v2/artifacts?dry_run=true"+query, "", name, contentType, text)
}

func requireSameRefusal(t *testing.T, what string, want, got *httptest.ResponseRecorder) {
	t.Helper()
	type refusal struct{ Code, Error string }
	if of, is := apitest.DecodeBody[refusal](t, want), apitest.DecodeBody[refusal](t, got); got.Code != want.Code || is != of ||
		got.Header().Get(contracts.TextRefusalHeader) != want.Header().Get(contracts.TextRefusalHeader) {
		t.Errorf("%s: answered %d %+v, %s %q\nwant %d %+v, %q", what, got.Code, is, contracts.TextRefusalHeader, got.Header().Get(contracts.TextRefusalHeader),
			want.Code, of, want.Header().Get(contracts.TextRefusalHeader))
	}
}

// Each text that the round trips refuse or store, a dry run without an owner refuses or answers alike,
// as a new document and as a replacement. With an owner, the name alone says which of the two it is,
// and a blank text over a document is refused in the words of the upload.
func TestADryRunJudgesATextAsTheRoundTripsDo(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	roundTrip := func(t *testing.T, kind, text string, newDocument bool) *httptest.ResponseRecorder {
		t.Helper()
		pattern, body := "/api/v2/markdown-round-trips", map[string]any{"markdown": text, "new_document": newDocument}
		if kind == "file" {
			pattern, body = "/api/v2/markdown-file-round-trips", map[string]any{"file": []byte(text), "new_document": newDocument}
		}
		return rig.AsPerson(t, http.MethodPost, pattern, body)
	}
	minted := func(t *testing.T, answer *httptest.ResponseRecorder) string {
		t.Helper()
		return mintedBlockID.ReplaceAllString(apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answer).Markdown, "#minted")
	}
	requireWritten(t, "the document to replace", rig.upload(t, ownerOfArtifacts("issue", rig.issue).one, "", "held.md", "", "Held."), http.StatusCreated)
	before := rig.stored(t)
	for _, test := range testserver.RoundTripRefusals(t) {
		for _, kind := range test.Sent {
			for _, newDocument := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, new_document %v", test.Name, kind, newDocument), func(t *testing.T) {
					want := roundTrip(t, kind, test.Text, newDocument)
					name := "held.md"
					if newDocument {
						name = "not-held.md"
					}
					blankOverHeld := !newDocument && kind == "inline" && strings.TrimSpace(test.Text) == ""
					for what, got := range map[string]*httptest.ResponseRecorder{
						"without an owner": rig.dryRun(t, fmt.Sprintf("&new_document=%v", newDocument), kind, "", test.Text),
						"with an issue":    rig.dryRun(t, "&issue="+rig.issue, kind, name, test.Text),
					} {
						if blankOverHeld && what == "with an issue" {
							requireSameRefusal(t, what, rig.upload(t, ownerOfArtifacts("issue", rig.issue).one, "", name, "", test.Text), got)
						} else if want.Code != http.StatusOK {
							requireSameRefusal(t, what, want, got)
						} else if got.Code != http.StatusOK || minted(t, got) != minted(t, want) {
							t.Errorf("%s: answered %d %.300s, want the round trip's %.300s", what, got.Code, got.Body.String(), want.Body.String())
						}
					}
				})
			}
		}
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the dry runs took the store from %s to %s", before, after)
	}
}

// What an upload names of the version that it replaces, a dry run with an owner judges as the upload
// does, and writes nothing: the token, the count of deletes, and the form of both.
func TestADryRunJudgesTheTokenAndTheCountOfDeletesAsTheUploadDoes(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	issue := "issue=" + rig.issue
	for _, held := range []struct{ name, contentType string }{{"held.md", ""}, {"held.txt", "text/plain"}} {
		requireWritten(t, held.name, rig.upload(t, "/api/v2/artifacts?"+issue, "", held.name, held.contentType, "Held."), http.StatusCreated)
	}
	before, old := rig.stored(t), apitest.FileVersionTokenOf([]byte("an older version"))
	for _, refused := range []struct {
		what, name, contentType string
		status                  int
		named                   map[string]any
	}{
		{"an old token of a document", "held.md", "", http.StatusConflict, documentToken(old)},
		{"an old token of a file", "held.txt", "text/plain", http.StatusConflict, documentToken(old)},
		{"a token under a new name of a document", "new.md", "", http.StatusConflict, documentToken(old)},
		{"a token under a new name of a file", "new.txt", "text/plain", http.StatusConflict, documentToken(old)},
		{"a token that no version has", "held.md", "", http.StatusConflict, documentToken("held")},
		{"a precondition with no token", "held.md", "", http.StatusBadRequest, documentToken("")},
		{"a count of deletes that no read gave", "held.md", "", http.StatusBadRequest, map[string]any{"delete_count": 5}},
	} {
		upload := rig.uploadNaming(t, "/api/v2/artifacts?"+issue, "", refused.name, refused.contentType, "Sent.", refused.named)
		if upload.Code != refused.status {
			t.Errorf("%s: the upload answered %d %s, want %d", refused.what, upload.Code, upload.Body.String(), refused.status)
		}
		requireAnsweredAlike(t, refused.what, upload, rig.uploadNaming(t, "/api/v2/artifacts?dry_run=true&"+issue, "", refused.name, refused.contentType, "Sent.", refused.named))
	}
	read := apitest.DecodeBody[struct{ Items []struct{ Token string } }](t, rig.AsPerson(t, http.MethodGet, "/api/v2/artifacts?"+issue+"&slug=held.md&include=text", nil)).Items[0].Token
	current := documentToken(read)
	current["delete_count"] = 0
	if tried := rig.uploadNaming(t, "/api/v2/artifacts?dry_run=true&"+issue, "", "held.md", "", "Sent.", current); tried.Code != http.StatusOK {
		t.Errorf("a dry run over the version that it names: answered %d %s, want 200", tried.Code, tried.Body.String())
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the uploads and the dry runs took the store from %s to %s", before, after)
	}
}

// What a dry run refuses for the name, the kind and the query, the upload refuses in the same words.
func TestADryRunRefusesWhatTheUploadRefusesForItsNameAndItsKind(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	apitest.SeedSession(t, rig.Database, openConversation, repeatsOpen)
	issue, agent := "issue="+rig.issue, "agent="+openConversation
	for _, held := range []struct{ name, contentType, content string }{{"held.md", "", "Held."}, {"held.txt", "text/plain", "held"}} {
		requireWritten(t, held.name, rig.upload(t, "/api/v2/artifacts?"+issue, "", held.name, held.contentType, held.content), http.StatusCreated)
	}
	before := rig.stored(t)
	for _, refused := range []struct{ what, owner, name, contentType, content, code string }{
		{"no name", issue, "", "", "Text.", "INVALID_ARTIFACT"},
		{"a file over a document", issue, "held.md", "text/plain", "plain", "ARTIFACT_KIND_MISMATCH"},
		{"a document over a file", issue, "held.txt", "", "Text.", "ARTIFACT_KIND_MISMATCH"},
		{"a file under the name of the plan", issue, "plan.md", "text/plain", "plain", "ARTIFACT_ROLE_NAME"},
		{"a document that would hold the decisions", issue, "decisions.md", "", "Text.", "DECISIONS_ARE_NODES"},
		{"a document in a conversation", agent, "notes.md", "text/markdown", "Text.", "ARTIFACT_INPUT"},
		{"a blank text over a document", issue, "held.md", "", " \n", "ARTIFACT_INPUT"},
	} {
		upload := rig.upload(t, "/api/v2/artifacts?"+refused.owner, "", refused.name, refused.contentType, refused.content)
		dry := rig.upload(t, "/api/v2/artifacts?dry_run=true&"+refused.owner, "", refused.name, refused.contentType, refused.content)
		if upload.Code/100 != 4 || refused.code != "" && apitest.RefusalCode(upload.Body.Bytes()) != refused.code {
			t.Errorf("%s: the upload answered %d %s, want the refusal %s", refused.what, upload.Code, upload.Body.String(), refused.code)
		}
		requireSameRefusal(t, refused.what, upload, dry)
	}
	for _, refused := range []struct {
		what, query, code string
		words             []string
	}{
		{"no owner", "", "INVALID_QUERY", []string{"issue", "project", "agent"}},
		{"two owners", "?" + issue + "&project=" + repeatsOpen, "INVALID_QUERY", []string{"issue and project"}},
		{"an empty owner", "?issue=", "INVALID_QUERY", []string{"issue"}},
		{"an owner twice", "?" + issue + "&" + issue, "INVALID_QUERY", []string{"issue"}},
		{"new_document with an owner", "?dry_run=true&new_document=true&" + issue, "INVALID_QUERY", []string{"new_document"}},
		{"new_document without a dry run", "?new_document=true&" + issue, "INVALID_QUERY", []string{"new_document"}},
		{"a dry run that is neither true nor false", "?dry_run=yes&" + issue, "INVALID_QUERY", []string{"dry_run"}},
		{"ids", "?ids=" + rig.openDocument, "QUERY_KEY_UNKNOWN", []string{"ids"}},
	} {
		requireRefused(t, refused.what, rig.upload(t, "/api/v2/artifacts"+refused.query, "", "new.md", "", "Text."), http.StatusBadRequest, refused.code, refused.words...)
	}
	if after := rig.stored(t); after != before {
		t.Errorf("the refusals took the store from %s to %s", before, after)
	}
}
