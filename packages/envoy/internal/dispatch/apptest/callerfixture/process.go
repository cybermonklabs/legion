//go:build testhooks

package callerfixture

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/principal"
)

type configuration struct {
	administrator string
	admins        []string
	members       bool
}

type Option func(*configuration)

func WithAdministrator(login string) Option {
	return func(config *configuration) {
		config.administrator = login
		config.admins = []string{login}
	}
}

func NewCallerMembers(t *testing.T, server CallerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, options ...Option) *CallerWorld {
	t.Helper()
	options = append(slices.Clone(options), func(config *configuration) { config.members = true })
	return NewCallerReads(t, server, service, iap, CallerQuiet, options...)
}

func callerConfiguration(t *testing.T, options []Option) configuration {
	t.Helper()
	config := configuration{admins: slices.Clone(CallerAdmins)}
	for _, option := range options {
		option(&config)
	}
	if config.administrator != "" {
		if err := principal.CheckPersonLogin(config.administrator); err != nil {
			t.Fatalf("configure the fixture administrator: %v", err)
		}
	}
	return config
}

type ProcessConfig struct {
	EnvoyURL, GitHubURL, AppClientID, AppKey        string
	SecretsURL, OIDCIssuer, ModelURL, Administrator string
	NATSURL, MergeWindowWorkerURL                   string
	Control                                         ProcessControl
}

