package routes

// invited_signin_test.go holds the router's tests of Google sign-in under a Workspace domain beside
// the invitations: the Workspace signs in by its ID token's hd, and a verified email outside the
// Workspace signs in while a project's access list names it, directly or through a group, or an
// admin's registration stands. Each test drives the router main serves over Postgres, the bucket
// envoy_private_projects and a stand-in Google (newInvitedSignInRig).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/access/buckettest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// notInvited is what the refusal page says of a verified email outside the Workspace that nothing
// invites, after the email; no other refusal says it.
const notInvited = "is not invited to Dispatch"

// notInDomain is what the refusal page says of an address of the Workspace whose token carries no
// hd, or another Workspace's, after the email.
const notInDomain = "is not in the domain that may use Dispatch"

// invitedSignInKeyOnce and invitedSignInKey are the key every invitedSignInRig's issuer signs
// with, generated once for the test binary by the first rig that asks for it
// (invitedSignInSigningKey): a 2048-bit RSA key takes a tenth of a second or more to generate under
// -race, and most rows here build a rig of their own. Each rig serves it from an issuer of its own,
// whose own address is the issuer its tokens name, so sharing the key shares no token between rigs.
var (
	invitedSignInKeyOnce sync.Once
	invitedSignInKey     *oidctest.Key
)

// invitedSignInSigningKey answers invitedSignInKey, generating it on the first call.
func invitedSignInSigningKey(t *testing.T) *oidctest.Key {
	t.Helper()
	invitedSignInKeyOnce.Do(func() { invitedSignInKey = oidctest.NewKey(t, "invited-signing-key") })
	if invitedSignInKey == nil {
		t.Fatal("the invited sign-in rigs' signing key was never generated: the rig that generated it failed first")
	}
	return invitedSignInKey
}

// standInInvitations is the rig's invitations (*access.Invitations), whose read of whether an
// invitation stands a row may answer in their stead for a while (answer): the callback's read
// (Invited) then answers what the row's read answers, and the hourly check's (Confirm) answers the
// row's read's error, when it has one, and writes nothing, as the real check answers a read that
// failed. Its sign-in (SignIn) is always the real one, which reads the invitation again under the
// person's row lock.
type standInInvitations struct {
	*access.Invitations
	mu   sync.Mutex
	read func() (bool, error)
}

var _ identity.Invitations = (*standInInvitations)(nil)

// answer makes read answer the invitations' reads until restore, which t's cleanup calls too.
func (s *standInInvitations) answer(t *testing.T, read func() (bool, error)) (restore func()) {
	s.set(read)
	restore = func() { s.set(nil) }
	t.Cleanup(restore)
	return restore
}

func (s *standInInvitations) set(read func() (bool, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = read
}

// standIn is the row's read, nil while the real one answers.
func (s *standInInvitations) standIn() func() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read
}

func (s *standInInvitations) Invited(ctx context.Context, email string) (bool, error) {
	if read := s.standIn(); read != nil {
		return read()
	}
	return s.Invitations.Invited(ctx, email)
}

func (s *standInInvitations) Confirm(ctx context.Context, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error) {
	if read := s.standIn(); read != nil {
		if _, err := read(); err != nil {
			return false, err
		}
	}
	return s.Invitations.Confirm(ctx, email, checked, subject, refreshToken)
}

// unreadable is a read of the invitations that fails, as a database that does not answer fails it.
func unreadable() (bool, error) {
	return false, fmt.Errorf("%w: the row's stand-in read fails", identity.ErrInvitationsUnreadable)
}

// invitedSignInRig is the router main serves under Google sign-in with a domain, over a database of
// its own: Dispatch's people, sessions, projects, access lists, groups and registrations in
// Postgres (storetest.Open), the bucket envoy_private_projects on a hub of its own
// (buckettest.StartHub), and a stand-in Google (oidctest) whose client lists the callbacks of the
// canonical address, tableCanonical, and of the served one, tableServed. Its rule admits the
// Workspace of rigDomain, whose other domain is alias.example, by the ID token's hd, and every
// verified email outside the Workspace that an access list or a registration invites
// (identity.NewDomainRule over access.Invitations). rigGoogleEmail, a person of the Workspace,
// signs in first: they are the administrator (DISPATCH_ADMINS), own the projects the rows create,
// and write each project, access list, group and registration through the API's routes with their
// cookie, from a page of the canonical address. Two writes go round the routes, each for the
// reason its helper gives: a project made private (makePrivate), and a person a header identity
// records (record).
//
// Its signInRig is that router, the context and options it was built from, the membership its
// cookie identity confirms people by, the issuer, and a fake clock that bounds the membership's
// refresh and that the issuer's token endpoint may wait on (DelayTokenOn). The signInRig's
// in-memory people and sessions are nil: the database holds both.
type invitedSignInRig struct {
	*signInRig
	database     *store.Store
	request      *store.Store
	peopleStore  *store.PgPeopleStore
	sessionStore *store.PgSessionStore
	flow         *oidc.CodeFlow
	invitations  *standInInvitations
	// bucket writes through the client bucketClient holds: writer, whose writes the hub takes,
	// until a row hands it putDenied, whose every key write the hub refuses (refuseBucketWrites).
	bucket            *access.Bucket
	bucketClient      atomic.Pointer[bus.Client]
	writer, putDenied *bus.Client
	// owner is the session cookie of rigGoogleEmail's sign-in.
	owner *http.Cookie
}

// newInvitedSignInRig builds the rig and signs its owner in.
func newInvitedSignInRig(t *testing.T) *invitedSignInRig {
	t.Helper()
	database := storetest.Open(t)
	people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	writer, putDenied := buckettest.StartHub(t)
	rig := &invitedSignInRig{
		signInRig:    &signInRig{issuer: oidctest.New(t), clock: clocktest.New(time.Unix(0, 0))},
		database:     database,
		request:      storetest.Request(t, database),
		peopleStore:  people,
		sessionStore: store.NewPgSessionStore(database.Pool),
		writer:       writer,
		putDenied:    putDenied,
	}
	rig.bucketClient.Store(writer)
	rig.bucket = access.NewBucket(func(context.Context) (access.BusClient, error) { return rig.bucketClient.Load(), nil }, 1, database.Pool)
	rig.invitations = &standInInvitations{Invitations: access.NewInvitations(database.Pool, rig.bucket, people)}
	key := invitedSignInSigningKey(t)
	rig.issuer.Publish(key)
	rig.issuer.EnableCodeFlow(key, rigClientID, "dispatch-secret", tableCanonical+"/auth/callback", tableServed+"/auth/callback")
	rig.flow = oidc.NewCodeFlow(rig.issuer.URL(), rigClientID, "dispatch-secret", rigDomain)
	rig.handler, rig.ctx, rig.options, rig.membership = rig.newProcess(t, "alias.example")
	rig.owner = admitted(t, "the owner's Workspace sign-in", rig.signIn(t, googleClaims("google-subject")))
	return rig
}

// newProcess is a Dispatch process over the rig's database, bucket, issuer and invitations, whose
// Google sign-in admits the Workspace of rigDomain, workspaceDomains being its other domains
// (DISPATCH_SIGNIN_WORKSPACE_DOMAINS), by hd, and the invited emails outside it: its router, the
// context and options it was built from, and the membership its cookie identity confirms people
// by, whose refresh is bounded on the rig's fake clock.
func (rig *invitedSignInRig) newProcess(t *testing.T, workspaceDomains ...string) (http.Handler, *AppContext, AppContextOptions, *identity.Membership) {
	t.Helper()
	rule, err := identity.NewDomainRule(rigDomain, workspaceDomains, rig.invitations)
	if err != nil {
		t.Fatalf("build the sign-in rule: %v", err)
	}
	membership := &identity.Membership{People: rig.peopleStore, Sessions: rig.sessionStore, SignIn: rig.flow, Rule: rule, Clock: rig.clock}
	cookies := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessionStore, Membership: membership}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: rig.database, Request: rig.request, Events: broker, Identity: cookies,
		Origins: text.ServerOrigins(tableCanonical, []string{tableServed}, nil),
	})
	t.Cleanup(func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	options := AppContextOptions{
		SigningKey:    testSigningKey,
		People:        rig.peopleStore,
		Sessions:      rig.sessionStore,
		Identity:      cookies,
		SignIn:        rig.flow,
		SignInRule:    rule,
		Store:         rig.request,
		System:        rig.database,
		Admins:        []string{rigGoogleEmail},
		PrivateBucket: rig.bucket,
		ServerURL:     tableCanonical,
		ServedOrigins: []string{tableServed},
		Docs:          documents,
		Events:        broker,
		Lifetime:      t.Context(),
	}
	ctx, err := BuildAppContext(options)
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	return handler, ctx, options, membership
}

