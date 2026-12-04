package dispatchstack

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The environment the launcher reads, by name. These are the harness's own names, which
// packages/dispatch/e2e's global setup, CI's jobs and the scripts already set, so each passes its
// environment as it did; the TypeScript switch modules that read the same names
// (e2e/harness-processes.ts, harness-signin.ts, harness-broker.ts, harness-real-broker.ts,
// harness-embedder.ts, harness-ports.ts) stay, and testdata/switches.json holds both parses to one
// corpus.
const (
	// The database a stack of one runs against; the launcher starts no Postgres then.
	databaseURLVariable = "DATABASE_URL"
	// 1 (or unset) runs one Dispatch server; 2 runs Dispatch A and B behind the round-robin proxy.
	processesVariable = "DISPATCH_E2E_PROCESSES"
	// Unset is dev sign-in; oidc is the production sign-in at a dev OIDC issuer.
	signInVariable = "DISPATCH_E2E_SIGNIN"
	// Unset is no embedder; 1 is the server's development embedder; fake is the fake Bedrock.
	embedderVariable = "DISPATCH_E2E_EMBEDDER"
	// Unset is the fake broker; empty is no broker; a URL is a broker the caller runs.
	agentSecretsURLVariable = "DISPATCH_E2E_AGENT_SECRETS_URL"
	// The ServiceAccount token a caller's broker verifies, beside agentSecretsURLVariable.
	agentSecretsTokenFileVariable = "DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
	// A deployed Dispatch the run tests: the launcher starts no server of its own then.
	baseURLVariable = "PLAYWRIGHT_BASE_URL"
	// The front door a caller stands before one server, its dashboard origin.
	serverURLVariable = "DISPATCH_E2E_SERVER_URL"
	// The web dist Dispatch (A) serves, and B's.
	webDistVariable  = "DISPATCH_E2E_SERVER_WEB_DIST"
	webDistBVariable = "DISPATCH_E2E_WEB_DIST_B"
	// A prebuilt server Dispatch (A) runs, and the previous release's build B runs.
	serverBinVariable = "DISPATCH_E2E_SERVER_BIN"
	binaryBVariable   = "DISPATCH_E2E_BINARY_B"
	// A docker run of this image per stack, or this installation's initdb and pg_ctl.
	pgImageVariable = "DISPATCH_E2E_PG_IMAGE"
	pgBinVariable   = "DISPATCH_E2E_PG_BIN"
	// The directory of the fsync stall library every stack's server preloads (postgres.go).
	pgStallDirVariable = "DISPATCH_E2E_PG_STALL_DIR"
	// The bus a stack of one runs against; the launcher starts none then.
	natsURLsVariable = "DISPATCH_E2E_NATS_URLS"
	// The S3-compatible file store a caller started, and the bucket it holds.
	fileStoreEndpointVariable = "DISPATCH_E2E_FILE_STORE_ENDPOINT"
	fileStoreBucketVariable   = "DISPATCH_E2E_FILE_STORE_BUCKET"
	// The issue keys Dispatch takes as the roots of The Spec.
	specRootsVariable = "DISPATCH_E2E_SPEC_ROOTS"
	// The directory `dispatch-stack build` wrote the launcher's binaries into (build.go), which
	// --bin-dir names when it is given.
	binDirVariable = "DISPATCH_E2E_BIN_DIR"
	// The OIDC sign-in's client under DISPATCH_E2E_SIGNIN=oidc (issuer.go): the person its issuer
	// signs in, the one callback it takes, the client, its secret and the group the servers admit,
	// and the key the servers sign cookies with. Each unset is the harness's own, and a secret and a
	// key the launcher makes for the run; a caller that starts the issuer and its servers in runs of
	// their own (--components signin, then --components dispatch) hands both runs the same ones.
	signInAsVariable           = "DISPATCH_E2E_SIGNIN_AS"
	signInCallbackVariable     = "DISPATCH_E2E_SIGNIN_CALLBACK"
	signInClientIDVariable     = "DISPATCH_E2E_SIGNIN_CLIENT_ID"
	signInClientSecretVariable = "DISPATCH_E2E_SIGNIN_CLIENT_SECRET"
	signInGroupVariable        = "DISPATCH_E2E_SIGNIN_GROUP"
	signingKeyVariable         = "DISPATCH_E2E_SIGNING_KEY"
)

