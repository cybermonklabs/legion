package dispatchstack

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// A stack's Dispatch: dispatchd-test (cmd/dispatch built with the testhooks tag, which
// `dispatch-stack build` writes) with the settings dispatchEnvironment gives it, one server or, in
// two-process mode, Dispatch A and B behind the round-robin proxy on one database. Each serves on a
// socket it inherits on descriptor 3 (listenfrom.go), so its port is held from the choice until it
// serves, and runs in packages/envoy, where a relative web dist or B's binary is read from.
//
// The server is a test fixture. It inherits no DISPATCH_*, ENVOY_* or NATS_* setting of the
// launcher's environment (a Legion pane exports ENVOY_URL, DISPATCH_URL and DISPATCH_TOKEN_FILE,
// and a developer's shell a GitHub App, a cookie key, an Envoy token, a dashboard origin or an
// operator's NATS_NKEY_SEED), and no home directory: every setting it runs with is set here. Each
// secret, the database URL with its password, the App key and the sign-in keys, reaches it in its
// environment and none in an argument, which every user of the machine reads while it runs.

// sweptPrefixes are the families of variable no Dispatch server inherits from the launcher's
// environment.
var sweptPrefixes = []string{"DISPATCH_", "ENVOY_", "NATS_"}

// The throwaway identity of each server: the agent bearer the rows seed with, a fake App's client
// id and the tokens it presents at the fake listener and the fake broker, which check no bearer.
const (
	dispatchAgentToken    = "e2e-token"
	dispatchAppClientID   = "Iv1.e2efake"
	listenerAccountToken  = "dispatch-e2e-fake-listener-account-token"
	brokerAccountToken    = "e2e-fake-broker-account-token"
	listenerTokenFileName = "fake-listener-account-token"
	brokerTokenFileName   = "fake-broker-account-token"
)

// appKeyBits is the size of the throwaway GitHub App key each stack mints: a fresh RSA key per run,
// nothing secret to commit, which signs the App's calls to the fake GitHub alone.
const appKeyBits = 2048

// dispatchServer is one Dispatch process of a stack.
type dispatchServer struct {
	// service is its row of stackServices: Dispatch, Dispatch A or Dispatch B.
	service string
	// binary is the server it runs, an absolute path.
	binary string
	// webDist is the web dist it serves, as DISPATCH_WEB_DIST takes it.
	webDist string
}

// dispatchInput is what every server of one stack is started with.
type dispatchInput struct {
	databaseURL string
	// envoyURL and githubURL are the fake Envoy's and the fake GitHub's, or an address that
	// refuses every connection under --no-peers.
	envoyURL, githubURL string
	// brokerURL is the broker the server relays credential requests to, and brokerTokenFile the
	// token it presents there; both empty for no broker.
	brokerURL, brokerTokenFile string
	// bedrockURL is the fake embedder's, empty unless the run embeds there.
	bedrockURL string
	natsURLs   []string
	// bucket is the stack's file-store bucket, empty for no file store.
	bucket string
	// origin is the dashboard origin every server of the stack serves: its own loopback origin,
	// the front door DISPATCH_E2E_SERVER_URL names, or the round-robin proxy's.
	origin            string
	listenerTokenFile string
	appKey            string
	// devSharedKey is the one dev sign-in key of two-process mode's servers, empty for a key each
	// server makes for itself.
	devSharedKey string
	// issuerURL, clientSecret and signingKey are the OIDC sign-in's, empty under dev sign-in.
	issuerURL, clientSecret, signingKey string
	// gomaxprocs is each server's share of the machine's CPUs in a run of more than one stack, 0
	// for Go's own sizing.
	gomaxprocs int
}