// refuseBucketWrites hands the bucket the put-denied client: from now on the hub refuses each key
// the rig's Dispatch writes, as a hub refuses a Dispatch whose grant names no key of the bucket.
func (rig *invitedSignInRig) refuseBucketWrites() {
	rig.bucketClient.Store(rig.putDenied)
}

// send is method path, with body as JSON (nil for none), sent to the canonical address by a
// browser on a page there (its Origin) holding cookie (none when nil).
func (rig *invitedSignInRig) send(t *testing.T, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
		payload = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, tableCanonical+path, payload)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Origin", tableCanonical)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// asOwner is send as the owner, failing t unless the route answers want.
func (rig *invitedSignInRig) asOwner(t *testing.T, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := rig.send(t, rig.owner, method, path, body)
	if response.Code != want {
		t.Fatalf("%s %s as the owner: %d %s, want %d", method, path, response.Code, strings.TrimSpace(response.Body.String()), want)
	}
	return response
}

// project creates the public project key, which the owner owns.
func (rig *invitedSignInRig) project(t *testing.T, key string) {
	t.Helper()
	rig.asOwner(t, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": key + " project"}, http.StatusCreated)
}

// makePrivate makes the project key private. Its route, PUT /api/v2/projects/{key}/access with
// visibility private, answers 409 PRIVATE_PROJECTS_OFF until the private-project switch ships, so
// the row writes the table, as the API's own tests of private projects do.
func (rig *invitedSignInRig) makePrivate(t *testing.T, key string) {
	t.Helper()
	rig.exec(t, `update projects set visibility = 'private' where key = $1`, key)
}

// giveProject makes email, a full member who has signed in, the owner of the project key.
func (rig *invitedSignInRig) giveProject(t *testing.T, key, email string) {
	t.Helper()
	rig.asOwner(t, http.MethodPut, "/api/v2/projects/"+key+"/access", map[string]string{"owner": email}, http.StatusOK)
}

// list puts email on the access list of the project key.
func (rig *invitedSignInRig) list(t *testing.T, key, email string) {
	t.Helper()
	rig.asOwner(t, http.MethodPut, "/api/v2/projects/"+key+"/access/persons/"+email, nil, http.StatusOK)
}

// unlist takes email off the access list of the project key.
func (rig *invitedSignInRig) unlist(t *testing.T, key, email string) {
	t.Helper()
	rig.asOwner(t, http.MethodDelete, "/api/v2/projects/"+key+"/access/persons/"+email, nil, http.StatusOK)
}

// group creates the access group name, or replaces its members, with members.
func (rig *invitedSignInRig) group(t *testing.T, name string, members ...string) {
	t.Helper()
	rig.asOwner(t, http.MethodPut, "/api/v2/access-groups/"+name, map[string][]string{"members": append([]string{}, members...)}, http.StatusOK)
}

// listGroup puts the group name on the access list of the project key.
func (rig *invitedSignInRig) listGroup(t *testing.T, key, name string) {
	t.Helper()
	rig.asOwner(t, http.MethodPut, "/api/v2/projects/"+key+"/access/groups/"+name, nil, http.StatusOK)
}

// unlistGroup takes the group name off the access list of the project key.
func (rig *invitedSignInRig) unlistGroup(t *testing.T, key, name string) {
	t.Helper()
	rig.asOwner(t, http.MethodDelete, "/api/v2/projects/"+key+"/access/groups/"+name, nil, http.StatusOK)
}

// register is the administrator's registration of email as kind, full or limited.
func (rig *invitedSignInRig) register(t *testing.T, email, kind string) {
	t.Helper()
	rig.asOwner(t, http.MethodPut, "/api/v2/members/"+email, map[string]string{"member_kind": kind}, http.StatusOK)
}

// removeRegistration is the administrator's removal of email's registration.
func (rig *invitedSignInRig) removeRegistration(t *testing.T, email string) {
	t.Helper()
	rig.asOwner(t, http.MethodDelete, "/api/v2/members/"+email, nil, http.StatusNoContent)
}

// record writes email's people row as a header identity records the person it names
// (store.PgPeopleStore.Record): a full member, signed in, holding no registration. No route of
// this router writes such a row for an address outside the Workspace: an administrator's PUT
// registers the person, and a sign-in an invitation admits makes them limited.
func (rig *invitedSignInRig) record(t *testing.T, email string) {
	t.Helper()
	if err := rig.peopleStore.Record(context.Background(), email); err != nil {
		t.Fatalf("record %s: %v", email, err)
	}
}

// issueDocument is the spec document of an issue the owner files in the project key: a room a
// document socket opens.
func (rig *invitedSignInRig) issueDocument(t *testing.T, key string) string {
	t.Helper()
	response := rig.asOwner(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": key, "title": "A documented issue", "spec": "The spec."}, http.StatusCreated)
	var created struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.PrimaryArtifactID == "" {
		t.Fatalf("the issue created names no document: %s (%v)", response.Body.String(), err)
	}
	return created.PrimaryArtifactID
}

func (rig *invitedSignInRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.Join(strings.Fields(sql), " "), err)
	}
}

// lapse dates email's confirmation two hours back, past identity.MembershipMaxAge, so the next
// request of each of their cookies checks their sign-in again.
func (rig *invitedSignInRig) lapse(t *testing.T, email string) {
	t.Helper()
	rig.exec(t, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, email)
}

// changeGrants changes the claims each refresh of email's sign-ins answers with, as Google does when
// that account changes, and leaves every other account's as they are.
func (rig *invitedSignInRig) changeGrants(email string, change func(claims map[string]any)) {
	rig.issuer.UpdateGrants(func(claims map[string]any) {
		if claims["email"] == email {
			change(claims)
		}
	})
}

// personRow is email's people row as the rows compare it: whether it exists, and each column a
// sign-in, the hourly check or an administrator writes, as text ("" for null). The refresh token is
// the sealed text the column holds, which every write of it seals anew.
type personRow struct {
	found                                                                    bool
	memberKind, signedInAt, subject, refreshToken, confirmedAt, registeredAt string
	invitedSignIn                                                            bool
}

func (rig *invitedSignInRig) row(t *testing.T, email string) personRow {
	t.Helper()
	row := personRow{found: true}
	err := rig.database.Pool.QueryRow(context.Background(), `
		select member_kind, coalesce(signed_in_at::text, ''), coalesce(sub, ''), coalesce(refresh_token, ''),
			coalesce(confirmed_at::text, ''), coalesce(registered_at::text, ''), invited_sign_in
		from people where email = $1
	`, email).Scan(&row.memberKind, &row.signedInAt, &row.subject, &row.refreshToken, &row.confirmedAt, &row.registeredAt, &row.invitedSignIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return personRow{}
	}
	if err != nil {
		t.Fatalf("read %s's people row: %v", email, err)
	}
	return row
}

// generation is email's session generation (user_sessions), 0 where the table holds no row.
func (rig *invitedSignInRig) generation(t *testing.T, email string) int64 {
	t.Helper()
	var generation int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce((select generation from user_sessions where login = $1), 0)`, email).Scan(&generation); err != nil {
		t.Fatalf("read %s's session generation: %v", email, err)
	}
	return generation
}

// refreshToken is the refresh token email's row holds, opened from its seal.
func (rig *invitedSignInRig) refreshToken(t *testing.T, email string) string {
	t.Helper()
	membership, found, err := rig.peopleStore.Membership(context.Background(), email)
	if err != nil || !found {
		t.Fatalf("read %s's membership: found %t, %v", email, found, err)
	}
	return membership.RefreshToken
}

// requireLogin requires GET /auth/whoami of the browser holding cookie to answer 200 naming login.
func (rig *invitedSignInRig) requireLogin(t *testing.T, cookie *http.Cookie, login string) {
	t.Helper()
	response := rig.whoami(cookie)
	var answer struct {
		Login string `json:"login"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Login != login {
		t.Fatalf("GET /auth/whoami with %s's cookie: %d %s, want 200 naming them", login, response.Code, strings.TrimSpace(response.Body.String()))
	}
}