// The port variables, each one listener's: set, the listener binds exactly that port; unset or
// empty, it binds a port the kernel chooses and the launcher reports it.
const (
	devIssuerPortVariable    = "DEV_OIDC_ISSUER_PORT"
	dispatchPortVariable     = "DISPATCH_E2E_PORT"
	dispatchPortAVariable    = "DISPATCH_E2E_PORT_A"
	dispatchPortBVariable    = "DISPATCH_E2E_PORT_B"
	fakeBrokerPortVariable   = "FAKE_BROKER_PORT"
	fakeEmbedderPortVariable = "FAKE_EMBEDDER_PORT"
	fakeEnvoyPortVariable    = "FAKE_ENVOY_PORT"
	fakeGitHubPortVariable   = "FAKE_GITHUB_PORT"
	plainHTTPPortVariable    = "PLAIN_HTTP_PORT"
	realBrokerPortVariable   = "REAL_BROKER_PORT"
	signInIssuerPortVariable = "DISPATCH_E2E_SIGNIN_ISSUER_PORT"
)

// portVariables are the port variables in the order e2e/harness-ports.ts lists them.
var portVariables = []string{
	devIssuerPortVariable,
	dispatchPortVariable,
	dispatchPortAVariable,
	dispatchPortBVariable,
	fakeBrokerPortVariable,
	fakeEmbedderPortVariable,
	fakeEnvoyPortVariable,
	fakeGitHubPortVariable,
	plainHTTPPortVariable,
	realBrokerPortVariable,
	signInIssuerPortVariable,
}

// serverTestSetting is one of the DISPATCH_TEST_* settings of dispatchd-test that e2e/run-server.sh
// read from its caller: the caller's own value when it set one, else the harness's default. An
// empty value is an unset one, as run-server.sh's `${VAR:-default}` reads it. The server parses
// each itself and refuses a malformed one by name, so the launcher passes the text on as it is.
type serverTestSetting struct {
	variable string
	// harness is the harness's value, which replaces the server's own default; empty passes
	// nothing, leaving the server's.
	harness string
}

