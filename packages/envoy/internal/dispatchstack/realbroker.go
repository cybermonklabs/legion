package dispatchstack

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The real secrets broker e2e/broker-approval.e2e.ts approves requests on, and the dev OIDC issuer
// it trusts, as e2e/run-broker.sh started them: cmd/cipherd on a database of its own beside the
// stack's, <database>_broker, made afresh at every start so each stack begins with no enrollment,
// request or session, with the memory secrets store and the issuer as its ServiceAccount token
// issuer and its sign-in provider. Dispatch never reaches this broker: it keeps relaying the fake
// broker, whose pending rows a row points at this broker's records, so only the browser and the
// seeding step (requestseed, which the stack names as DISPATCH_E2E_REQUESTSEED_BIN) speak to it.
// Both start after Dispatch, since the broker's page links to the stack's Dispatch
// (BROKER_MACHINE_LOGIN_URL).

// The broker's client at its issuer, and the people and accounts it serves, as run-broker.sh named
// them; requestseed names the same launcher service, accounts and audience as its own constants.
const (
	brokerClientID = "dispatch-e2e-broker"
	// brokerCallback is the approval page's sign-in callback on loopback, taken at whatever port
	// the broker binds.
	brokerCallback = "http://127.0.0.1/signin/callback"
	// brokerSignInDomain is the domain every signed-in person's hd claim names, the one the broker
	// requires.
	brokerSignInDomain = "example.com"
	brokerPodAudience  = "example-broker-pod"
	brokerLauncher     = "example-launcher"
	brokerLauncherAcct = "system:serviceaccount:example-system:example-launcher"
	// brokerPodAccount is the account requestseed's worker pods run as, which BROKER_SERVICES binds
	// to the launcher's service: the deployment saying the launcher launches those pods.
	brokerPodAccount      = "system:serviceaccount:example:example-worker"
	brokerDispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	// brokerSecretsPrefix is the namespace the memory secrets sit under.
	brokerSecretsPrefix = "example/agent-secrets/"
	// brokerPlaceholderPort is the Dispatch port the broker's machine-login link names when the run
	// starts no Dispatch and none is given, run-broker.sh's placeholder.
	brokerPlaceholderPort = 8777
)

// brokerMemorySecrets is the memory store's file: a human-tier secret each of the suite's people
// owns, which a pod's request waits on that person to approve, and a shared one anyone signed in
// may approve.
const brokerMemorySecrets = `{"secrets": [
  {"name": "` + brokerSecretsPrefix + `alice-deploy-key",
   "tags": {"owner": "alice@` + brokerSignInDomain + `", "tier": "human"}, "value": "alice-deploy-value"},
  {"name": "` + brokerSecretsPrefix + `bob-deploy-key",
   "tags": {"owner": "bob@` + brokerSignInDomain + `", "tier": "human"}, "value": "bob-deploy-value"},
  {"name": "` + brokerSecretsPrefix + `shared-deploy-key",
   "tags": {"owner": "shared", "tier": "human"}, "value": "shared-deploy-value"}
]}
`

// brokerListeningLine is the one line of cipherd's JSON log (internal/logging's NewCloudHandler)
// that reports the address it serves on: `{…,"message":"broker listening","addr":"127.0.0.1:<port>"}`.
type brokerListeningLine struct {
	Message string `json:"message"`
	Addr    string `json:"addr"`
}

// parseBrokerListening is the port line reports cipherd serving on, and whether it is cipherd's
// listening line at all: its "broker listening" message, not the metrics listener's or any other.
func parseBrokerListening(line string) (int, bool) {
	var parsed brokerListeningLine
	if err := json.Unmarshal([]byte(line), &parsed); err != nil || parsed.Message != "broker listening" {
		return 0, false
	}
	host, port, err := net.SplitHostPort(parsed.Addr)
	if err != nil || host != "127.0.0.1" {
		return 0, false
	}
	return portOf([]string{parsed.Addr, port})
}

