package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	s1ServiceTokenAudience = "dispatch"
	s1ServiceTokenSubject  = "system:serviceaccount:legion:legion-worker"
	s1RepositoryReader     = "system:serviceaccount:cipher:cipherd"
	s1AccessOwner          = "owner@example.com"
	s1AccessAdmin          = "admin@example.com"
	s1AccessFull           = "full@example.com"
	s1AccessRestricted     = "restricted@example.com"
)

type s1ServiceIssuer struct {
	*oidctest.Issuer
	signing *oidctest.Key
}

func newS1ServiceIssuer(t *testing.T) *s1ServiceIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	return &s1ServiceIssuer{Issuer: issuer, signing: issuer.PublishKey(t, "service-token-key")}
}

func (i *s1ServiceIssuer) mint(t *testing.T, subject string) string {
	t.Helper()
	return i.Mint(t, i.signing, i.Claims(subject, s1ServiceTokenAudience))
}

func (i *s1ServiceIssuer) verifier(t *testing.T) *oidc.VerifierSet {
	t.Helper()
	return oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: i.URL()}}, s1ServiceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
}

type s1AccessFixture struct {
	handler  http.Handler
	database *store.Store
	served   *server
}

func newS1AccessFixture(t *testing.T, issuer *s1ServiceIssuer, projects ProjectsDepsInput, testHooks bool) s1AccessFixture {
	t.Helper()
	projects.Admins = []string{s1AccessAdmin}
	handler, database, served := newS1TestServer(t, DepsInput{
		IdentityDepsInput: IdentityDepsInput{OIDC: issuer.verifier(t)},
		ProjectsDepsInput: projects,
		TestHooksEnabled:  testHooks,
	})
	for email, kind := range map[string]string{s1AccessOwner: "full", s1AccessAdmin: "full", s1AccessFull: "full", s1AccessRestricted: "restricted"} {
		if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, $2)
			on conflict (email) do update set member_kind = excluded.member_kind`, email, kind); err != nil {
			t.Fatalf("seed member %s: %v", email, err)
		}
	}
	return s1AccessFixture{handler: handler, database: database, served: served}
}

func (f s1AccessFixture) project(t *testing.T, key string) {
	t.Helper()
	if response := f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, s1AccessOwner); response.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", key, response.Code, response.Body.String())
	}
	err := pgx.BeginFunc(t.Context(), f.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, f.served.Deps.Events, key, s1AccessOwner, model.Actor{Kind: "user", ID: s1AccessOwner})
		return err
	})
	if err != nil {
		t.Fatalf("give %s to its owner: %v", key, err)
	}
	if response := f.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": key, "title": "Work of " + key, "spec": "# Spec\n\nA passage of " + key + ".",
	}, s1AccessOwner); response.Code != http.StatusCreated {
		t.Fatalf("file %s's issue: %d %s", key, response.Code, response.Body.String())
	}
}

func (f s1AccessFixture) send(t *testing.T, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	request := newS1ServiceRequest(t, method, target, body)
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f s1AccessFixture) makePrivate(t *testing.T, key string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), f.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.served.Deps.Events, key, model.ProjectPrivate, model.Actor{Kind: "user", ID: s1AccessOwner})
		return err
	})
	if err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if record, err := access.ReadProject(t.Context(), f.database.Pool, key, access.VisibilityArgument(*model.ServerViewer)); err != nil || record.Visibility != model.ProjectPrivate {
		t.Fatalf("%s after the owner made it private reads %+v (%v), want private", key, record, err)
	}
}

func newS1ServiceRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, target, err)
		}
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func s1ServiceRequest(t *testing.T, handler http.Handler, method, target string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil {
		body = json.RawMessage("null")
	}
	request := newS1ServiceRequest(t, method, target, body)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeS1ServiceReply[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %d %s: %v", response.Code, response.Body.String(), err)
	}
	return value
}

func s1ServiceRefusalCode(response *httptest.ResponseRecorder) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code
}

func wantS1Access(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	if response.Code != status || !code.IsZero() && s1ServiceRefusalCode(response) != code.Name() {
		t.Errorf("%s: %d %.400s, want %d %s", what, response.Code, response.Body.String(), status, code.Name())
	}
}

func TestTheAccessAnswersAdmitOnlyTheAccessAccounts(t *testing.T) {
	t.Parallel()
	issuer := newS1ServiceIssuer(t)
	f := newS1AccessFixture(t, issuer, ProjectsDepsInput{AccessAccounts: []core.ServiceSubject{{Subject: s1ServiceTokenSubject}}}, false)
	f.project(t, "PRIV")
	wantS1Access(t, "the owner lists the restricted member on PRIV", f.send(t, http.MethodPut,
		"/api/v2/projects/PRIV/access/persons/"+s1AccessRestricted, nil, s1AccessOwner), http.StatusOK, apicode.Code{})

	f.makePrivate(t, "PRIV")
	account := issuer.mint(t, s1ServiceTokenSubject)
	owners := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the owner's", "scopes": []string{model.ScopePerson}, "projects": []string{"PRIV"}}, s1AccessOwner)
	wantS1Access(t, "the owner mints a token listing PRIV", owners, http.StatusCreated, apicode.Code{})
	fulls := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the full member's", "scopes": []string{model.ScopePerson}}, s1AccessFull)
	wantS1Access(t, "a full member PRIV does not list mints a token", fulls, http.StatusCreated, apicode.Code{})
	type refusal struct {
		status int
		code   apicode.Code
	}
	tokenOf := func(response *httptest.ResponseRecorder) string {
		return decodeS1ServiceReply[struct {
			Token string `json:"token"`
		}](t, response).Token
	}
	refused := map[string]struct {
		token              string
		membership, person refusal
	}{
		"another workload's token": {issuer.mint(t, "system:serviceaccount:legion:another-workload"),
			refusal{http.StatusForbidden, apicode.AccessAccountRequired}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
		"the owner's personal token": {tokenOf(owners),
			refusal{http.StatusForbidden, apicode.AccessAccountRequired}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
		"a full member's personal token, which does not see PRIV": {tokenOf(fulls),
			refusal{http.StatusNotFound, apicode.ProjectNotFound}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := func(person string) model.AccessAnswer {
			response := s1ServiceRequest(t, f.handler, http.MethodGet, version+"/projects/PRIV/membership?person="+person, nil, account)
			wantS1Access(t, version+" PRIV's answer for "+person, response, http.StatusOK, apicode.Code{})
			return decodeS1ServiceReply[model.AccessAnswer](t, response)
		}
		if got := answer(s1AccessRestricted); !got.Visible || got.MemberKind != "restricted" || got.Visibility != model.ProjectPrivate || got.Owner != s1AccessOwner {
			t.Errorf("%s: PRIV's answer for its listed restricted member = %+v, want visible, restricted, private, owned by %s", version, got, s1AccessOwner)
		}
		if got := answer(s1AccessFull); got.Visible {
			t.Errorf("%s: PRIV's answer for a full member it does not list = %+v, want not visible", version, got)
		}
		if got := answer(""); got.Visible {
			t.Errorf("%s: PRIV's answer for no person = %+v, want not visible, since PRIV is private", version, got)
		}
		person := s1ServiceRequest(t, f.handler, http.MethodGet, version+"/access/person?person="+s1AccessRestricted, nil, account)
		wantS1Access(t, version+" the restricted member's answer", person, http.StatusOK, apicode.Code{})
		got := decodeS1ServiceReply[map[string]any](t, person)
		memberKindAt, _ := got["member_kind_as_of"].(string)
		memberKindAsOf, err := time.Parse(time.RFC3339Nano, memberKindAt)
		_, hasHeld := got["held"]
		_, hasAsOf := got["as_of"]
		if got["member_kind"] != "restricted" || err != nil || memberKindAsOf.IsZero() || hasHeld || hasAsOf {
			t.Errorf("%s: the restricted member's answer without a standing reader = %+v, want restricted with member_kind_as_of and no held or as_of", version, got)
		}
		wantS1Access(t, version+" a person answer naming nobody", s1ServiceRequest(t, f.handler, http.MethodGet, version+"/access/person", nil, account),
			http.StatusBadRequest, apicode.InvalidQuery)

		wantS1Access(t, version+" a key no project holds", s1ServiceRequest(t, f.handler, http.MethodGet, version+"/projects/NOPE/membership", nil, account),
			http.StatusNotFound, apicode.ProjectNotFound)

		for name, caller := range refused {
			membership := s1ServiceRequest(t, f.handler, http.MethodGet, version+"/projects/PRIV/membership?person="+s1AccessRestricted, nil, caller.token)
			wantS1Access(t, version+" PRIV's membership by "+name, membership, caller.membership.status, caller.membership.code)
			wantS1Access(t, version+" the person answer by "+name, s1ServiceRequest(t, f.handler, http.MethodGet,
				version+"/access/person?person="+s1AccessRestricted, nil, caller.token), caller.person.status, caller.person.code)
		}
	}
	unlisted := newS1AccessFixture(t, issuer, ProjectsDepsInput{}, false)
	unlisted.project(t, "OPEN")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		wantS1Access(t, version+" the person answer on a server that lists no access account", s1ServiceRequest(t, unlisted.handler,
			http.MethodGet, version+"/access/person?person="+s1AccessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
		wantS1Access(t, version+" OPEN's membership on a server that lists no access account", s1ServiceRequest(t, unlisted.handler,
			http.MethodGet, version+"/projects/OPEN/membership?person="+s1AccessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
	}
}

var s1RouteWildcard = regexp.MustCompile(`\{[^}]*\}`)

func s1RouteTarget(pattern string) string {
	return s1RouteWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if wildcard == "{$}" {
			return ""
		}
		return "zz-walk"
	})
}

const s1RepositoriesRoute = "GET /api/v2/access/projects/{key}/repositories"

var s1AccessAnswerRoutes = []string{
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v1/access/person",
	"GET /api/v2/access/person",
}

// Whether or not DISPATCH_PROJECT_REPOSITORY_READERS and DISPATCH_ACCESS_ACCOUNTS list a subject, a
// verified service-account token is accepted only where its settings list it, each entry a subject
// of its issuer: a reader's on the project repositories route, an access account's on the two
// access answers at both versions, a subject both list on all five, and an unlisted subject's
// nowhere. Each reads a stored project through the routes it is admitted to, 200, and is refused
// on the others of the five: 403 PROJECT_REPOSITORY_READER_REQUIRED at the repositories route and
// 403 ACCESS_ACCOUNT_REQUIRED at the access answers. Sent to every other route the table mounts,
// test hooks and public routes included, GET /api/v1/whoami among them, and to the live socket,
// each token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not know gets, before the
// route reads anything. In a deployment the reader is cipherd and the access account the secrets
// broker's, two subjects. Control: name serviceListAccessAccounts on another caller kind, and the
// walk finds a route it does not list taking the access account's token.
func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
	)
	issuer := newS1ServiceIssuer(t)
	readers := []core.ServiceSubject{{Subject: s1RepositoryReader}, {Subject: bothRoles}}
	accounts := []core.ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}}
	callers := []struct{ name, token string }{
		{"reader", issuer.mint(t, s1RepositoryReader)},
		{"access-account", issuer.mint(t, accessAccount)},
		{"unlisted", issuer.mint(t, s1ServiceTokenSubject)},
	}
	reads := map[string]string{
		s1RepositoriesRoute:                     "/api/v2/access/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership": "/api/v1/projects/SEEN/membership?person=" + s1AccessFull,
		"GET /api/v2/projects/{key}/membership": "/api/v2/projects/SEEN/membership?person=" + s1AccessFull,
		"GET /api/v1/access/person":             "/api/v1/access/person?person=" + s1AccessFull,
		"GET /api/v2/access/person":             "/api/v2/access/person?person=" + s1AccessFull,
	}
	for _, lists := range []struct {
		name              string
		readers, accounts []core.ServiceSubject
	}{
		{"no-lists", nil, nil},
		{"readers-only", readers, nil},
		{"access-accounts-only", nil, accounts},
		{"both-lists", readers, accounts},
	} {
		t.Run(lists.name, func(t *testing.T) {
			f := newS1AccessFixture(t, issuer, ProjectsDepsInput{
				ProjectRepositoryReaders: lists.readers,
				AccessAccounts:           lists.accounts,
			}, true)
			if response := f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEEN", "name": "SEEN"}, s1AccessOwner); response.Code != http.StatusCreated {
				t.Fatalf("create SEEN: %d %s", response.Code, response.Body.String())
			}
			routes := f.served.routes()
			walk := func(t *testing.T, token string, admitted []string) {
				t.Helper()
				check := func(method, target string, status int, want string) {
					t.Helper()
					response := s1ServiceRequest(t, f.handler, method, target, nil, token)
					if code := s1ServiceRefusalCode(response); response.Code != status || code != want {
						line, _, _ := strings.Cut(response.Body.String(), "\n")
						t.Fatalf("%s %s answered %d %s, want %d %s", method, target, response.Code, line, status, want)
					}
				}
				check(http.MethodGet, "/api/v1/whoami", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				listed := 0
				for _, route := range routes {
					name := route.Method + " " + route.Pattern
					target, hasList := reads[name]
					if hasList {
						listed++
					} else {
						target = s1RouteTarget(route.Pattern)
					}
					status, want := s1ServiceTokenListRefusal(name)
					if slices.Contains(admitted, name) {
						status, want = http.StatusOK, ""
					}
					check(route.Method, target, status, want)
					if name == s1RepositoriesRoute && status == http.StatusOK {
						check(route.Method, s1RouteTarget(route.Pattern), http.StatusNotFound, apicode.ProjectNotFound.Name())
					}
				}
				if listed != len(reads) || len(routes)-listed < 500 {
					t.Fatalf("walked %d routes with an account-list rule and %d others, want %d and the table's hundreds of others", listed, len(routes)-listed, len(reads))
				}
				check(http.MethodGet, "/ws/live", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				t.Logf("walked %d routes and /ws/live", len(routes))
			}
			for _, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					var admitted []string
					switch {
					case caller.name == "reader" && len(lists.readers) != 0:
						admitted = []string{s1RepositoriesRoute}
					case caller.name == "access-account" && len(lists.accounts) != 0:
						admitted = s1AccessAnswerRoutes
					}
					walk(t, caller.token, admitted)
				})
			}
			if len(lists.readers) != 0 && len(lists.accounts) != 0 {
				walk(t, issuer.mint(t, bothRoles), append([]string{s1RepositoriesRoute}, s1AccessAnswerRoutes...))
			}
		})
	}
}

func s1ServiceTokenListRefusal(route string) (int, string) {
	switch {
	case route == s1RepositoriesRoute:
		return http.StatusForbidden, apicode.ProjectRepositoryReaderRequired.Name()
	case slices.Contains(s1AccessAnswerRoutes, route):
		return http.StatusForbidden, apicode.AccessAccountRequired.Name()
	default:
		return http.StatusUnauthorized, apicode.Unauthorized.Name()
	}
}

const s1PrivacyStoreSubject = "system:serviceaccount:stores:archive"

func s1PrivacyStores() core.PrivacyStores {
	return core.PrivacyStores{{Subject: s1PrivacyStoreSubject}: "archive"}
}

func requireS1PrivacyState(t *testing.T, response *httptest.ResponseRecorder, project, state string, revision int64) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: %d %s, want 200", project, response.Code, response.Body.String())
	}
	type answer struct {
		Project  string `json:"project"`
		State    string `json:"state"`
		Revision int64  `json:"revision"`
	}
	if got, want := decodeS1ServiceReply[answer](t, response), (answer{project, state, revision}); got != want {
		t.Errorf("privacy state = %+v, want %+v", got, want)
	}
}

func seedS1PrivacyPreparation(t *testing.T, f s1AccessFixture, project, state string, revision int64) {
	t.Helper()
	if _, err := f.database.Pool.Exec(t.Context(), `
		INSERT INTO project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		VALUES ($1, $2, $3, $4, now())`, project, revision, state, s1AccessOwner); err != nil {
		t.Fatalf("seed %s's privacy preparation: %v", project, err)
	}
}

func requireS1PrivacyRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || s1ServiceRefusalCode(response) != code {
		t.Errorf("privacy refusal = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

func TestThePrivacyStateAnswersOnlyListedStores(t *testing.T) {
	t.Parallel()
	issuer := newS1ServiceIssuer(t)
	options := ProjectsDepsInput{
		AccessAccounts: []core.ServiceSubject{{Subject: s1ServiceTokenSubject}},
		PrivacyStores:  s1PrivacyStores(),
	}
	f := newS1AccessFixture(t, issuer, options, false)
	f.project(t, "PHASE")
	f.project(t, "HIDDEN")
	f.makePrivate(t, "HIDDEN")
	listed := issuer.mint(t, s1PrivacyStoreSubject)
	read := func(path, token string) *httptest.ResponseRecorder {
		return s1ServiceRequest(t, f.handler, http.MethodGet, path, nil, token)
	}
	requireS1PrivacyState(t, read("/api/v2/projects/PHASE/privacy-state", listed), "PHASE", "public", 0)
	seedS1PrivacyPreparation(t, f, "PHASE", "preparing", 8)
	var switched int64
	if err := f.database.Pool.QueryRow(t.Context(), `select revision from project_privacy_preparations where project_key = 'HIDDEN'`).Scan(&switched); err != nil {
		t.Fatalf("read the switch that made HIDDEN private: %v", err)
	}
	broker := issuer.mint(t, s1ServiceTokenSubject)
	unlisted := issuer.mint(t, "system:serviceaccount:stores:unlisted")
	mint := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "privacy state probe", "scopes": []string{model.ScopePerson}, "projects": []string{"PHASE"},
	}, s1AccessFull)
	wantS1Access(t, "mint a person-scoped agent token", mint, http.StatusCreated, apicode.Code{})
	agent := decodeS1ServiceReply[struct {
		Token string `json:"token"`
	}](t, mint).Token
	for _, version := range []string{"/api/v1", "/api/v2"} {
		prefix := version + "/projects/"
		open := prefix + "PHASE/privacy-state"
		hidden := prefix + "HIDDEN/privacy-state"
		missing := prefix + "MISSING/privacy-state"
		requireS1PrivacyState(t, read(open, listed), "PHASE", "preparing", 8)
		requireS1PrivacyState(t, read(hidden, listed), "HIDDEN", "private", switched)
		wantS1Access(t, "listed store reads an unknown project", read(missing, listed), http.StatusNotFound, apicode.ProjectNotFound)
		wantS1Access(t, "access-account credential is not a store credential", read(open, broker), http.StatusUnauthorized, apicode.Unauthorized)
		wantS1Access(t, "unlisted service credential cannot read privacy state", read(open, unlisted), http.StatusUnauthorized, apicode.Unauthorized)
		wantS1Access(t, "listed store cannot read membership", read(prefix+"PHASE/membership", listed), http.StatusForbidden, apicode.AccessAccountRequired)
		wantS1Access(t, "access account can read membership", read(prefix+"PHASE/membership", broker), http.StatusOK, apicode.Code{})
		requireS1PrivacyRefusal(t, f.send(t, http.MethodGet, open, nil, s1AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		requireS1PrivacyRefusal(t, read(open, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		body := map[string]any{"revision": 8, "held": "held"}
		for _, token := range []string{broker, unlisted} {
			wantS1Access(t, "an unlisted service cannot acknowledge", s1ServiceRequest(t, f.handler, http.MethodPut, open+"/acks/archive", body, token),
				http.StatusUnauthorized, apicode.Unauthorized)
		}
		requireS1PrivacyRefusal(t, f.send(t, http.MethodPut, open+"/acks/archive", body, s1AccessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		requireS1PrivacyRefusal(t, s1ServiceRequest(t, f.handler, http.MethodPut, open+"/acks/archive", body, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		for _, path := range []string{hidden, missing} {
			wantS1Access(t, "person cannot see the project", f.send(t, http.MethodGet, path, nil, s1AccessFull), http.StatusNotFound, apicode.ProjectNotFound)
			wantS1Access(t, "agent cannot see the project", read(path, agent), http.StatusNotFound, apicode.ProjectNotFound)
			wantS1Access(t, "person cannot acknowledge for an unseen project", f.send(t, http.MethodPut, path+"/acks/archive", body, s1AccessFull),
				http.StatusNotFound, apicode.ProjectNotFound)
			wantS1Access(t, "agent cannot acknowledge for an unseen project", s1ServiceRequest(t, f.handler, http.MethodPut, path+"/acks/archive", body, agent),
				http.StatusNotFound, apicode.ProjectNotFound)
		}
	}
	empty := newS1AccessFixture(t, issuer, ProjectsDepsInput{}, false)
	empty.project(t, "PHASE")
	wantS1Access(t, "a service token with no configured store", s1ServiceRequest(t, empty.handler, http.MethodGet,
		"/api/v2/projects/PHASE/privacy-state", nil, listed), http.StatusUnauthorized, apicode.Unauthorized)

	t.Run("the access account reads when listed as a store", func(t *testing.T) {
		options.PrivacyStores = s1PrivacyStores()
		options.PrivacyStores[core.ServiceSubject{Subject: s1ServiceTokenSubject}] = "broker"
		control := newS1AccessFixture(t, issuer, options, false)
		control.project(t, "PHASE")
		seedS1PrivacyPreparation(t, control, "PHASE", "preparing", 8)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			response := s1ServiceRequest(t, control.handler, http.MethodGet, version+"/projects/PHASE/privacy-state", nil, broker)
			requireS1PrivacyState(t, response, "PHASE", "preparing", 8)
		}
	})
}

func TestAnAcknowledgementRecordsOnlyItsOwnStoreAtTheOpenRevision(t *testing.T) {
	t.Parallel()
	issuer := newS1ServiceIssuer(t)
	f := newS1AccessFixture(t, issuer, ProjectsDepsInput{PrivacyStores: s1PrivacyStores()}, false)
	f.project(t, "OPEN")
	f.project(t, "OTHER")
	listed := issuer.mint(t, s1PrivacyStoreSubject)
	ack := func(version, project, store, held string, revision int64) *httptest.ResponseRecorder {
		return s1ServiceRequest(t, f.handler, http.MethodPut, version+"/projects/"+project+"/privacy-state/acks/"+store,
			map[string]any{"revision": revision, "held": held}, listed)
	}
	first := ack("/api/v2", "OPEN", "archive", "held", 8)
	if first.Code != http.StatusConflict {
		t.Fatalf("ack with no open preparation: %d %s, want 409", first.Code, first.Body.String())
	}
	const stale = "PRIVACY_REVISION_STALE"
	requireS1PrivacyRefusal(t, first, http.StatusConflict, stale)
	seedS1PrivacyPreparation(t, f, "OPEN", "preparing", 8)
	seedS1PrivacyPreparation(t, f, "OPEN", "preparing", 7)
	seedS1PrivacyPreparation(t, f, "OTHER", "preparing", 9)
	wantRows := func(count int) {
		t.Helper()
		var got int
		if err := f.database.Pool.QueryRow(t.Context(), `SELECT count(*) FROM project_privacy_acks`).Scan(&got); err != nil || got != count {
			t.Fatalf("acknowledgements = %d (%v), want %d", got, err, count)
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requireS1PrivacyRefusal(t, ack(version, "OPEN", "transcripts", "held", 8), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		requireS1PrivacyRefusal(t, ack(version, "OPEN", "archive", "held", 7), http.StatusConflict, stale)
		requireS1PrivacyRefusal(t, ack(version, "OTHER", "archive", "held", 8), http.StatusConflict, stale)
		requireS1PrivacyRefusal(t, ack(version, "ABSENT", "archive", "held", 8), http.StatusConflict, stale)
		wantS1Access(t, "an invalid hold is refused", ack(version, "OPEN", "archive", "unknown", 8), http.StatusBadRequest, apicode.InvalidBody)
	}
	wantRows(0)
	wantS1Access(t, "v1 records the store's hold", ack("/api/v1", "OPEN", "archive", "held", 8), http.StatusOK, apicode.Code{})
	wantRows(1)
	wantS1Access(t, "v2 records the same store's acknowledgement", ack("/api/v2", "OTHER", "archive", "none", 9), http.StatusOK, apicode.Code{})
	wantRows(2)
	var held string
	if err := f.database.Pool.QueryRow(t.Context(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OPEN' AND revision = 8 AND store = 'archive'`).Scan(&held); err != nil || held != "held" {
		t.Errorf("OPEN revision 8 archive acknowledgement = %q (%v), want held", held, err)
	}
	if err := f.database.Pool.QueryRow(t.Context(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OTHER' AND revision = 9 AND store = 'archive'`).Scan(&held); err != nil || held != "none" {
		t.Errorf("OTHER revision 9 archive acknowledgement = %q (%v), want none", held, err)
	}
	retry := func() *httptest.ResponseRecorder {
		t.Helper()
		request := newS1ServiceRequest(t, http.MethodPut, "/api/v2/projects/OPEN/privacy-state/acks/archive",
			map[string]any{"revision": 8, "held": "held"})
		request.Header.Set("Authorization", "Bearer "+listed)
		request.Header.Set("Idempotency-Key", "archive-revision-8")
		reply := httptest.NewRecorder()
		f.handler.ServeHTTP(reply, request)
		return reply
	}
	wantS1Access(t, "a repeat at the open revision", retry(), http.StatusOK, apicode.Code{})
	seedS1PrivacyPreparation(t, f, "OPEN", "cancelled", 9)
	requireS1PrivacyState(t, s1ServiceRequest(t, f.handler, http.MethodGet, "/api/v2/projects/OPEN/privacy-state", nil, listed), "OPEN", "public", 9)
	requireS1PrivacyRefusal(t, retry(), http.StatusConflict, stale)
	seedS1PrivacyPreparation(t, f, "OTHER", "committed", 10)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requireS1PrivacyRefusal(t, ack(version, "OPEN", "archive", "held", 9), http.StatusConflict, stale)
		requireS1PrivacyRefusal(t, ack(version, "OTHER", "archive", "held", 10), http.StatusConflict, stale)
	}
	wantRows(2)
}