var (
	// A room settles 250ms after its last live update, not 2 s.
	settleDelaySetting = serverTestSetting{"DISPATCH_TEST_SETTLE_DELAY", "250ms"}
	// A mark the browser says it wrote is waited for 250ms, not 1 s.
	markWaitSetting = serverTestSetting{"DISPATCH_TEST_MARK_WAIT", "250ms"}
	// An unrecorded mark is swept 4 s after the settlement that first saw it, not a minute.
	unrecordedMarkTTLSetting = serverTestSetting{"DISPATCH_TEST_UNRECORDED_MARK_TTL", "4s"}
	// A sender tries a listener being replaced for 500ms, not 12 s.
	listenerTakeoverWindowSetting = serverTestSetting{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", "500ms"}
	// The delivery reconcile pass runs at the server's own five minutes unless a caller asks.
	deliveryReconcileIntervalSetting = serverTestSetting{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", ""}
)

// embedderOffVariable builds no embedder in the server, so no text the queue picks up and no
// search query calls Bedrock on the file store's static keys. Its default follows the embedder the
// harness builds (Settings.EmbedderOff).
const embedderOffVariable = "DISPATCH_TEST_EMBEDDER_OFF"

// passedOnVariables are the server's own settings a caller may set for the run, each handed to the
// server exactly as it was set, an empty value included, and nothing when unset, as run-server.sh's
// `${VAR+set}` reads them: whether a parent's status follows its children's, and the addresses the
// server answers at beside its dashboard origin and answered at before.
var passedOnVariables = []string{"DISPATCH_PARENT_STATUS_RULE", "DISPATCH_SERVED_ORIGINS", "DISPATCH_FORMER_ORIGINS"}

// SignIn is how the stack's Dispatch servers sign a person in.
type SignIn string

const (
	// SignInDev mounts each server's dev sign-in route (DISPATCH_DEV_SIGNIN=1).
	SignInDev SignIn = "dev"
	// SignInOIDC is the production sign-in, at a dev OIDC issuer: the launcher's own, or under
	// --components dispatch without signin the caller's (DISPATCH_E2E_SIGNIN_ISSUER_PORT).
	SignInOIDC SignIn = "oidc"
)

// Embedder is where the stack's Dispatch server embeds text for meaning search.
type Embedder string

const (
	// EmbedderOff builds no embedder: search answers its keyword leg alone.
	EmbedderOff Embedder = "off"
	// EmbedderDev is the server's own development embedder, which calls nothing; the server reads
	// it beside dev sign-in alone.
	EmbedderDev Embedder = "dev"
	// EmbedderFake is the fake Bedrock the launcher starts (embedtest.BedrockServer).
	EmbedderFake Embedder = "fake"
)

// Broker is the secrets broker the stack's Dispatch server relays credential requests to.
type Broker string

const (
	// BrokerFake is cipherfake, which the launcher starts.
	BrokerFake Broker = "fake"
	// BrokerNone is no broker: the credential feature off, as in a deployment that configures none.
	BrokerNone Broker = "none"
	// BrokerExternal is a broker the caller runs, at Settings.BrokerURL.
	BrokerExternal Broker = "external"
)

// Settings is the launcher's environment, read once and refused by name where a value is
// malformed (ParseSettings). A field holds the value the run uses: a default the harness applies
// is applied here, and a path is kept as it was given, for the start that reads it from its own
// directory.
type Settings struct {
	// DatabaseURL is the database a run of one stack runs against, starting no Postgres; empty
	// when none was given. Its host is loopback or a unix socket (databaseURLRefusal).
	DatabaseURL string `json:"databaseUrl"`
	// Processes is 1, one Dispatch server, or 2, Dispatch A and B behind the round-robin proxy.
	Processes int    `json:"processes"`
	SignIn    SignIn `json:"signIn"`
	// SignInAs, SignInCallback, SignInClientID and SignInGroup are the OIDC sign-in's person, the
	// callback its issuer takes, its client and the group its servers admit, as given, each empty
	// for the harness's own (Settings.signInClient).
	SignInAs       string `json:"signInAs"`
	SignInCallback string `json:"signInCallback"`
	SignInClientID string `json:"signInClientId"`
	SignInGroup    string `json:"signInGroup"`
	// SignInClientSecret and SigningKey are the client's secret and the servers' cookie key, as
	// given, each empty for one the launcher makes for the run. No JSON carries either.
	SignInClientSecret string `json:"-"`
	SigningKey         string `json:"-"`
	// Embedder is the embedder the switch asks for. The dev embedder reaches the server under dev
	// sign-in alone; EmbedderOff is what the server is told.
	Embedder Embedder `json:"embedder"`
	Broker   Broker   `json:"broker"`
	// BrokerURL and BrokerAccountTokenFile are the caller's broker and the token the server
	// presents there, set with BrokerExternal alone.
	BrokerURL              string `json:"brokerUrl"`
	BrokerAccountTokenFile string `json:"brokerAccountTokenFile"`
	// BaseURL is the deployed Dispatch a deployed run tests (PLAYWRIGHT_BASE_URL), empty for a run
	// that starts its own.
	BaseURL string `json:"baseUrl"`
	// ServerURL is the front door a caller stands before a one-process run's server, which the
	// server takes as its dashboard origin; empty for the server's own origin.
	ServerURL string `json:"serverUrl"`
	// WebDist and WebDistB are the web dists Dispatch (A) and B serve, as given, empty for the
	// harness's default; a relative path is read from packages/envoy, where the server runs.
	WebDist  string `json:"webDist"`
	WebDistB string `json:"webDistB"`
	// ServerBin is a prebuilt server Dispatch (A) runs instead of this checkout's dispatchd-test,
	// a relative path read from the caller's directory; BinaryB the previous release's build B
	// runs, a relative path read from packages/envoy. Empty for none.
	ServerBin string `json:"serverBin"`
	BinaryB   string `json:"binaryB"`
	// BinDir is the directory of the binaries `dispatch-stack build` writes, as given, a relative
	// path read from the caller's directory; empty for none.
	BinDir string `json:"binDir"`
	// PostgresImage and PostgresBin name where each stack's Postgres comes from, at most one of
	// them (postgres.go); empty for neither.
	PostgresImage string `json:"pgImage"`
	PostgresBin   string `json:"pgBin"`
	// StallDir is the directory of the fsync stall library every stack's server preloads, an
	// absolute path the server is handed as it is; empty for none.
	StallDir string `json:"pgStallDir"`
	// NATSURLs is the bus a run of one stack runs against, starting none; nil for none given.
	NATSURLs []string `json:"natsUrls"`
	// FileStoreEndpoint is the S3-compatible store the caller started, without a trailing slash,
	// and FileStoreBucket the bucket it holds; both empty for none.
	FileStoreEndpoint string `json:"fileStoreEndpoint"`
	FileStoreBucket   string `json:"fileStoreBucket"`
	// SpecRoots is the server's DISPATCH_SPEC_ROOTS: STE-1, the root e2e/spec-form.e2e.ts seeds,
	// when unset, and as given when set, empty naming no root.
	SpecRoots string `json:"specRoots"`
	// The DISPATCH_TEST_* settings of dispatchd-test (serverTestSetting), each the caller's value
	// or the harness's; DeliveryReconcileInterval is empty for the server's own.
	SettleDelay               string `json:"settleDelay"`
	MarkWait                  string `json:"markWait"`
	UnrecordedMarkTTL         string `json:"unrecordedMarkTtl"`
	ListenerTakeoverWindow    string `json:"listenerTakeoverWindow"`
	DeliveryReconcileInterval string `json:"deliveryReconcileInterval"`
	// EmbedderOff is the server's DISPATCH_TEST_EMBEDDER_OFF: the caller's value, else "0" when the
	// harness builds an embedder (the dev embedder under dev sign-in, or the fake) and "1" when it
	// builds none.
	EmbedderOff string `json:"embedderOff"`
	// PassedOn holds each of passedOnVariables the caller set, as it set it.
	PassedOn map[string]string `json:"passedOn"`
	// Ports holds each port variable set, by name: its listener binds that port.
	Ports map[string]int `json:"ports"`
}

// Deployed is whether the run tests a deployed Dispatch: it starts no server, and so none of the
// fakes only a server of its own reads.
func (s Settings) Deployed() bool { return s.BaseURL != "" }

// UsesFakeBroker is whether the run starts the fake broker: the switch names it, and the run
// starts a server to relay to it (e2e/harness-broker.ts).
func (s Settings) UsesFakeBroker() bool { return s.Broker == BrokerFake && !s.Deployed() }

// UsesRealBroker is whether the run starts the real broker and its dev OIDC issuer, which only a
// one-process run beside the fake broker can reach (e2e/harness-real-broker.ts).
func (s Settings) UsesRealBroker() bool { return s.UsesFakeBroker() && s.Processes == 1 }

// UsesFakeEmbedder is whether the run starts the fake embedder: the switch names it, and the run
// starts a server to embed there (e2e/harness-embedder.ts).
func (s Settings) UsesFakeEmbedder() bool { return s.Embedder == EmbedderFake && !s.Deployed() }

// ParseSettings reads the launcher's environment for a whole stack, the OIDC sign-in's issuer and
// its servers both, through lookup, which answers as os.LookupEnv does, and refuses the first
// malformed value, naming its variable. DATABASE_URL is read first and refused before anything
// touches it when it names a host that is neither loopback nor a unix socket: every stack empties
// its database before each row.
func ParseSettings(lookup func(name string) (string, bool)) (Settings, error) {
	return parseSettings(lookup, wholeSignIn)
}

// signInHalves are the halves of the OIDC sign-in a run starts: its issuer (--components' signin)
// and its servers (dispatch). A whole stack starts both, and so needs two processes, since its one
// spec starts a sign-in on Dispatch A and completes it on B; a run of one half, the issuer alone or
// Dispatch alone at an issuer the caller runs, takes one process as well.
type signInHalves struct{ issuer, servers bool }

// wholeSignIn is a whole stack's sign-in: both halves.
var wholeSignIn = signInHalves{issuer: true, servers: true}

// signInHalvesOf is the halves a run of the parts components names starts, nil naming every part.
func signInHalvesOf(components []string) signInHalves {
	if components == nil {
		return wholeSignIn
	}
	return signInHalves{issuer: slices.Contains(components, componentSignIn), servers: slices.Contains(components, componentDispatch)}
}

// parseSettings is ParseSettings for a run that starts halves of the OIDC sign-in.
func parseSettings(lookup func(name string) (string, bool), halves signInHalves) (Settings, error) {
	get := func(name string) string {
		value, _ := lookup(name)
		return value
	}
	s := Settings{PassedOn: map[string]string{}, Ports: map[string]int{}}

	s.DatabaseURL = strings.TrimSpace(get(databaseURLVariable))
	if s.DatabaseURL != "" {
		if refusal := databaseURLRefusal(s.DatabaseURL); refusal != "" {
			return Settings{}, errors.New(refusal)
		}
	}

	switch processes := get(processesVariable); processes {
	case "", "1":
		s.Processes = 1
	case "2":
		s.Processes = 2
	default:
		return Settings{}, fmt.Errorf("%s must be \"1\", \"2\" or unset, not %q: leave it unset (or 1) to run one Dispatch server, or set it to 2 to run two behind the round-robin proxy", processesVariable, processes)
	}

	switch signIn := get(signInVariable); signIn {
	case "":
		s.SignIn = SignInDev
	case string(SignInOIDC):
		if halves.issuer && halves.servers && s.Processes != 2 {
			return Settings{}, fmt.Errorf("%s=oidc needs %s=2: its one spec starts a sign-in on Dispatch A and completes it on B; a run of the issuer alone (--components %s) or of Dispatch alone (--components %s) takes one", signInVariable, processesVariable, componentSignIn, componentDispatch)
		}
		s.SignIn = SignInOIDC
	default:
		return Settings{}, fmt.Errorf("%s must be \"oidc\" or unset, not %q: leave it unset to sign people in through dev sign-in, or set it to oidc, with %s=2, to sign in through the dev OIDC issuer", signInVariable, signIn, processesVariable)
	}
	s.SignInAs, s.SignInClientID, s.SignInGroup = get(signInAsVariable), get(signInClientIDVariable), get(signInGroupVariable)
	s.SignInClientSecret, s.SigningKey = get(signInClientSecretVariable), get(signingKeyVariable)
	if s.SignInCallback = get(signInCallbackVariable); s.SignInCallback != "" {
		if err := requireHTTPURL(signInCallbackVariable, s.SignInCallback); err != nil {
			return Settings{}, err
		}
	}

	switch embedder := get(embedderVariable); embedder {
	case "":
		s.Embedder = EmbedderOff
	case "1":
		s.Embedder = EmbedderDev
	case string(EmbedderFake):
		s.Embedder = EmbedderFake
	default:
		return Settings{}, fmt.Errorf("%s must be \"1\", \"fake\" or unset, not %q: unset builds no embedder, 1 the server's development embedder and fake the fake Bedrock", embedderVariable, embedder)
	}

	// Unset and empty differ here, as run-server.sh's `${VAR-default}` reads them.
	switch brokerURL, set := lookup(agentSecretsURLVariable); {
	case !set:
		s.Broker = BrokerFake
	case brokerURL == "":
		s.Broker = BrokerNone
	default:
		if err := requireHTTPURL(agentSecretsURLVariable, brokerURL); err != nil {
			return Settings{}, err
		}
		s.BrokerAccountTokenFile = get(agentSecretsTokenFileVariable)
		if s.BrokerAccountTokenFile == "" {
			return Settings{}, fmt.Errorf("%s must accompany %s: it names the ServiceAccount token the broker the run names verifies", agentSecretsTokenFileVariable, agentSecretsURLVariable)
		}
		s.Broker, s.BrokerURL = BrokerExternal, brokerURL
	}

	if s.BaseURL = get(baseURLVariable); s.BaseURL != "" {
		if err := requireHTTPURL(baseURLVariable, s.BaseURL); err != nil {
			return Settings{}, err
		}
	}
	if s.ServerURL = get(serverURLVariable); s.ServerURL != "" {
		if s.Processes == 2 {
			return Settings{}, fmt.Errorf("%s names one server's front door, and both processes of %s=2 serve the round-robin proxy's origin: unset one of them", serverURLVariable, processesVariable)
		}
		if err := requireHTTPURL(serverURLVariable, s.ServerURL); err != nil {
			return Settings{}, err
		}
	}

	s.WebDist, s.WebDistB = get(webDistVariable), get(webDistBVariable)
	s.ServerBin, s.BinaryB = get(serverBinVariable), get(binaryBVariable)
	s.BinDir = strings.TrimSpace(get(binDirVariable))

	s.PostgresImage = strings.TrimSpace(get(pgImageVariable))
	s.PostgresBin = strings.TrimSpace(get(pgBinVariable))
	if s.PostgresImage != "" && s.PostgresBin != "" {
		return Settings{}, fmt.Errorf("%s and %s both name a Postgres for this run's stacks: set one of them, the image for a docker run per stack, the directory for a server per stack from its initdb and pg_ctl", pgImageVariable, pgBinVariable)
	}
	stallDir, err := parseStallDir(get(pgStallDirVariable))
	if err != nil {
		return Settings{}, err
	}
	s.StallDir = stallDir

	if s.NATSURLs, err = parseNATSURLs(get(natsURLsVariable)); err != nil {
		return Settings{}, err
	}

	s.FileStoreEndpoint = strings.TrimSuffix(strings.TrimSpace(get(fileStoreEndpointVariable)), "/")
	s.FileStoreBucket = strings.TrimSpace(get(fileStoreBucketVariable))
	if s.FileStoreEndpoint != "" {
		if err := requireHTTPURL(fileStoreEndpointVariable, s.FileStoreEndpoint); err != nil {
			return Settings{}, err
		}
		if s.FileStoreBucket == "" {
			return Settings{}, fmt.Errorf("%s must accompany %s: it names the bucket the store holds", fileStoreBucketVariable, fileStoreEndpointVariable)
		}
	}

	s.SpecRoots = "STE-1"
	if roots, set := lookup(specRootsVariable); set {
		s.SpecRoots = roots
	}
	s.SettleDelay = settleDelaySetting.read(get)
	s.MarkWait = markWaitSetting.read(get)
	s.UnrecordedMarkTTL = unrecordedMarkTTLSetting.read(get)
	s.ListenerTakeoverWindow = listenerTakeoverWindowSetting.read(get)
	s.DeliveryReconcileInterval = deliveryReconcileIntervalSetting.read(get)
	s.EmbedderOff = "1"
	if (s.Embedder == EmbedderDev && s.SignIn == SignInDev) || s.Embedder == EmbedderFake {
		s.EmbedderOff = "0"
	}
	if off := get(embedderOffVariable); off != "" {
		s.EmbedderOff = off
	}
	for _, name := range passedOnVariables {
		if value, set := lookup(name); set {
			s.PassedOn[name] = value
		}
	}

	for _, name := range portVariables {
		given := get(name)
		if given == "" {
			continue
		}
		port, err := strconv.Atoi(given)
		if !canonicalPort.MatchString(given) || err != nil || port > 65535 {
			return Settings{}, fmt.Errorf("%s must be a port number, not %q: leave it unset to have the OS choose one", name, given)
		}
		s.Ports[name] = port
	}
	if err := s.refusePorts(halves); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// read is the setting's value: the caller's when it set one, else the harness's.
func (setting serverTestSetting) read(get func(string) string) string {
	if value := get(setting.variable); value != "" {
		return value
	}
	return setting.harness
}

// canonicalPort is a port in canonical decimal: no sign, no leading zero, no other base, and not
// 0, which reads as a port a URL can name while it asks for none. Unset is how a caller asks for a
// port the kernel chooses, and one port written two ways would leave the launcher as two values.
var canonicalPort = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)

// refusePorts refuses a port variable its listener cannot honour: a dev OIDC issuer's, since an
// issuer serves on a port the kernel chooses, under the mode that starts it (a run of Dispatch
// alone binds nothing at DISPATCH_E2E_SIGNIN_ISSUER_PORT: it reaches the caller's issuer there);
// and two set variables naming one port, among the listeners the run starts, which would otherwise
// pass each alone and fail as one listener's "address already in use" naming no variable.
func (s Settings) refusePorts(halves signInHalves) error {
	signInIssuer := s.SignIn == SignInOIDC && halves.issuer
	if _, set := s.Ports[signInIssuerPortVariable]; set && signInIssuer {
		return fmt.Errorf("the dev OIDC issuer of %s=oidc serves on a port the OS chooses: unset %s", signInVariable, signInIssuerPortVariable)
	}
	if _, set := s.Ports[devIssuerPortVariable]; set && s.UsesRealBroker() {
		return fmt.Errorf("the real broker's dev OIDC issuer serves on a port the OS chooses: unset %s", devIssuerPortVariable)
	}
	starts := func(name string) bool {
		switch name {
		case dispatchPortAVariable, dispatchPortBVariable:
			return s.Processes == 2
		case signInIssuerPortVariable:
			return signInIssuer
		case devIssuerPortVariable, realBrokerPortVariable:
			return s.UsesRealBroker()
		case fakeEmbedderPortVariable:
			return s.UsesFakeEmbedder()
		}
		return true
	}
	byPort := map[int][]string{}
	var ports []int
	for _, name := range portVariables {
		port, set := s.Ports[name]
		if !set || !starts(name) {
			continue
		}
		if len(byPort[port]) == 0 {
			ports = append(ports, port)
		}
		byPort[port] = append(byPort[port], name)
	}
	var collisions []string
	for _, port := range ports {
		if names := byPort[port]; len(names) > 1 {
			collisions = append(collisions, fmt.Sprintf("%s name port %d", strings.Join(names, " and "), port))
		}
	}
	if len(collisions) > 0 {
		return fmt.Errorf("%s: give each listener of the stack its own port, or leave the variables unset to have the OS choose", strings.Join(collisions, "; "))
	}
	return nil
}

// stackConflictReasons are the variables that name a thing one stack owns, beside the port
// variables, and why a run of more stacks cannot honour one: it would hand every stack the one
// database, bus or server, and each stack empties its database before every row, so the rows of
// one stack would delete another's.
var stackConflictReasons = map[string]string{
	databaseURLVariable: "each stack runs its own Postgres, whose URL the launcher hands that stack",
	natsURLsVariable:    "each stack of a bus run runs its own JetStream server, whose stream and buckets that stack's Dispatch and fake Envoy read, so one bus would hand every stack's fake the other stacks' frames",
	processesVariable:   "two-process mode is two servers on one stack's database, which one stack runs",
	baseURLVariable:     "a deployed run has one server, which every stack would share",
}

// RefuseStacks refuses a run of stacks stacks when the environment names something one stack
// owns, naming the first such variable in name order (e2e/harness-ports.ts's
// refuseStackConflicts). A run of one stack is refused nothing.
func (s Settings) RefuseStacks(stacks int) error {
	if stacks < 2 {
		return nil
	}
	var named []string
	if s.DatabaseURL != "" {
		named = append(named, databaseURLVariable)
	}
	if s.NATSURLs != nil {
		named = append(named, natsURLsVariable)
	}
	if s.Processes == 2 {
		named = append(named, processesVariable)
	}
	if s.Deployed() {
		named = append(named, baseURLVariable)
	}
	for name := range s.Ports {
		named = append(named, name)
	}
	if len(named) == 0 {
		return nil
	}
	slices.Sort(named)
	reason, ok := stackConflictReasons[named[0]]
	if !ok {
		reason = "a port is one listener's, and each stack needs listeners of its own"
	}
	return fmt.Errorf("a run of %d stacks gives each stack its own, so %s must not be set: %s; unset it, or run one stack", stacks, named[0], reason)
}

// loopbackHosts are the hosts databaseURLRefusal reads as this machine.
var loopbackHosts = []string{"127.0.0.1", "localhost", "[::1]", "::1"}

// databaseURLRefusal is why raw may not be a stack's database, or "" when it names this machine:
// every host libpq would connect to is a loopback name or address or a unix socket directory
// (e2e/local-instance-support.ts's databaseUrlRefusal). The host is the URL's `host` query
// parameter when it has one, as libpq reads it, else the URL's own, percent-decoded, so
// `%2Fvar%2Frun%2Fpostgresql` is a socket directory; an empty one is libpq's default socket. A
// key=value string is not a URL and is refused, and so is a URL whose authority names hosts by
// a list. The refusal names the hosts it read and never raw, which can carry a password.
func databaseURLRefusal(raw string) string {
	const single = "DATABASE_URL must be a single postgres:// URL naming a loopback host or a Unix socket: each stack empties its database before every row"
	scheme, rest, found := strings.Cut(raw, "://")
	if !found || (!strings.EqualFold(scheme, "postgres") && !strings.EqualFold(scheme, "postgresql")) {
		return single
	}
	authority, query := rest, ""
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority, rest = rest[:end], rest[end:]
		if start := strings.IndexByte(rest, '?'); start >= 0 {
			query, _, _ = strings.Cut(rest[start+1:], "#")
		}
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
	}
	host := authority
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end < 0 || !validPort(authority[end+1:]) {
			return single
		}
		host = authority[:end+1]
	} else if colon := strings.LastIndexByte(authority, ':'); colon >= 0 {
		if !validPort(authority[colon:]) {
			return single
		}
		host = authority[:colon]
	}
	named, err := url.PathUnescape(host)
	if err != nil || strings.ContainsAny(host, ",") {
		return single
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return single
	}
	if values.Has("host") {
		named = values.Get("host")
	}
	var remote []string
	for _, h := range strings.Split(named, ",") {
		h = strings.TrimSpace(h)
		if h != "" && !strings.HasPrefix(h, "/") && !slices.Contains(loopbackHosts, strings.ToLower(h)) {
			remote = append(remote, h)
		}
	}
	if len(remote) == 0 {
		return ""
	}
	return "DATABASE_URL must name a loopback Postgres (127.0.0.1, localhost or [::1]) or a Unix socket, not " + strings.Join(remote, ", ") + ": each stack empties its database before every row"
}

