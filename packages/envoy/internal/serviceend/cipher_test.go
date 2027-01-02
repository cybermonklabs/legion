package serviceend_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/serviceend"
)

const ownToken = "example-own-account-token"

type heldToken string

func (h heldToken) Read() (string, error) { return string(h), nil }

func serves(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

type reply struct {
	status  int
	mark    string
	body    string
	headers map[string]string
}

func (r reply) write(w http.ResponseWriter) {
	for name, value := range r.headers {
		w.Header().Set(name, value)
	}
	if r.mark != "" {
		w.Header().Set(cipherwire.HeaderAnswerID, r.mark)
	}
	w.WriteHeader(r.status)
	_, _ = io.WriteString(w, r.body)
}

func TestOnlyASoundAnswerOfCiphersSaysWhetherAServiceHasEnded(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.March, 4, 5, 6, 7, 600_000_000, time.UTC)
	elsewhere := serves(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a redirect was followed to %s with Authorization %q", r.URL, r.Header.Get("Authorization"))
	})
	const yes = `{"ended":true,"ended_at":"2026-03-04T05:06:07.6Z"}`
	routeless := reply{status: 404, mark: "id", body: "404 page not found\n"}
	introspects := reply{status: 400, mark: "id", body: `{"code":"TOKEN_REQUIRED","error":"token is required","answer_id":"id"}`}
	machine := serviceend.Service{Account: account}
	for name, row := range map[string]struct {
		about      serviceend.Service
		says       reply
		introspect reply
		end        serviceend.End
		tooOld     bool
		fails      string
	}{
		"a pod that nobody ended":         {about: pod(soundPod), says: reply{status: 200, body: `{"ended":false}`}},
		"an ended pod":                    {about: pod(leakedPod), says: reply{status: 200, body: yes}, end: serviceend.End{Ended: true, At: at}},
		"an ended pod without a time":     {about: pod(leakedPod), says: reply{status: 200, body: `{"ended":true}`}, end: serviceend.End{Ended: true}},
		"an ended account":                {about: machine, says: reply{status: 200, body: yes}, end: serviceend.End{Ended: true, At: at}},
		"an ended account without a time": {about: machine, says: reply{status: 200, body: `{"ended":true}`}, fails: "not when"},
		"an empty object":                 {about: pod(soundPod), says: reply{status: 200, body: `{}`}, fails: "does not say"},
		"a word for the answer":           {about: pod(soundPod), says: reply{status: 200, body: `{"ended":"false"}`}, fails: "decode"},
		"a page":                          {about: pod(soundPod), says: reply{status: 200, body: "<html>"}, fails: "decode"},

		"a Cipher without the route":                     {says: routeless, introspect: introspects, tooOld: true},
		"a 404 of something else":                        {says: reply{status: 404, body: "404 page not found\n"}, introspect: introspects, fails: "404"},
		"a 404 with a refusal code":                      {says: reply{status: 404, mark: "id", body: `{"code":"NOT_FOUND","error":"not found"}`}, introspect: introspects, fails: "404 NOT_FOUND"},
		"a Cipher at another path":                       {says: routeless, introspect: routeless, fails: "404"},
		"a Cipher without the route that refuses us":     {says: routeless, introspect: reply{status: 401, mark: "id", body: `{"code":"ACCOUNT_TOKEN_INVALID","error":"no"}`}, fails: "404"},
		"a Cipher without the route that limits us":      {says: routeless, introspect: reply{status: 429, mark: "id", body: `{"code":"RATE_LIMITED","error":"no"}`}, fails: "404"},
		"a 404 beside another server's introspection":    {says: routeless, introspect: reply{status: 400, body: `{"code":"TOKEN_REQUIRED","error":"token is required"}`}, fails: "404"},
		"a 404 beside another refusal of the empty form": {says: routeless, introspect: reply{status: 400, mark: "id", body: `{"code":"INVALID_REQUEST","error":"no"}`}, fails: "404"},
		"a 400 that says the token is required":          {says: introspects, introspect: introspects, fails: "400 TOKEN_REQUIRED"},
		"a refusal of the question":                      {says: reply{status: 400, mark: "id", body: `{"code":"INVALID_REQUEST","error":"no"}`}, introspect: introspects, fails: "400 INVALID_REQUEST"},
		"a token that Cipher does not take":              {says: reply{status: 401, mark: "id", body: `{"code":"ACCOUNT_TOKEN_INVALID","error":"no"}`}, introspect: introspects, fails: "BROKER_API_ACCOUNTS"},
		"an account that Cipher does not list for it":    {says: reply{status: 403, mark: "id", body: `{"code":"ACCOUNT_LACKS_POWER","error":"no"}`}, introspect: introspects, fails: "403 ACCOUNT_LACKS_POWER"},
		"a program whose own pod has ended":              {says: reply{status: 403, mark: "id", body: `{"code":"service_ended","error":"no"}`}, introspect: introspects, fails: "its own pod has ended"},
		"an address past its rate":                       {says: reply{status: 429, mark: "id", body: `{"code":"RATE_LIMITED","error":"no"}`}, introspect: introspects, fails: "429 RATE_LIMITED"},
		"a Cipher that cannot read its ends":             {says: reply{status: 503, mark: "id", body: `{"code":"DATABASE_UNAVAILABLE","error":"no"}`}, introspect: introspects, fails: "503 DATABASE_UNAVAILABLE"},
		"a proxy whose Cipher is down":                   {says: reply{status: 502, body: "bad gateway"}, introspect: introspects, fails: "502"},
		"a redirect":                                     {says: reply{status: 307, headers: map[string]string{"Location": elsewhere}}, introspect: introspects, fails: "307"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			about := row.about
			if about == (serviceend.Service{}) {
				about = pod(soundPod)
			}
			base := serves(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+ownToken {
					t.Errorf("%s %s came with Authorization %q, want the program's own token", r.Method, r.URL.Path, got)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET " + cipherwire.ServiceEndsPath:
					row.says.write(w)
				case "POST " + ciphertoken.IntrospectPath:
					if body, _ := io.ReadAll(r.Body); len(body) != 0 {
						t.Errorf("the introspection names %q, want nothing", body)
					}
					row.introspect.write(w)
				default:
					t.Errorf("asked %s %s", r.Method, r.URL.Path)
				}
			})
			end, err := serviceend.NewCipher(base, heldToken(ownToken), nil).Ask(t.Context(), about)
			require.Equal(t, row.tooOld, errors.Is(err, serviceend.ErrTooOld), "%v", err)
			if row.fails != "" {
				require.ErrorContains(t, err, row.fails)
				require.NotContains(t, err.Error(), ownToken)
				return
			}
			if !row.tooOld {
				require.NoError(t, err)
			}
			require.Equal(t, row.end.Ended, end.Ended)
			require.True(t, row.end.At.Equal(end.At), "the end counts from %s, want %s", end.At, row.end.At)
		})
	}
}