// apiWhoami is GET /api/v1/whoami's answer to a browser at host holding cookie: whom the server
// takes it for, and that person's member kind.
type apiWhoami struct {
	Kind       string `json:"kind"`
	Login      string `json:"login"`
	MemberKind string `json:"member_kind"`
}

func (rig *invitedSignInRig) apiWhoami(t *testing.T, host string, cookie *http.Cookie) apiWhoami {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "https://"+host+"/api/v1/whoami", nil)
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	var answer apiWhoami
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil {
		t.Fatalf("GET /api/v1/whoami at %s: %d %s, want 200 and the caller", host, response.Code, strings.TrimSpace(response.Body.String()))
	}
	return answer
}

// projectsSeen is the keys GET /api/v2/projects lists to the browser holding cookie: the projects
// its person sees, read on the request pool under their viewer.
func (rig *invitedSignInRig) projectsSeen(t *testing.T, cookie *http.Cookie) []string {
	t.Helper()
	response := rig.send(t, cookie, http.MethodGet, "/api/v2/projects", nil)
	var page struct {
		Items []struct {
			Key string `json:"key"`
		} `json:"items"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil {
		t.Fatalf("GET /api/v2/projects: %d %s, want 200 and a page of projects", response.Code, strings.TrimSpace(response.Body.String()))
	}
	keys := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	return keys
}

// memberKinds is each member's kind as the administrator's GET /api/v2/members lists it.
func (rig *invitedSignInRig) memberKinds(t *testing.T) map[string]string {
	t.Helper()
	response := rig.asOwner(t, http.MethodGet, "/api/v2/members", nil, http.StatusOK)
	var page struct {
		Items []struct {
			Email      string `json:"email"`
			MemberKind string `json:"member_kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode GET /api/v2/members %s: %v", response.Body.String(), err)
	}
	kinds := make(map[string]string, len(page.Items))
	for _, item := range page.Items {
		kinds[item.Email] = item.MemberKind
	}
	return kinds
}

// limitedMembers is the bucket's limited-members entry as the hub holds it, read through the
// writer's client, and the entry's revision: the zero LimitedMembers at revision 0 while the hub
// holds no bucket or no such key.
func (rig *invitedSignInRig) limitedMembers(t *testing.T) (privatebucket.LimitedMembers, uint64) {
	t.Helper()
	kv, err := rig.writer.JS().KeyValue(privatebucket.Bucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return privatebucket.LimitedMembers{}, 0
	}
	if err != nil {
		t.Fatalf("open the bucket %s: %v", privatebucket.Bucket, err)
	}
	entry, err := kv.Get(privatebucket.LimitedMembersKey)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return privatebucket.LimitedMembers{}, 0
	}
	if err != nil {
		t.Fatalf("read the key %s: %v", privatebucket.LimitedMembersKey, err)
	}
	value, err := privatebucket.Decode(privatebucket.LimitedMembersKey, entry.Value())
	limited, ok := value.(privatebucket.LimitedMembers)
	if err != nil || !ok {
		t.Fatalf("the key %s holds %s, no limited-members record: %v", privatebucket.LimitedMembersKey, entry.Value(), err)
	}
	return limited, entry.Revision()
}

// dialDocument opens the document socket of the room artifact on server as the browser holding
// cookie and answers its upgrade's status: 101 once the socket opened, which it then closes.
func dialDocument(t *testing.T, server *httptest.Server, artifact string, cookie *http.Cookie) int {
	t.Helper()
	connection, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifact,
		http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
	if connection != nil {
		_ = connection.Close()
	}
	if response == nil {
		t.Fatalf("open the document socket of %s: no answer: %v", artifact, err)
	}
	return response.StatusCode
}

// personalClaims is a Google ID token's claims for a personal Google account, one of no Workspace
// (no hd), under subject, whose email Google verified.
func personalClaims(subject, email string) map[string]any {
	return map[string]any{"sub": subject, "email": email, "email_verified": true}
}

// workspaceClaims is personalClaims for an account of the Workspace: its token's hd is rigDomain.
func workspaceClaims(subject, email string) map[string]any {
	claims := personalClaims(subject, email)
	claims["hd"] = rigDomain
	return claims
}

// unverified is claims with an email Google has not verified.
func unverified(claims map[string]any) map[string]any {
	claims["email_verified"] = false
	return claims
}

// admitted requires response, the callback of the sign-in what names, to sign its person in: the
// sign-in's 302 with a session cookie, which it answers.
func admitted(t *testing.T, what string, response *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	cookie := sessionCookie(response)
	if response.Code != http.StatusFound || cookie == nil {
		t.Fatalf("%s: callback %d %s, want the sign-in's 302 with a session cookie", what, response.Code, strings.TrimSpace(response.Body.String()))
	}
	return cookie
}

// refused requires response, the callback of the sign-in what names, to be the 403 refusal page
// saying page and offering another sign-in, with no session cookie. Only the refusal of an email
// nothing invites says it is not invited.
func refused(t *testing.T, what string, response *httptest.ResponseRecorder, page string) {
	t.Helper()
	body := response.Body.String()
	if response.Code != http.StatusForbidden || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%s: callback %d %q %s, want the 403 refusal page", what, response.Code, response.Header().Get("Content-Type"), strings.TrimSpace(body))
	}
	if !strings.Contains(body, page) || !strings.Contains(body, `href="/auth/start"`) {
		t.Errorf("%s: the refusal page does not say %q and offer another sign-in: %s", what, page, body)
	}
	if !strings.Contains(page, notInvited) && strings.Contains(body, notInvited) {
		t.Errorf("%s: the refusal page says the email is not invited, for another reason: %s", what, body)
	}
	if sessionCookie(response) != nil {
		t.Errorf("%s: a refused sign-in received a session cookie", what)
	}
}

// requireRefusalLogged requires logs to hold the sign-in refusal's line carrying field, the email
// the token carried as the line writes it.
func requireRefusalLogged(t *testing.T, logs *bytes.Buffer, field string) {
	t.Helper()
	logged := logs.String()
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, "dispatch: sign-in refused") && strings.Contains(line, field) {
			return
		}
	}
	t.Errorf("no dispatch: sign-in refused line carries %s: %q", field, logged)
}

// requireStatus requires response, to the request what names, to answer status.
func requireStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: %d %s, want %d", what, response.Code, strings.TrimSpace(response.Body.String()), status)
	}
}

