//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const hiddenConversation = "01a1058e-f14f-7684-87eb-3dc885955552"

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

func (rig *artifactsRig) hiddenOwners() []artifactOwner {
	return []artifactOwner{ownerOfArtifacts("issue", rig.other), ownerOfArtifacts("project", repeatsHidden), ownerOfArtifacts("agent", hiddenConversation)}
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

// A token of one project reads nothing of another through the query of the one address.
func TestATokenOfOneProjectListsNoArtifactOfAnother(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	agent := rig.holding(t, func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsOpen}
	})
	for _, owner := range rig.hiddenOwners() {
		for _, query := range []string{"", "&slug=notes-md"} {
			old, one := agent.read(t, owner.old+"?limit=10"+query), agent.read(t, owner.one+"&limit=10"+query)
			requireAnsweredAlike(t, "a list by "+owner.name+query, old, one)
			if one.Code == http.StatusOK && apitest.DecodeBody[artifactsPage](t, one).Total != 0 {
				t.Errorf("a list by %s%s holds what the token may not read: %s", owner.name, query, one.Body.String())
			}
		}
	}
	named := agent.read(t, "/api/v2/artifacts?ids="+rig.hiddenDocument+","+rig.openDocument)
	if page := apitest.DecodeBody[artifactsPage](t, named); named.Code != http.StatusOK || page.Total != 1 ||
		strings.Contains(named.Body.String(), rig.hiddenDocument) || !strings.Contains(named.Body.String(), rig.openDocument) {
		t.Errorf("ids= of both projects answered %d %s, want the one document of the token's own project", named.Code, named.Body.String())
	}
}

func (rig *artifactsRig) stranger(t *testing.T) artifactSender {
	t.Helper()
	testserver.SeedMember(t, rig.Database, rig.Deps, "stranger@example.com", "full", "")
	return rig.holding(t, func(says *ciphertoken.Introspection) {
		says.Person, says.Projects = "stranger@example.com", []string{repeatsOpen}
	})
}

func requireHiddenAsMissing(t *testing.T, what string, hidden, missing *httptest.ResponseRecorder, hiddenName, missingName string) {
	t.Helper()
	named := func(answer *httptest.ResponseRecorder, value string) string {
		return fmt.Sprintln(answer.Code, withoutRequestID(answer.Header()), strings.ReplaceAll(answer.Body.String(), value, "{it}"))
	}
	if at, of := named(hidden, hiddenName), named(missing, missingName); at != of {
		t.Errorf("%s that is hidden: %s\none that is not there: %s", what, at, of)
	}
}

func TestTheListOfArtifactsAnswersAHiddenOwnerAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newArtifactsRig(t)
	stranger := rig.stranger(t)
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
		hidden, missing := stranger.read(t, "/api/v2/artifacts?"+target.hidden), stranger.read(t, "/api/v2/artifacts?"+target.missing)
		if hidden.Code != target.status || apitest.RefusalCode(hidden.Body.Bytes()) != target.code {
			t.Errorf("the list of %s that is hidden: answered %d %s, want %d %s", target.name, hidden.Code, hidden.Body.String(), target.status, target.code)
		}
		value := func(query string) string { return query[strings.LastIndex(query, "=")+1:] }
		requireHiddenAsMissing(t, "the list of "+target.name, hidden, missing, value(target.hidden), value(target.missing))
	}
}
