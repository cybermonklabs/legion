// Package losshttp_test takes access away in Dispatch and asks Dispatch and the listener's own program,
// with the token of who lost it, until both refuse.
package losshttp_test

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/lossdispatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lossToldAfter  = 3 * time.Second
	lossBound      = 10 * time.Second
	lossAskedEvery = 250 * time.Millisecond

	lossOwner = "owner@example.com"
	lossPod   = "3c0a4f2e-5b7d-4e1a-9f63-2d8b6a71c045"

	listenerReady        = `"msg":"envoy-listener ready (NATS connected)"`
	listenerListsPrivate = `"msg":"listener found the bucket of private projects`
)

type lossHTTP struct {
	clock     *clocktest.Fake
	dispatch  *lossdispatchtest.Dispatch
	broker    *ciphertest.Rig
	logins    *ciphertest.Client
	tokenFile string
	tokensAt  string
	listener  *listenertest.Listener
	elsewhere lossCaller
}

type lossCaller struct {
	proofs      *ciphertokentest.Caller
	token, asks string
	trade       func(t *testing.T) ciphertest.TokenResponse
}

func (c lossCaller) aboutItself() lossCaller {
	c.asks = "/api/v1/whoami"
	return c
}

func newLossHTTP(t *testing.T) *lossHTTP {
	t.Helper()
	s := &lossHTTP{clock: clocktest.New(time.Now().UTC().Truncate(time.Second)), dispatch: lossdispatchtest.New(t)}
	file := func(name, token string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s.broker = ciphertest.NewRig(t, ciphertest.WithPatientDispatchAccess(t, s.dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", file("broker", s.dispatch.Token)), s.clock.Now))
	s.logins = ciphertest.NewClient(t, s.broker.URL, strings.TrimPrefix(s.broker.URL, "http://"))
	s.logins.UIToken, s.logins.DPoP = s.broker.UIToken, cipherclient.NewDPoPTransport
	s.tokenFile = file("dispatch", s.broker.UIToken)
	s.tokensAt = s.dispatch.ServeTokensOf(t, s.broker.URL, s.tokenFile, s.clock.Now())

	s.listener = listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
			"main.relayLifecycleBuild=controlled",
			"main.brokerTokenGiveUpBuild=none",
			"main.storeRequestWaitBuild=2h0m0s",
			"main.sendRequestBudgetBuild=2h0m0s",
		}}),
		NATSURL: testnats.URL(t), MachineID: "losshttp", PublicURL: true, Observe: true,
		Env: []string{
			"ENVOY_AGENT_SECRETS_URL=" + s.broker.URL,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + file("listener", s.broker.ListenerToken),
			"ENVOY_OBSERVATION_CLOCK_START=" + s.clock.Now().Format(time.RFC3339),
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", s.listener.Output.String())
		}
	})
	s.listener.WaitForOutput(t, listenerReady)

	s.dispatch.AddPeople(t, lossOwner, "stays@example.com", ciphertest.ExchangePerson)
	s.projectOf(t, "ELSEWHERE", "stays@example.com")
	s.dispatch.Limit(t, "stays@example.com")
	s.tellBroker(t)
	s.elsewhere = s.signsIn(t, "stays@example.com", "ELSEWHERE")
	return s
}

func (s *lossHTTP) projectOf(t *testing.T, project string, listed ...string) {
	t.Helper()
	s.dispatch.AddProject(t, project, lossOwner)
	for _, person := range listed {
		s.dispatch.AddPerson(t, project, person)
	}
}

func (s *lossHTTP) tellBroker(t *testing.T) {
	t.Helper()
	s.dispatch.SendTo(t, s.broker.URL, s.tokenFile)
	s.dispatch.AwaitTold(t)
	s.dispatch.StopSending(t)
}

func (s *lossHTTP) tellListener(t *testing.T, private string) {
	t.Helper()
	stream, err := testnats.Connect(t, testnats.URL(t)).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionPrivateProjects(stream, 1); err != nil {
		t.Fatal(err)
	}
	list, err := bus.ConnectPrivateProjects([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer list.Close()
	if !list.AwaitConnected(testwait.Context(t)) {
		t.Fatal("the writer of the private projects did not connect")
	}
	says := map[string]bus.ProjectPrivacy{private: {Explained: true, Newest: 1, NewestState: "committed"}}
	if _, err := list.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) { return says, nil }); err != nil {
		t.Fatalf("list %s as private: %v", private, err)
	}
	s.listener.WaitForOutput(t, listenerListsPrivate)
}

