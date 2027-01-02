//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type podsReadFrom struct {
	url      string
	bindings map[string]podview.Binding
}

func (p podsReadFrom) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	if p.bindings != nil {
		return p.bindings, nil
	}
	return nil, p.ask(ctx)
}

func (p podsReadFrom) Read(ctx context.Context, _ []podview.Session) ([]podview.Reading, error) {
	return nil, p.ask(ctx)
}

func (podsReadFrom) StoredBindings() (map[string]podview.Binding, bool) { return nil, false }

func (podsReadFrom) StoredReadings([]podview.Session) ([]podview.Reading, bool) { return nil, false }

func (p podsReadFrom) ask(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("query the pods: %w", err)
	}
	defer response.Body.Close()
	return fmt.Errorf("query the pods: %s", response.Status)
}

// TestADependencyHeldAsItsClientLeavesIsNoFaultOfTheDependency holds the service that a request waits on. Where the
// request's client leaves, its line says 499 with no warning. Where the client waits, the service's own failure is a 503
// with the warnings that its site writes. Both answers are the site's 503. Dispatch keeps the listener's last answer in
// the database, so the claims that can be taken have a database of their own: on a shared one, another part's answer
// serves them and they ask nobody.
func TestADependencyHeldAsItsClientLeavesIsNoFaultOfTheDependency(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	issuer := apitest.NewServiceTokenIssuer(t)
	type serving = func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request)
	route := func(method, target string, body any) serving {
		return func(t *testing.T, deps core.Deps, _ string) (http.Handler, *http.Request) {
			mux := http.NewServeMux()
			served := api.RegisterForTest(mux, t.Context(), deps)
			testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
			return mux, apitest.NewDispatchRequest(t, method, target, body, "alice")
		}
	}
	pods := func(bindings map[string]podview.Binding) serving {
		return func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request) {
			deps.Envoy, deps.PodView = envoy.New(apitest.PodsListener(t)), podsReadFrom{held, bindings}
			return route(http.MethodGet, "/api/v2/agents/pods?id=pod", nil)(t, deps, held)
		}
	}
	takeable := func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request) {
		deps.Store = storetest.Open(t)
		deps.Identity = apitest.HeaderIdentity(deps.Store)
		return route(http.MethodGet, "/api/v2/issues?claim=takeable", nil)(t, deps, held)
	}
	move := func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request) {
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
			EnvoyURL: held, Oidc: deps.OIDC, SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}}, Logger: deps.Logger,
		})
		box := testserver.NewBrokerCaller(t)
		answer := apitest.PersonScopedTokenAnswer(box.Jkt)
		answer.Machine = "box@project.iam.gserviceaccount.com"
		rig.Broker.Says("box-token", answer)
		return rig.Handler, box.Presenting(t, http.MethodPost, "/api/v2/session-moves", "box-token", map[string]string{
			"sandbox_uid": "019a0000-1234-7000-8000-000000000003", "registration_proof": "the-sessions-proof",
		})
	}
	direct := func(answer func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request)) serving {
		return func(_ *testing.T, deps core.Deps, _ string) (http.Handler, *http.Request) {
			s := testserver.DirectServer(deps)
			return accesslog.HandlerOn("/held", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(s, w, r) }), nil, deps.Logger, nil),
				httptest.NewRequest(http.MethodGet, "/held", nil)
		}
	}
	refused := func(call func(*api.ServerForTest, context.Context) error) serving {
		return direct(func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request) {
			api.ServerWriteHandlerErrorForTest(s, w, r, call(s, r.Context()))
		})
	}
	presenting := func(check func(s *api.ServerForTest, r *http.Request, token string) error) serving {
		return func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request) {
			claims := issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
			claims["iss"] = held
			token := issuer.Mint(t, issuer.Signing, claims)
			return direct(func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request) {
				api.ServerWriteAuthenticationErrorForTest(s, w, r, check(s, r, token))
			})(t, deps, held)
		}
	}
	podOf := func(t *testing.T, deps core.Deps, held string) (http.Handler, *http.Request) {
		deps.OIDC = issuer.Verifier(t)
		account := ciphertoken.NewAccountToken("", apitest.TestEnvoyAccountTokenFile(t, held))
		deps.ServiceEnds = serviceend.New(serviceend.NewCipher(held, account, nil), clock.Real(), slog.New(slog.DiscardHandler))
		handler, _ := route(http.MethodGet, "/api/v2/me", nil)(t, deps, held)
		return handler, apitest.NewAgentRequest(t, http.MethodGet, "/api/v2/me", nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
	}
	replier, replaced := model.Actor{Kind: "session", ID: "replier"}, "replaced"
	for _, site := range []struct {
		name, code string
		warnings   int
		serve      serving
	}{
		{"the holder of a role a kept delivery names", "ENVOY_UNAVAILABLE", 1, refused(func(s *api.ServerForTest, ctx context.Context) error {
			_, err := api.ServerKeptRoleHolderForTest(s, ctx, "role:planner")
			return err
		})},
		{"the holder of a role a reply names", "ENVOY_UNAVAILABLE", 1, refused(func(s *api.ServerForTest, ctx context.Context) error {
			_, err := api.ServerLookUpRoleHolderReplyForTest(s, ctx, "role:planner", nil, replier, "")
			return err
		})},
		{"the successors of a session a reply names", "ENVOY_UNAVAILABLE", 1, refused(func(s *api.ServerForTest, ctx context.Context) error {
			_, err := api.ServerLookUpRoleHolderReplyForTest(s, ctx, "session:"+replaced, &replaced, replier, "")
			return err
		})},
		{"the holder of an issue's claim", "ENVOY_UNAVAILABLE", 1, refused(func(s *api.ServerForTest, ctx context.Context) error {
			_, err := api.ServerFetchHolderLivenessForTest(s, ctx, database.Pool, model.IssueClaim{Actor: replier}, model.Viewer{Person: "alice", Restricted: true})
			return err
		})},
		{"the sessions of a broadcast", "ENVOY_UNAVAILABLE", 1, route(http.MethodPost, "/api/v2/broadcasts",
			map[string]any{"body": "Status?", "delivery": "steer", "session_ids": []string{"planner"}})},
		{"the claims that can be taken", "ENVOY_UNAVAILABLE", 0, takeable},
		{"the bindings of an agent's pod", "POD_VIEW_UNAVAILABLE", 2, pods(nil)},
		{"the series of an agent's pod", "POD_VIEW_UNAVAILABLE", 1, pods(map[string]podview.Binding{"pod": {Pod: "example-pod-a"}})},
		{"the requests the broker holds for a person", "AGENT_SECRETS_UNAVAILABLE", 1, direct(func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request) {
			_, err := api.ServerDepsForTest(s).AgentSecrets.Pending(r.Context(), "alice")
			api.ServerWriteBrokerUnansweredForTest(s, w, r, err)
		})},
		{"the registration of a session that moves", "ENVOY_UNAVAILABLE", 0, move},
		{"the issuer of a service token", "OIDC_ISSUER_UNAVAILABLE", 0, presenting(func(s *api.ServerForTest, r *http.Request, token string) error {
			_, _, err := s.ServiceTokenActor(r, token)
			return err
		})},
		{"whether the pod of a service token has ended", "SERVICE_CALLER_UNCHECKED", 0, podOf},
		{"the issuer of a person's sign-in", "SIGNIN_UNAVAILABLE", 0, presenting(func(s *api.ServerForTest, r *http.Request, token string) error {
			_, _, err := api.ServerDepsForTest(s).OIDC.VerifyClaims(r.Context(), token)
			return fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err)
		})},
	} {
		for _, client := range []struct {
			name             string
			leaves           bool
			status, warnings int
		}{
			{"its client left", true, accesslog.StatusClientClosed, 0},
			{"its client waits", false, http.StatusServiceUnavailable, site.warnings},
		} {
			t.Run(site.name+", "+client.name, func(t *testing.T) {
				t.Parallel()
				var calls atomic.Int32
				held, release := apitest.HeldUntilReleased(t)
				dependency := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					<-held
					http.Error(w, "restarting", http.StatusServiceUnavailable)
				}))
				testcleanup.Add(t, dependency.Close)
				testcleanup.Add(t, release)
				var logs logtest.Buffer
				handler, request := site.serve(t, core.Deps{
					Store: database, Identity: apitest.HeaderIdentity(database), Envoy: envoy.New(dependency.URL, envoy.WithLogger(slog.New(slog.DiscardHandler))),
					AgentSecrets: cipher.New(dependency.URL, apitest.TestEnvoyAccountTokenFile(t, dependency.URL)), OIDC: apitest.ServiceVerifierAt(t, dependency.URL),
					Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
				}, dependency.URL)
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				response, answered := httptest.NewRecorder(), make(chan struct{})
				go func() {
					defer close(answered)
					handler.ServeHTTP(response, request.WithContext(ctx))
				}()
				apitest.AwaitCalls(t, &calls, 1)
				if client.leaves {
					leave()
				} else {
					release()
				}
				testwait.Receive(t, "the request to answer", answered)
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != site.code {
					t.Errorf("the request answers %d %s, want 503 %s", response.Code, response.Body, site.code)
				}
				lines := accesslogtest.Lines(logs.String())
				if len(lines) != 1 || accesslogtest.Field(lines[0], "status") != strconv.Itoa(client.status) {
					t.Errorf("the request wrote the lines %q, want one with status=%d", lines, client.status)
				}
				if warnings := strings.Count(logs.String(), "level=WARN "); warnings != client.warnings {
					t.Errorf("the request wrote %d warnings, want %d:\n%s", warnings, client.warnings, logs.String())
				}
			})
		}
	}
}