// TestSignInAdmitsAnEmailOnAProjectAccessListOutsideTheWorkspace: a Google account whose verified
// email is no address of the Workspace signs in while a project's access list names the email,
// directly or through a group the list names, and is named by it, lowercased. A private project's
// list invites too: the sign-in reads it before the person has a viewer, and the person then sees
// the project on the request pool. An account of another Workspace, whose token carries that
// Workspace's hd, signs in the same way. The list is read in the email's stored form, whatever case
// the owner and the token wrote it in. The sign-in records the Google account, so another account
// that takes the address ends the first one's sessions. Owning a project invites nobody: an
// outside owner whom no list names and no administrator registered is refused, and their row stays
// as it was.
func TestSignInAdmitsAnEmailOnAProjectAccessListOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)
	rig.project(t, "LIST")

	t.Run("listed_directly", func(t *testing.T) {
		rig.list(t, "LIST", "nora@outside.example")
		cookie := admitted(t, "the sign-in of an email the list names", rig.signIn(t, personalClaims("nora-subject", "nora@outside.example")))
		rig.requireLogin(t, cookie, "nora@outside.example")
	})

	t.Run("through_a_listed_group", func(t *testing.T) {
		rig.group(t, "crew", "gus@outside.example")
		rig.listGroup(t, "LIST", "crew")
		cookie := admitted(t, "the sign-in of a member of a group the list names", rig.signIn(t, personalClaims("gus-subject", "gus@outside.example")))
		rig.requireLogin(t, cookie, "gus@outside.example")
	})

	t.Run("on_a_private_project", func(t *testing.T) {
		rig.project(t, "HIDDEN")
		rig.makePrivate(t, "HIDDEN")
		rig.list(t, "HIDDEN", "petra@outside.example")
		cookie := admitted(t, "the sign-in of an email a private project's list names", rig.signIn(t, personalClaims("petra-subject", "petra@outside.example")))
		if seen := rig.projectsSeen(t, cookie); !slices.Contains(seen, "HIDDEN") {
			t.Errorf("GET /api/v2/projects with the invited person's cookie lists %v, want the private project HIDDEN that invited them", seen)
		}
	})

	t.Run("invitee_of_another_workspace", func(t *testing.T) {
		rig.list(t, "LIST", "pat@partner.example")
		claims := personalClaims("pat-subject", "pat@partner.example")
		claims["hd"] = "partner.example"
		cookie := admitted(t, "the sign-in of a listed account of another Workspace", rig.signIn(t, claims))
		rig.requireLogin(t, cookie, "pat@partner.example")
	})

	t.Run("listed_in_capitals", func(t *testing.T) {
		rig.list(t, "LIST", "Quinn.Caps@Outside.Example")
		cookie := admitted(t, "the sign-in of an email listed in capitals", rig.signIn(t, personalClaims("quinn-subject", "QUINN.CAPS@outside.example")))
		rig.requireLogin(t, cookie, "quinn.caps@outside.example")
	})

	t.Run("another_account_takes_the_address", func(t *testing.T) {
		const email = "ada@outside.example"
		rig.list(t, "LIST", email)
		first := admitted(t, "the first account's sign-in", rig.signIn(t, personalClaims("ada-subject-1", email)))
		rig.requireLogin(t, first, email)
		generation := rig.generation(t, email)
		second := admitted(t, "another account's sign-in to the same address", rig.signIn(t, personalClaims("ada-subject-2", email)))
		requireStatus(t, "the first account's cookie once another account signed in to the address", rig.whoami(first), http.StatusUnauthorized)
		rig.requireLogin(t, second, email)
		if row := rig.row(t, email); row.subject != "ada-subject-2" {
			t.Errorf("the address's row records the account %q, want ada-subject-2", row.subject)
		}
		if got := rig.generation(t, email); got != generation+1 {
			t.Errorf("session generation %d, want %d: the other account's sign-in ends every session of the first", got, generation+1)
		}
	})

	t.Run("outside_owner_with_no_listing", func(t *testing.T) {
		const email = "otis@outside.example"
		rig.record(t, email)
		rig.project(t, "OTIS")
		rig.giveProject(t, "OTIS", email)
		before := rig.row(t, email)
		refused(t, "the sign-in of an outside owner whom nothing invites", rig.signIn(t, personalClaims("otis-subject", email)), email+" "+notInvited)
		if after := rig.row(t, email); after != before {
			t.Errorf("the refused sign-in changed the owner's row from %+v to %+v", before, after)
		}
	})
}

// TestSignInAdmitsARegisteredEmailOutsideTheWorkspace: an administrator's registration
// (PUT /api/v2/members/{email}) invites a verified email outside the Workspace, at the kind it
// names, and it stands until removed: a second sign-in, after the first stamped the row, is
// admitted by it too. A registration that names the kind the row already holds, of a person who
// has signed in, is recorded all the same: once the access list that first invited them drops
// them, the registration alone still admits them.
func TestSignInAdmitsARegisteredEmailOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)

	for _, row := range []struct{ name, email, kind string }{
		{"registered_limited", "rita@outside.example", "limited"},
		{"registered_full", "ruth@outside.example", "full"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.register(t, row.email, row.kind)
			cookie := admitted(t, "the sign-in of an email registered "+row.kind, rig.signIn(t, personalClaims(row.email+"-subject", row.email)))
			if who := rig.apiWhoami(t, "a.example.test", cookie); who.Login != row.email || who.MemberKind != row.kind {
				t.Errorf("GET /api/v1/whoami answers %+v, want %s as a %s member", who, row.email, row.kind)
			}
		})
	}

	t.Run("second_sign_in", func(t *testing.T) {
		const email = "sid@outside.example"
		rig.register(t, email, "limited")
		claims := personalClaims("sid-subject", email)
		admitted(t, "the first sign-in the registration admits", rig.signIn(t, claims))
		cookie := admitted(t, "the second sign-in, once the first stamped the row", rig.signIn(t, claims))
		rig.requireLogin(t, cookie, email)
	})

	t.Run("registered_at_their_own_kind_after_the_listing_goes", func(t *testing.T) {
		const email = "kim@outside.example"
		rig.project(t, "KIM")
		rig.list(t, "KIM", email)
		claims := personalClaims("kim-subject", email)
		admitted(t, "the sign-in the listing admits", rig.signIn(t, claims))
		if row := rig.row(t, email); row.memberKind != "restricted" || row.registeredAt != "" {
			t.Fatalf("after the listed sign-in the row is %+v, want a limited member with no registration", row)
		}
		rig.register(t, email, "limited")
		rig.unlist(t, "KIM", email)
		cookie := admitted(t, "the sign-in the registration at the row's own kind admits, the listing gone", rig.signIn(t, claims))
		rig.requireLogin(t, cookie, email)
	})
}

// TestSignInRefusesAnUninvitedEmailOutsideTheWorkspace: a verified email outside the Workspace that
// no access list names and no registration invites is refused with the 403 page, which says it is
// not invited, and the dispatch: sign-in refused log line, and writes no people row. So is one
// whose invitation went between the callback's read and its write, which the sign-in reads again
// under the person's row lock (the rig's invitations answer the callback's read as invited for an
// address no list names, as such a withdrawal leaves it), and one whose registration an
// administrator removed after they signed in, whose row then stays as the removal left it.
func TestSignInRefusesAnUninvitedEmailOutsideTheWorkspace(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureRouterLogs).
	rig := newInvitedSignInRig(t)
	logs := captureRouterLogs(t)
	const email = "otto@outside.example"
	refused(t, "the sign-in of an email nothing invites", rig.signIn(t, personalClaims("otto-subject", email)), email+" "+notInvited)
	requireRefusalLogged(t, logs, "email="+email)
	if row := rig.row(t, email); row.found {
		t.Errorf("the refused sign-in wrote a people row: %+v", row)
	}

	t.Run("withdrawn_before_the_write", func(t *testing.T) {
		logs := captureRouterLogs(t)
		const email = "wanda@outside.example"
		rig.invitations.answer(t, func() (bool, error) { return true, nil })
		refused(t, "the sign-in whose invitation went before its write", rig.signIn(t, personalClaims("wanda-subject", email)), email+" "+notInvited)
		requireRefusalLogged(t, logs, "email="+email)
		if row := rig.row(t, email); row.found {
			t.Errorf("the refused sign-in wrote a people row: %+v", row)
		}
	})

	t.Run("registration_removed", func(t *testing.T) {
		logs := captureRouterLogs(t)
		const email = "remy@outside.example"
		rig.register(t, email, "limited")
		claims := personalClaims("remy-subject", email)
		admitted(t, "the sign-in the registration admits", rig.signIn(t, claims))
		rig.removeRegistration(t, email)
		before := rig.row(t, email)
		refused(t, "the sign-in after the registration's removal", rig.signIn(t, claims), email+" "+notInvited)
		requireRefusalLogged(t, logs, "email="+email)
		if after := rig.row(t, email); after != before {
			t.Errorf("the refused sign-in changed the row from %+v to %+v", before, after)
		}
	})
}