func (s *lossHTTP) signsIn(t *testing.T, person, project string, others ...string) lossCaller {
	t.Helper()
	machine := s.logsIn(t, person)
	return s.caller(t, machine.key, project, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {machine.token.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		"session": {"ses_" + machine.box}, oauthwire.FormProjects: {strings.Join(append([]string{project}, others...), " ")},
	})
}

func (s *lossHTTP) pod(t *testing.T, account, project string) lossCaller {
	t.Helper()
	return s.caller(t, ciphertest.NewSigningKey(t), project, ciphertest.PodExchangeForm(s.broker.MintSubjectToken(t, account, lossPod), ""))
}

func (s *lossHTTP) caller(t *testing.T, key *ecdsa.PrivateKey, project string, form url.Values) lossCaller {
	t.Helper()
	who := lossCaller{proofs: ciphertokentest.NewCallerWith(t, key), asks: "/api/v1/projects/" + project + "/artifacts", trade: func(t *testing.T) ciphertest.TokenResponse {
		t.Helper()
		return ciphertest.TokenForm(t, s.broker.URL, key, form)
	}}
	return who.renewed(t)
}

func (c lossCaller) renewed(t *testing.T) lossCaller {
	t.Helper()
	traded := c.trade(t)
	if traded.Status != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("the trade of who asks Dispatch for %s = %d %s, want 200 with an access token", c.asks, traded.Status, traded.Body)
	}
	c.token = traded.AccessToken
	return c
}

type machineLogin struct {
	box        string
	key        *ecdsa.PrivateKey
	credential string
	token      *oauth2.Token
}

func (s *lossHTTP) logsIn(t *testing.T, person string) machineLogin {
	t.Helper()
	machine := machineLogin{box: strings.TrimSuffix(person, "@example.com"), key: ciphertest.NewSigningKey(t)}
	login := s.logins.DeviceLogin(t, machine.key, person, machine.box)
	machine.credential = s.logins.ApproveMachineLogin(t, person, login.UserCode)
	var err error
	if machine.token, err = s.logins.DeviceToken(t, machine.key, login); err != nil {
		t.Fatalf("log %s's machine in: %v", person, err)
	}
	return machine
}

func (s *lossHTTP) advance(t *testing.T, d time.Duration) {
	t.Helper()
	s.clock.Advance(d)
	s.listener.Control.SetNamedClock(t, "token-lifecycle", s.clock.Now())
	s.dispatch.SetClock(t, s.clock.Now())
}

func (s *lossHTTP) ask(t *testing.T, who lossCaller) map[string]int {
	t.Helper()
	answers := map[string]int{}
	for service, route := range map[string]string{
		"Dispatch": s.tokensAt + who.asks, "the listener": s.listener.URL + "/v1/sessions",
	} {
		signed := who.proofs.Signed(t, http.MethodGet, route, who.token)
		answer, err := http.DefaultClient.Do(signed.WithContext(testwait.Context(t)))
		if err != nil {
			t.Fatalf("ask %s: %v", service, err)
		}
		answer.Body.Close()
		answers[service] = answer.StatusCode
	}
	return answers
}

func (s *lossHTTP) requireTaken(t *testing.T, when string, who lossCaller) {
	t.Helper()
	for route, status := range s.ask(t, who) {
		if status != http.StatusOK {
			t.Fatalf("%s, %s answers %d, want 200", when, route, status)
		}
	}
}

func TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newLossHTTP(t)
	var daemon lossCaller
	for name, part := range map[string]struct {
		comes func(t *testing.T) lossCaller
		lose  func(t *testing.T)
		next  func(t *testing.T, lost lossCaller)
	}{
		"removed": {
			comes: func(t *testing.T) lossCaller {
				s.projectOf(t, ciphertest.OtherProject, ciphertest.ExchangePerson)
				s.dispatch.MakePrivate(t, ciphertest.OtherProject)
				s.tellBroker(t)
				return s.pod(t, ciphertest.OtherProjectAccount, ciphertest.OtherProject).aboutItself()
			},
			lose: func(t *testing.T) { s.dispatch.RemovePerson(t, ciphertest.OtherProject, ciphertest.ExchangePerson) },
		},
		"private-and-a-full-member": {
			comes: func(t *testing.T) lossCaller {
				s.dispatch.AddPeople(t, "full@example.com")
				s.projectOf(t, "TURNED", "full@example.com")
				s.projectOf(t, "STAYS")
				both := s.signsIn(t, "full@example.com", "TURNED", "STAYS")
				if named := s.broker.Introspect(t, both.token).Projects; !slices.Equal(named, []string{"STAYS", "TURNED"}) {
					t.Fatalf("while both projects are public, the token of a full member's machine names %v, want STAYS and TURNED", named)
				}
				return both
			},
			lose: func(t *testing.T) { s.dispatch.MakePrivate(t, "TURNED") },
			next: func(t *testing.T, lost lossCaller) {
				again := lost.renewed(t)
				if answer := s.broker.Introspect(t, again.token); !answer.Active || !slices.Equal(answer.Projects, []string{"STAYS"}) {
					t.Errorf("the next token of a full member's machine is active %t and names %v, want a live token for STAYS alone", answer.Active, answer.Projects)
				}
				if status := s.ask(t, again)["Dispatch"]; status != http.StatusNotFound {
					t.Errorf("by the next token of a full member's machine, Dispatch answers %d for the private project, want 404", status)
				}
				again.asks = "/api/v1/projects/STAYS/artifacts"
				s.requireTaken(t, "by the next token of a full member's machine, for the project that stays public", again)
			},
		},
		"private": {
			comes: func(t *testing.T) lossCaller {
				s.dispatch.AddPeople(t, "private@example.com")
				s.projectOf(t, ciphertest.ExchangeProject, "private@example.com", ciphertest.ExchangePerson)
				s.dispatch.Limit(t, "private@example.com")
				s.tellBroker(t)
				daemon = s.pod(t, ciphertest.DaemonExchangeAccount, ciphertest.ExchangeProject)
				s.requireTaken(t, "before the loss", daemon)
				return s.signsIn(t, "private@example.com", ciphertest.ExchangeProject)
			},
			lose: func(t *testing.T) { s.dispatch.MakePrivate(t, ciphertest.ExchangeProject) },
			next: func(t *testing.T, lost lossCaller) {
				if again := lost.trade(t); again.Status != http.StatusBadRequest || again.AccessToken != "" {
					t.Errorf("the next trade of a limited member's machine for the private project = %d %s, want 400 and no token", again.Status, again.Body)
				}
				for route, status := range s.ask(t, daemon) {
					if status != http.StatusUnauthorized {
						t.Errorf("by the token that the project's daemon had before the loss, %s answers %d, want 401", route, status)
					}
				}
				s.requireTaken(t, "by the next token of the project's daemon", daemon.renewed(t))
			},
		},
		"limited": {
			comes: func(t *testing.T) lossCaller {
				s.dispatch.AddPeople(t, "limited@example.com")
				s.projectOf(t, "PUBLIC")
				return s.signsIn(t, "limited@example.com", "PUBLIC").aboutItself()
			},
			lose: func(t *testing.T) { s.dispatch.Limit(t, "limited@example.com") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			loses := part.comes(t)
			s.requireTaken(t, "before the loss", loses)
			s.advance(t, oauthwire.MaxAcceptedValidFor)

			part.lose(t)
			s.advance(t, lossToldAfter-time.Millisecond)
			s.requireTaken(t, "just before the broker is told", loses)
			s.advance(t, time.Millisecond)
			s.tellBroker(t)
			last := map[string]time.Duration{}
			for after := lossToldAfter; after <= lossBound+lossToldAfter; after += lossAskedEvery {
				for route, status := range s.ask(t, loses) {
					switch status {
					case http.StatusOK:
						last[route] = after
					case http.StatusUnauthorized:
					default:
						t.Fatalf("%s after the loss, %s answers %d, want 200 or 401", after, route, status)
					}
				}
				s.requireTaken(t, after.String()+" after another person's loss", s.elsewhere)
				s.advance(t, lossAskedEvery)
			}
			for route, passed := range last {
				t.Logf("%s took its last request %s after the loss", route, passed)
				if passed > lossBound {
					t.Errorf("%s took a request %s after the loss, want none after %s", route, passed, lossBound)
				}
			}
			if used := lossToldAfter + oauthwire.MaxValidFor - 2*lossAskedEvery; len(last) != 2 || min(last["Dispatch"], last["the listener"]) < used {
				t.Errorf("the last requests passed after %v, want each after %s or later: the answer from just before the note has to be in use", last, used)
			}
			if part.next != nil {
				part.next(t, loses)
			}
		})
	}
}
