package hubend_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/hubend"
)

const (
	pod     = "0f7c1c0e-1111-4222-8333-444455556666"
	address = "example-machine@example-project.iam.gserviceaccount.com"
	started = "2027-01-02T03:04:05.123456Z"
)

type token string

func (t token) Read() (string, error) {
	if t == "" {
		return "", errors.New("--token-file: the file is empty")
	}
	return string(t), nil
}

func ends() map[string]hubend.End {
	return map[string]hubend.End{
		"a pod":      {PodUID: pod, Reason: "its token leaked"},
		"an account": {Account: "google:" + address, Reason: "its key leaked"},
		"a role":     {Account: "arn:aws:iam::111122223333:role/example-role", Reason: "its credentials leaked"},
	}
}

func record(end hubend.End) string {
	if end.PodUID != "" {
		return fmt.Sprintf(`"pod_uid":%q`, end.PodUID)
	}
	return fmt.Sprintf(`"account":%q`, strings.TrimPrefix(end.Account, "google:"))
}

type answer struct {
	name   string
	status int
	body   string
	halves []string
	codes  string
}

func serve(t *testing.T, end hubend.End, said answer) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("the body: %v", err)
		}
		want := map[string]string{"pod_uid": end.PodUID, "reason": end.Reason}
		if end.Account != "" {
			want = map[string]string{"account": end.Account, "reason": end.Reason}
		}
		if got := r.Method + " " + r.URL.Path; got != "POST /v1/nats/ends" || r.Header.Get("Authorization") != "Bearer example-token" || !maps.Equal(body, want) {
			t.Errorf("%s was asked %s with %q and %v, want the end %v", said.name, got, r.Header.Get("Authorization"), body, want)
		}
		if said.status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Location", "https://elsewhere.example.test/")
		w.WriteHeader(said.status)
		fmt.Fprint(w, strings.ReplaceAll(said.body, "RECORD", record(end)))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestAnEndCountsOnlyOnceBothHalvesStand(t *testing.T) {
	t.Parallel()
	const (
		of    = `{RECORD,"ended_at":"` + started + `"`
		other = `{"pod_uid":"0f7c1c0e-1111-4222-8333-000000000000","ended_at":"` + started + `","confirms":["broker","hub"]}`
		page  = `<html>Sign in</html>`
	)
	both, broker, hub := []string{hubend.Broker, hubend.Hub}, []string{hubend.Broker}, []string{hubend.Hub}
	logins := []answer{
		{name: "no login named"},
		{name: "its half", status: 200, body: of + `,"confirms":["hub"],"other_half":{"half":"broker","url":"https://broker.example.test"}}`, halves: hub},
		{name: "its database away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Not confirmed.","confirms":[]}`},
		{name: "its cut off", status: 409, body: `{"error":"cut_off","message":"this program cuts no connection","confirms":[]}`},
		{name: "a refused caller", status: 403, body: `{"error":"not_operator","message":"another account"}`},
		{name: "a 200 that confirms nothing", status: 200, body: of + `,"machine_logins_ended":0,"enrollments_ended":0}`},
		{name: "a page", status: 200, body: page},
		{name: "a failure", status: 500, body: `{"code":"INTERNAL","error":"internal error"}`},
	}
	ciphers := []answer{
		{name: "both halves", status: 200, body: of + `,"confirms":["broker","hub"],"machine_logins_ended":1,"enrollments_ended":2}`, halves: both, codes: "oooooooo"},
		{name: "its own half alone", status: 200, body: of + `,"confirms":["broker"],"other_half":{"half":"hub","url":"https://login.example.test"}}`, halves: broker, codes: "yoyrrrry"},
		{name: "the hub's database away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"The hub is not confirmed.","confirms":["broker"]}`, halves: broker, codes: "yoyyyyyy"},
		{name: "its own database away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"The routes are not confirmed.","confirms":["hub"]}`, halves: hub, codes: "yyyyyyyy"},
		{name: "both databases away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Neither is confirmed.","confirms":[]}`, codes: "yyyyyyyy"},
		{name: "the caller unread", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"the caller could not be read"}`, codes: "yyyyyyyy"},
		{name: "its cut off", status: 409, body: `{"error":"cut_off","message":"this broker cuts no connection","confirms":["broker"]}`, halves: broker, codes: "yoyrrrry"},
		{name: "an older one's cut off", status: 409, body: `{"error":"cut_off","message":"this broker cuts no connection"}`, codes: "yryrrrry"},
		{name: "an older one", status: 200, body: of + `,"cut":7,"machine_logins_ended":0,"enrollments_ended":0}`, halves: both, codes: "oooooooo"},
		{name: "one that ends at the hub alone", status: 200, body: of + `,"cut":7}`, halves: hub, codes: "rrrrrrrr"},
		{name: "a page", status: 200, body: page, codes: "rryrrrry"},
		{name: "the end of another pod", status: 200, body: other, codes: "rryrrrry"},
		{name: "no time", status: 200, body: `{RECORD,"confirms":["broker","hub"]}`, codes: "rryrrrry"},
		{name: "a refused caller", status: 403, body: `{"error":"not_operator","message":"another account"}`, codes: "rryrrrry"},
		{name: "no such route", status: 404, body: `404 page not found`, codes: "rryrrrry"},
		{name: "a redirect", status: 302, codes: "rryrrrry"},
		{name: "too many requests", status: 429, body: `{"code":"RATE_LIMITED","error":"slow down"}`, codes: "yyyyyyyy"},
		{name: "a lost connection", codes: "yyyyyyyy"},
	}
	codes := map[byte]struct {
		code int
		last string
	}{'o': {0, "out: "}, 'y': {75, "NOT OUT YET: "}, 'r': {1, "NOT OUT: "}}
	for what, end := range ends() {
		loginURLs := make([]string, len(logins))
		for i, login := range logins[1:] {
			loginURLs[i+1] = serve(t, end, login)
		}
		for _, cipher := range ciphers {
			cipherURL := serve(t, end, cipher)
			for i, login := range logins {
				t.Run(what+"/"+cipher.name+"/"+login.name, func(t *testing.T) {
					t.Parallel()
					at := hubend.Programs{Cipher: cipherURL, Login: loginURLs[i]}
					report := hubend.Run(t.Context(), end, at, token("example-token"))
					missing := slices.DeleteFunc(slices.Clone(both), func(half string) bool {
						return slices.Contains(cipher.halves, half) || slices.Contains(login.halves, half)
					})
					text, code := report.Told(end, at)
					lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
					want := codes[cipher.codes[i]]
					if code != want.code || !strings.HasPrefix(lines[len(lines)-1], want.last) || !slices.Equal(report.Missing, missing) {
						t.Errorf("ended with %d and %q missing, want %d and %q:\n%s", code, report.Missing, want.code, missing, text)
					}
				})
			}
		}
	}
}

