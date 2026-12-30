//go:build testhooks

package callerfixture

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/testwait"
)

// processPushKey is the private half of apitest.PushTestPublicKey.
const processPushKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"

type ProcessControl interface {
	Configure(*exec.Cmd) error
	Ready(context.Context) error
	ReleaseBuild(context.Context) (string, error)
	ReleasePasses(context.Context) ([]string, error)
	QuestionMapContext(context.Context, string) (sidebyside.QuestionMapTagContext, error)
}

type ProcessServer struct {
	Process                   *cmdtest.Process
	URL                       string
	BootStarted, BootFinished time.Time
	PersonAnswersPass         bool
	client                    *http.Client
	control                   ProcessControl
	ReleaseBuild              string
	PassReceipt               time.Time
}

func StartProcess(t *testing.T, binary, databaseURL string, config ProcessConfig) *ProcessServer {
	t.Helper()
	if config.Control == nil {
		t.Fatal("the real Dispatch process needs its private test-only control")
	}
	connection, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	var cutoff time.Time
	var maxConnections, reserved int
	if err := connection.QueryRow(t.Context(), `select now(), current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int`).Scan(&cutoff, &maxConnections, &reserved); err != nil {
		t.Fatal(err)
	}
	if config.NATSURL == "" || config.MergeWindowWorkerURL == "" {
		t.Fatal("the required-members process needs its shared NATS fixture and merge-window worker")
	}
	home := t.TempDir()
	account := filepath.Join(home, "account-token")
	if err := os.WriteFile(account, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	held := cmdtest.HoldPort(t)
	command := exec.Command(binary)
	command.Dir = home
	environment := map[string]string{
		"HOME":                                      home,
		"XDG_CONFIG_HOME":                           home,
		"XDG_DATA_HOME":                             home,
		"DATABASE_URL":                              databaseURL,
		"DISPATCH_LISTEN_HOST":                      "127.0.0.1",
		"DISPATCH_PORT":                             strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST":                         home,
		"DISPATCH_TEST_HOOKS":                       "1",
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SIGNING_KEY":                      "signing-key",
		"DISPATCH_AGENT_TOKEN":                      "agent-token",
		"DISPATCH_SERVER_URL":                       apitest.TestServerURL,
		"DISPATCH_SIGNIN_ISSUER":                    config.OIDCIssuer,
		"DISPATCH_SIGNIN_CLIENT_ID":                 "dispatch-client",
		"DISPATCH_SIGNIN_CLIENT_SECRET":             "client-secret",
		"DISPATCH_SIGNIN_GROUP":                     "dispatch-members",
		"ENVOY_URL":                                 config.EnvoyURL,
		"ENVOY_ACCOUNT_TOKEN_FILE":                  account,
		"DISPATCH_GITHUB_API_BASE":                  config.GitHubURL,
		"DISPATCH_APP_CLIENT_ID":                    config.AppClientID,
		"DISPATCH_APP_PEM_B64":                      base64.StdEncoding.EncodeToString([]byte(config.AppKey)),
		"DISPATCH_AGENT_SECRETS_URL":                config.SecretsURL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": account,
		"DISPATCH_OIDC_ISSUER":                      config.OIDCIssuer,
		"DISPATCH_OIDC_AUDIENCE":                    apitest.ServiceTokenAudience,
		"DISPATCH_ADMINS":                           config.Administrator,
		"DISPATCH_PROJECT_REPOSITORY_READERS":       apitest.ProjectRepositoryReader,
		"DISPATCH_SESSION_MOVE_CONSUMERS":           apitest.ProjectRepositoryReader,
		"DISPATCH_ACCESS_ACCOUNTS":                  apitest.ProjectRepositoryReader,
		"DISPATCH_PRIVACY_STORES":                   "archive/" + apitest.ProjectRepositoryReader,
		"DISPATCH_EXCLUSION_ROSTER_READERS":         apitest.DriveProject + "=" + callerRosterService,
		"DISPATCH_PUSH_VAPID_KEY":                   processPushKey,
		"DISPATCH_TEST_ROSTER_UNCACHED":             "1",
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
		"NATS_URLS":                                 config.NATSURL,
		"DISPATCH_MERGE_WINDOW_REPOS":               apitest.DriveWindowRepo,
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":          apitest.DriveWindowRepo + "=" + strconv.Itoa(apitest.DriveWindowCap),
		"DISPATCH_MERGE_WINDOW_WORKER_URL":          config.MergeWindowWorkerURL,
	}
	budget, err := testlimits.PoolBudget(maxConnections, reserved)
	if err != nil {
		t.Fatal(err)
	}
	if budget > 0 {
		environment["DISPATCH_TEST_POOL_BUDGET"] = strconv.Itoa(budget)
	}
	if config.ModelURL != "" {
		environment["DISPATCH_TEST_MODEL_URL"] = config.ModelURL
		environment["DISPATCH_REWRITE_DEFINE_MODEL_KIND"] = "azure"
		environment["DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT"] = "test-model"
		environment["DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE"] = "1000000"
	}
	for name, value := range environment {
		command.Env = append(command.Env, name+"="+value)
	}
	slices.Sort(command.Env)
	held.Pass(command, "DISPATCH_LISTEN_FD")
	if err := config.Control.Configure(command); err != nil {
		t.Fatal(err)
	}
	server := &ProcessServer{
		URL:         "http://127.0.0.1:" + strconv.Itoa(held.Port),
		BootStarted: time.Now(),
		control:     config.Control,
		client: &http.Client{
			Transport:     &http.Transport{DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	server.Process = cmdtest.StartThen(t, "required-members Dispatch", command, nil)
	server.Process.WaitForOutput(t, `msg="dispatch: listening" addr=127.0.0.1:`+strconv.Itoa(held.Port))
	listening := time.Since(server.BootStarted)
	testwait.Until(t, "the copied server to answer /healthz", func() (string, bool) {
		select {
		case <-server.Process.Exited:
			t.Fatalf("Dispatch exited during startup:\n%s", server.Process.Output.String())
		default:
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.client.Do(request)
		if err != nil {
			return err.Error(), false
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		var health struct {
			NATS           *bool    `json:"nats"`
			MissingStreams []string `json:"missing_streams"`
		}
		ready := err == nil && json.Unmarshal(body, &health) == nil &&
			health.NATS != nil && *health.NATS && health.MissingStreams != nil && len(health.MissingStreams) == 0
		return string(body), response.StatusCode == http.StatusOK && ready
	})
	healthy := time.Since(server.BootStarted)
	if err := server.control.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.ReleaseBuild, err = server.control.ReleaseBuild(t.Context())
	if err != nil || server.ReleaseBuild == "" {
		t.Fatalf("read the running binary's release build: %q (%v)", server.ReleaseBuild, err)
	}
	passes, err := server.control.ReleasePasses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	server.PersonAnswersPass = slices.Contains(passes, "person-answers-fill")
	controlled := time.Since(server.BootStarted)
	if server.PersonAnswersPass {
		// A seed receipt is not evidence that this build filled this copy.
		testwait.Until(t, "this build's person-answers-fill receipt", func() (string, bool) {
			var completed time.Time
			err := connection.QueryRow(t.Context(), `select completed_at from public.release_pass_receipts where pass = 'person-answers-fill' and build = $1 and completed_at >= $2`, server.ReleaseBuild, cutoff).Scan(&completed)
			if err == pgx.ErrNoRows {
				return server.ReleaseBuild, false
			}
			if err != nil {
				t.Fatal(err)
			}
			server.PassReceipt = completed
			return server.ReleaseBuild, true
		})
	}
	server.BootFinished = time.Now()
	t.Logf("PARTS listening=%d healthy=%d controlled=%d filled=%d", listening.Milliseconds(), healthy.Milliseconds(), controlled.Milliseconds(), server.BootFinished.Sub(server.BootStarted).Milliseconds())
	t.Cleanup(func() { server.Close(t) })
	return server
}

// Close kills the server. Its database copy is dropped next, so nothing reads what a graceful stop
// would write, and that stop takes five seconds for each request of a test that starts thousands.
func (server *ProcessServer) Close(t *testing.T) {
	t.Helper()
	select {
	case <-server.Process.Exited:
		return
	default:
	}
	if err := server.Process.Cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("kill the required-members Dispatch: %v", err)
	}
	server.Process.WaitExit(t, "SIGKILL")
}

func (server *ProcessServer) Do(t *testing.T, request *http.Request) (status int, header http.Header, body []byte, started, finished time.Time) {
	t.Helper()
	target, err := url.Parse(server.URL + request.URL.RequestURI())
	if err != nil {
		t.Fatal(err)
	}
	// A stream that never ends must fail its request by name, not hold the run to its deadline.
	request = request.Clone(testwait.ReadingContext(t))
	request.URL, request.RequestURI = target, ""
	canonical, err := url.Parse(apitest.TestServerURL)
	if err != nil {
		t.Fatal(err)
	}
	// A cookie write is admitted only at the canonical origin, which the loopback address is not.
	request.Host = canonical.Host
	request.Header.Set("Origin", apitest.TestServerURL)
	started = time.Now()
	response, err := server.client.Do(request)
	if err != nil {
		t.Fatalf("send %s %s: %v\n%s", request.Method, target, err, server.Process.Output.String())
	}
	body, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", request.Method, target, err)
	}
	return response.StatusCode, response.Header.Clone(), body, started, time.Now()
}

func (server *ProcessServer) QuestionMapState(ctx context.Context, header http.Header) (json.RawMessage, error) {
	tags := header.Values("ETag")
	if !slices.ContainsFunc(tags, sidebyside.IsQuestionMapTag) {
		return nil, nil
	}
	if len(tags) != 1 {
		return nil, fmt.Errorf("the question-map answer has more than one ETag")
	}
	captured, err := server.control.QuestionMapContext(ctx, tags[0])
	if err != nil {
		return nil, fmt.Errorf("read the question-map tag's captured producer context: %w", err)
	}
	keys := apitest.TestSigningKey.Derive("dispatch question-map etag v1")
	if len(keys) == 0 {
		return nil, fmt.Errorf("the fixture has no question-map signing key")
	}
	return sidebyside.OpenQuestionMapTag(keys[0], captured.AAD, tags[0])
}

var gateRefusals = []string{
	"NO_IDENTITY", "UNAUTHORIZED", "ORIGIN_REFUSED", "OIDC_ISSUER_UNAVAILABLE", "FORWARDED_FOR_INVALID",
	"BROKER_TOKEN_KEY_MISMATCH", "PROJECT_REPOSITORY_READER_REQUIRED",
}

// ProcessReached is false for an answer that only the router gives, before a handler runs. A 503 or a 400
// can come from either side of the gate, so the code decides. So can a 403 or a 404, whose codes the two
// sides share: this takes those for the handler's, and the operation's other requests must show it.
func ProcessReached(status int, body []byte) bool {
	if status == http.StatusUnauthorized {
		return false
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return !slices.Contains(gateRefusals, refusal.Code)
}