// databaseServer is the server DATABASE_URL names in the environment lookup reads, which the
// database subcommands make a database on and drop it from (CreateDatabase, DropDatabase):
// refused, before anything touches it, where it is unset or names a host that is neither loopback
// nor a unix socket (databaseURLRefusal).
func databaseServer(lookup func(name string) (string, bool)) (string, error) {
	server, _ := lookup(databaseURLVariable)
	if server = strings.TrimSpace(server); server == "" {
		return "", UsageError{databaseURLVariable + " must name the Postgres server the database is made on and dropped from"}
	}
	if refusal := databaseURLRefusal(server); refusal != "" {
		return "", errors.New(refusal)
	}
	return server, nil
}

// validPort is whether colonPort, the authority's text from its last colon, is empty or a colon
// and the digits of a port.
func validPort(colonPort string) bool {
	if colonPort == "" || colonPort == ":" {
		return true
	}
	if colonPort[0] != ':' {
		return false
	}
	for _, c := range colonPort[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// requireHTTPURL refuses value, the setting name holds, unless it is an absolute http or https URL
// with a host.
func requireHTTPURL(name, value string) error {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s must be an http:// or https:// URL with a host, not %q", name, value)
	}
	return nil
}

// parseNATSURLs is the bus DISPATCH_E2E_NATS_URLS names, split at its commas, or nil when it names
// none. Each part must be a URL with a scheme and a host.
func parseNATSURLs(given string) ([]string, error) {
	if strings.TrimSpace(given) == "" {
		return nil, nil
	}
	var urls []string
	for _, part := range strings.Split(given, ",") {
		part = strings.TrimSpace(part)
		parsed, err := url.Parse(part)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return nil, fmt.Errorf("%s must be the bus's URLs separated by commas, each with a scheme and a host (nats://127.0.0.1:4222), and %q is not one", natsURLsVariable, part)
		}
		urls = append(urls, part)
	}
	return urls, nil
}

// parseStallDir is the directory DISPATCH_E2E_PG_STALL_DIR names, or "" when it names none
// (e2e/disk-stall.ts's diskStallDir). A relative path is refused, since the server is handed the
// same path and a container resolves it against a working directory of its own; so is a path
// holding any whitespace or a colon, since the loader splits LD_PRELOAD on a space and a colon and
// the server's memory map escapes a newline, so it could not load the library or show it had.
func parseStallDir(given string) (string, error) {
	dir := strings.TrimSpace(given)
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s=%q is not an absolute path: the run's Postgres is given the same path, and a container would resolve a relative one against its own", pgStallDirVariable, dir)
	}
	if strings.ContainsAny(dir, ":") || strings.IndexFunc(dir, isSpace) >= 0 {
		return "", fmt.Errorf("%s=%q holds whitespace or a colon, and none is allowed: the run's Postgres preloads the library under it through LD_PRELOAD, which the loader splits on a space and a colon, and its memory map escapes a newline", pgStallDirVariable, dir)
	}
	return dir, nil
}

// isSpace is JavaScript's \s, the class e2e/disk-stall.ts refuses: Unicode's white space and the
// byte order mark.
func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