func TestWithoutACipherTheHubsHalfAloneIsOut(t *testing.T) {
	t.Parallel()
	const (
		of     = `{RECORD,"ended_at":"` + started + `"`
		cipher = `,"other_half":{"half":"broker","url":"https://broker.example.test"}}`
		asks   = " This stack has a secrets broker (the answer names https://broker.example.test). Leave out --without-cipher and add --cipher-url with its address."
	)
	broker, hub := []string{hubend.Broker}, []string{hubend.Hub}
	both := slices.Concat(broker, hub)
	for _, row := range []struct {
		said    answer
		missing []string
		code    int
		last    string
	}{
		{answer{name: "its half", status: 200, body: of + `,"confirms":["hub"]}`}, nil, 0, "out: the hub refuses "},
		{answer{name: "its half beside a Cipher", status: 200, body: of + `,"confirms":["hub"]` + cipher}, broker, 75, "NOT OUT YET: the broker's half is missing." + asks},
		{answer{name: "its half beside a Cipher without an address", status: 200, body: of + `,"confirms":["hub"],"other_half":{"half":"broker"}}`}, broker, 75, "NOT OUT YET: the broker's half is missing. This stack has a secrets broker (the answer names no address)."},
		{answer{name: "its database away beside a Cipher", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Not confirmed.","confirms":[]` + cipher}, both, 75, "NOT OUT YET: the broker's half and the hub's half are missing." + asks},
		{answer{name: "its database away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Not confirmed.","confirms":[]}`}, hub, 75, "NOT OUT YET: the hub's half is missing. Send the same command again."},
		{answer{name: "its cut off", status: 409, body: `{"error":"cut_off","message":"this program cuts no connection","confirms":[]}`}, hub, 1, "NOT OUT: the hub's half is missing, and the same command again does not change that. Switch the cut on"},
		{answer{name: "a refused caller", status: 403, body: `{"error":"not_operator","message":"another account"}`}, hub, 1, "NOT OUT: the hub's half is missing"},
		{answer{name: "a page", status: 200, body: `<html>Sign in</html>`}, hub, 1, "NOT OUT: the hub's half is missing"},
		{answer{name: "a lost connection"}, hub, 75, "NOT OUT YET: the hub's half is missing. Send the same command again."},
	} {
		for what, end := range ends() {
			t.Run(what+"/"+row.said.name, func(t *testing.T) {
				t.Parallel()
				at := hubend.Programs{Login: serve(t, end, row.said)}
				end.WithoutCipher = true
				report := hubend.Run(t.Context(), end, at, token("example-token"))
				require.Equal(t, row.missing, report.Missing)
				text, code := report.Told(end, at)
				lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
				require.Equal(t, row.code, code, text)
				require.True(t, strings.HasPrefix(lines[len(lines)-1], row.last), text)
			})
		}
	}
}

func TestTheTokenGoesToTheNamedAddressesAlone(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	third := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	t.Cleanup(third.Close)
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"pod_uid":%q,"ended_at":%q,"confirms":["broker"],"other_half":{"half":"hub","url":%q}}`, pod, started, third.URL)
	}))
	t.Cleanup(cipher.Close)
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		login := httptest.NewServer(http.RedirectHandler(third.URL+"/v1/nats/ends", status))
		t.Cleanup(login.Close)
		report := hubend.Run(t.Context(), ends()["a pod"], hubend.Programs{Cipher: cipher.URL, Login: login.URL}, token("example-token"))
		require.Equal(t, &hubend.Heard{Code: fmt.Sprintf("http_%d", status)}, report.Login)
		require.Equal(t, third.URL, report.Cipher.Elsewhere)
	}
	require.Zero(t, asked.Load(), "requests at an address that no flag names")
}

