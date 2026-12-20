package main

// loadgen stub-broker: the secrets broker, as Dispatch calls it, stood in for a copy of production.
// Production's Dispatch calls the broker for the credential pages a person reads (the pending
// requests, the grants, the machine logins and sign-ins, and the broker's metadata) and to
// introspect each access token a caller presents (DISPATCH_AGENT_SECRETS_URL); the copy may reach no
// broker of production's, so without the stand-in those routes answer at once with the feature off.
//
// Dispatch's own clients are the contract: internal/dispatch/cipher's Client, whose routes and
// bodies the stand-in serves as the broker's own wire types (internal/cipher/wire) encode them, and
// internal/ciphertoken's introspection (IntrospectPath, oauthwire.Introspection).
// TestStubBrokerServesEveryRouteDispatchCalls reads those routes from Dispatch's code and fails by
// name on one this stand-in does not serve. Every call must carry, as its bearer, the token the
// stand-in was given (-token-file), which the copy's Dispatch presents as its own account token
// (DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE). The stand-in holds no credential request, grant,
// machine login or sign-in: each list answers empty, a decision on a record answers the broker's
// 404 NOT_FOUND, a machine-login lookup NO_SUCH_CODE, and an introspection inactive, unless
// -introspections names the token.
//
// Each answer waits a time drawn from a sample of Dispatch's own request lines of one named day
// (-sample): the lines of the routes that call the broker, each read for its time outside
// Dispatch's database and roster waits (stubRequestLines), drawn by the broker route the Dispatch
// route calls. With no sample each answer waits -latency, the stated fallback.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// The broker routes the stand-in serves, as http.ServeMux patterns: each one Dispatch's broker
// client (internal/dispatch/cipher) or its token check (internal/ciphertoken) calls.
const (
	stubBrokerPending           = "GET /v1/pending"
	stubBrokerGrants            = "GET /v1/grants"
	stubBrokerLaunchers         = "GET /v1/launcher-credentials"
	stubBrokerSignIns           = "GET /v1/person-signins"
	stubBrokerApprove           = "POST /v1/credential-requests/{id}/approve"
	stubBrokerDeny              = "POST /v1/credential-requests/{id}/deny"
	stubBrokerDismiss           = "POST /v1/credential-requests/{id}/dismiss"
	stubBrokerMachineLookup     = "POST /v1/machine-logins/lookup"
	stubBrokerRevokeGrant       = "POST /v1/grants/{id}/revoke-by-approver"
	stubBrokerRevokeLauncher    = "POST /v1/launcher-credentials/{id}/revoke-by-approver"
	stubBrokerRevokeSignIn      = "POST /v1/person-signins/{id}/revoke"
	stubBrokerIntrospect        = "POST /v1/oauth/introspect"
	stubBrokerMetadata          = "GET /.well-known/oauth-authorization-server"
	stubBrokerDeviceCodeGrant   = "urn:ietf:params:oauth:grant-type:device_code"
	stubBrokerRequestLimit      = 1 << 20
	stubBrokerLatencyDefault    = time.Second
	stubBrokerAnswerTimeWhyNone = "no sample of Dispatch's request lines of the routes that call the broker was given (-sample), so each call waits the stated -latency"
)

// stubBrokerRoutes is each route the stand-in serves and what it answers there.
var stubBrokerRoutes = map[string]func(s *stubBroker, r *http.Request) (int, any){
	stubBrokerPending:   stubBrokerEmpty("pending"),
	stubBrokerGrants:    stubBrokerEmpty("grants"),
	stubBrokerLaunchers: stubBrokerEmpty("credentials"),
	stubBrokerSignIns:   stubBrokerEmpty("signins"),
	stubBrokerApprove:   stubBrokerNoRecord,
	stubBrokerDeny:      stubBrokerNoRecord,
	stubBrokerDismiss:   stubBrokerNoRecord,
	stubBrokerMachineLookup: func(*stubBroker, *http.Request) (int, any) {
		return http.StatusNotFound, stubBrokerRefusal{Code: "NO_SUCH_CODE", Error: "the stand-in holds no machine login"}
	},
	stubBrokerRevokeGrant:    stubBrokerNoRecord,
	stubBrokerRevokeLauncher: stubBrokerNoRecord,
	stubBrokerRevokeSignIn:   stubBrokerNoRecord,
	stubBrokerIntrospect:     (*stubBroker).introspect,
	stubBrokerMetadata: func(*stubBroker, *http.Request) (int, any) {
		return http.StatusOK, map[string][]string{"grant_types_supported": {stubBrokerDeviceCodeGrant}, "scopes_supported": {}}
	},
}