func TestAQuestionEndsWithItsContext(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{}, 1)
	base := serves(t, func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	})
	for name, account := range map[string]ciphertoken.Account{"Cipher hangs": heldToken(ownToken), "the token's source hangs": hangingAccount{arrived}} {
		ctx, cancel := context.WithCancel(t.Context())
		asked := make(chan error, 1)
		go func() {
			_, err := serviceend.NewCipher(base, account, nil).Ask(ctx, pod(soundPod))
			asked <- err
		}()
		<-arrived
		cancel()
		if err := <-asked; !errors.Is(err, context.Canceled) {
			t.Errorf("%s: the question ended with %v, want its context's end", name, err)
		}
	}
}

type hangingAccount struct{ arrived chan<- struct{} }

func (hangingAccount) Read() (string, error) { panic("a token is read without the question's context") }

func (h hangingAccount) ReadContext(ctx context.Context) (string, error) {
	h.arrived <- struct{}{}
	<-ctx.Done()
	return "", ctx.Err()
}

func TestAProgramAsksAboutTheServiceOfItsOwnToken(t *testing.T) {
	t.Parallel()
	jwt := func(claims string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c2ln"
	}
	for name, row := range map[string]struct{ token, want string }{
		"a pod's":                   {jwt(`{"sub":"system:serviceaccount:example-ns:example","kubernetes.io":{"pod":{"uid":"` + soundPod + `"}}}`), "pod_uid=" + soundPod},
		"a Google account's":        {jwt(`{"sub":"1234567890","email":"` + account + `"}`), "account=" + url.QueryEscape(account)},
		"a ServiceAccount's":        {jwt(`{"sub":"system:serviceaccount:example-ns:example"}`), "account=" + url.QueryEscape("system:serviceaccount:example-ns:example")},
		"one that is no JSON token": {ownToken, "account=" + url.QueryEscape("a token that names no service")},
	} {
		var asked atomic.Value
		base := serves(t, func(w http.ResponseWriter, r *http.Request) {
			asked.Store(r.URL.RawQuery)
			_, _ = io.WriteString(w, `{"ended":false}`)
		})
		_, err := serviceend.NewCipher(base+"/", heldToken(row.token), nil).Ask(t.Context(), serviceend.Service{})
		require.NoError(t, err, name)
		require.Equal(t, row.want, asked.Load(), name)
	}
}

func TestCipherItselfAnswersTheQuestion(t *testing.T) {
	t.Parallel()
	broker := ciphertest.NewContractBroker(t, ciphertest.ContractConfig{
		Approver: "ada@example.com", DispatchAccount: "system:serviceaccount:example-ns:example-dispatch",
		DaemonAccount: "system:serviceaccount:example-ns:example-daemon", TokenAudience: "example-broker", Lease: 10 * time.Minute,
	})
	broker.EndService(t, leakedPod, "")
	broker.EndService(t, "", account)
	asks := func(base, token string) *serviceend.Cipher { return serviceend.NewCipher(base, heldToken(token), nil) }

	for about, ended := range map[serviceend.Service]bool{
		pod(leakedPod): true, pod(soundPod): false, {Account: account}: true, {Account: "other-" + account}: false, {}: false,
	} {
		end, err := asks(broker.URL, broker.DispatchToken).Ask(t.Context(), about)
		require.NoError(t, err, "%+v", about)
		require.Equal(t, ended, end.Ended, "%+v", about)
		require.Equal(t, ended, !end.At.IsZero(), "%+v counts from %s", about, end.At)
	}

	target, err := url.Parse(broker.URL)
	require.NoError(t, err)
	forward := answer.Middleware(httputil.NewSingleHostReverseProxy(target), nil)
	withoutTheRoute := serves(t, func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, cipherwire.ServiceEndsPath, "/v1/a-route-of-a-later-release", 1)
		forward.ServeHTTP(w, r)
	})
	_, err = asks(withoutTheRoute, broker.DispatchToken).Ask(t.Context(), pod(soundPod))
	require.ErrorIs(t, err, serviceend.ErrTooOld, "a Cipher whose own code knows no such path")
	_, err = asks(withoutTheRoute, "not-a-token").Ask(t.Context(), pod(soundPod))
	require.Error(t, err)
	require.NotErrorIs(t, err, serviceend.ErrTooOld, "a Cipher that refuses this program's token")
	_, err = asks(broker.URL+"/elsewhere", broker.DispatchToken).Ask(t.Context(), pod(soundPod))
	require.Error(t, err)
	require.NotErrorIs(t, err, serviceend.ErrTooOld, "a wrong address of a Cipher that knows the question")
}