// TestSignInStillAdmitsTheWorkspace: an account of the Workspace, its token's hd the sign-in
// domain and its email verified, signs in as it does with no invitation at all, admitted by hd
// alone and never by its email's domain: on the sign-in domain and on another address. Its new row
// is a full member's, and a row an administrator registered limited stays limited. The sign-in
// records the account and that hd, not an invitation, admitted it.
func TestSignInStillAdmitsTheWorkspace(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)

	for _, row := range []struct{ name, email string }{
		{"workspace_account", "Wendy@example.com"},
		{"workspace_account_on_an_alias_address", "Wade@alias.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			login := strings.ToLower(row.email)
			cookie := admitted(t, "a Workspace account's sign-in", rig.signIn(t, workspaceClaims(login+"-subject", row.email)))
			rig.requireLogin(t, cookie, login)
			if got := rig.row(t, login); got.subject != login+"-subject" || got.invitedSignIn {
				t.Errorf("the Workspace sign-in recorded %+v, want its account and no invitation", got)
			}
		})
	}

	t.Run("new_row_is_full", func(t *testing.T) {
		const email = "nina@example.com"
		cookie := admitted(t, "a Workspace account's first sign-in", rig.signIn(t, workspaceClaims("nina-subject", email)))
		if row := rig.row(t, email); row.memberKind != "full" {
			t.Errorf("the new row is %+v, want a full member", row)
		}
		if who := rig.apiWhoami(t, "a.example.test", cookie); who.MemberKind != "full" {
			t.Errorf("GET /api/v1/whoami answers %+v, want a full member", who)
		}
	})

	t.Run("registered_limited_stays_limited", func(t *testing.T) {
		const email = "lena@example.com"
		rig.register(t, email, "limited")
		cookie := admitted(t, "the sign-in of a Workspace account registered limited", rig.signIn(t, workspaceClaims("lena-subject", email)))
		if row := rig.row(t, email); row.memberKind != "restricted" || row.invitedSignIn {
			t.Errorf("the row is %+v, want a limited member the Workspace admitted", row)
		}
		if who := rig.apiWhoami(t, "a.example.test", cookie); who.MemberKind != "limited" {
			t.Errorf("GET /api/v1/whoami answers %+v, want a limited member", who)
		}
	})
}

// TestSignInRefusesAPersonalAccountOnTheWorkspaceDomain: an address of the Workspace — on the
// sign-in domain, on a domain DISPATCH_SIGNIN_WORKSPACE_DOMAINS lists, or on a subdomain of either,
// in any case — is admitted by the Workspace's hd alone. A personal account on such an address,
// whose token carries no hd, and an account of another Workspace, whose token carries that
// Workspace's hd, are refused as not in the domain, though an access list names the address and an
// administrator registered it; the address's row stays as the registration wrote it.
func TestSignInRefusesAPersonalAccountOnTheWorkspaceDomain(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)
	rig.project(t, "WS")
	for _, row := range []struct {
		name   string
		emails []string
		hd     string
	}{
		{"sign_in_domain", []string{"pat@example.com"}, ""},
		{"listed_workspace_domain", []string{"pat@alias.example"}, ""},
		{"subdomain", []string{"pat@eng.example.com", "pat@eng.alias.example"}, ""},
		{"domain_in_capitals", []string{"Pat.Caps@Example.COM", "Pat.Caps@ALIAS.Example"}, ""},
		{"another_workspaces_hd", []string{"pia@example.com"}, "partner.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, email := range row.emails {
				login := strings.ToLower(email)
				rig.list(t, "WS", email)
				rig.register(t, email, "limited")
				claims := personalClaims(login+"-subject", email)
				if row.hd != "" {
					claims["hd"] = row.hd
				}
				before := rig.row(t, login)
				refused(t, fmt.Sprintf("the sign-in of an account with hd %q on %s", row.hd, email), rig.signIn(t, claims), login+" "+notInDomain)
				if after := rig.row(t, login); after != before {
					t.Errorf("the refused sign-in changed %s's row from %+v to %+v", login, before, after)
				}
			}
		})
	}
}

// TestAnInvitedPersonStartsAsTheSettledMemberKind: a person an invitation admits is a limited
// member — GET /api/v1/whoami, the administrator's GET /api/v2/members and the projects they see
// say so — unless an administrator registered them full. No sign-in an invitation admits makes a
// person full: a full row no registration set, a header identity's say, becomes limited, also when
// its person owns a project, which they still own and see beside the project that invited them.
// Each such sign-in writes the bucket's limited-members entry before it commits, and a bucket that
// refuses that write signs nobody in: 500, no cookie, no row.
func TestAnInvitedPersonStartsAsTheSettledMemberKind(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)
	rig.project(t, "INV")
	rig.project(t, "PUB")

	t.Run("listed_person_is_limited", func(t *testing.T) {
		const email = "lisa@outside.example"
		rig.list(t, "INV", email)
		cookie := admitted(t, "the listed person's sign-in", rig.signIn(t, personalClaims("lisa-subject", email)))
		if who := rig.apiWhoami(t, "a.example.test", cookie); who.MemberKind != "limited" {
			t.Errorf("GET /api/v1/whoami answers %+v, want a limited member", who)
		}
		if kind := rig.memberKinds(t)[email]; kind != "limited" {
			t.Errorf("GET /api/v2/members lists %s as %q, want limited", email, kind)
		}
		if seen := rig.projectsSeen(t, cookie); !slices.Contains(seen, "INV") || slices.Contains(seen, "PUB") {
			t.Errorf("the listed person sees %v, want INV, which invited them, and not the public PUB", seen)
		}
	})

	t.Run("registered_full_stays_full", func(t *testing.T) {
		const email = "fran@outside.example"
		rig.register(t, email, "full")
		cookie := admitted(t, "the sign-in of a person registered full", rig.signIn(t, personalClaims("fran-subject", email)))
		if who := rig.apiWhoami(t, "a.example.test", cookie); who.MemberKind != "full" {
			t.Errorf("GET /api/v1/whoami answers %+v, want a full member", who)
		}
		if kind := rig.memberKinds(t)[email]; kind != "full" {
			t.Errorf("GET /api/v2/members lists %s as %q, want full", email, kind)
		}
		if seen := rig.projectsSeen(t, cookie); !slices.Contains(seen, "PUB") {
			t.Errorf("the person registered full sees %v, want the public PUB among them", seen)
		}
	})

	t.Run("full_row_no_registration_set_becomes_limited", func(t *testing.T) {
		const email = "fay@outside.example"
		rig.record(t, email)
		rig.list(t, "INV", email)
		cookie := admitted(t, "the listed sign-in of a full row no registration set", rig.signIn(t, personalClaims("fay-subject", email)))
		if row := rig.row(t, email); row.memberKind != "restricted" || row.registeredAt != "" {
			t.Errorf("the row is %+v, want a limited member and still no registration", row)
		}
		if who := rig.apiWhoami(t, "a.example.test", cookie); who.MemberKind != "limited" {
			t.Errorf("GET /api/v1/whoami answers %+v, want a limited member", who)
		}
	})

	t.Run("an_owner_with_a_full_row_becomes_limited", func(t *testing.T) {
		const email = "owen@outside.example"
		rig.record(t, email)
		rig.project(t, "OWNED")
		rig.giveProject(t, "OWNED", email)
		rig.list(t, "INV", email)
		cookie := admitted(t, "the listed sign-in of an owner with a full row", rig.signIn(t, personalClaims("owen-subject", email)))
		if row := rig.row(t, email); row.memberKind != "restricted" {
			t.Errorf("the row is %+v, want a limited member", row)
		}
		var owner string
		if err := rig.database.Pool.QueryRow(context.Background(), `select owner from projects where key = 'OWNED'`).Scan(&owner); err != nil || owner != email {
			t.Errorf("OWNED's owner is %q (%v), want %s still", owner, err, email)
		}
		if seen := rig.projectsSeen(t, cookie); !slices.Contains(seen, "OWNED") || !slices.Contains(seen, "INV") || slices.Contains(seen, "PUB") {
			t.Errorf("the limited owner sees %v, want OWNED, which they own, and INV, which invited them, and not the public PUB", seen)
		}
	})

	t.Run("limited_members_entry_follows", func(t *testing.T) {
		const email = "lim@outside.example"
		rig.project(t, "LIM")
		rig.list(t, "LIM", email)
		before, _ := rig.limitedMembers(t)
		if _, named := before.Projects(email); named {
			t.Fatalf("limited-members names %s before their sign-in", email)
		}
		admitted(t, "the listed person's sign-in", rig.signIn(t, personalClaims("lim-subject", email)))
		entry, _ := rig.limitedMembers(t)
		if projects, named := entry.Projects(email); !named || !slices.Equal(projects, []string{"LIM"}) {
			t.Errorf("limited-members names %s %t with projects %v, want them with [LIM]", email, named, projects)
		}
	})

	t.Run("a_refused_bucket_signs_nobody_in", func(t *testing.T) {
		rig := newInvitedSignInRig(t)
		const email = "bea@outside.example"
		rig.project(t, "BKT")
		rig.list(t, "BKT", email)
		rig.refuseBucketWrites()
		response := rig.signIn(t, personalClaims("bea-subject", email))
		if response.Code != http.StatusInternalServerError || sessionCookie(response) != nil {
			t.Errorf("the sign-in while the bucket refuses its write: %d %v %s, want 500 with no session cookie",
				response.Code, response.Result().Cookies(), strings.TrimSpace(response.Body.String()))
		}
		if row := rig.row(t, email); row.found {
			t.Errorf("the failed sign-in left a people row: %+v", row)
		}
	})
}

