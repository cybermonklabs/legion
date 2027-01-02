//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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

// newRoleFrontRig serves Dispatch with front, with every service list naming frontListed, the
// privacy store archive paired with it, DISPATCH_ADMINS naming apitest.AccessAdmin, and a clock
// whose now the test moves.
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

// asService sends the request as subject's verified service-account token, with x-theorem-roles
// holding groups, one copy per entry of copies; no copy at all where copies is nil.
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
}

var frontRoutes = map[string]frontRoute{
	"access-read":     {http.MethodGet, "/api/v2/access/person?person=" + apitest.AccessFull, nil},
	"repo-read":       {http.MethodGet, "/api/v2/access/projects/SEEN/repositories", nil},
	"session-move":    {http.MethodPost, "/api/v2/session-moves/consume", func(roleFrontRig) any { return map[string]any{} }},
	"privacy-archive": {http.MethodGet, "/api/v2/projects/SEEN/privacy-state", nil},
	"group-set": {http.MethodPut, "/api/internal/groups", func(r roleFrontRig) any {
		r.stamps.Advance(time.Second)
		return map[string]any{"as_of": r.stamps.Now(), "groups": map[string][]string{}}
	}},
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

func frontAdmitted(response *httptest.ResponseRecorder) bool {
	return response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden
}

// TestEachServiceRoleIsTheListItReplaces is DOORS's proof for each role that replaces a service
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
			offListed := route.send(off, frontListed)
			if role == "group-set" {
				if offListed.Code != http.StatusUnauthorized {
					t.Errorf("off: the group set from a listed subject answered %d %s, want 401", offListed.Code, apitest.FirstLine(offListed.Body.String()))
				}
			} else {
				if !frontAdmitted(offListed) {
					t.Errorf("off: the listed subject answered %d %s, want the route to take it", offListed.Code, apitest.FirstLine(offListed.Body.String()))
				}
				if twice := route.send(off, frontListed, []string{frontGroup("x")}, []string{"not a group"}); !frontAdmitted(twice) {
					t.Errorf("off: the listed subject with two malformed x-theorem-roles answered %d %s, want the header unread and the route to take it", twice.Code, apitest.FirstLine(twice.Body.String()))
				}
			}
			if claimed := route.send(off, frontUnlisted, []string{frontGroup(role)}); claimed.Code != http.StatusUnauthorized {
				t.Errorf("off: an unlisted subject that sends the group of %s itself answered %d %s, want 401", role, claimed.Code, apitest.FirstLine(claimed.Body.String()))
			}
			if held := route.send(enforce, frontUnlisted, []string{frontGroup(role)}); !frontAdmitted(held) {
				t.Errorf("enforce: an unlisted subject with the role %s answered %d %s, want the route to take it", role, held.Code, apitest.FirstLine(held.Body.String()))
			}
			if others := route.send(enforce, frontListed, frontGroupsBut(role)); others.Code != http.StatusUnauthorized {
				t.Errorf("enforce: the listed subject with every role but %s answered %d %s, want 401", role, others.Code, apitest.FirstLine(others.Body.String()))
			}
			missing := route.send(enforce, frontListed)
			if code := apitest.RefusalCode(missing.Body.Bytes()); missing.Code != http.StatusUnauthorized || code != apicode.Unauthorized.Name() {
				t.Errorf("enforce: the listed subject with no x-theorem-roles answered %d %s, want 401 %s", missing.Code, apitest.FirstLine(missing.Body.String()), apicode.Unauthorized.Name())
			}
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
			if held := route.sendToken(enforce, mint(frontUnlisted, false), []string{frontGroup(role)}); !frontAdmitted(held) {
				t.Errorf("enforce: the same token with a subject and the role %s answered %d %s, want the route to take it", role, held.Code, apitest.FirstLine(held.Body.String()))
			}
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
	if code, name := off.members(apitest.AccessFull, frontGroup("admin")); code != http.StatusForbidden || name != apicode.AdminRequired.Name() {
		t.Fatalf("off: full@ with the admin group in a header of its own reads the members %d %s, want 403 %s", code, name, apicode.AdminRequired.Name())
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