// dispatchEnvironment is the whole environment of server, which serves on port: inherited without
// every swept variable, and every setting of the harness's, each set here.
func dispatchEnvironment(inherited []string, s Settings, in dispatchInput, server dispatchServer, port int) []string {
	env := map[string]string{}
	for _, entry := range withoutPrefixes(inherited, sweptPrefixes...) {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	set := func(pairs ...string) {
		for i := 0; i+1 < len(pairs); i += 2 {
			env[pairs[i]] = pairs[i+1]
		}
	}
	set(
		databaseURLVariable, in.databaseURL,
		"DISPATCH_APP_PEM_B64", in.appKey,
		"DISPATCH_AGENT_TOKEN", dispatchAgentToken,
		"DISPATCH_APP_CLIENT_ID", dispatchAppClientID,
		"DISPATCH_GITHUB_API_BASE", in.githubURL,
		"DISPATCH_IDENTITY", "cookie",
		"DISPATCH_INSECURE_COOKIE", "1",
		"DISPATCH_LISTEN_HOST", "127.0.0.1",
		"DISPATCH_LISTEN_FD", "3",
		"DISPATCH_PORT", strconv.Itoa(port),
		"DISPATCH_SERVER_URL", in.origin,
		"DISPATCH_WEB_DIST", server.webDist,
		"DISPATCH_SPEC_ROOTS", s.SpecRoots,
		settleDelaySetting.variable, s.SettleDelay,
		markWaitSetting.variable, s.MarkWait,
		unrecordedMarkTTLSetting.variable, s.UnrecordedMarkTTL,
		listenerTakeoverWindowSetting.variable, s.ListenerTakeoverWindow,
		"DISPATCH_TEST_ROSTER_UNCACHED", "1",
		embedderOffVariable, s.EmbedderOff,
		// dispatchd-test takes it and ignores it; a build from before the testhooks tag, which
		// DISPATCH_E2E_SERVER_BIN or DISPATCH_E2E_BINARY_B may name, mounts its hooks and takes the
		// DISPATCH_TEST_* settings above only with it.
		"DISPATCH_TEST_HOOKS", "1",
		"ENVOY_URL", in.envoyURL,
		"ENVOY_ACCOUNT_TOKEN_FILE", in.listenerTokenFile,
	)
	if s.DeliveryReconcileInterval != "" {
		set(deliveryReconcileIntervalSetting.variable, s.DeliveryReconcileInterval)
	}
	for name, value := range s.PassedOn {
		set(name, value)
	}
	// The outbox publishes through the stack's bus, and with none the server is told so, rather
	// than logging a reconnect loop for every run.
	if len(in.natsURLs) > 0 {
		set("NATS_URLS", strings.Join(in.natsURLs, ","))
	} else {
		set("DISPATCH_NATS_DISABLED", "1")
	}
	if in.brokerURL != "" {
		set("DISPATCH_AGENT_SECRETS_URL", in.brokerURL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", in.brokerTokenFile)
	}
	// The file store and the fake Bedrock each take the AWS SDK's own variables: an IP-literal
	// endpoint, a region, static keys neither verifies, and no metadata service.
	staticAWS := []string{"AWS_REGION", "us-east-1", "AWS_ACCESS_KEY_ID", "e2e", "AWS_SECRET_ACCESS_KEY", "e2e", "AWS_EC2_METADATA_DISABLED", "true"}
	if in.bucket != "" {
		set("DISPATCH_FILE_STORE_BUCKET", in.bucket, "AWS_ENDPOINT_URL_S3", s.FileStoreEndpoint)
		set(staticAWS...)
	}
	if in.bedrockURL != "" {
		set("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", in.bedrockURL)
		set(staticAWS...)
	}
	switch s.SignIn {
	case SignInOIDC:
		client := s.signInClient()
		set(
			"DISPATCH_SIGNIN_ISSUER", in.issuerURL,
			"DISPATCH_SIGNIN_CLIENT_ID", client.id,
			"DISPATCH_SIGNIN_GROUP", client.group,
			"DISPATCH_SIGNIN_CLIENT_SECRET", in.clientSecret,
			"DISPATCH_SIGNING_KEY", in.signingKey,
		)
	default:
		set("DISPATCH_DEV_SIGNIN", "1")
		// The development embedder hashes a text's words into a vector in the process; the
		// server reads it beside dev sign-in alone.
		if s.Embedder == EmbedderDev {
			set("DISPATCH_DEV_EMBEDDER", "1")
		}
		if in.devSharedKey != "" {
			set("DISPATCH_DEV_SIGNIN_SHARED_KEY", in.devSharedKey)
		}
	}
	if in.gomaxprocs > 0 {
		set("GOMAXPROCS", strconv.Itoa(in.gomaxprocs))
	}
	for _, pair := range noHome {
		name, value, _ := strings.Cut(pair, "=")
		set(name, value)
	}
	environment := make([]string, 0, len(env))
	for name, value := range env {
		environment = append(environment, name+"="+value)
	}
	slices.Sort(environment)
	return environment
}

// startDispatchServers starts st's Dispatch: one server, or the round-robin proxy and Dispatch A
// and B behind it, each returned once it answers GET /healthz with 200. It puts the port every
// helper addresses in DISPATCH_E2E_PORT, and in two-process mode A's and B's in theirs.
func (l *launcher) startDispatchServers(ctx context.Context, st *stack) error {
	s := l.plan.settings
	in, err := l.dispatchInput(st)
	if err != nil {
		return err
	}
	serverA := l.serverBinary()
	webDist := s.WebDist
	if webDist == "" {
		webDist = filepath.Join(l.dispatchDir, "web", "dist")
	}
	if s.Processes == 1 {
		socket, port, err := l.dispatchSocket(st, serviceDispatch, dispatchPortVariable)
		if err != nil {
			return err
		}
		st.env[dispatchPortVariable] = strconv.Itoa(port)
		in.origin = s.ServerURL
		if in.origin == "" {
			in.origin = "http://127.0.0.1:" + strconv.Itoa(port)
		}
		return l.startDispatch(ctx, st, in, dispatchServer{service: serviceDispatch, binary: serverA, webDist: webDist}, socket, port)
	}
	// Both servers serve the round-robin proxy's origin, so the proxy starts first, in front of
	// ports held for them before it.
	socketA, portA, err := l.dispatchSocket(st, serviceDispatchA, dispatchPortAVariable)
	if err != nil {
		return err
	}
	socketB, portB, err := l.dispatchSocket(st, serviceDispatchB, dispatchPortBVariable)
	if err != nil {
		return err
	}
	st.env[dispatchPortAVariable], st.env[dispatchPortBVariable] = strconv.Itoa(portA), strconv.Itoa(portB)
	proxyPort, err := l.startRoundRobinProxy(ctx, st)
	if err != nil {
		return err
	}
	st.env[dispatchPortVariable] = strconv.Itoa(proxyPort)
	in.origin = "http://127.0.0.1:" + strconv.Itoa(proxyPort)
	// B runs the previous release's build where DISPATCH_E2E_BINARY_B names one, and otherwise
	// the server A runs; it serves its own web dist where DISPATCH_E2E_WEB_DIST_B names one.
	serverB, webDistB := serverA, webDist
	if s.BinaryB != "" {
		serverB = absoluteFrom(l.envoyDir, s.BinaryB)
	}
	if s.WebDistB != "" {
		webDistB = s.WebDistB
	}
	a := dispatchServer{service: serviceDispatchA, binary: serverA, webDist: webDist}
	b := dispatchServer{service: serviceDispatchB, binary: serverB, webDist: webDistB}
	// The first server to start migrates the empty database. Where B is an earlier build, it
	// starts first and A, this tree, migrates the database forward, production's order: a
	// database this tree migrated from empty records this tree's text of each migration, which an
	// earlier build that judges the applied text refuses wherever this tree edits one it holds.
	type held struct {
		server dispatchServer
		socket *os.File
		port   int
	}
	order := []held{{a, socketA, portA}, {b, socketB, portB}}
	if s.BinaryB != "" {
		slices.Reverse(order)
	}
	for _, next := range order {
		if err := l.startDispatch(ctx, st, in, next.server, next.socket, next.port); err != nil {
			return err
		}
	}
	return nil
}

// serverBinary is the server Dispatch (A) runs: DISPATCH_E2E_SERVER_BIN's, read from the caller's
// directory, else the dispatchd-test of the run's binaries.
func (l *launcher) serverBinary() string {
	if bin := l.plan.settings.ServerBin; bin != "" {
		return absoluteFrom(l.host.workDir, bin)
	}
	return filepath.Join(l.binDir, binaryDispatchdTest)
}

// absoluteFrom is path, read from dir when it is relative.
func absoluteFrom(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// dispatchSocket is the listening socket service of st serves on and its port: the keeper's under
// --listen-from, else one the launcher opens on the port variable names, or on a port the kernel
// chooses with it unset. The stack's stop closes the launcher's copy where no server took it.
func (l *launcher) dispatchSocket(st *stack, service, variable string) (*os.File, int, error) {
	var socket *os.File
	var port int
	var err error
	given, set := l.plan.settings.Ports[variable]
	switch {
	case l.plan.listenFrom != "":
		socket, port, err = receiveListeningSocket(l.plan.listenFrom)
	default:
		socket, port, err = holdLoopbackSocket(given)
		if set && errors.Is(err, syscall.EADDRINUSE) {
			return nil, 0, fmt.Errorf("%s cannot listen on %s=%d: address already in use; free the port, or unset %s to have the OS choose one", st.what(service), variable, given, variable)
		}
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", st.what(service), err)
	}
	st.releases = append(st.releases, func() { _ = socket.Close() })
	return socket, port, nil
}

// startDispatch starts server for st on socket, which listens on port, and returns once it answers
// GET /healthz with 200.
func (l *launcher) startDispatch(ctx context.Context, st *stack, in dispatchInput, server dispatchServer, socket *os.File, port int) error {
	if err := executableFile(server.binary); err != nil {
		return fmt.Errorf("%s cannot start: %w", st.what(server.service), err)
	}
	process, err := l.startChild(st, childSpec{
		service:    server.service,
		path:       server.binary,
		env:        dispatchEnvironment(l.host.environ, l.plan.settings, in, server, port),
		dir:        l.envoyDir,
		extraFiles: []*os.File{socket},
	})
	if err != nil {
		return err
	}
	ready := httpReadiness(st.what(server.service), "http://127.0.0.1:"+strconv.Itoa(port)+"/healthz", dispatchBound)
	ready.ended, ready.howEnded, ready.lastLines = process.exited, process.how, process.tail.String
	return awaitReady(ctx, ready)
}

// dispatchInput is what st's servers start with: the peers its fakes serve, the files and keys the
// launcher made for it, its bus, bucket and share of the CPUs.
func (l *launcher) dispatchInput(st *stack) (dispatchInput, error) {
	p, s := l.plan, l.plan.settings
	what := st.what(serviceDispatch)
	in := dispatchInput{
		databaseURL:       st.databaseURL,
		listenerTokenFile: filepath.Join(st.files, listenerTokenFileName),
		bucket:            st.env[fileStoreBucketVariable],
	}
	if st.bus != nil {
		in.natsURLs = st.bus.urls
	}
	envoyPort, err := l.peerPort(st, fakeEnvoyPortVariable)
	if err != nil {
		return dispatchInput{}, err
	}
	githubPort, err := l.peerPort(st, fakeGitHubPortVariable)
	if err != nil {
		return dispatchInput{}, err
	}
	in.envoyURL = "http://127.0.0.1:" + strconv.Itoa(envoyPort)
	in.githubURL = "http://127.0.0.1:" + strconv.Itoa(githubPort)
	if err := writeSecretFile(in.listenerTokenFile, listenerAccountToken+"\n"); err != nil {
		return dispatchInput{}, fmt.Errorf("%s: %w", what, err)
	}
	switch s.Broker {
	case BrokerFake:
		port, err := l.peerPort(st, fakeBrokerPortVariable)
		if err != nil {
			return dispatchInput{}, err
		}
		in.brokerURL = "http://127.0.0.1:" + strconv.Itoa(port)
		in.brokerTokenFile = filepath.Join(st.files, brokerTokenFileName)
		if err := writeSecretFile(in.brokerTokenFile, brokerAccountToken+"\n"); err != nil {
			return dispatchInput{}, fmt.Errorf("%s: %w", what, err)
		}
	case BrokerExternal:
		// The server reads the file itself on each call, so no argument carries the token and a
		// rewrite reaches it.
		in.brokerURL, in.brokerTokenFile = s.BrokerURL, absoluteFrom(l.host.workDir, s.BrokerAccountTokenFile)
	}
	if s.UsesFakeEmbedder() {
		port, err := l.peerPort(st, fakeEmbedderPortVariable)
		if err != nil {
			return dispatchInput{}, err
		}
		in.bedrockURL = "http://127.0.0.1:" + strconv.Itoa(port)
	}
	if in.appKey, err = mintAppKey(); err != nil {
		return dispatchInput{}, fmt.Errorf("%s: mint the throwaway App key: %w", what, err)
	}
	switch {
	case s.SignIn == SignInOIDC:
		// The stack's sign-in issuer, or under --components dispatch alone the caller's.
		issuerPort, err := l.peerPort(st, signInIssuerPortVariable)
		if err != nil {
			return dispatchInput{}, err
		}
		in.issuerURL = "http://127.0.0.1:" + strconv.Itoa(issuerPort)
		in.clientSecret, in.signingKey = st.signIn.clientSecret, st.signIn.signingKey
	case s.Processes == 2:
		// With a key apiece, a person signed in on one process would be signed out by the first
		// request the other answers.
		if in.devSharedKey, err = randomKey(); err != nil {
			return dispatchInput{}, fmt.Errorf("%s: make the shared dev sign-in key: %w", what, err)
		}
	}
	// One core each by integer division, with a floor of one, in a run of more than one stack: Go
	// sizes its scheduler and collector from every CPU it sees, however many stacks share them.
	// One stack passes none, which keeps Go's own sizing from a container's CPU limit.
	if p.stacks > 1 {
		in.gomaxprocs = max(1, l.host.numCPU/p.stacks)
	}
	return in, nil
}

// peerPort is the port st's Dispatch reaches the peer whose port variable is variable at: its fake's
// or its sign-in issuer's in this stack, an address that refuses every connection for Envoy and
// GitHub under --no-peers, or the port the variable names, for a fake or an issuer the caller runs
// (newPlan refuses a run with none).
func (l *launcher) peerPort(st *stack, variable string) (int, error) {
	if port, started := st.env[variable]; started {
		return strconv.Atoi(port)
	}
	if l.plan.noPeers && (variable == fakeEnvoyPortVariable || variable == fakeGitHubPortVariable) {
		if st.refusedPort == 0 {
			port, release, err := holdRefusedLoopback()
			if err != nil {
				return 0, fmt.Errorf("%s: %w", st.what(serviceDispatch), err)
			}
			st.refusedPort = port
			st.releases = append(st.releases, release)
		}
		return st.refusedPort, nil
	}
	if port, given := l.plan.settings.Ports[variable]; given {
		return port, nil
	}
	return 0, fmt.Errorf("%s has no peer at %s: the run starts none there and the variable names no port", st.what(serviceDispatch), variable)
}

// mintAppKey is a fresh 2048-bit RSA key in PEM, the throwaway GitHub App key DISPATCH_APP_PEM_B64
// takes.
func mintAppKey() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, appKeyBits)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
}

// randomKey is 32 random bytes as unpadded base64url, 43 characters: a shared cookie key, a
// signing key or a client secret of one run.
func randomKey() (string, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(key[:]), nil
}