// startRealBroker starts st's real broker and its issuer, once its Dispatch serves on
// dispatchPort (0 for a run that started none), and puts their ports and requestseed's path in the
// stack's variables.
func (l *launcher) startRealBroker(ctx context.Context, st *stack, dispatchPort int) error {
	brokerURL, err := l.createBrokerDatabase(ctx, st)
	if err != nil {
		return err
	}
	secret, err := randomKey()
	if err != nil {
		return fmt.Errorf("%s: make its sign-in client's secret: %w", st.what(serviceRealBroker), err)
	}
	secretFile := filepath.Join(st.files, "broker-signin-client-secret")
	secretsFile := filepath.Join(st.files, "broker-memory-secrets.json")
	for path, content := range map[string]string{secretFile: secret + "\n", secretsFile: brokerMemorySecrets} {
		if err := writeSecretFile(path, content); err != nil {
			return fmt.Errorf("%s: %w", st.what(serviceRealBroker), err)
		}
	}
	issuerPort, err := l.startIssuer(ctx, st, issuerClient{
		service:  serviceRealBrokerIssuer,
		id:       brokerClientID,
		secret:   secret,
		callback: brokerCallback,
		signInAs: "alice@" + brokerSignInDomain,
	})
	if err != nil {
		return err
	}
	st.env[devIssuerPortVariable] = strconv.Itoa(issuerPort)
	issuerURL := "http://127.0.0.1:" + strconv.Itoa(issuerPort)
	if dispatchPort == 0 {
		dispatchPort = brokerPlaceholderPort
	}
	brokerPort := l.plan.settings.Ports[realBrokerPortVariable]
	// A port the OS chooses is 0 in both, which cipherd resolves from the address it bound, since
	// the approval page refuses a form post from any other origin than its public URL's.
	env := withoutPrefixes(l.host.environ, "BROKER_")
	env = append(env,
		"BROKER_DATABASE_URL="+brokerURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:"+strconv.Itoa(brokerPort),
		"BROKER_PUBLIC_URL=http://127.0.0.1:"+strconv.Itoa(brokerPort),
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_MACHINE_LOGIN_URL=http://127.0.0.1:"+strconv.Itoa(dispatchPort)+"/credentials/machine",
		"BROKER_SECRETS_PREFIX="+brokerSecretsPrefix,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+secretsFile,
		"BROKER_DRAIN_SECONDS=0",
		"BROKER_K8S_OIDC_ISSUER="+issuerURL,
		"BROKER_K8S_OIDC_AUDIENCE="+brokerPodAudience,
		"BROKER_SERVICE_LOGINS="+brokerLauncher+"="+brokerLauncherAcct,
		"BROKER_SERVICES="+brokerLauncher+"="+brokerPodAccount,
		"BROKER_API_ACCOUNTS=dispatch="+brokerDispatchAccount,
		"BROKER_SIGNIN_ISSUER="+issuerURL,
		"BROKER_SIGNIN_CLIENT_ID="+brokerClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE="+secretFile,
		"BROKER_SIGNIN_DOMAIN="+brokerSignInDomain,
	)
	env = append(env, noHome...)
	broker, err := l.startChild(st, childSpec{
		service:   serviceRealBroker,
		path:      filepath.Join(l.binDir, binaryCipherd),
		env:       env,
		dir:       l.dispatchDir,
		listening: parseBrokerListening,
	})
	if err != nil {
		return err
	}
	if err := awaitReady(ctx, broker.readiness("/healthz", cipherdBound)); err != nil {
		return err
	}
	st.env[realBrokerPortVariable] = strconv.Itoa(broker.port())
	st.env[requestseedBinVariable] = filepath.Join(l.binDir, binaryRequestseed)
	return nil
}

// requestseedBinVariable names, among a stack's variables, the seeding step e2e/real-broker.ts runs
// against the stack's real broker.
const requestseedBinVariable = "DISPATCH_E2E_REQUESTSEED_BIN"

// createBrokerDatabase makes st's real broker's database afresh beside the stack's own, on the same
// server: <database>_broker, dropped first where it exists, then made by createDatabase (not
// createStackDatabase: it is no Dispatch database). It returns the broker's URL. On a server the
// launcher did not start, the stop drops it again.
func (l *launcher) createBrokerDatabase(ctx context.Context, st *stack) (string, error) {
	what := st.what(serviceRealBroker)
	conn, err := pgx.Connect(ctx, st.databaseURL)
	if err != nil {
		return "", fmt.Errorf("%s: connect to the stack's database to make the broker's beside it: %w", what, err)
	}
	defer conn.Close(ctx)
	name := conn.Config().Database + "_broker"
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "drop database if exists "+quoted+" with (force)"); err != nil {
		return "", fmt.Errorf("%s: drop the broker database an earlier run left, %s: %w", what, quoted, err)
	}
	if err := createDatabase(ctx, conn, name); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	if st.postgres == nil || st.postgres.socketDir == "" {
		st.drops = append(st.drops, databaseDrop{server: st.databaseURL, name: name})
	}
	url, err := withDatabase(st.databaseURL, name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return url, nil
}

// withoutPrefixes is environ without every variable whose name begins with one of prefixes.
func withoutPrefixes(environ []string, prefixes ...string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		swept := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				swept = true
				break
			}
		}
		if !swept {
			kept = append(kept, entry)
		}
	}
	return kept
}

// noHome is the home and XDG directories each fixture process runs with: none, so no process of a
// stack reads or writes the caller's own data, configuration or cache.
var noHome = []string{
	"HOME=/nonexistent",
	"XDG_CACHE_HOME=/nonexistent",
	"XDG_CONFIG_HOME=/nonexistent",
	"XDG_DATA_HOME=/nonexistent",
}

// writeSecretFile writes content to path, readable by its owner alone.
func writeSecretFile(path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