// TestAWithdrawnInvitationEndsTheSessionAtTheRecheck: the hourly check of a sign-in an invitation
// admitted needs Google's refresh of the same account and an invitation that still stands. A
// confirmation younger than the hour stands, whatever was withdrawn, and Google is not asked. Once
// it is due, the withdrawal of the last invitation — the owner's removal from the access list, the
// email's removal from the listed group, the group's removal from the list, the administrator's
// removal of the registration — ends every session of the person at their next request: that
// request answers 401, the session generation rises by one, the refresh token goes, and another
// browser's cookie, unused since, answers 401 too. So does Google's refusal of the grant, and a
// refresh that names another Google account for the email. One invitation that stays keeps the
// session, with no kind and no bucket write. A read of the invitations that fails ends nothing and
// serves that request as nobody's, each surface as it answers any failed read of the caller; once
// the read answers again the same cookie is served. A person whose sessions ended signs in again
// once invited again.
//
// The check judges by the rule that admitted the sign-in, which the row records: a sign-in the
// Workspace's hd admitted ends once the refresh carries no hd, though an access list names the
// address; one an invitation admitted needs an invitation whatever hd the refresh carries, and once
// it ended, a new sign-in with the Workspace's hd is admitted by it. It judges no address of the
// Workspace again: a process that has since listed the address's domain in
// DISPATCH_SIGNIN_WORKSPACE_DOMAINS keeps the session, though it refuses a new sign-in. A check
// whose refresh was in flight while the same account signed in again ends nothing and confirms
// nothing, whether Google refused its grant or granted it: its own request is not served, and the
// newer sign-in's cookie is, on what that sign-in wrote.
func TestAWithdrawnInvitationEndsTheSessionAtTheRecheck(t *testing.T) {
	t.Parallel()
	const email = "vera@outside.example"
	// signIn is vera's sign-in on rig through her personal Google account, which must be admitted.
	signIn := func(t *testing.T, rig *invitedSignInRig, what string) *http.Cookie {
		t.Helper()
		return admitted(t, what, rig.signIn(t, personalClaims("vera-subject", email)))
	}
	// listedRig is a rig whose project WD's access list names vera.
	listedRig := func(t *testing.T) *invitedSignInRig {
		t.Helper()
		rig := newInvitedSignInRig(t)
		rig.project(t, "WD")
		rig.list(t, "WD", email)
		return rig
	}

	t.Run("younger_than_the_hour", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		cookie := signIn(t, rig, "her sign-in")
		rig.unlist(t, "WD", email)
		requireStatus(t, "her request within the hour of her confirmation, after the withdrawal", rig.whoami(cookie), http.StatusOK)
		if refreshes := rig.issuer.Refreshes(); refreshes != 0 {
			t.Errorf("Google was asked %d times within the hour, want 0", refreshes)
		}
	})

	for _, withdrawal := range []struct {
		name             string
		invite, withdraw func(t *testing.T, rig *invitedSignInRig)
	}{
		{"access_list",
			func(t *testing.T, rig *invitedSignInRig) { rig.list(t, "WD", email) },
			func(t *testing.T, rig *invitedSignInRig) { rig.unlist(t, "WD", email) }},
		{"group_member_removed",
			func(t *testing.T, rig *invitedSignInRig) { rig.group(t, "crew", email); rig.listGroup(t, "WD", "crew") },
			func(t *testing.T, rig *invitedSignInRig) { rig.group(t, "crew") }},
		{"group_unlisted",
			func(t *testing.T, rig *invitedSignInRig) { rig.group(t, "crew", email); rig.listGroup(t, "WD", "crew") },
			func(t *testing.T, rig *invitedSignInRig) { rig.unlistGroup(t, "WD", "crew") }},
		{"registration",
			func(t *testing.T, rig *invitedSignInRig) { rig.register(t, email, "limited") },
			func(t *testing.T, rig *invitedSignInRig) { rig.removeRegistration(t, email) }},
	} {
		t.Run(withdrawal.name, func(t *testing.T) {
			t.Parallel()
			rig := newInvitedSignInRig(t)
			rig.project(t, "WD")
			withdrawal.invite(t, rig)
			first := signIn(t, rig, "her sign-in in one browser")
			second := signIn(t, rig, "her sign-in in another browser")
			generation := rig.generation(t, email)
			withdrawal.withdraw(t, rig)
			rig.lapse(t, email)
			requireStatus(t, "her first browser's request once the confirmation is due", rig.whoami(first), http.StatusUnauthorized)
			if got := rig.generation(t, email); got != generation+1 {
				t.Errorf("session generation %d, want %d: the check ends every session", got, generation+1)
			}
			if row := rig.row(t, email); row.refreshToken != "" {
				t.Errorf("the ended sign-in's row still holds a refresh token: %+v", row)
			}
			requireStatus(t, "her other browser's first request since the end", rig.whoami(second), http.StatusUnauthorized)
		})
	}

	t.Run("google_refuses_the_grant", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		cookie := signIn(t, rig, "her sign-in")
		generation := rig.generation(t, email)
		rig.issuer.RevokeGrants()
		rig.lapse(t, email)
		requireStatus(t, "her request once the confirmation is due and Google refuses the grant", rig.whoami(cookie), http.StatusUnauthorized)
		if got := rig.generation(t, email); got != generation+1 {
			t.Errorf("session generation %d, want %d: a refused grant ends every session, though an invitation stands", got, generation+1)
		}
	})

	t.Run("a_read_that_fails", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		artifact := rig.issueDocument(t, "WD")
		cookie := signIn(t, rig, "her sign-in")
		server := httptest.NewServer(rig.handler)
		t.Cleanup(func() { testwait.Returns(t, "the document socket's HTTP server to close", server.Close) })
		rig.lapse(t, email)
		before, generation, token := rig.row(t, email), rig.generation(t, email), rig.refreshToken(t, email)

		restore := rig.invitations.answer(t, unreadable)
		requireCodedRefusal(t, "GET /auth/whoami while the invitations cannot be read", rig.whoami(cookie), http.StatusInternalServerError, "IDENTITY_ERROR")
		requireStatus(t, "GET /api/v2/projects, which needs a caller, while the invitations cannot be read",
			rig.send(t, cookie, http.MethodGet, "/api/v2/projects", nil), http.StatusInternalServerError)
		withCookie, withNone := rig.send(t, cookie, http.MethodGet, "/api/v2", nil), rig.send(t, nil, http.MethodGet, "/api/v2", nil)
		if withCookie.Code != withNone.Code || withCookie.Body.String() != withNone.Body.String() {
			t.Errorf("GET /api/v2 while the invitations cannot be read: %d %s, want the answer to no credential, %d %s",
				withCookie.Code, strings.TrimSpace(withCookie.Body.String()), withNone.Code, strings.TrimSpace(withNone.Body.String()))
		}
		if status := dialDocument(t, server, artifact, cookie); status != http.StatusUnauthorized {
			t.Errorf("the document socket's upgrade while the invitations cannot be read: %d, want 401", status)
		}
		if after := rig.row(t, email); after != before {
			t.Errorf("the failed reads changed her row from %+v to %+v, want nothing ended and nothing confirmed", before, after)
		}
		if got := rig.generation(t, email); got != generation {
			t.Errorf("session generation %d after the failed reads, want %d", got, generation)
		}

		restore()
		requireStatus(t, "GET /auth/whoami once the read answers again", rig.whoami(cookie), http.StatusOK)
		requireStatus(t, "GET /api/v2/projects once the read answers again", rig.send(t, cookie, http.MethodGet, "/api/v2/projects", nil), http.StatusOK)
		requireStatus(t, "GET /api/v2 once the read answers again", rig.send(t, cookie, http.MethodGet, "/api/v2", nil), http.StatusOK)
		if status := dialDocument(t, server, artifact, cookie); status != http.StatusSwitchingProtocols {
			t.Errorf("the document socket's upgrade once the read answers again: %d, want 101", status)
		}
		if got := rig.generation(t, email); got != generation {
			t.Errorf("session generation %d, want %d: no read ended her sessions", got, generation)
		}
		if got := rig.refreshToken(t, email); got != token {
			t.Errorf("her refresh token is %q, want %q as before", got, token)
		}
	})

	t.Run("one_invitation_stays", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		rig.group(t, "crew", email)
		rig.listGroup(t, "WD", "crew")
		cookie := signIn(t, rig, "her sign-in")
		rig.unlist(t, "WD", email)
		rig.lapse(t, email)
		entry, revision := rig.limitedMembers(t)
		before, generation := rig.row(t, email), rig.generation(t, email)
		requireStatus(t, "her request once the confirmation is due, the group still listed", rig.whoami(cookie), http.StatusOK)
		requireStatus(t, "her next request, on the confirmation the check wrote", rig.whoami(cookie), http.StatusOK)
		if refreshes := rig.issuer.Refreshes(); refreshes != 1 {
			t.Errorf("Google was asked %d times, want once: the check confirms the sign-in for the hour", refreshes)
		}
		if after := rig.row(t, email); after.memberKind != before.memberKind {
			t.Errorf("the check changed her kind from %s to %s", before.memberKind, after.memberKind)
		}
		if got := rig.generation(t, email); got != generation {
			t.Errorf("session generation %d, want %d", got, generation)
		}
		after, afterRevision := rig.limitedMembers(t)
		beforeProjects, _ := entry.Projects(email)
		afterProjects, named := after.Projects(email)
		if afterRevision != revision || !named || !slices.Equal(afterProjects, beforeProjects) {
			t.Errorf("limited-members moved from revision %d naming %v to revision %d naming %v (%t): the check writes no bucket",
				revision, beforeProjects, afterRevision, afterProjects, named)
		}
	})

	t.Run("invited_again_signs_in", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		cookie := signIn(t, rig, "her sign-in")
		rig.unlist(t, "WD", email)
		rig.lapse(t, email)
		requireStatus(t, "her request once the confirmation is due, the invitation gone", rig.whoami(cookie), http.StatusUnauthorized)
		rig.list(t, "WD", email)
		again := signIn(t, rig, "her sign-in once invited again")
		rig.requireLogin(t, again, email)
	})

	t.Run("a_workspace_sign_in_that_loses_hd_ends_though_invited", func(t *testing.T) {
		t.Parallel()
		const wes = "wes@example.com"
		rig := newInvitedSignInRig(t)
		rig.project(t, "WD")
		rig.list(t, "WD", wes)
		cookie := admitted(t, "a Workspace account's sign-in", rig.signIn(t, workspaceClaims("wes-subject", wes)))
		if row := rig.row(t, wes); row.invitedSignIn {
			t.Fatalf("the Workspace sign-in recorded %+v, want hd, not an invitation, as what admitted it", row)
		}
		generation := rig.generation(t, wes)
		rig.changeGrants(wes, func(claims map[string]any) { delete(claims, "hd") })
		rig.lapse(t, wes)
		requireStatus(t, "his request once the refresh carries no hd", rig.whoami(cookie), http.StatusUnauthorized)
		if got := rig.generation(t, wes); got != generation+1 {
			t.Errorf("session generation %d, want %d", got, generation+1)
		}
	})

	t.Run("now_a_workspace_account_needs_a_new_sign_in", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		first := signIn(t, rig, "her sign-in in one browser")
		second := signIn(t, rig, "her sign-in in another browser")
		rig.unlist(t, "WD", email)
		rig.changeGrants(email, func(claims map[string]any) { claims["hd"] = rigDomain })
		rig.lapse(t, email)
		requireStatus(t, "her first browser's request once the refresh carries the Workspace's hd and no invitation stands", rig.whoami(first), http.StatusUnauthorized)
		requireStatus(t, "her other browser's request", rig.whoami(second), http.StatusUnauthorized)
		cookie := admitted(t, "her new sign-in with the Workspace's hd", rig.signIn(t, workspaceClaims("vera-subject", email)))
		if row := rig.row(t, email); row.invitedSignIn {
			t.Errorf("the new sign-in recorded %+v, want hd, not an invitation, as what admitted it", row)
		}
		rig.requireLogin(t, cookie, email)
	})

	t.Run("another_workspaces_hd_still_needs_an_invitation", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		cookie := signIn(t, rig, "her sign-in")
		rig.unlist(t, "WD", email)
		rig.changeGrants(email, func(claims map[string]any) { claims["hd"] = "partner.example" })
		rig.lapse(t, email)
		requireStatus(t, "her request once the refresh carries another Workspace's hd and no invitation stands", rig.whoami(cookie), http.StatusUnauthorized)
	})

	for _, stale := range []struct {
		name   string
		refuse bool
	}{
		{"a_stale_check_ends_no_newer_sign_in", true},
		{"a_stale_check_granted_ends_no_newer_sign_in", false},
	} {
		t.Run(stale.name, func(t *testing.T) {
			t.Parallel()
			rig := listedRig(t)
			old := signIn(t, rig, "the sign-in the held check checks")
			rig.lapse(t, email)
			generation := rig.generation(t, email)
			rig.issuer.DelayTokenOn(rig.clock, time.Second)
			held := make(chan *httptest.ResponseRecorder, 1)
			go func() { held <- rig.whoami(old) }()
			rig.clock.AwaitArmedAt(t, "the check's refresh held at Google's token endpoint", rig.clock.Now().Add(time.Second))
			rig.issuer.DelayTokenOn(rig.clock, 0)
			if stale.refuse {
				rig.issuer.RevokeGrants()
			}
			newer := signIn(t, rig, "the same account's sign-in while the check is held")
			written := rig.row(t, email)
			rig.clock.Advance(time.Second)
			requireStatus(t, "the held check's request", testwait.Receive(t, "the held check's answer", held), http.StatusUnauthorized)
			if got := rig.row(t, email); got != written {
				t.Errorf("the held check changed the row the newer sign-in wrote, from %+v to %+v", written, got)
			}
			if got := rig.generation(t, email); got != generation {
				t.Errorf("session generation %d, want %d: the held check ends nothing", got, generation)
			}
			rig.requireLogin(t, newer, email)
			if got := rig.row(t, email); got != written {
				t.Errorf("the newer sign-in's request changed its row from %+v to %+v, want its confirmation and refresh token as it wrote them", written, got)
			}
		})
	}

	t.Run("a_workspace_domain_added_after_sign_in_keeps_the_session", func(t *testing.T) {
		t.Parallel()
		const olga = "olga@partner.example"
		rig := newInvitedSignInRig(t)
		rig.project(t, "WD")
		rig.list(t, "WD", olga)
		cookie := admitted(t, "her invited sign-in", rig.signIn(t, personalClaims("olga-subject", olga)))
		widened, ctx, _, _ := rig.newProcess(t, "alias.example", "partner.example")
		rig.lapse(t, olga)
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		widened.ServeHTTP(response, request)
		requireStatus(t, "her request, once due, at a process whose Workspace lists partner.example", response, http.StatusOK)
		rig.issuer.SignInAs(personalClaims("olga-subject", olga))
		location, state := rig.startOn(t, widened, ctx.SigningKey, "http://dispatch.test/auth/start")
		code, returned := rig.issuer.Authorize(t, location.String())
		refused(t, "her new sign-in at that process", callbackOn(widened, code, returned, state), olga+" "+notInDomain)
	})

	t.Run("another_google_account_ends_the_invited_sign_in", func(t *testing.T) {
		t.Parallel()
		rig := listedRig(t)
		first := signIn(t, rig, "her sign-in in one browser")
		second := signIn(t, rig, "her sign-in in another browser")
		generation := rig.generation(t, email)
		rig.changeGrants(email, func(claims map[string]any) { claims["sub"] = "vera-other-subject" })
		rig.lapse(t, email)
		requireStatus(t, "her first browser's request once the refresh names another Google account", rig.whoami(first), http.StatusUnauthorized)
		if got := rig.generation(t, email); got != generation+1 {
			t.Errorf("session generation %d, want %d", got, generation+1)
		}
		requireStatus(t, "her other browser's request", rig.whoami(second), http.StatusUnauthorized)
	})
}