func (w *CallerWorld) seedProcessSignIns(t *testing.T) {
	t.Helper()
	testserver.SeedMember(t, w.Database, w.Deps, w.admin, "full", "")
	people := peoplestore.NewPgPeopleStore(w.Database.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(w.Database.Pool)
	w.principalCookies = map[string]*http.Cookie{}
	for _, login := range []string{"alice", w.admin, callerRestricted, callerOutsider, apitest.DrivePerson, apitest.TourPrincipalLogin} {
		person := CallerPrincipal
		if login == apitest.DrivePerson {
			person = apitest.DrivePrincipal
		} else if login == apitest.TourPrincipalLogin {
			person = apitest.TourPrincipal
		} else if login != "alice" {
			person = auth.Principal{Issuer: "https://issuer.callers.example", Subject: "callers-subject-" + login}
		}
		run, err := people.SignInPrincipal(t.Context(), login, "caller-fixture-refresh", login, person)
		if err != nil {
			t.Fatalf("seed %s's verified sign-in: %v", login, err)
		}
		generation, err := sessions.EnsureSession(t.Context(), login)
		if err != nil {
			t.Fatalf("seed %s's session: %v", login, err)
		}
		session, principalCookie := auth.IssuePrincipalSession(login, generation, run, apitest.TestSigningKey, false)
		w.cookies[login], err = http.ParseSetCookie(session)
		if err != nil {
			t.Fatal(err)
		}
		w.principalCookies[login], err = http.ParseSetCookie(principalCookie)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, scopes := range [][]string{nil, {model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}} {
		w.PersonalToken(t, scopes...)
	}
	if _, err := w.Database.Pool.Exec(t.Context(), `update people set confirmed_at = now() + interval '1 day' where confirmed_at is not null`); err != nil {
		t.Fatal(err)
	}
}

// Prepared is a request to a mount, and the credentials whose request reaches its handler. Caller is the one
// it is sent as.
type Prepared struct {
	World   *CallerWorld
	Mount   CallerMount
	Built   CallerBuilt
	Caller  CapturedCaller
	Callers []CapturedCaller
	Kinds   map[string]string
}

// fixtureCaller sends a request with the credential of its own fixture, whose session or daemon the request's
// record names.
var fixtureCaller = CapturedCaller{Id: "fixture", What: "the credential that the request's own fixture sends it with",
	Present: func(t *testing.T, _ *CallerWorld, send CallerSend, _ CallerTarget) *http.Request {
		if send.As.Broker == nil {
			return send.Request(t, "Bearer "+send.As.Token, "")
		}
		signed := send.As.Broker.Caller.Signed(t, send.Method, apitest.TestServerURL+send.Target, send.As.Token)
		return send.Request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
	}}

// Prepare makes a request to mount and finds the credentials that reach its handler: the first of the captured
// ones, and beside it the session's own, the project's daemon's and the fixture's, since a handler can refuse the
// first. Where none does, the error names what each one was answered. A request of the media type multipart/form-data
// is an upload, also where the mount's own request states its body in JSON.
func (w *CallerWorld) Prepare(t *testing.T, mount CallerMount, media string, build CallerRequest) (*Prepared, error) {
	t.Helper()
	if w.members != nil && mount.Method != http.MethodGet && mount.Method != http.MethodHead {
		view := *w
		view.Drive, view.Session = nil, apitest.TourSession
		w = &view
	}
	built := build(t, w, mount)(t)
	if w.members != nil && mount.Name() == "GET /api/v2/repositories/{owner}/{repo}/forward-merge" {
		query := url.Values{"base": {"main"}, "from": {w.members.origin.SHA("x_one")}, "to": {w.members.origin.SHA("m_dep")}}
		built.Send.Target = "/api/v2/repositories/" + apitest.DriveWindowRepo + "/forward-merge?" + query.Encode()
	}
	if w.members != nil && mount.Name() == "POST /api/v2/session-moves/consume" {
		built.Send.Body = reserveMove(t, w.Database)
	}
	if w.members != nil && mount.Name() == "PUT /api/v2/messages/{id}/deliveries/{attempt}/state" {
		keepDeliveryFresh(t, w.Database, strings.Split(built.Send.Target, "/")[4])
	}
	if w.members != nil && mount.Name() == "PUT /api/v2/issues/{key}/workflow/import" {
		task := built.Send.Body.(map[string]any)["plan"].(map[string]any)["tasks"].([]map[string]any)[0]
		task["needs"], task["attesters"], task["role_prompt"] = []string{}, nil, nil
		task["guidance"] = map[string]any{"skills": "", "docs": ""}
	}
	if media == "multipart/form-data" && built.Send.Raw == nil {
		built.Send.Body = nil
		callerBody(t, &built.Send, apitest.TourUpload{
			Fields: map[string]string{"name": "members-upload.txt"}, Filename: "members-upload.txt", ContentType: "text/plain", Content: []byte("A file that the test uploads.\n"),
		})
	}
	if !mount.Socket {
		mount.Route = w.servedRoute(t, mount)
	}
	candidates := slices.Clone(CapturedCallers)
	if mount.Route.Caller.Kind == routing.CallerBoxSession {
		candidates = []CapturedCaller{{Id: "box-session", What: "the sign-in token a box minted for this session itself", Present: CallerBrokered(boxSessionToken)}}
	}
	if w.admin != "" && strings.HasPrefix(core.CallerKindFactsOf(mount.Route.Caller.Kind).Name, "callerAdmin") {
		candidates = []CapturedCaller{{Id: "administrator-cookie", What: "the seeded administrator's sign-in cookie", Present: callerCookie(w.admin)}}
	}
	if built.Send.As.Token != "" {
		candidates = append(candidates, fixtureCaller)
	}
	var refused []string
	prepared := &Prepared{World: w, Mount: mount, Built: built}
	for _, candidate := range candidates {
		if len(prepared.Callers) > 0 && !slices.Contains([]string{"session-own", "daemon", fixtureCaller.Id}, candidate.Id) {
			continue
		}
		if candidate.Id == "iap" || strings.HasPrefix(candidate.Id, "none") || strings.Contains(candidate.Id, "changed-login") {
			continue
		}
		if len(candidate.Only) > 0 && !slices.Contains(candidate.Only, mount.Name()) {
			continue
		}
		world, gated := w.ForCaller(t, mount, candidate)
		send := built.Send
		if send.Header.Get(contracts.IdempotencyKeyHeader) != "" {
			send.Header = send.Header.Clone()
			send.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		request := candidate.Present(t, world, send, built.Target)
		reply, reached := world.Probe(t, gated, request)
		if reached == 0 {
			refused = append(refused, fmt.Sprintf("%s: %+v", candidate.Id, reply))
			continue
		}
		prepared.Callers = append(prepared.Callers, candidate)
	}
	if len(prepared.Callers) == 0 {
		return nil, fmt.Errorf("no fixture credential reaches the handler:\n%s", strings.Join(refused, "\n"))
	}
	if len(refused) > 0 {
		t.Logf("%s: the handler is not reached by\n%s", mount.Name(), strings.Join(refused, "\n"))
	}
	prepared.Caller = prepared.Callers[0]
	if strings.HasPrefix(mount.Name(), "PATCH /api/v2/me/marks") {
		prepared.Kinds = w.markedRecords(t)
	}
	return prepared, nil
}

// markedRecords makes a record of each kind that a person's marks name, and answers its id by its kind.
func (w *CallerWorld) markedRecords(t *testing.T) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, step := range testserver.TourSteps() {
		if step.Method == http.MethodPatch && step.Pattern == "/me/marks/{kind}/{id}" {
			named := step.Setup(t, w.Tour).Path
			ids[named["kind"]] = named["id"]
		}
	}
	return ids
}

// Actor names the session of the caller's credential as a request's writer, and nil where it names none.
func (p *Prepared) Actor() map[string]any {
	session := ""
	switch p.Caller.Id {
	case "session-own":
		session = cmp.Or(p.Built.Target.Session, p.World.Session)
	case "box-session":
		session = p.World.Session
	case "daemon":
		session = core.LegionDaemonSessionPrefixForTest + p.Built.Target.Project
	default:
		return nil
	}
	return map[string]any{"kind": "session", "id": session}
}

// servedRoute is mount's route as this world's server holds it. A mount's own route comes from a
// table composed with no store, and a gate before the handler may read the store.
func (w *CallerWorld) servedRoute(t *testing.T, mount CallerMount) core.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(w.Served) {
		if route.Method == mount.Method && route.Pattern == mount.Pattern {
			return route
		}
	}
	t.Fatalf("this world's server serves no %s", mount.Name())
	return core.ApiRouteForTest{}
}

func boxSessionToken(_ *testing.T, w *CallerWorld, target CallerTarget) string {
	return w.Says(ciphertoken.Introspection{
		Active: true, Session: w.Session, Person: "alice", ProjectScope: ciphertoken.ProjectScopePerson, Projects: target.Projects,
		Scope: "dispatch.write", Machine: "members-box", ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.Key.Jkt,
	})
}

func (p *Prepared) Request(t *testing.T, method, target, contentType string, body []byte, header http.Header) *http.Request {
	t.Helper()
	send := CallerSend{Method: method, Target: target, Raw: body, ContentType: contentType, Header: header.Clone(), BearerActor: p.Built.Send.BearerActor, As: p.Built.Send.As}
	if send.Header == nil {
		send.Header = http.Header{}
	}
	send.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	request := p.Caller.Present(t, p.World, send, p.Built.Target)
	for _, cookie := range request.Cookies() {
		for login, held := range p.World.cookies {
			if held.Value == cookie.Value && p.World.principalCookies[login] != nil {
				request.AddCookie(p.World.principalCookies[login])
			}
		}
	}
	return request
}

func (p *Prepared) Sample(t *testing.T) (target, contentType string, body []byte, header http.Header) {
	t.Helper()
	request := p.Caller.Present(t, p.World, p.Built.Send, p.Built.Target)
	if request.Body != nil {
		var err error
		body, err = io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		_ = request.Body.Close()
	}
	header = request.Header.Clone()
	for _, name := range []string{"Authorization", "DPoP", "Cookie"} {
		header.Del(name)
	}
	return p.Built.Send.Target, request.Header.Get("Content-Type"), body, header
}

func (w *CallerWorld) freezeFakes(t *testing.T) func(*testing.T) ProcessConfig {
	t.Helper()
	config := w.process
	var makeListener func(*testing.T) string
	var makeGitHub func(*testing.T) string
	secrets := map[string]struct {
		Status int
		Body   string
	}{}
	if w.Tour != nil {
		listener := w.Tour.Listener
		listener.Mu.Lock()
		interests := make(map[string][]string, len(listener.Interests))
		for session, topics := range listener.Interests {
			interests[session] = slices.Clone(topics)
		}
		sessions := make([]map[string]any, len(listener.Sessions))
		for index, row := range listener.Sessions {
			sessions[index] = maps.Clone(row)
		}
		lastSeen, stopped := maps.Clone(listener.LastSeen), maps.Clone(listener.Stopped)
		stoppedSessions, handedOver := maps.Clone(listener.StoppedSessions), maps.Clone(listener.HandedOver)
		listener.Mu.Unlock()
		moved := map[any]any{}
		w.Tour.MoveRegistrations.Range(func(session, registration any) bool {
			moved[session] = registration
			return true
		})
		makeListener = func(t *testing.T) string {
			copied := make(map[string][]string, len(interests))
			for session, topics := range interests {
				copied[session] = slices.Clone(topics)
			}
			upstream, fresh := testserver.NewFakeListener(t, copied, slices.Clone(sessions))
			fresh.LastSeen, fresh.Stopped = maps.Clone(lastSeen), maps.Clone(stopped)
			fresh.StoppedSessions, fresh.HandedOver = maps.Clone(stoppedSessions), maps.Clone(handedOver)
			registrations := &sync.Map{}
			for session, registration := range moved {
				registrations.Store(session, registration)
			}
			return testserver.TourDeliveryListener(t, upstream, registrations)
		}
		w.Tour.Github.Mu.Lock()
		answers := maps.Clone(w.Tour.Github.Answers)
		w.Tour.Github.Mu.Unlock()
		makeGitHub = func(t *testing.T) string {
			writeURL := callerWritesGitHub(t, &apitest.TourGitHub{Answers: maps.Clone(answers)})
			if w.members == nil {
				return writeURL
			}
			return combineMemberGitHub(t, config.GitHubURL, writeURL, func(name string) bool {
				_, held := answers[name]
				return held
			})
		}
		w.Tour.Secrets.Mu.Lock()
		for route, answer := range w.Tour.Secrets.Answers {
			secrets[route] = struct {
				Status int
				Body   string
			}{answer.Status, answer.Body}
		}
		w.Tour.Secrets.Mu.Unlock()
	}
	if w.members != nil {
		makeWriteListener := makeListener
		makeListener = func(t *testing.T) string {
			return registerMovingSession(t, combineMemberListener(t, config.EnvoyURL, makeWriteListener(t)), w.Key.Jkt)
		}
	}
	return func(t *testing.T) ProcessConfig {
		t.Helper()
		fresh := config
		if makeListener != nil {
			fresh.EnvoyURL, fresh.GitHubURL = makeListener(t), makeGitHub(t)
		}
		brokerURL, err := url.Parse(w.broker.Server.URL)
		if err != nil {
			t.Fatal(err)
		}
		broker := httputil.NewSingleHostReverseProxy(brokerURL)
		secretsURL, err := url.Parse(config.SecretsURL)
		if err != nil {
			t.Fatal(err)
		}
		fallback := httputil.NewSingleHostReverseProxy(secretsURL)
		combined := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, request *http.Request) {
			if request.URL.Path == ciphertoken.IntrospectPath {
				broker.ServeHTTP(rw, request)
				return
			}
			if w.Tour == nil {
				fallback.ServeHTTP(rw, request)
				return
			}
			answer, held := secrets[request.Method+" "+request.URL.Path]
			if !held {
				answer.Status, answer.Body = http.StatusOK, `{"ok":true}`
			}
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(answer.Status)
			_, _ = fmt.Fprint(rw, answer.Body)
		}))
		t.Cleanup(combined.Close)
		fresh.SecretsURL = combined.URL
		return fresh
	}
}

func (w *CallerWorld) ProcessConfigurations(t *testing.T) func(*testing.T) ProcessConfig {
	t.Helper()
	return w.freezeFakes(t)
}

func (w *CallerWorld) Settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.Served)
	testserver.AwaitRelayAndOutboxIdle(t, w.Database)
	testserver.AwaitSettledDocuments(t, w.Database)
	testserver.AwaitRelayAndOutboxIdle(t, w.Database)
	apitest.DrainSearchItems(t, context.Background(), w.Database)
}
