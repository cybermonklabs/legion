//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	accessapi "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	frontGroupForm = "access-dispatch-{role}@example.com"
	frontListed    = "system:serviceaccount:ops:listed-everywhere"
	frontUnlisted  = "system:serviceaccount:ops:listed-nowhere"
	frontFeed      = "system:serviceaccount:role-front:group-feed"
)

var frontServiceRoles = []string{"access-read", "repo-read", "session-move", "privacy-archive", "group-set"}

func frontGroup(role string) string {
	return strings.Replace(frontGroupForm, rolefront.RolePlace, role, 1)
}

func frontGroupsBut(role string) []string {
	var groups []string
	for _, other := range frontServiceRoles {
		if other != role {
			groups = append(groups, frontGroup(other))
		}
	}
	return append(groups, frontGroup("admin"))
}

type roleFrontRig struct {
	testserver.AccessFixture
	t      *testing.T
	issuer *apitest.ServiceTokenIssuer
	stamps *clocktest.Fake
}

func newRoleFrontRig(t *testing.T, front rolefront.Front) roleFrontRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	stamps := clocktest.New(time.Now().UTC().Truncate(time.Second))
	listed := []core.ServiceSubject{{Subject: frontListed}}
	fixture := testserver.NewAccessFixture(t, testserver.TestServerOptions{
		TestHooks: true, Register: apptest.RegisterModules, Oidc: issuer.Verifier(t),
		Clock:          clocktest.WithNow(clock.Real(), stamps.Now),
		RoleFront:      front,
		AccessAccounts: listed, ProjectRepositoryReaders: listed, SessionMoveConsumers: listed,
		PrivacyStores: core.PrivacyStores{{Subject: frontListed}: "archive"},
	})
	fixture.Project(t, "SEEN")
	return roleFrontRig{AccessFixture: fixture, t: t, issuer: issuer, stamps: stamps}
}

func enforcedFront(t *testing.T) rolefront.Front {
	t.Helper()
	front, err := rolefront.Enforce(frontGroupForm, "wp-")
	if err != nil {
		t.Fatal(err)
	}
	return front
}

func (r roleFrontRig) asService(method, target string, body any, subject string, copies ...[]string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.asToken(method, target, body, r.issuer.MintAs(r.t, subject), copies...)
}