// TestSignInAtAServedOriginCallsBackToThatOrigin (c-l-served 3): a Google sign-in started at a
// served address sends Google that address's callback as its redirect_uri and ends there with the
// canonical address's session cookie, dsession, host-only at /, whichever rule admits the person: a
// person of the Workspace, and an invited person outside it, whose cookie GET /api/v1/whoami at
// that address takes. A sign-in started at the canonical Host, whatever X-Forwarded-Host says,
// comes back to the canonical callback: a forwarded header chooses nothing.
func TestSignInAtAServedOriginCallsBackToThatOrigin(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t)
	redirectURI, cookie := signInAt(t, rig.signInRig, "b.example.test")
	if redirectURI != tableServed+"/auth/callback" {
		t.Errorf("GET /auth/start at Host b.example.test: redirect_uri %q, want the served address's callback %q", redirectURI, tableServed+"/auth/callback")
	}
	if cookie.Name != "dsession" || cookie.Domain != "" || cookie.Path != "/" {
		t.Errorf("the sign-in at the served address set %s with Domain %q and Path %q, want the canonical address's dsession, host-only at /", cookie.Name, cookie.Domain, cookie.Path)
	}
	forwarded := httptest.NewRequest(http.MethodGet, "https://a.example.test/auth/start", nil)
	forwarded.Header.Set("X-Forwarded-Host", "b.example.test")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, forwarded)
	location, err := url.Parse(response.Header().Get("Location"))
	if response.Code != http.StatusFound || err != nil || location.Query().Get("redirect_uri") != tableCanonical+"/auth/callback" {
		t.Errorf("GET /auth/start at Host a.example.test, X-Forwarded-Host b.example.test: %d to %q, want a redirect_uri of the canonical callback", response.Code, response.Header().Get("Location"))
	}

	const invitee = "sam@outside.example"
	rig.project(t, "EDGE")
	rig.list(t, "EDGE", invitee)
	rig.issuer.SignInAs(personalClaims("sam-subject", invitee))
	started, state := rig.start(t, "https://b.example.test/auth/start")
	redirectURI = started.Query().Get("redirect_uri")
	if redirectURI != tableServed+"/auth/callback" {
		t.Errorf("the invited person's GET /auth/start at Host b.example.test: redirect_uri %q, want the served address's callback %q", redirectURI, tableServed+"/auth/callback")
	}
	code, returned := rig.issuer.Authorize(t, started.String())
	callback := httptest.NewRequest(http.MethodGet, redirectURI+"?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(returned), nil)
	callback.AddCookie(state)
	response = httptest.NewRecorder()
	rig.handler.ServeHTTP(response, callback)
	cookie = admitted(t, "the invited person's callback at "+redirectURI, response)
	if cookie.Domain != "" || cookie.Path != "/" {
		t.Errorf("the invited person's sign-in at the served address set %s with Domain %q and Path %q, want it host-only at /", cookie.Name, cookie.Domain, cookie.Path)
	}
	if who := rig.apiWhoami(t, "b.example.test", cookie); who.Kind != "user" || who.Login != invitee {
		t.Errorf("GET /api/v1/whoami at b.example.test with the invited person's cookie answers %+v, want them", who)
	}
}