func TestNothingIsSentWithoutAToken(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	t.Cleanup(server.Close)
	report := hubend.Run(t.Context(), ends()["a pod"], hubend.Programs{Cipher: server.URL}, token(""))
	require.Equal(t, hubend.Report{Cipher: &hubend.Heard{Message: "--token-file: the file is empty"}, Missing: []string{"broker", "hub"}}, report)
	require.Zero(t, asked.Load())
}

func TestTheReportSaysWhatStandsAndWhatToDo(t *testing.T) {
	t.Parallel()
	at := hubend.Programs{Cipher: "https://broker.example.test", Login: "https://login.example.test"}
	early, late := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), time.Date(2027, 1, 2, 3, 4, 7, 0, time.UTC)
	for name, row := range map[string]struct {
		end    string
		report hubend.Report
		text   string
	}{
		"out, by the earlier time": {"an account", hubend.Report{
			Cipher: &hubend.Heard{Halves: []string{"broker", "hub"}, At: late, Ended: []string{"1 machine login", "0 enrollments"}, GoOn: []string{"example-pane", "b\x1b[2J"}},
			Login:  &hubend.Heard{Halves: []string{"hub"}, At: early},
		}, `https://broker.example.test: the broker's half and the hub's half are stored since 2027-01-02T03:04:07Z
  ended with it: 1 machine login, 0 enrollments
  this pane goes on: example-pane
  this pane goes on: "b\x1b[2J"
https://login.example.test: the hub's half is stored since 2027-01-02T03:04:05Z
out: the broker's routes and the hub refuse account google:example-machine@example-project.iam.gserviceaccount.com since 2027-01-02T03:04:05Z
`},
		"again": {"a pod", hubend.Report{
			Cipher:  &hubend.Heard{Code: "DATABASE_UNAVAILABLE", Message: "Neither is confirmed.", Again: true},
			Missing: []string{"broker", "hub"},
		}, `https://broker.example.test: it confirms no half
  DATABASE_UNAVAILABLE: Neither is confirmed.
NOT OUT YET: the broker's half and the hub's half are missing. Send the same command again.
`},
		"a flag that is missing": {"a pod", hubend.Report{
			Cipher:  &hubend.Heard{Halves: []string{"broker"}, At: early, Elsewhere: "https://login.example.test"},
			Missing: []string{"hub"},
		}, `https://broker.example.test: the broker's half is stored since 2027-01-02T03:04:05Z
NOT OUT YET: the hub's half is missing. Add --login-url with the address of this stack's login (the answer names https://login.example.test). A stack that has no such program cannot cut: delete the pod.
`},
		"an account where nothing is cut": {"an account", hubend.Report{
			Cipher:  &hubend.Heard{Halves: []string{"broker"}, Code: "cut_off", Message: "set the names"},
			Missing: []string{"hub"},
		}, `https://broker.example.test: the broker's half is stored
  cut_off: set the names
NOT OUT YET: the hub's half is missing. Add --login-url with the address of this stack's login. A stack that has no such program cannot cut: take away the key or the credentials that make its tokens, and they run out within an hour.
`},
		"a login whose cut is off": {"a pod", hubend.Report{
			Cipher:  &hubend.Heard{Halves: []string{"broker"}, Code: "cut_off", Message: "set the names"},
			Login:   &hubend.Heard{Code: "cut_off", Message: "set other names"},
			Missing: []string{"hub"},
		}, `https://broker.example.test: the broker's half is stored
  cut_off: set the names
https://login.example.test: it confirms no half
  cut_off: set other names
NOT OUT: the hub's half is missing, and the same command again does not change that. Switch the cut on with the settings that the answer names, or delete the pod.
`},
		"a refused caller": {"a pod", hubend.Report{
			Cipher:  &hubend.Heard{Code: "not_operator", Message: "another account"},
			Missing: []string{"broker", "hub"},
		}, `https://broker.example.test: it confirms no half
  not_operator: another account
NOT OUT: the broker's half and the hub's half are missing, and the same command again does not change that.
`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text, _ := row.report.Told(ends()[row.end], at)
			require.Equal(t, row.text, text)
		})
	}
}