// stubBrokerDispatchRoutes is, for each of Dispatch's routes that calls the broker, the broker
// route it calls, which a sample's line of that Dispatch route draws for; the test holds it to the
// Dispatch routes whose handlers reach the broker client.
var stubBrokerDispatchRoutes = map[string]string{
	"GET /api/v1/credential-requests":                 stubBrokerPending,
	"GET /api/v2/credential-requests":                 stubBrokerPending,
	"GET /api/v1/credential-grants":                   stubBrokerGrants,
	"GET /api/v2/credential-grants":                   stubBrokerGrants,
	"GET /api/v1/machine-logins":                      stubBrokerLaunchers,
	"GET /api/v2/machine-logins":                      stubBrokerLaunchers,
	"GET /api/v1/signins":                             stubBrokerSignIns,
	"GET /api/v2/me/signins":                          stubBrokerSignIns,
	"POST /api/v1/credential-requests/{id}/approve":   stubBrokerApprove,
	"POST /api/v1/credential-requests/{id}/deny":      stubBrokerDeny,
	"PUT /api/v2/credential-requests/{id}/state":      stubBrokerApprove,
	"POST /api/v1/credential-requests/{id}/dismiss":   stubBrokerDismiss,
	"POST /api/v1/credential-requests/machine-lookup": stubBrokerMachineLookup,
	"POST /api/v2/machine-login-lookups":              stubBrokerMachineLookup,
	"POST /api/v1/credential-grants/{id}/revoke":      stubBrokerRevokeGrant,
	"DELETE /api/v2/credential-grants/{id}":           stubBrokerRevokeGrant,
	"POST /api/v1/machine-logins/{id}/revoke":         stubBrokerRevokeLauncher,
	"DELETE /api/v2/machine-logins/{id}":              stubBrokerRevokeLauncher,
	"POST /api/v1/signins/{id}/revoke":                stubBrokerRevokeSignIn,
	"DELETE /api/v2/me/signins/{id}":                  stubBrokerRevokeSignIn,
	"GET /api/v1/credentials/capabilities":            stubBrokerMetadata,
	"GET /api/v2/settings/credential-broker":          stubBrokerMetadata,
}

// stubBrokerRefusal is the broker's refusal body, {"code","error"}, which Dispatch relays
// (cipher.Error).
type stubBrokerRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func stubBrokerNoRecord(*stubBroker, *http.Request) (int, any) {
	return http.StatusNotFound, stubBrokerRefusal{Code: "NOT_FOUND", Error: "the stand-in holds no credential request, grant, machine login or sign-in"}
}

// stubBrokerEmpty answers a list route with its one key, named as the broker's wire types name it,
// holding an empty list. The load test may not import those types (dispatch-modules'
// dispatch-cipher-published-only), so TestDispatchsBrokerClientTakesTheStandInsAnswers holds each
// answer to their encoding.
func stubBrokerEmpty(key string) func(*stubBroker, *http.Request) (int, any) {
	return func(*stubBroker, *http.Request) (int, any) {
		return http.StatusOK, map[string][]struct{}{key: {}}
	}
}

// stubBroker answers the broker's routes: token is the bearer every call but the metadata's must
// carry; introspections the answer for each token -introspections names; each answer waits a time
// drawn from draws, or latency where no sample was given.
type stubBroker struct {
	token          string
	introspections map[string]json.RawMessage
	latency        time.Duration
	draws          *stubDraws[time.Duration]
	lg             *log.Logger
}

// handler is the mux of every route of stubBrokerRoutes, each behind the bearer check and the
// answer's wait.
func (s *stubBroker) handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range slices.Sorted(maps.Keys(stubBrokerRoutes)) {
		answer := stubBrokerRoutes[route]
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			status, body := http.StatusUnauthorized, any(stubBrokerRefusal{Code: "UNAUTHORIZED", Error: "the call carries no bearer the stand-in admits"})
			if route == stubBrokerMetadata || r.Header.Get("Authorization") == "Bearer "+s.token {
				status, body = answer(s, r)
			}
			wait := s.latency
			if s.draws != nil {
				wait = s.draws.draw(route)
			}
			if status != http.StatusUnauthorized && wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			s.lg.Printf("%s %s: HTTP %d after %s", r.Method, r.URL.Path, status, wait)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				s.lg.Printf("write the answer: %v", err)
			}
		})
	}
	return countStandIn(mux, s.lg, func(*http.Request) string { return stubBrokerKey }, stubBrokerKey)
}

// introspect answers RFC 7662's form, token=<the presented token>, with the answer
// -introspections names for it, or inactive: the stand-in issued no token.
func (s *stubBroker) introspect(r *http.Request) (int, any) {
	body, err := io.ReadAll(io.LimitReader(r.Body, stubBrokerRequestLimit))
	if err != nil {
		return http.StatusBadRequest, stubBrokerRefusal{Code: "INVALID_REQUEST", Error: "the form could not be read"}
	}
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	if err := r.ParseForm(); err != nil || r.PostForm.Get("token") == "" {
		return http.StatusBadRequest, stubBrokerRefusal{Code: "INVALID_REQUEST", Error: "the form names no token"}
	}
	if answer, ok := s.introspections[r.PostForm.Get("token")]; ok {
		return http.StatusOK, answer
	}
	return http.StatusOK, json.RawMessage(`{"active":false}`)
}