func (r roleFrontRig) asToken(method, target string, body any, token string, copies ...[]string) *httptest.ResponseRecorder {
	r.t.Helper()
	request := apitest.NewAgentRequest(r.t, method, target, body, token)
	for _, groups := range copies {
		request.Header.Add(rolefront.Header, strings.Join(groups, ","))
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	return response
}

func (r roleFrontRig) asPerson(method, target string, body any, login string, groups ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	request := apitest.NewDispatchRequest(r.t, method, target, body, login)
	if groups != nil {
		request.Header.Set(rolefront.Header, strings.Join(groups, ","))
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	return response
}

func (r roleFrontRig) putGroups(asOf time.Time, groups map[string][]string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.asService(http.MethodPut, "/api/internal/groups", map[string]any{"as_of": asOf, "groups": groups}, frontFeed, []string{frontGroup("group-set")})
}

type frontRoute struct {
	method, target string
	body           func(r roleFrontRig) any
	status         int
	refusal        apicode.Code
	check          func(*testing.T, roleFrontRig, *httptest.ResponseRecorder)
}

var frontRoutes = map[string]frontRoute{
	"access-read": {
		method: http.MethodGet, target: "/api/v2/access/person?person=" + apitest.AccessFull, status: http.StatusOK,
		check: func(t *testing.T, _ roleFrontRig, response *httptest.ResponseRecorder) {
			answer := apitest.DecodeBody[model.PersonAnswer](t, response)
			if answer.MemberKind != "full" || answer.Held == nil || *answer.Held {
				t.Errorf("person answer = %+v, want full and held false", answer)
			}
		},
	},
	"repo-read": {
		method: http.MethodGet, target: "/api/v2/access/projects/SEEN/repositories", status: http.StatusOK,
		check: func(t *testing.T, _ roleFrontRig, response *httptest.ResponseRecorder) {
			answer := apitest.DecodeBody[struct {
				Project      string   `json:"project"`
				Repositories []string `json:"repositories"`
			}](t, response)
			if answer.Project != "SEEN" || answer.Repositories == nil || len(answer.Repositories) != 0 {
				t.Errorf("repository answer = %+v, want SEEN with no repositories", answer)
			}
		},
	},
	"session-move": {
		method: http.MethodPost, target: "/api/v2/session-moves/consume",
		body: func(roleFrontRig) any {
			return map[string]string{
				"sandbox_uid": "019a0000-1234-7000-8000-000000000001", "session_id": apitest.BrokerTestSession, "person": apitest.AccessFull,
			}
		},
		status: http.StatusNotFound, refusal: apicode.SessionMoveNotFound,
	},
	"privacy-archive": {
		method: http.MethodGet, target: "/api/v2/projects/SEEN/privacy-state", status: http.StatusOK,
		check: func(t *testing.T, _ roleFrontRig, response *httptest.ResponseRecorder) {
			privacyTestState(t, response, "SEEN", "public", 0)
		},
	},
	"group-set": {
		method: http.MethodPut, target: "/api/internal/groups", status: http.StatusOK,
		body: func(r roleFrontRig) any {
			r.stamps.Advance(time.Second)
			return map[string]any{"as_of": r.stamps.Now(), "groups": map[string][]string{}}
		},
		check: func(t *testing.T, r roleFrontRig, response *httptest.ResponseRecorder) {
			answer := apitest.DecodeBody[frontGroupsAnswer](t, response)
			if !answer.AsOf.Equal(r.stamps.Now()) || answer.Changed == nil || len(answer.Changed) != 0 {
				t.Errorf("group answer = %+v, want %s and an empty changed list", answer, r.stamps.Now())
			}
		},
	},
}

type frontGroupsAnswer struct {
	AsOf    time.Time `json:"as_of"`
	Changed []string  `json:"changed"`
}

func (route frontRoute) send(r roleFrontRig, subject string, copies ...[]string) *httptest.ResponseRecorder {
	r.t.Helper()
	return route.sendToken(r, r.issuer.MintAs(r.t, subject), copies...)
}

func (route frontRoute) sendToken(r roleFrontRig, token string, copies ...[]string) *httptest.ResponseRecorder {
	r.t.Helper()
	var body any
	if route.body != nil {
		body = route.body(r)
	}
	return r.asToken(route.method, route.target, body, token, copies...)
}

func (route frontRoute) requireResult(t *testing.T, what string, r roleFrontRig, response *httptest.ResponseRecorder) {
	t.Helper()
	if !route.refusal.IsZero() {
		apitest.RequireRefused(t, response, route.status, route.refusal.Name())
		return
	}
	apitest.RequireTaken(t, what, response, route.status)
	if route.check != nil {
		route.check(t, r, response)
	}
}

func (route frontRoute) requireOffControls(t *testing.T, off roleFrontRig, role string) {
	t.Helper()
	listed := route.send(off, frontListed)
	malformed := route.send(off, frontListed, []string{frontGroup("x")}, []string{"not a group"})
	if role == "group-set" {
		apitest.RequireRefused(t, listed, http.StatusUnauthorized, apicode.Unauthorized.Name())
		apitest.RequireRefused(t, malformed, http.StatusUnauthorized, apicode.Unauthorized.Name())
	} else {
		route.requireResult(t, "off: listed subject", off, listed)
		route.requireResult(t, "off: listed subject with two malformed role headers", off, malformed)
	}
	apitest.RequireRefused(t, route.send(off, frontUnlisted, []string{frontGroup(role)}), http.StatusUnauthorized, apicode.Unauthorized.Name())
}

// TestEachServiceRoleIsTheListItReplaces checks each role that replaces a service
// list (access-read DISPATCH_ACCESS_ACCOUNTS, repo-read DISPATCH_PROJECT_REPOSITORY_READERS,
// session-move DISPATCH_SESSION_MOVE_CONSUMERS, privacy-<store> DISPATCH_PRIVACY_STORES, and
// group-set, which no list gives): with DISPATCH_ROLE_FRONT off the list decides and the header is
// never read, so a listed subject is admitted with a header the front could not have set, and an
// unlisted subject that sends the role's group itself is 401; under enforce the role decides, so an
// unlisted subject with the role is admitted, the listed subject with every other role is 401,
// and a request without the header is 401 UNAUTHORIZED. Off, nobody sends the group set.
// Control: ServiceListAdmits that reads the lists under enforce admits the listed subject.
func TestEachServiceRoleIsTheListItReplaces(t *testing.T) {
	t.Parallel()
	off, enforce := newRoleFrontRig(t, rolefront.Front{}), newRoleFrontRig(t, enforcedFront(t))
	for _, role := range frontServiceRoles {
		route := frontRoutes[role]
		t.Run(role, func(t *testing.T) {
			route.requireOffControls(t, off, role)
			route.requireResult(t, "enforce: unlisted subject with the role", enforce, route.send(enforce, frontUnlisted, []string{frontGroup(role)}))
			apitest.RequireRefused(t, route.send(enforce, frontListed, frontGroupsBut(role)), http.StatusUnauthorized, apicode.Unauthorized.Name())
			apitest.RequireRefused(t, route.send(enforce, frontListed), http.StatusUnauthorized, apicode.Unauthorized.Name())
		})
	}
}

// TestUnderEnforceAServiceTokenWithNoSubjectIsRefusedOnEveryRoleRoute: under
// DISPATCH_ROLE_FRONT=enforce, a verified service-account token with no sub claim, or a blank one,
// is 401 OIDC_TOKEN_INVALID on the route of each service role, though x-theorem-roles holds that
// role and the token carries an email: the email is not the subject. Control: the same token with
// a subject is taken.
func TestUnderEnforceAServiceTokenWithNoSubjectIsRefusedOnEveryRoleRoute(t *testing.T) {
	t.Parallel()
	enforce := newRoleFrontRig(t, enforcedFront(t))
	mint := func(subject string, drop bool) string {
		claims := enforce.issuer.Claims(subject, apitest.ServiceTokenAudience)
		claims["email"], claims["email_verified"] = "group-feed@project.iam.gserviceaccount.com", true
		if drop {
			delete(claims, "sub")
		}
		return enforce.issuer.Mint(t, enforce.issuer.Signing, claims)
	}
	for _, role := range frontServiceRoles {
		route := frontRoutes[role]
		t.Run(role, func(t *testing.T) {
			for name, token := range map[string]string{"no sub": mint("", true), "an empty sub": mint("", false), "a blank sub": mint("  ", false)} {
				response := route.sendToken(enforce, token, []string{frontGroup(role)})
				if code := apitest.RefusalCode(response.Body.Bytes()); response.Code != http.StatusUnauthorized || code != apicode.OIDCTokenInvalid.Name() {
					t.Errorf("enforce: a token with %s and the role %s answered %d %s, want 401 %s", name, role, response.Code, apitest.FirstLine(response.Body.String()), apicode.OIDCTokenInvalid.Name())
				}
			}
			route.requireResult(t, "enforce: token with the role and a subject", enforce, route.sendToken(enforce, mint(frontUnlisted, false), []string{frontGroup(role)}))
		})
	}
}

func (r roleFrontRig) members(login string, groups ...string) (int, string) {
	r.t.Helper()
	response := r.asPerson(http.MethodGet, "/api/v2/members", nil, login, groups...)
	return response.Code, apitest.RefusalCode(response.Body.Bytes())
}

// TestTheAdministratorsAreTheAdminGroupOfAFreshSet is DOORS's clock rule at the administrators'
// routes: with the front off DISPATCH_ADMINS decides and a client's x-theorem-roles gives nothing;
// under enforce, with no set the route is 503 GROUP_SET_STALE; once a set names full@ in the admin
// group, full@ reads the members and DISPATCH_ADMINS's admin@ is 403 ADMIN_REQUIRED; 14 minutes
// after the set's as_of full@ still reads them, 16 minutes after it the route is 503
// GROUP_SET_STALE, a fresh set admits full@ again, and a set read earlier than the held one is 409
// GROUPS_OUTDATED naming the held read. Control: an AdminsNow that ignores the set's age admits
// full@ at 16 minutes.
func TestTheAdministratorsAreTheAdminGroupOfAFreshSet(t *testing.T) {
	t.Parallel()
	off := newRoleFrontRig(t, rolefront.Front{})
	if code, name := off.members(apitest.AccessAdmin); code != http.StatusOK {
		t.Fatalf("off: DISPATCH_ADMINS's admin@ reads the members %d %s, want 200", code, name)
	}
	const offMessage = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"
	for _, attempt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v2/members", nil},
		{http.MethodPut, "/api/v2/members/" + apitest.AccessRestricted, map[string]string{"member_kind": "full"}},
	} {
		response := off.asPerson(attempt.method, attempt.path, attempt.body, apitest.AccessFull, frontGroup("admin"))
		refusal := apitest.RequireRefused(t, response, http.StatusForbidden, apicode.AdminRequired.Name())
		if refusal.Error != offMessage {
			t.Errorf("off: %s %s as full@ with a client-sent admin role answered %q, want %q", attempt.method, attempt.path, refusal.Error, offMessage)
		}
	}

	r := newRoleFrontRig(t, enforcedFront(t))
	stale := apicode.GroupSetStale.Name()
	for _, login := range []string{apitest.AccessAdmin, apitest.AccessFull} {
		if code, name := r.members(login); code != http.StatusServiceUnavailable || name != stale {
			t.Fatalf("enforce with no set: %s reads the members %d %s, want 503 %s", login, code, name, stale)
		}
	}
	read := r.stamps.Now()
	if put := r.putGroups(read, map[string][]string{frontGroup("admin"): {apitest.AccessFull}}); put.Code != http.StatusOK {
		t.Fatalf("the first set answered %d %s, want 200", put.Code, put.Body.String())
	}
	if code, name := r.members(apitest.AccessFull); code != http.StatusOK {
		t.Fatalf("enforce: full@, in the admin group, reads the members %d %s, want 200", code, name)
	}
	if code, name := r.members(apitest.AccessAdmin); code != http.StatusForbidden || name != apicode.AdminRequired.Name() {
		t.Fatalf("enforce: DISPATCH_ADMINS's admin@, in no admin group, reads the members %d %s, want 403 %s", code, name, apicode.AdminRequired.Name())
	}
	r.stamps.Set(read.Add(14 * time.Minute))
	if code, name := r.members(apitest.AccessFull); code != http.StatusOK {
		t.Fatalf("14 minutes after the read full@ reads the members %d %s, want 200", code, name)
	}
	r.stamps.Set(read.Add(16 * time.Minute))
	if code, name := r.members(apitest.AccessFull); code != http.StatusServiceUnavailable || name != stale {
		t.Fatalf("16 minutes after the read full@ reads the members %d %s, want 503 %s", code, name, stale)
	}
	fresh := r.stamps.Now()
	if put := r.putGroups(fresh, map[string][]string{frontGroup("admin"): {apitest.AccessFull}}); put.Code != http.StatusOK {
		t.Fatalf("a fresh set answered %d %s, want 200", put.Code, put.Body.String())
	}
	if code, name := r.members(apitest.AccessFull); code != http.StatusOK {
		t.Fatalf("after a fresh set full@ reads the members %d %s, want 200", code, name)
	}
	older := r.putGroups(fresh.Add(-time.Minute), map[string][]string{frontGroup("admin"): {apitest.AccessAdmin}})
	var outdated struct {
		Code     string    `json:"code"`
		HeldAsOf time.Time `json:"held_as_of"`
	}
	if err := json.Unmarshal(older.Body.Bytes(), &outdated); err != nil || older.Code != http.StatusConflict ||
		outdated.Code != apicode.GroupsOutdated.Name() || !outdated.HeldAsOf.Equal(fresh) {
		t.Fatalf("a set read before the held one answered %d %s, want 409 %s naming the held read %s", older.Code, older.Body.String(), apicode.GroupsOutdated.Name(), fresh)
	}
	if code, name := r.members(apitest.AccessFull); code != http.StatusOK {
		t.Fatalf("after the refused older set full@ reads the members %d %s, want 200 as the held set gives", code, name)
	}
}

// TestEveryOtherAdministratorCheckFailsClosedOnAStaleSet: the checks of administrator power
// outside the administrators' routes - GET /api/v2/me's admin (AdminReaches), the sight of a
// private project that its list does not give the administrator (SightPassesUnread, AdminsReach),
// and DELETE /api/v2/tokens/{id} of another person's agent token (tokenRevokeRule) - give full@, the
// admin group's member, that power while the set is fresh, and take it while the set is missing or
// older than 15 minutes. DISPATCH_ADMINS's admin@, in no admin group, never revokes another
// person's token under enforce. Control: AdminsOrNone that answers DISPATCH_ADMINS, or the set's
// members, on ErrGroupSetStale fails the missing and the old set.
func TestEveryOtherAdministratorCheckFailsClosedOnAStaleSet(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	r.Project(t, "HIDDEN")
	r.MakePrivate(t, "HIDDEN")
	power := func(when string, want bool) {
		t.Helper()
		me := r.asPerson(http.MethodGet, "/api/v2/me", nil, apitest.AccessFull)
		var answer struct {
			Admin bool `json:"admin"`
		}
		if err := json.Unmarshal(me.Body.Bytes(), &answer); err != nil || me.Code != http.StatusOK || answer.Admin != want {
			t.Errorf("%s: GET /api/v2/me for full@ answered %d %s, want 200 with admin %t", when, me.Code, apitest.FirstLine(me.Body.String()), want)
		}
		wantCode := http.StatusNotFound
		if want {
			wantCode = http.StatusOK
		}
		if access := r.asPerson(http.MethodGet, "/api/v2/projects/HIDDEN/access", nil, apitest.AccessFull); access.Code != wantCode {
			t.Errorf("%s: full@ reads the private HIDDEN's access %d %s, want %d", when, access.Code, apitest.FirstLine(access.Body.String()), wantCode)
		}
		minted := r.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "a token", "scopes": []string{model.ScopePerson}}, apitest.AccessOwner)
		if minted.Code != http.StatusCreated {
			t.Fatalf("%s: owner@ mints an agent token %d %s, want 201", when, minted.Code, apitest.FirstLine(minted.Body.String()))
		}
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
		notFound := apicode.AgentTokenNotFound.Name()
		if listed := r.Send(t, http.MethodDelete, "/api/v2/tokens/"+token.ID, nil, apitest.AccessAdmin); listed.Code != http.StatusNotFound || apitest.RefusalCode(listed.Body.Bytes()) != notFound {
			t.Errorf("%s: DISPATCH_ADMINS's admin@ revokes owner@'s token %d %s, want 404 %s", when, listed.Code, apitest.FirstLine(listed.Body.String()), notFound)
		}
		revoke := r.Send(t, http.MethodDelete, "/api/v2/tokens/"+token.ID, nil, apitest.AccessFull)
		switch {
		case want && revoke.Code != http.StatusNoContent:
			t.Errorf("%s: full@ revokes owner@'s token %d %s, want 204", when, revoke.Code, apitest.FirstLine(revoke.Body.String()))
		case !want && (revoke.Code != http.StatusNotFound || apitest.RefusalCode(revoke.Body.Bytes()) != notFound):
			t.Errorf("%s: full@ revokes owner@'s token %d %s, want 404 %s", when, revoke.Code, apitest.FirstLine(revoke.Body.String()), notFound)
		}
	}
	power("no set", false)
	read := r.stamps.Now()
	if put := r.putGroups(read, map[string][]string{frontGroup("admin"): {apitest.AccessFull}}); put.Code != http.StatusOK {
		t.Fatalf("the set answered %d %s, want 200", put.Code, put.Body.String())
	}
	power("a fresh set", true)
	r.stamps.Set(read.Add(16 * time.Minute))
	power("16 minutes after the read", false)
}

