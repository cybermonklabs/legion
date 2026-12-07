package api

//ci:reads packages/envoy/internal/agenttoken/testdata/whoami-*.json TestWhoamiAnswersTheTokenAndTheProjectsItSees

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The projects of TestWhoamiAnswersTheTokenAndTheProjectsItSees' world, beside the people of the
// row-security world (seedRLSPeople).
const (
	// whoamiPrivate is private, owned by rlsOwner, and its access list names rlsMember, a full
	// member, and rlsListed, a limited member.
	whoamiPrivate = "PRIV"
	// whoamiPublic is public and its access list names nobody, so no limited member sees it.
	whoamiPublic = "PUB"
)

// whoamiSharedToken is the deployment's shared agent token newRLSServer configures.
const whoamiSharedToken = "agent-token"

// whoamiFixtures is where TestWhoamiAnswersTheTokenAndTheProjectsItSees keeps each answer it
// captured, as whoami-<row>.json: the answers internal/agenttoken's tests have their stand-in
// Dispatch give (dispatch://INFRA-8301, task a-admission).
var whoamiFixtures = filepath.Join("..", "..", "agenttoken", "testdata")

// whoamiWant is what one credential's GET /api/v1/whoami and GET /api/v2/me must both answer:
// the id of the personal token it presents ("" for null), the key of each project it sees, in
// order, and the scopes it holds (nil leaves them unread).
type whoamiWant struct {
	tokenID  string
	projects []string
	scopes   []string
}

