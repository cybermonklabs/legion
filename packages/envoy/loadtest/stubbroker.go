package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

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

const stubBrokerIntrospectionTiming = "token introspection delays use the pooled Dispatch request timings as a proxy; token introspection latency is not measured by this sample"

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

type stubBrokerRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func stubBrokerNoRecord(*stubBroker, *http.Request) (int, any) {
	return http.StatusNotFound, stubBrokerRefusal{Code: "NOT_FOUND", Error: "the stand-in holds no credential request, grant, machine login or sign-in"}
}

func stubBrokerEmpty(key string) func(*stubBroker, *http.Request) (int, any) {
	return func(*stubBroker, *http.Request) (int, any) {
		return http.StatusOK, map[string][]struct{}{key: {}}
	}
}

type stubBroker struct {
	token          string
	introspections map[string]json.RawMessage
	latency        time.Duration
	draws          *stubDraws[time.Duration]
	github         *url.URL
	lg             *log.Logger
}

func (s *stubBroker) handler() http.Handler {
	mux := http.NewServeMux()
	routes := maps.Clone(stubBrokerRoutes)
	maps.Copy(routes, stubBrokerSessionRoutes)
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		answer := routes[route]
		_, proves := stubBrokerSessionRoutes[route]
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			status, body := http.StatusUnauthorized, any(stubBrokerRefusal{Code: "UNAUTHORIZED", Error: "the call carries no bearer the stand-in admits"})
			if route == stubBrokerMetadata || proves || r.Header.Get("Authorization") == "Bearer "+s.token {
				status, body = answer(s, r)
			}
			wait := s.latency
			if s.draws != nil {
				wait = s.draws.draw(route)
			}
			if status != http.StatusUnauthorized && !standInWait(r, wait) {
				return
			}
			s.lg.Printf("%s %s: HTTP %d after %s", r.Method, r.URL.Path, status, wait)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				s.lg.Printf("write the answer: %v", err)
			}
		})
	}
	counted := countStandIn(mux, s.lg, func(*http.Request) string { return stubBrokerKey }, stubBrokerKey)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect || r.URL.IsAbs() {
			s.proxy(w, r)
			return
		}
		counted.ServeHTTP(w, r)
	})
}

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
	answerTime.Why = stubBrokerIntrospectionTiming
	return draws, answerTime, err
}

type stubBrokerOptions struct {
	listen         string
	tlsListen      string
	tlsDir         string
	hosts          []string
	github         *url.URL
	token          string
	introspections map[string]json.RawMessage
	latency        time.Duration
	draws          *stubDraws[time.Duration]
	answerTime     standIn
	describe       bool
}

func stubBrokerArgs(args []string) (stubBrokerOptions, error) {
	fs := newCommandFlagSet("stub-broker", "", "")
	listen := fs.String("listen", "127.0.0.1:8781", "address to serve http on, the address DISPATCH_AGENT_SECRETS_URL names")
	tlsListen := fs.String("tls-listen", "", "address to serve the same routes on over https, the address DISPATCH_BROKER_URL names, since Dispatch opens its merge bot's session at an https broker alone (none without it)")
	tlsDir := fs.String("tls-dir", "", "directory of -tls-listen's cert.pem and key.pem, made at the first start and read at the next, so a restart keeps the certificate a running Dispatch trusts (required with -tls-listen)")
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP that certificate covers, such as the stand-in's Service; repeatable (default "+strings.Join(standInDefaultHosts, ", ")+")")
	github := fs.String("github-fake", "", "URL of loadgen github-fake, the one place the broker's airlock proxy, which -listen serves too, carries a request to (nowhere without it)")
	var tokenGiven removedFlag
	tokenFile := fs.String("token-file", "", "file holding the bearer every call must carry, the token DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE holds (required, but with -describe)")
	tokenGiven.register(fs, "token", "-token-file")
	introspectionsFile := fs.String("introspections", "", "JSON object of token to the RFC 7662 answer the broker gives it (oauthwire.Introspection); any other token is answered inactive")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of one of Dispatch's \"dispatch: request\" lines of a route that calls the broker, answered 2xx, holding only "+strings.Join(stubRequestLineFields, ", "),
		stubBrokerLatencyDefault, "the default is the one fallback every stand-in states")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-broker -token-file <path> [-listen <addr>] [-tls-listen <addr> -tls-dir <dir> [-host <name or ip>]...] [-github-fake <url>] [-introspections <file>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over http the secrets broker's routes Dispatch calls (its credential pages' relays, its")
		_, _ = fmt.Fprintln(fs.Output(), "metadata and token introspection), holding no record, each after a time drawn from -sample or")
		_, _ = fmt.Fprintln(fs.Output(), "after -latency with none: point Dispatch's DISPATCH_AGENT_SECRETS_URL at it. It also trades the")
		_, _ = fmt.Fprintln(fs.Output(), "merge bot's Google identity token for a session and releases it a placeholder of each of the merge")
		_, _ = fmt.Fprintln(fs.Output(), "bot's profiles, which its airlock proxy carries to -github-fake: point DISPATCH_BROKER_URL at")
		_, _ = fmt.Fprintln(fs.Output(), "-tls-listen and DISPATCH_BROKER_PROXY_URL at -listen.")
		_, _ = fmt.Fprintln(fs.Output(), "With -sample, "+stubBrokerIntrospectionTiming+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubBrokerOptions{}, err
	}
	fake, err := stubBrokerGitHub(*github)
	if err != nil {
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
	case *tlsListen != "" && *tlsDir == "":
		return stubBrokerOptions{}, errors.New("-tls-listen needs -tls-dir, where its certificate is kept")
	case token == "" && !*describe:
		return stubBrokerOptions{}, errors.New("-token-file is required: the bearer Dispatch presents (DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE)")
	}
	opts := stubBrokerOptions{listen: *listen, tlsListen: *tlsListen, tlsDir: *tlsDir, hosts: hosts, github: fake, token: token, latency: *answer.latency, describe: *describe}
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
	broker := &stubBroker{token: opts.token, introspections: opts.introspections, latency: opts.latency, draws: opts.draws, github: opts.github, lg: lg}
	server := &http.Server{Handler: broker.handler(), ReadHeaderTimeout: 10 * time.Second}
	ended := make(chan error, 2)
	if opts.tlsListen != "" {
		certificate, err := standInKeptCertificate(opts.tlsDir, opts.hosts, time.Now())
		if err != nil {
			return err
		}
		tlsListener, err := net.Listen("tcp", opts.tlsListen)
		if err != nil {
			return err
		}
		secure := &http.Server{Handler: server.Handler, ReadHeaderTimeout: server.ReadHeaderTimeout,
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}}
		standInServing(lg, "https", tlsListener.Addr(), "the same routes, its certificate kept in "+opts.tlsDir)
		go func() { ended <- secure.ServeTLS(tlsListener, "", "") }()
	}
	if opts.answerTime.AnswerTime == standInSample {
		lg.Print(stubBrokerIntrospectionTiming)
	}
	standInServing(lg, "http", ln.Addr(), fmt.Sprintf("the secrets broker's %d routes Dispatch calls, holding no record, and the merge bot's %d of its session; %s",
		len(stubBrokerRoutes), len(stubBrokerSessionRoutes), opts.answerTime.says()))
	go func() { ended <- server.Serve(ln) }()
	return <-ended
}