// TestTheGroupSetBodyIsRefusedWholeForEachFault: PUT /api/internal/groups refuses a body of each
// fault with its own code and writes nothing, so the next sound set is the first one held.
func TestTheGroupSetBodyIsRefusedWholeForEachFault(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	now := r.stamps.Now()
	stamp := now.Format(time.RFC3339Nano)
	for _, row := range []struct {
		name string
		body any
		want apicode.Code
	}{
		{"no JSON object", json.RawMessage(`["as_of"]`), apicode.InvalidJSON},
		{"no as_of", json.RawMessage(`{"groups":{}}`), apicode.GroupsBody},
		{"groups null", json.RawMessage(`{"as_of":"` + stamp + `","groups":null}`), apicode.GroupsBody},
		{"a key of its own", json.RawMessage(`{"as_of":"` + stamp + `","groups":{},"more":1}`), apicode.GroupsBody},
		{"as_of twice", json.RawMessage(`{"as_of":"` + stamp + `","as_of":"` + stamp + `","groups":{}}`), apicode.GroupsBody},
		{"a group of another domain", map[string]any{"as_of": now, "groups": map[string][]string{"eng@other.example": {}}}, apicode.GroupAddressInvalid},
		{"a member that is no address", map[string]any{"as_of": now, "groups": map[string][]string{frontGroup("admin"): {"not-an-address"}}}, apicode.GroupAddressInvalid},
		{"one group named twice", json.RawMessage(`{"as_of":"` + stamp + `","groups":{"Eng@example.com":[],"eng@example.com":[]}}`), apicode.GroupNamedTwice},
		{"members null", json.RawMessage(`{"as_of":"` + stamp + `","groups":{"eng@example.com":null}}`), apicode.GroupMembersNull},
		{"as_of two minutes ahead", map[string]any{"as_of": now.Add(2 * time.Minute), "groups": map[string][]string{}}, apicode.GroupsAsOfAhead},
	} {
		response := r.asService(http.MethodPut, "/api/internal/groups", row.body, frontFeed, []string{frontGroup("group-set")})
		if code := apitest.RefusalCode(response.Body.Bytes()); response.Code != http.StatusBadRequest || code != row.want.Name() {
			t.Errorf("%s: answered %d %s, want 400 %s", row.name, response.Code, apitest.FirstLine(response.Body.String()), row.want.Name())
		}
	}
	if put := r.putGroups(now.Add(-time.Minute), map[string][]string{}); put.Code != http.StatusOK {
		t.Fatalf("a sound set after the refused ones answered %d %s, want 200: a refused body wrote a set", put.Code, put.Body.String())
	}
}