// TestWhoamiAnswersTheTokenAndTheProjectsItSees: GET /api/v1/whoami and its successor GET
// /api/v2/me answer every credential that is not a browser session the id of the personal agent
// token it presents (token_id, null for every other credential) and the key of each project it
// sees at the moment of the request (projects, sorted, never null), which an Envoy listener in
// edge mode reads to admit an agent token with no project list of its own. The world holds a
// private project PRIV, owned by alice, whose access list names bob, a full member, and liam, a
// limited member, and a public project PUB whose list names nobody. Rows:
//
//   - full-member: bob's token listing PRIV answers its id and [PRIV PUB];
//   - project-off-list: the same token once PRIV leaves its list answers [PUB];
//   - access-lost: the same token, listing PRIV again, once bob leaves PRIV's access list answers
//     [PUB];
//   - limited-member: liam's token listing PRIV answers [PRIV] alone, since PUB's list does not
//     name him;
//   - empty-list: alice's token listing nothing answers no private project, though she owns PRIV;
//   - revoked: bob's token, revoked, answers 401 TOKEN_REVOKED;
//   - read-only: alice's read-only token listing PRIV answers its id, the scope read and [PRIV
//     PUB];
//   - shared and broker: the shared token and alice's broker token listing PRIV answer a null
//     token_id and the projects each sees, [PUB] and [PRIV PUB].
//
// Beside the rows: while no project is private the shared token sees every project, read from
// the projects table (model.Viewer.SeesEveryProject); a person at a browser is answered whoami's
// browser body with neither field, and GET /api/v2/me's one shape with a null token_id and the
// projects the person sees.
//
// Each row's GET /api/v1/whoami answer is the fixture internal/agenttoken/testdata/whoami-<row>.json,
// with each minted token's id read as the stand-in id its row names, which -update
// (updateFixtures) writes and every other run requires.
func TestWhoamiAnswersTheTokenAndTheProjectsItSees(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	world := &rlsWorld{broker: ciphertokentest.NewStubBroker(t), caller: newBrokerCaller(t)}
	world.rlsServer = newRLSServer(t, database, rlsServerConfig{broker: world.broker})
	for _, project := range []string{whoamiPrivate, whoamiPublic} {
		world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	shared := world.personal(whoamiSharedToken)
	requireWhoami(t, "the shared token while no project is private", shared, whoamiWant{projects: []string{whoamiPrivate, whoamiPublic}})
	listOnProject(t, database, whoamiPrivate, "person", rlsMember)
	listOnProject(t, database, whoamiPrivate, "person", rlsListed)
	makeRLSPrivate(t, database, world.deps.Events, whoamiPrivate)

	alice, bob, liam := world.browser(rlsOwner), world.browser(rlsMember), world.browser(rlsListed)
	mint := func(send rlsSend, name string, scopes, projects []string) createAgentTokenResponse {
		t.Helper()
		minted := send(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "scopes": scopes, "projects": projects})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		token := decodeBody[createAgentTokenResponse](t, minted)
		if token.Token == "" || token.ID == "" || !slices.Equal(token.Projects, projects) {
			t.Fatalf("mint %s = %s, want a token and its id listing %v", name, minted.Body.String(), projects)
		}
		return token
	}
	setList := func(token createAgentTokenResponse, projects []string) {
		t.Helper()
		if changed := bob(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.ID, map[string]any{"projects": projects}); changed.Code != http.StatusOK {
			t.Fatalf("list %v on %s: status=%d body=%s", projects, token.Name, changed.Code, changed.Body.String())
		}
	}
	person := []string{model.ScopePerson}
	both := []string{whoamiPrivate, whoamiPublic}
	// Each personal token a row presents and the id its fixture names in place of the one this
	// run minted: a UUID, as agent_tokens.id is, the same in every run.
	standIns := map[string]string{}

	full := mint(bob, "full member's", person, []string{whoamiPrivate})
	standIns[full.ID] = "00000000-0000-4000-8000-000000000001"
	fullMember := world.personal(full.Token)
	requireWhoamiFixture(t, "full-member", requireWhoami(t, "full-member", fullMember, whoamiWant{full.ID, both, person}), standIns)
	setList(full, []string{})
	requireWhoamiFixture(t, "project-off-list", requireWhoami(t, "project-off-list", fullMember, whoamiWant{full.ID, []string{whoamiPublic}, person}), standIns)
	setList(full, []string{whoamiPrivate})
	requireWhoami(t, "the full member's token listing PRIV again", fullMember, whoamiWant{full.ID, both, person})
	if _, err := database.Pool.Exec(context.Background(), `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
		whoamiPrivate, rlsMember); err != nil {
		t.Fatalf("take %s off %s's access list: %v", rlsMember, whoamiPrivate, err)
	}
	requireWhoamiFixture(t, "access-lost", requireWhoami(t, "access-lost", fullMember, whoamiWant{full.ID, []string{whoamiPublic}, person}), standIns)

	limited := mint(liam, "limited member's", person, []string{whoamiPrivate})
	standIns[limited.ID] = "00000000-0000-4000-8000-000000000002"
	requireWhoamiFixture(t, "limited-member", requireWhoami(t, "limited-member", world.personal(limited.Token),
		whoamiWant{limited.ID, []string{whoamiPrivate}, person}), standIns)

	unlisted := mint(alice, "listing nothing", person, []string{})
	standIns[unlisted.ID] = "00000000-0000-4000-8000-000000000003"
	requireWhoamiFixture(t, "empty-list", requireWhoami(t, "empty-list", world.personal(unlisted.Token),
		whoamiWant{unlisted.ID, []string{whoamiPublic}, person}), standIns)

	if revoked := bob(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+full.ID, nil); revoked.Code != http.StatusNoContent {
		t.Fatalf("revoke the full member's token: status=%d body=%s", revoked.Code, revoked.Body.String())
	}
	requireWhoamiFixture(t, "revoked", requireWhoamiRefused(t, "revoked", fullMember), standIns)

	reader := mint(alice, "read only", []string{model.ScopeRead}, []string{whoamiPrivate})
	standIns[reader.ID] = "00000000-0000-4000-8000-000000000004"
	requireWhoamiFixture(t, "read-only", requireWhoami(t, "read-only", world.personal(reader.Token),
		whoamiWant{reader.ID, both, []string{model.ScopeRead}}), standIns)

	requireWhoamiFixture(t, "shared", requireWhoami(t, "shared", shared, whoamiWant{projects: []string{whoamiPublic}, scopes: []string{}}), standIns)
	requireWhoamiFixture(t, "broker", requireWhoami(t, "broker", world.brokered(world.personToken(rlsOwner, whoamiPrivate)),
		whoamiWant{projects: both, scopes: person}), standIns)

	t.Run("a person at a browser", func(t *testing.T) {
		browser := alice(t, http.MethodGet, "/api/v1/whoami", nil)
		fields := decodeBody[map[string]json.RawMessage](t, browser)
		if _, named := fields["token_id"]; browser.Code != http.StatusOK || named || fields["projects"] != nil || string(fields["kind"]) != `"user"` {
			t.Errorf("GET /api/v1/whoami at alice's browser = %d %s, want whoami's browser body, which names neither token_id nor projects", browser.Code, browser.Body.String())
		}
		me := alice(t, http.MethodGet, "/api/v2/me", nil)
		if me.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me at alice's browser: status=%d body=%s", me.Code, me.Body.String())
		}
		if why := whoamiFieldsDiffer(decodeBody[map[string]json.RawMessage](t, me), "user", whoamiWant{projects: both}); why != "" {
			t.Errorf("GET /api/v2/me at alice's browser = %s: %s", me.Body.String(), why)
		}
	})
}

// requireWhoami fails t unless GET /api/v1/whoami and GET /api/v2/me each answer send's caller 200,
// as an agent, with want's token_id, projects and scopes, and answers the GET /api/v1/whoami body.
func requireWhoami(t *testing.T, row string, send rlsSend, want whoamiWant) []byte {
	t.Helper()
	var whoami []byte
	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		answer := send(t, http.MethodGet, path, nil)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s, want 200", row, path, answer.Code, answer.Body.String())
		}
		if why := whoamiFieldsDiffer(decodeBody[map[string]json.RawMessage](t, answer), "agent", want); why != "" {
			t.Fatalf("%s: GET %s = %s: %s", row, path, answer.Body.String(), why)
		}
		if whoami == nil {
			whoami = answer.Body.Bytes()
		}
	}
	return whoami
}

// requireWhoamiRefused fails t unless GET /api/v1/whoami and GET /api/v2/me each refuse send's
// caller 401 TOKEN_REVOKED, and answers the GET /api/v1/whoami refusal's body.
func requireWhoamiRefused(t *testing.T, row string, send rlsSend) []byte {
	t.Helper()
	var whoami []byte
	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		answer := send(t, http.MethodGet, path, nil)
		if code, _ := answerCode(answer); answer.Code != http.StatusUnauthorized || code != apicode.TokenRevoked.Name() {
			t.Fatalf("%s: GET %s: status=%d body=%s, want 401 %s", row, path, answer.Code, answer.Body.String(), apicode.TokenRevoked.Name())
		}
		if whoami == nil {
			whoami = answer.Body.Bytes()
		}
	}
	return whoami
}

// whoamiFieldsDiffer says how fields, one answer of GET /api/v1/whoami or GET /api/v2/me read
// member by member, differs from an answer of kind holding want, and is empty where it does not:
// token_id is want's id as one NATS subject token, or null; projects is present, an array and
// never null, and lists want's keys in their order; and scopes, where want names them, are
// want's.
func whoamiFieldsDiffer(fields map[string]json.RawMessage, kind string, want whoamiWant) string {
	if got := string(fields["kind"]); got != strconv.Quote(kind) {
		return "kind is " + got + ", want " + strconv.Quote(kind)
	}
	rawID, named := fields["token_id"]
	switch {
	case !named:
		return "token_id is left out"
	case want.tokenID == "" && string(rawID) != "null":
		return "token_id is " + string(rawID) + ", want null"
	case want.tokenID != "":
		var id string
		if err := json.Unmarshal(rawID, &id); err != nil || id != want.tokenID {
			return "token_id is " + string(rawID) + ", want " + strconv.Quote(want.tokenID)
		}
		if !oneSubjectToken(id) {
			return "token_id " + strconv.Quote(id) + " is not one NATS subject token"
		}
	}
	rawProjects := bytes.TrimSpace(fields["projects"])
	var projects []string
	if !bytes.HasPrefix(rawProjects, []byte("[")) || json.Unmarshal(rawProjects, &projects) != nil || !slices.Equal(projects, want.projects) {
		return "projects is " + string(rawProjects) + ", want the array " + strings.Join(want.projects, ", ")
	}
	if want.scopes != nil {
		var scopes []string
		if err := json.Unmarshal(fields["scopes"], &scopes); err != nil || !slices.Equal(scopes, want.scopes) {
			return "scopes is " + string(fields["scopes"]) + ", want " + strings.Join(want.scopes, ", ")
		}
	}
	return ""
}

// oneSubjectToken reports whether s can stand as one token of a NATS subject: not empty, and
// holding no dot, wildcard or white space.
func oneSubjectToken(s string) bool {
	return s != "" && !strings.ContainsAny(s, ".*>") && !strings.ContainsFunc(s, unicode.IsSpace)
}

// requireWhoamiFixture writes answer, each token id of standIns read as its stand-in and indented
// with one line feed at its end, to whoami-<row>.json in whoamiFixtures under -update
// (updateFixtures), and otherwise fails t unless the committed fixture is those bytes.
func requireWhoamiFixture(t *testing.T, row string, answer []byte, standIns map[string]string) {
	t.Helper()
	held := bytes.TrimSpace(answer)
	for id, standIn := range standIns {
		if !oneSubjectToken(standIn) {
			t.Fatalf("the stand-in id %q is not one NATS subject token", standIn)
		}
		held = bytes.ReplaceAll(held, []byte(strconv.Quote(id)), []byte(strconv.Quote(standIn)))
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, held, "", "  "); err != nil {
		t.Fatalf("%s: indent the answer %s: %v", row, answer, err)
	}
	indented.WriteByte('\n')
	path := filepath.Join(whoamiFixtures, "whoami-"+row+".json")
	if *updateFixtures {
		if err := os.MkdirAll(whoamiFixtures, 0o755); err != nil {
			t.Fatalf("make the fixture directory: %v", err)
		}
		if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s", path)
		return
	}
	fixture, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s, which -update writes: %v", path, err)
	}
	if !bytes.Equal(fixture, indented.Bytes()) {
		t.Fatalf("%s is not what this build answers. Write it again with -update.\nfixture: %s\nanswer:  %s", path, fixture, indented.Bytes())
	}
}