// stubBrokerSample reads the broker's answer times from sample: every line must be one of
// Dispatch's request lines of a route that calls the broker (stubBrokerDispatchRoutes), answered
// 2xx, of the sample's day.
func stubBrokerSample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	lines, err := stubRequestLines(sample)
	if err != nil {
		return nil, standIn{}, err
	}
	draws := newStubDraws[time.Duration]()
	for i, line := range lines {
		route, ok := stubBrokerDispatchRoutes[line.line.Method+" "+line.line.Route]
		if !ok {
			return nil, standIn{}, fmt.Errorf("line %d is a request of %s %s, which calls no broker route", i+1, line.line.Method, line.line.Route)
		}
		if line.line.Status < 200 || line.line.Status > 299 {
			return nil, standIn{}, fmt.Errorf("line %d answered %d, so its broker call may not have been made", i+1, line.line.Status)
		}
		draws.add(route, line.outside)
	}
	answerTime, err := standInSampled(sample, draws.all)
	return draws, answerTime, err
}

// stubBrokerKey is the secrets broker's key in stand-ins.json.
const stubBrokerKey = "secrets_broker"

// stubBrokerOptions is what `loadgen stub-broker` was given.
type stubBrokerOptions struct {
	listen         string
	token          string
	introspections map[string]json.RawMessage
	latency        time.Duration
	draws          *stubDraws[time.Duration]
	answerTime     standIn
	describe       bool
}

// stubBrokerArgs is what `loadgen stub-broker` was given, its files read, so a test reads what a
// command line resolves to.
func stubBrokerArgs(args []string) (stubBrokerOptions, error) {
	fs := newCommandFlagSet("stub-broker", "", "")
	listen := fs.String("listen", "127.0.0.1:8781", "address to serve http on, the address DISPATCH_AGENT_SECRETS_URL names")
	var tokenGiven removedFlag
	tokenFile := fs.String("token-file", "", "file holding the bearer every call must carry, the token DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE holds (required, but with -describe)")
	tokenGiven.register(fs, "token", "-token-file")
	introspectionsFile := fs.String("introspections", "", "JSON object of token to the RFC 7662 answer the broker gives it (oauthwire.Introspection); any other token is answered inactive")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of one of Dispatch's \"dispatch: request\" lines of a route that calls the broker, answered 2xx",
		stubBrokerLatencyDefault, "the default is the one fallback every stand-in states")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-broker -token-file <path> [-listen <addr>] [-introspections <file>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over http the secrets broker's routes Dispatch calls (its credential pages' relays, its")
		_, _ = fmt.Fprintln(fs.Output(), "metadata and token introspection), holding no record, each after a time drawn from -sample or")
		_, _ = fmt.Fprintln(fs.Output(), "after -latency with none: point Dispatch's DISPATCH_AGENT_SECRETS_URL at it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubBrokerOptions{}, err
	}
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return stubBrokerOptions{}, err
	}
	switch {
	case fs.NArg() > 0:
		return stubBrokerOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "":
		return stubBrokerOptions{}, errors.New("-listen is required")
	case token == "" && !*describe:
		return stubBrokerOptions{}, errors.New("-token-file is required: the bearer Dispatch presents (DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE)")
	}
	opts := stubBrokerOptions{listen: *listen, token: token, latency: *answer.latency, describe: *describe}
	if *introspectionsFile != "" {
		raw, err := os.ReadFile(*introspectionsFile)
		if err != nil {
			return stubBrokerOptions{}, fmt.Errorf("-introspections: %w", err)
		}
		if err := json.Unmarshal(raw, &opts.introspections); err != nil {
			return stubBrokerOptions{}, fmt.Errorf("-introspections %s is no object of token to introspection: %w", *introspectionsFile, err)
		}
		for token, answer := range opts.introspections {
			var active struct {
				Active *bool `json:"active"`
			}
			if err := json.Unmarshal(answer, &active); err != nil || active.Active == nil {
				return stubBrokerOptions{}, fmt.Errorf("-introspections %s: the answer for %q is no RFC 7662 answer with a boolean active: %s", *introspectionsFile, token, answer)
			}
		}
	}
	var err error
	opts.answerTime, err = answer.resolve(fs, stubBrokerAnswerTimeWhyNone, func(sample stubSample) (standIn, error) {
		var in standIn
		var err error
		opts.draws, in, err = stubBrokerSample(sample)
		return in, err
	})
	if err != nil {
		return stubBrokerOptions{}, err
	}
	return opts, nil
}

func runStubBroker(args []string) error {
	opts, err := stubBrokerArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(opts.answerTime)
	}
	lg := newLogger("stub-broker")
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	broker := &stubBroker{token: opts.token, introspections: opts.introspections, latency: opts.latency, draws: opts.draws, lg: lg}
	server := &http.Server{Handler: broker.handler(), ReadHeaderTimeout: 10 * time.Second}
	lg.Printf("serving http://%s, the secrets broker's %d routes Dispatch calls, holding no record; %s", ln.Addr(), len(stubBrokerRoutes), opts.answerTime.says())
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