// TestPrivacyAcknowledgementsUseTheRoleStore proves that an unlisted caller can
// acknowledge the open revision for the store in its role. A listed caller without
// the role and a caller naming another store are refused.
func TestPrivacyAcknowledgementsUseTheRoleStore(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	testserver.SeedPrivacyPreparation(t, r.AccessFixture, "SEEN", "preparing", 8)
	const target = "/api/v2/projects/SEEN/privacy-state/acks/"
	body := map[string]any{"revision": 8, "held": "held"}

	apitest.RequireRefused(t, r.asService(http.MethodPut, target+"archive", body, frontListed, frontGroupsBut("privacy-archive")),
		http.StatusUnauthorized, apicode.Unauthorized.Name())
	role := []string{frontGroup("privacy-archive")}
	apitest.RequireRefused(t, r.asService(http.MethodPut, target+"other", body, frontUnlisted, role),
		http.StatusForbidden, apicode.PrivacyStoreRequired.Name())
	response := r.asService(http.MethodPut, target+"archive", body, frontUnlisted, role)
	apitest.RequireTaken(t, "the role holder acknowledges its store", response, http.StatusOK)
	result := apitest.DecodeBody[struct {
		Project  string `json:"project"`
		Store    string `json:"store"`
		Revision int64  `json:"revision"`
		Held     string `json:"held"`
	}](t, response)
	if result.Project != "SEEN" || result.Store != "archive" || result.Revision != 8 || result.Held != "held" {
		t.Errorf("acknowledgement = %+v, want SEEN archive revision 8 held", result)
	}
	var held string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'SEEN' AND revision = 8 AND store = 'archive'`).Scan(&held); err != nil || held != "held" {
		t.Errorf("stored acknowledgement = %q (%v), want held", held, err)
	}
}

// TestLegacySessionMoveAssignmentUsesTheRole proves that, with only the legacy account
// configured, a session-move holder assigns the stopped session and receives its prior
// registration. Control: a caller without that role is refused.
func TestLegacySessionMoveAssignmentUsesTheRole(t *testing.T) {
	t.Parallel()
	const (
		account    = "system:serviceaccount:example-source:runner"
		source     = "019a0000-1234-7000-8000-000000000001"
		target     = "019a0000-1234-7000-8000-000000000002"
		generation = "2026-12-21T14:25:00.123456789Z"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "stopped-move-registration" {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": apitest.BrokerTestSession, "principal": "service:" + account, "key_thumbprint": "old-key",
		})
	}))
	t.Cleanup(listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	fixture := testserver.NewAccessFixture(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), RoleFront: enforcedFront(t),
		SessionMoveLegacy: core.SessionMoveLegacy{Account: account},
	})
	r := roleFrontRig{AccessFixture: fixture, t: t, issuer: issuer}
	body := map[string]string{
		"session_id": apitest.BrokerTestSession, "person": apitest.AccessFull,
		"sandbox_uid": target, "legacy_source_sandbox_uid": source, "generation": generation,
	}
	const path = "/api/v2/session-moves/assign"
	apitest.RequireRefused(t, r.asService(http.MethodPost, path, body, frontUnlisted, frontGroupsBut("session-move")),
		http.StatusUnauthorized, apicode.Unauthorized.Name())
	response := r.asService(http.MethodPost, path, body, frontUnlisted, []string{frontGroup("session-move")})
	apitest.RequireTaken(t, "the role holder assigns the legacy session", response, http.StatusOK)
	assignment := apitest.DecodeBody[accessapi.SessionMoveAssignedForTest](t, response)
	if assignment.SessionID != apitest.BrokerTestSession || assignment.Person != apitest.AccessFull ||
		assignment.SandboxUID != target || assignment.LegacySourceSandboxUID != source || assignment.Generation != generation ||
		assignment.PriorRegistration == nil || assignment.PriorRegistration.Principal != "service:"+account ||
		assignment.PriorRegistration.KeyThumbprint != "old-key" {
		t.Errorf("legacy assignment = %s, want the requested move and the legacy account's prior key", response.Body.String())
	}
}

// TestAccessReadRoleReachesPrivateProjectMembership proves that an unlisted caller
// holding access-read gets the actual membership of a private project. Control:
// a listed caller holding other roles is refused.
func TestAccessReadRoleReachesPrivateProjectMembership(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	r.Project(t, "PRIV")
	apitest.RequireTaken(t, "the owner lists the restricted member",
		r.Send(t, http.MethodPut, "/api/v2/projects/PRIV/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	r.MakePrivate(t, "PRIV")
	const path = "/api/v2/projects/PRIV/membership?person=" + apitest.AccessRestricted
	apitest.RequireRefused(t, r.asService(http.MethodGet, path, nil, frontListed, frontGroupsBut("access-read")),
		http.StatusUnauthorized, apicode.Unauthorized.Name())
	response := r.asService(http.MethodGet, path, nil, frontUnlisted, []string{frontGroup("access-read")})
	apitest.RequireTaken(t, "the role holder reads private project membership", response, http.StatusOK)
	answer := apitest.DecodeBody[model.AccessAnswer](t, response)
	if !answer.Visible || answer.MemberKind != "restricted" || answer.Visibility != model.ProjectPrivate || answer.Owner != apitest.AccessOwner {
		t.Errorf("private membership = %+v, want visible, restricted, private and owned by %s", answer, apitest.AccessOwner)
	}
}

// TestOnlyAFreshAdministratorSignedInAsThemselvesCanChangeMembers proves that a
// stale set refuses an eligible write without changing the member. Controls: an
// agent credential is refused before the freshness check, a full non-admin is
// refused with a fresh set, and a fresh administrator can make the same change.
func TestOnlyAFreshAdministratorSignedInAsThemselvesCanChangeMembers(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	admins := map[string][]string{frontGroup("admin"): {apitest.AccessFull}}
	read := r.stamps.Now()
	apitest.RequireTaken(t, "populate the admin group", r.putGroups(read, admins), http.StatusOK)
	const target = "/api/v2/members/" + apitest.AccessRestricted
	body := map[string]string{"member_kind": "full"}
	apitest.RequireRefused(t, r.asPerson(http.MethodPut, target, body, apitest.AccessOwner),
		http.StatusForbidden, apicode.AdminRequired.Name())
	minted := r.Send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "administrator's agent", "scopes": []string{model.ScopePerson, model.ScopeApprove}}, apitest.AccessFull)
	apitest.RequireTaken(t, "the administrator mints an agent token", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token

	r.stamps.Set(read.Add(16 * time.Minute))
	apitest.RequireRefused(t, r.asPerson(http.MethodPut, target, body, apitest.AccessFull),
		http.StatusServiceUnavailable, apicode.GroupSetStale.Name())
	apitest.RequireRefused(t, r.asToken(http.MethodPut, target, body, token),
		http.StatusForbidden, apicode.AdminRequired.Name())
	if kind, err := access.MemberKind(t.Context(), r.Database.Pool, apitest.AccessRestricted); err != nil || kind != model.MemberRestricted {
		t.Fatalf("the refused writes left the target %q (%v), want restricted", kind, err)
	}
	apitest.RequireTaken(t, "refresh the admin group", r.putGroups(r.stamps.Now(), admins), http.StatusOK)
	apitest.RequireTaken(t, "the administrator changes the member", r.asPerson(http.MethodPut, target, body, apitest.AccessFull), http.StatusOK)
	if kind, err := access.MemberKind(t.Context(), r.Database.Pool, apitest.AccessRestricted); err != nil || kind != model.MemberFull {
		t.Errorf("the administrator's write left the target %q (%v), want full", kind, err)
	}
}

// TestSessionMoveReservationWorksWithTheFrontAndNoConsumers proves that a live box
// session can reserve a move for a role holder to consume when the old list is empty.
// Control: the same box credential and request are refused with the front off.
func TestSessionMoveReservationWorksWithTheFrontAndNoConsumers(t *testing.T) {
	t.Parallel()
	const (
		proof   = "the-box-registration-proof"
		sandbox = "019a0000-1234-7000-8000-0000000000d1"
		path    = "/api/v2/session-moves"
	)
	box := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson,
			"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof),
		})
	}))
	t.Cleanup(listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	reserve := func(front rolefront.Front) (*httptest.ResponseRecorder, http.Handler) {
		t.Helper()
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
			EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), RoleFront: front,
		})
		token := apitest.PersonScopedTokenAnswer(box.Jkt)
		token.Machine = "box@project.iam.gserviceaccount.com"
		rig.Broker.Says("box", token)
		response := rig.Serve(box.Presenting(t, http.MethodPost, path, "box",
			map[string]string{"sandbox_uid": sandbox, "registration_proof": proof}))
		return response, rig.Handler
	}
	off, _ := reserve(rolefront.Front{})
	apitest.RequireRefused(t, off, http.StatusForbidden, apicode.NotAuthor.Name())
	response, handler := reserve(enforcedFront(t))
	apitest.RequireTaken(t, "the front enables reservations without a consumer list", response, http.StatusCreated)
	result := apitest.DecodeBody[struct {
		SessionID  string `json:"session_id"`
		SandboxUID string `json:"sandbox_uid"`
	}](t, response)
	if result.SessionID != apitest.BrokerTestSession || result.SandboxUID != sandbox {
		t.Errorf("reservation = %+v, want the box session and Sandbox %s", result, sandbox)
	}
	request := apitest.NewAgentRequest(t, http.MethodPost, path+"/consume", map[string]string{
		"sandbox_uid": sandbox, "session_id": apitest.BrokerTestSession, "person": apitest.BrokerTestPerson,
	}, issuer.MintAs(t, frontUnlisted))
	request.Header.Set(rolefront.Header, frontGroup("session-move"))
	consumed := httptest.NewRecorder()
	handler.ServeHTTP(consumed, request)
	apitest.RequireTaken(t, "the role holder consumes the reservation", consumed, http.StatusOK)
}

// TestTheOffRoleFrontIgnoresRolloutSettingsOnRequests proves that a loaded off
// front with a group form and principal prefix still admits by the lists. Controls:
// a client role cannot admit an unlisted caller, and a listed cluster token's
// non-string email claim does not change its existing admission.
func TestTheOffRoleFrontIgnoresRolloutSettingsOnRequests(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"DISPATCH_ROLE_FRONT": "off", "DISPATCH_ROLE_GROUP": frontGroupForm, "DISPATCH_ROLE_PRINCIPAL_PREFIX": "wp-",
	}
	front, err := rolefront.Load(func(key string) string { return settings[key] },
		"DISPATCH_ROLE_FRONT", "DISPATCH_ROLE_GROUP", "DISPATCH_ROLE_PRINCIPAL_PREFIX")
	if err != nil {
		t.Fatal(err)
	}
	r := newRoleFrontRig(t, front)
	for _, role := range frontServiceRoles {
		t.Run(role, func(t *testing.T) {
			frontRoutes[role].requireOffControls(t, r, role)
		})
	}
	claims := r.issuer.Claims(frontListed, apitest.ServiceTokenAudience)
	claims["email"] = map[string]string{"address": "wp-box@example.com"}
	token := r.issuer.Mint(t, r.issuer.Signing, claims)
	route := frontRoutes["access-read"]
	route.requireResult(t, "off: listed cluster token with a non-string email",
		r, route.sendToken(r, token, []string{frontGroup("repo-read")}))
}

// TestGroupSetReplayAndBodyLimitPreserveTheHeldSet proves that successful writes
// return the stored timestamp and the sorted changed groups. Controls: an exact
// replay and an oversized newer set are refused and leave the accepted set held.
func TestGroupSetReplayAndBodyLimitPreserveTheHeldSet(t *testing.T) {
	t.Parallel()
	r := newRoleFrontRig(t, enforcedFront(t))
	now := r.stamps.Now()
	first := now.Add(-2 * time.Second)
	admin := frontGroup("admin")
	apitest.RequireTaken(t, "the initial group set",
		r.putGroups(first, map[string][]string{admin: {apitest.AccessFull}, "zeta@example.com": {apitest.AccessOwner}}), http.StatusOK)
	asOf := first.Add(time.Second + 123456789*time.Nanosecond)
	groups := map[string][]string{admin: {apitest.AccessFull}, "alpha@example.com": {apitest.AccessOwner}}
	updated := r.putGroups(asOf, groups)
	apitest.RequireTaken(t, "the newer group set", updated, http.StatusOK)
	wantAsOf := asOf.Truncate(time.Microsecond)
	answer := apitest.DecodeBody[frontGroupsAnswer](t, updated)
	if !answer.AsOf.Equal(wantAsOf) || !slices.Equal(answer.Changed, []string{"workspace.alpha", "workspace.zeta"}) {
		t.Errorf("updated set = %+v, want as_of %s and changed [workspace.alpha workspace.zeta]", answer, wantAsOf)
	}
	replay := func() {
		t.Helper()
		response := r.putGroups(asOf, groups)
		apitest.RequireRefused(t, response, http.StatusConflict, apicode.GroupsOutdated.Name())
		held := apitest.DecodeBody[struct {
			AsOf time.Time `json:"held_as_of"`
		}](t, response)
		if !held.AsOf.Equal(wantAsOf) {
			t.Errorf("replay held_as_of = %s, want %s", held.AsOf, wantAsOf)
		}
	}
	replay()
	body := `{"as_of":"` + now.Format(time.RFC3339Nano) + `","groups":{}}` + strings.Repeat(" ", 8<<20)
	request := httptest.NewRequest(http.MethodPut, "/api/internal/groups", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+r.issuer.MintAs(t, frontFeed))
	request.Header.Set(rolefront.Header, frontGroup("group-set"))
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	apitest.RequireRefused(t, response, http.StatusRequestEntityTooLarge, apicode.RequestTooLarge.Name())
	replay()
	if status, code := r.members(apitest.AccessFull); status != http.StatusOK {
		t.Errorf("the held admin group answers %d %s after the oversized update, want 200", status, code)
	}
}