// TestSignInRefusalsKeepTheirReasons: each refusal keeps the reason main gives it — no email, an
// email Google has not verified, whether or not an invitation names it and on either rule's path,
// and an address of the Workspace whose token carries no hd — and only a verified email outside
// the Workspace that nothing invites is refused as not invited. Every refusal is the 403 page and
// the dispatch: sign-in refused log line, sets no cookie and changes no row: another Google
// account refused on an address whose row a sign-in wrote leaves that row, its sessions and its
// first account's cookie as they were. A read of the invitations that fails refuses nothing: it is
// 500 IDENTITY_ERROR, with no cookie, no row and no refusal logged.
func TestSignInRefusalsKeepTheirReasons(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureRouterLogs).
	rig := newInvitedSignInRig(t)
	rig.project(t, "WHY")
	rig.list(t, "WHY", "ivy@outside.example")
	for _, row := range []struct {
		name        string
		claims      map[string]any
		login, page string
		loggedEmail string
	}{
		{"no_email", map[string]any{"sub": "nobody-subject", "email_verified": true}, "",
			"No email: this sign-in carries no email address", `email=""`},
		{"unverified_outside", unverified(personalClaims("uma-subject", "uma@outside.example")), "uma@outside.example",
			"uma@outside.example: email not verified", "email=uma@outside.example"},
		{"invited_unverified", unverified(personalClaims("ivy-subject", "ivy@outside.example")), "ivy@outside.example",
			"ivy@outside.example: email not verified", "email=ivy@outside.example"},
		{"workspace_address_without_hd", personalClaims("walt-subject", "walt@example.com"), "walt@example.com",
			"walt@example.com " + notInDomain, "email=walt@example.com"},
		{"workspace_hd_unverified", unverified(workspaceClaims("hank-subject", "hank@example.com")), "hank@example.com",
			"hank@example.com: email not verified", "email=hank@example.com"},
		{"uninvited_verified_outside", personalClaims("ursula-subject", "ursula@outside.example"), "ursula@outside.example",
			"ursula@outside.example " + notInvited, "email=ursula@outside.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := captureRouterLogs(t)
			before := rig.row(t, row.login)
			refused(t, "the sign-in", rig.signIn(t, row.claims), row.page)
			requireRefusalLogged(t, logs, row.loggedEmail)
			if after := rig.row(t, row.login); after != before {
				t.Errorf("the refused sign-in changed %q's row from %+v to %+v", row.login, before, after)
			}
		})
	}

	t.Run("against_an_existing_row", func(t *testing.T) {
		logs := captureRouterLogs(t)
		const email = "rex@outside.example"
		rig.project(t, "REX")
		rig.list(t, "REX", email)
		first := admitted(t, "the first account's sign-in the listing admits", rig.signIn(t, personalClaims("rex-subject-1", email)))
		rig.unlist(t, "REX", email)
		before, generation := rig.row(t, email), rig.generation(t, email)
		refused(t, "another account's sign-in to the address, which nothing invites any more",
			rig.signIn(t, personalClaims("rex-subject-2", email)), email+" "+notInvited)
		requireRefusalLogged(t, logs, "email="+email)
		if after := rig.row(t, email); after != before {
			t.Errorf("the refused sign-in changed the row from %+v to %+v", before, after)
		}
		if got := rig.generation(t, email); got != generation {
			t.Errorf("session generation %d, want %d: a refused sign-in ends no session", got, generation)
		}
		rig.requireLogin(t, first, email)
	})

	t.Run("the_invitations_cannot_be_read", func(t *testing.T) {
		logs := captureRouterLogs(t)
		const email = "ike@outside.example"
		rig.list(t, "WHY", email)
		rig.invitations.answer(t, unreadable)
		response := rig.signIn(t, personalClaims("ike-subject", email))
		requireCodedRefusal(t, "the sign-in while the invitations cannot be read", response, http.StatusInternalServerError, "IDENTITY_ERROR")
		if sessionCookie(response) != nil {
			t.Error("a sign-in that could not be decided received a session cookie")
		}
		if row := rig.row(t, email); row.found {
			t.Errorf("a sign-in that could not be decided wrote a people row: %+v", row)
		}
		if logged := logs.String(); strings.Contains(logged, "dispatch: sign-in refused") {
			t.Errorf("a read that failed was logged as a refusal: %q", logged)
		}
	})
}
