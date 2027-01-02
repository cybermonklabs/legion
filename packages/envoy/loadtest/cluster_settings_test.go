package main

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

var copySettingExceptions = map[string]string{
	"DISPATCH_IDENTITY":                   "production's render sets it only for an IAP door (iap), which production's stack (" + agentInfra + "dispatch/Pulumi.prod.yaml: entrance tailnet, signIn) has not: unset is cookie identity, production's, which the copy runs too",
	"DISPATCH_SIGNIN_WORKSPACE_DOMAINS":   "a stated difference: production names its Workspace domains (" + liveDispatch + "; value at source), and loadgen stub-identity signs the run's people in for DISPATCH_SIGNIN_DOMAIN alone",
	"DISPATCH_IAP_AUDIENCE":               "a stated difference: production's stack has no IAP door, so no request of its day carries an IAP assertion, and one Dispatch takes one identity mode, cookie in production and the copy; IAP's key set is at a fixed address no setting moves (oidc.IAPKeySetURL), and TestTheServersIAPCheckVerifiesAnAssertionOfTheStandInsKey shows the server's IAP check verifying a stand-in key's assertion",
	"DISPATCH_SERVED_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_FORMER_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_TRUSTED_PROXY_RANGES":       "the copy's callers reach it at its Service alone, through no proxy",
	"DISPATCH_CONVERSATION_FRAME_ORIGINS": "the copy's callers reach it at its Service alone, framed by no page",
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET":  "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":   "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_BROKER_URL":                 "production's secrets broker, which no copy may reach; the merge bot needs it only in stage, drain or land mode, and the copy runs it in print (DISPATCH_MERGE_BOT_MODES)",
	"DISPATCH_BROKER_PROXY_URL":           "production's secrets broker, which no copy may reach",
	"DISPATCH_BROKER_CA_FILE":             "production's secrets broker, which no copy may reach",
	"DISPATCH_AZURE_TENANT_ID":            "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its model groups are anthropic, each with its key file, and the server refuses the sign-in where neither reads it",
	"DISPATCH_AZURE_CLIENT_ID":            "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its model groups are anthropic, each with its key file, and the server refuses the sign-in where neither reads it",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its model groups are anthropic, each with its key file, and the server refuses the sign-in where neither reads it",
	"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "a stated difference: the stub serves every deployment's model name through the same embeddings route and only logs the name " +
		"(stubembed.go's stubEmbedder.answer and ServeHTTP). Unset, the server still sends both concurrent query calls to the primary and takes the first answer " +
		"(internal/dispatch/api/search.go's queryEmbedders and embedQueryBounded); naming another deployment changes neither the stub's vectors nor its sampled or stated waits",
	"DISPATCH_EMBED_KEEP_WARM_INTERVAL": "a stated difference: the stub has no cold deployment or host-idle penalty; each query waits its production timing draw or stated latency " +
		"regardless of earlier calls (stubembed.go's stubEmbedder.answer and ServeHTTP). Leaving the interval unset keeps the loop off " +
		"(cmd/dispatch/embedder.go's resolveEmbedder and newKeepWarmTarget) without shortening a replayed query's wait",
	"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "the copy leaves DISPATCH_EMBED_KEEP_WARM_INTERVAL unset because stub-embed has no idle warmth to maintain; " +
		"the server checks but does not use a target deployment while the interval is off (cmd/dispatch/embedder.go's keepWarmDeployment and resolveEmbedder)",
	"DISPATCH_AZURE_EMBED_KEY_FILE":         "the copy gives its stub embedder's throwaway key as DISPATCH_AZURE_EMBED_KEY from the run's Secret",
	"NATS_NKEY_SEED_FILE":                   "the copy's NATS runs without auth",
	"ENVOY_STREAMS_OPERATOR_MADE":           "a stated difference: production held 1 on 2027-01-02 (" + liveDispatch + "), with which a server makes no stream or bucket that another process owns; the copy's hub starts empty, so the copy's servers and listeners make them",
	"ENVOY_NATS_SOCKS5_PROXY":               "the copy's NATS is a Service of its own namespace, reached through no proxy",
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":      "production's stack sets no queue cap, so production renders none",
	"DISPATCH_MERGE_WINDOW_CI_GATE":         "production's stack sets no mergeWindowCIGateRepos, so production renders none",
	"DISPATCH_MERGE_BOT_STACKS":             "production's stack proves no stack route, so production renders none",
	"DISPATCH_ISSUE_CREATE_SCOPE":           "production's stack sets issueCreateScope false, so production renders none",
	"ENVOY_CONSUMER_NAMES":                  "production's stack sets no consumerNames, so production renders none",
	"DISPATCH_PROJECT_OWNER_FALLBACK":       "production's stack sets no projectOwnerFallback, so production renders none",
	"DISPATCH_PARENT_STATUS_RULE_PROJECTS":  "production's stack has no parentStatusRuleProjects, so production renders none",
	"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS": "production's stack has no issueCreateOutageProjects, so production renders none",
	"DISPATCH_WEB_SEARCH_KIND":              whyNoWebSearch,
	"DISPATCH_WEB_SEARCH_ENDPOINT":          whyNoWebSearch,
	"DISPATCH_WEB_SEARCH_KEY_FILE":          whyNoWebSearch,
	"DISPATCH_SESSION_MOVE_CONSUMERS":       "a stated difference: it names the one service account that production admits to consume and assign session moves (" + agentInfraNow + "dispatch/Pulumi.prod.yaml:34), which calls no copy, and the replay sends none of its requests",
	"DISPATCH_CONNECTION_BUDGET":            whyNoBudget,
	"DISPATCH_CONNECTION_PROCESSES":         whyNoBudget,
	"DISPATCH_MEANING_SLOTS":                "production's stack sets no meaningSlots, so production renders none and the server's default applies, in production and in the copy alike",
	"DISPATCH_MEANING_PREWARM_SCOPE":        "production's stack sets no meaningPrewarmScope, so production renders none" + setAtRunTime + setAgainByPrewarm,
	"DISPATCH_MEANING_PREWARM_SESSIONS":     "production's stack sets no meaningPrewarmSessions, so production renders none" + setAtRunTime + setAgainByPrewarm,
	"DISPATCH_MEANING_VECTOR_ARMS": "production's stack sets no meaningVectorArms, so production renders none; campaign.go's productionSettings does not set it either, so the server's default, off, applies in the copy " +
		"but where a run that measures the arms sets it on every Dispatch Deployment before it serves, with --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on (cluster.sh up, tenfold, prepare and shape, " +
		"and the campaign from a shape's table dispatch_env; dispatch_env_set), never in the manifests it renders",
	"DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION": "production's stack sets no requireOutsideTaskArchitectSession, so production renders none and the server's default applies, in production and in the copy alike",
	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS":     "production's stack sets no mergeWindowRunningHolderLimits (theorem-labs/agent-infra@19068fd1 dispatch), so production renders none, and no pull request holds lower ones while its own CI runs (internal/dispatch/mergewindow/running_holder.go)",
	"DISPATCH_MEANING_GRAPH_BUILD_MEMORY":             "production's worker held 4GB on 2027-01-02 (" + liveDispatch + ")" + setAtRunTime,
	"DISPATCH_MEANING_GRAPH_BUILD_CPUS":               "production's worker held 4 on 2027-01-02 (" + liveDispatch + ")" + setAtRunTime,
	"DISPATCH_MEANING_GRAPH_BUILD_WORKERS":            "production's worker held 3 on 2027-01-02 (" + liveDispatch + ")" + setAtRunTime,
	"DISPATCH_ANSWERER":                               retiredAnswererSetting,
	"DISPATCH_AZURE_CHAT_API_VERSION":                 retiredAnswererSetting,
	"DISPATCH_AZURE_CHAT_DEPLOYMENT":                  retiredAnswererSetting,
	"DISPATCH_AZURE_CHAT_ENDPOINT":                    retiredAnswererSetting,
	"DISPATCH_AZURE_CHAT_SCOPE":                       retiredAnswererSetting,
	"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE":           retiredAnswererSetting,
	"DISPATCH_CHAT_ENDPOINT":                          retiredAnswererSetting,
	"DISPATCH_CHAT_MODEL":                             retiredAnswererSetting,
	"DISPATCH_CHAT_TOKEN_FILE":                        retiredAnswererSetting,
	"DISPATCH_RERANKER":                               whyNoReranker,
	"DISPATCH_AZURE_RERANK_ENDPOINT":                  whyNoReranker,
	"DISPATCH_AZURE_RERANK_DEPLOYMENT":                whyNoReranker,
	"DISPATCH_RERANK_TIMEOUT":                         whyNoReranker,
	"DISPATCH_RERANK_EVERY_SEARCH":                    whyNotLive,
	"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS":           whyNotLive,
	"DISPATCH_MERGE_BOT_PROFILES":                     whyNotLive,
	"DISPATCH_NATIVE_NATS_URLS":                       whyNotLive,
	"DISPATCH_ROLE_DELIVERY":                          whyNotLive,
}

const retiredAnswererSetting = "the server reads it no more than to warn that it is retired (cmd/dispatch's retiredSettings): the command bar's card calls its own model group, whose DISPATCH_COMMAND_BAR_MODEL_* settings the copy sets (copyCommandBarSettings)"

const setAtRunTime = ", and no manifest of the copy renders it: each shape run at the head's build sets it at run time, on every Dispatch Deployment before it serves " +
	"where the build lists it, to the value production's deployment of the head's build sets for the shape (campaign.go's productionSettings, " +
	"cluster.sh's --production-env and production_env_place); the base's control sets none"

const setAgainByPrewarm = "; a --prewarm step may set it again for its restart (cluster.sh dispatch_env_set)"

const liveDispatch = "the environment of production's dispatch and dispatch-worker on 2027-01-02"

const whyNotLive = "production sets none (" + liveDispatch + "), so the server's default applies, in production and in the copy alike"

const whyNoReranker = "a stated difference: production reranks the first results of a search whose request asks for it, at Azure and for 1s at most (" + liveDispatch + "), " +
	"and no search of the replay asks (mix_request.go's searchQuery); the call needs Azure's keyless sign-in, which the copy does not have (DISPATCH_AZURE_TENANT_ID)"

const whySetByRun = "no manifest of the copy renders it: a run at production's value gives it with --dispatch-env (README.md), and in a run without that the server's default applies"

const whyNoWebSearch = "production's stack sets no webSearchKind (theorem-labs/agent-infra@9b77201e dispatch/Pulumi.prod.yaml), so production renders none"

const whyNoBudget = "a stated difference: production sets a budget of 648 connections for 8 processes on its api,rooms entry and 725 for 5 on its worker entry (" + agentInfraNow + "dispatch/roles.go:14-16,47-64), " +
	"which the server checks once at its start against its own demand and logs (cmd/dispatch/connection_budget.go); it sizes no pool, so the load is the same without it, and the copy's servers are not the processes that production's budget counts"

func init() {
	for _, name := range []string{"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
		copySettingExceptions[name] = whyNoEventStore
	}
	for _, name := range []string{"DISPATCH_CLICKHOUSE_READ_USER_FILE", "DISPATCH_CLICKHOUSE_READ_PASSWORD_FILE"} {
		copyUnrenderedSettings[name] = unrendered{"", whyNoEventStore}
	}
}

const whyNoEventStore = "a stated difference: production's workers copy its events to a ClickHouse store (" + agentInfraNow + "dispatch/Pulumi.prod.yaml:369, clickhouseEventStore), and the copy has none; " +
	"no read of that store falls on PostgreSQL, and the one statement its workers send PostgreSQL for it (cmd/dispatch/startup_event_store.go's currentProjectVisibilitiesStatement) is left out of the load"

var copyCommandBarSettings = []struct{ name, value, why string }{
	{"DISPATCH_COMMAND_BAR_MODEL_KIND", "anthropic", "the one kind the server takes for the group, Anthropic Messages, which the stand-in serves"},
	{"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", "https://stub-chat.__NAMESPACE__.svc:8444/command-bar", "the stand-in's Service, under the base by which it tells the card's calls from Rewrite and Define's (stubChatBase)"},
	{"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT", "claude-opus-5-5", "production's, the same as Rewrite and Define's: every call names it, and the pacer keys the deployment by it, so both groups share one limiter as in production"},
	{"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE", "/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, mounted from the run's Secret, which the stand-in takes as the x-api-key"},
	{"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE", "200000", "production's ceiling on the group's share, so the pacer is no kinder than production's"},
	{"SSL_CERT_DIR", "/var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store", "the stand-ins' certificates, each its own root: stub-chat's, mounted from ConfigMap stub-chat-cert, the sign-in's, from ConfigMap stub-identity-cert, and the file store's, from ConfigMap stub-file-store-cert"},
}

var (
	manifestEnvValue  = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+value: (\S+)$`)
	manifestEnvFlow   = regexp.MustCompile(`(?m)^\s+- \{name: ([A-Z][A-Z0-9_]*), value: "([^"]*)"\}$`)
	manifestEnvSecret = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+valueFrom:\n\s+secretKeyRef:\n\s+name: (\S+)\n\s+key: (\S+)$`)
)

func manifestValues(t *testing.T, name string) map[string]string {
	t.Helper()
	return envValues(manifestText(t, name))
}

func manifestText(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(body), "__P__", "")
}

func envValues(body string) map[string]string {
	values := map[string]string{}
	for _, m := range manifestEnvValue.FindAllStringSubmatch(body, -1) {
		values[m[1]] = strings.Trim(m[2], `"`)
	}
	for _, m := range manifestEnvFlow.FindAllStringSubmatch(body, -1) {
		values[m[1]] = m[2]
	}
	for _, m := range manifestEnvSecret.FindAllStringSubmatch(body, -1) {
		values[m[1]] = "secretKeyRef " + m[2] + "/" + m[3]
	}
	return values
}

// TestTheCopysModelGroupsCallTheStandIn: the copy's Dispatch and its migrate Job set each of
// copyCommandBarSettings to its value; each model endpoint they set is the stand-in's Service at
// the port it serves, so no run calls a real model, and its calls reach the stand-in's route for
// that group, so no call of the card's lands on Rewrite and Define's route, which refuses it, and
// no call of theirs on the card's, which answers it with the card's sentence.
func TestTheCopysModelGroupsCallTheStandIn(t *testing.T) {
	t.Parallel()
	for _, manifest := range []string{"dispatch.yaml", "dispatch-migrate.yaml"} {
		values := manifestValues(t, manifest)
		for _, setting := range copyCommandBarSettings {
			if values[setting.name] != setting.value {
				t.Errorf("%s sets %s to %q, want %q: %s", manifest, setting.name, values[setting.name], setting.value, setting.why)
			}
		}
		routes := map[string]string{"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT": stubChatRoute, "DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT": stubGatewayRoute}
		for name := range envNames(manifestText(t, manifest)) {
			if _, ok := routes[name]; !ok && strings.HasSuffix(name, "_MODEL_ENDPOINT") {
				t.Errorf("%s sets %s, a model group's endpoint that no route of the stand-in is named for", manifest, name)
			}
		}
		for setting, route := range routes {
			endpoint, err := url.Parse(values[setting])
			if err != nil || endpoint.Host != "stub-chat.__NAMESPACE__.svc:8444" || endpoint.Path+stubGatewayRoute != route {
				t.Errorf("%s sets %s to %q (%v), whose calls do not reach the stand-in's %s at stub-chat.__NAMESPACE__.svc:8444", manifest, setting, values[setting], err, route)
			}
		}
	}
	service, err := os.ReadFile(filepath.Join("cluster", "manifests", "stub-chat.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "\n      port: 8444\n      targetPort: 8444\n") {
		t.Errorf("stub-chat.yaml's Service serves no port 8444, the one DISPATCH_COMMAND_BAR_MODEL_ENDPOINT and DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT name:\n%s", service)
	}
}

var copyStandInSettings = []struct{ name, value, why string }{
	{"DISPATCH_LEGION_STATE_TOKEN_DIR", "/var/run/secrets/legion-state", "the run's throwaway bearer of each project the Legion sample names, a file of Secret stub-legion-tokens, which loadgen stub-legion holds too"},
	{"DISPATCH_LEGION_STATE_TOKEN_URLS", "__LEGION_STATE_TOKEN_URLS__", "each such project's bearer bound to the stand-in's URL alone, which cluster.sh renders from the sample's projects (and leaves out with no sample); a project's setting that names production's daemon then fails before any request"},
	{"GOOGLE_CLOUD_UNIVERSE_DOMAIN", "__NAMESPACE__.svc.cluster.local", "the universe the store's Cloud Storage client is of, so its endpoint https://storage.<universe>/ is the Service storage in front of loadgen stub-file-store"},
	{"GOOGLE_APPLICATION_CREDENTIALS", "/var/run/secrets/stub-file-store/account.json", "the run's throwaway service account of that universe, from Secret stub-file-store-account, with which the client signs its own token and calls no token endpoint"},
}

var manifestFlowValue = regexp.MustCompile(`(?m)^\s+- \{name: ([A-Z][A-Z0-9_]*), value: "([^"]*)"\}$`)

// TestTheCopysLegionDaemonsAndFileStoreAreTheStandIns: the copy's Dispatch and its migrate Job set
// each of copyStandInSettings to its value and mount what it names, and the stand-ins' Services
// serve the ports Dispatch dials: the file store's on 443, the port of an https endpoint that names
// none, and the Legion daemons' on the port the bearers are bound to.
func TestTheCopysLegionDaemonsAndFileStoreAreTheStandIns(t *testing.T) {
	t.Parallel()
	for _, manifest := range []string{"dispatch.yaml", "dispatch-migrate.yaml"} {
		values := manifestValues(t, manifest)
		body := manifestText(t, manifest)
		for _, m := range manifestFlowValue.FindAllStringSubmatch(body, -1) {
			values[m[1]] = m[2]
		}
		for _, setting := range copyStandInSettings {
			if values[setting.name] != setting.value {
				t.Errorf("%s sets %s to %q, want %q: %s", manifest, setting.name, values[setting.name], setting.value, setting.why)
			}
		}
		for _, mount := range []string{"mountPath: /var/run/secrets/legion-state", "secretName: stub-legion-tokens\n            optional: true",
			"mountPath: /var/run/secrets/stub-file-store", "secretName: stub-file-store-account", "mountPath: /var/run/stub-file-store", "name: stub-file-store-cert"} {
			if !strings.Contains(body, mount) {
				t.Errorf("%s holds no %q, which a setting of copyStandInSettings names", manifest, mount)
			}
		}
	}
	for manifest, port := range map[string]string{"stub-file-store.yaml": "\n      port: 443\n      targetPort: 8446\n", "stub-legion.yaml": "\n      port: 8782\n      targetPort: 8782\n"} {
		service, err := os.ReadFile(filepath.Join("cluster", "manifests", manifest))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(service), port) {
			t.Errorf("%s's Service does not serve %q:\n%s", manifest, port, service)
		}
	}
}

var manifestEnvName = regexp.MustCompile(`(?m)^\s+- \{?name: ([A-Z][A-Z0-9_]*)\b`)

func envNames(body string) map[string]bool {
	names := map[string]bool{}
	for _, m := range manifestEnvName.FindAllStringSubmatch(body, -1) {
		names[m[1]] = true
	}
	return names
}

const copyUpShape = "up"

var copyRunShapes = []struct{ name, change string }{
	{copyUpShape, "."},
	{"--database cloudsql", `.database = "cloudsql" | .cloudsql = {host: "10.20.0.5", port: "5432", login_secret: "dispatch-db-login", instance: "dispatch-copy"}`},
	{"--github-fake", `.github_fake = {latency: "sample", image: $image, client_id: "Iv1.0123456789abcdef", cancel_client_id: "Iv1.fedcba9876543210", repos: "cybermonklabs/legion,theorem-labs/agent-infra",
		merge_window: {repos: "cybermonklabs/legion,theorem-labs/agent-infra", bot_modes: "cybermonklabs/legion=print", bot_group_sizes: "cybermonklabs/legion=8"},
		merge_group_cancels: "cybermonklabs/legion/ci.yaml"}
		| .secrets.github_app_pem_b64 = $pem | .secrets.cancel_app_pem_b64 = $pem | .secrets.github_webhook_secret = $hex
		| .stub_merge_window = {answer_time: "fallback", latency: "1s", why: "a test"}`},
	{"replay-mix", `.stub_embed = {answer_time: "fallback", latency: "300ms", why: "a test"} | .secrets.stub_embed_key = $hex
		| .stub_embed_host = "models.example.test" | .stub_embed_deployment = "embed-v-4-0" | .stub_embed_ip = "10.96.0.79"`},
	{"--legion-sample", `.stub_legion_projects = [{project: "LGA"}]`},
	{"migrate step", `.migrate_step = true`},
	{"--outbox-lane-window", `.outbox_lane_window = 1`},
	{"access accounts", `.access_accounts = true | .settings_table = ["DISPATCH_ACCESS_ACCOUNTS"]`},
	{"version pass", `.settings_table = ["DISPATCH_VERSION_PASS"]`},
}

const copyTestNamespace = "loadtest"

const copyTestRun = "lt-20261220t000000-abcd"

func copyUpState(image, hex string) string {
	return fmt.Sprintf(`{"namespace": %[3]q, "run": %[5]q, "storage_class": "premium-rwo",
  "oidc_issuer": "http://oidc-issuer.%[3]s.svc:8080", "database": "incluster", "migrate_step": false, "session": null, "sign_in_issuer_ip": "10.96.0.77", "file_store_ip": "10.96.0.78",
  "log_run": "i0001-1",
  "images": {"dispatch": %[1]q, "loadgen": %[1]q, "listener": %[1]q, "postgres": %[1]q, "socat": %[1]q, "runner": %[1]q, "nats": %[1]q},
  "postgres": {"tier": "db-custom-16-61440", "cpu": "16", "memory": "60Gi", "volume": "100Gi",
    "settings": {"max_connections": "1000", "shared_buffers": "20480MB", "effective_cache_size": "45GB", "work_mem": "4MB",
      "maintenance_work_mem": "1GB", "max_wal_size": "4GB"}},
  "oidc_key": {"kid": %[4]q, "x": %[4]q, "y": %[4]q},
  "secrets": {"account_token": "header.claims.signature", "pg_password": %[2]q, "dispatch_token": %[2]q, "listener_token": %[2]q,
    "signing_key": %[2]q, "push_vapid_key": %[4]q, "stub_chat_token": %[2]q, "stub_broker_token": %[2]q, "sign_in_client_secret": %[2]q}}`,
		image, hex, copyTestNamespace, strings.Repeat("k", 43), copyTestRun)
}

type copyRendered map[string]struct {
	names  map[string]bool
	values map[string]string
}

var copyRenderedManifests = []string{"dispatch.yaml", "dispatch-migrate.yaml", "listener.yaml", "dispatch-listener.yaml"}

var copyRenders = sync.OnceValues(func() (map[string]copyRendered, error) {
	dir, err := os.MkdirTemp("", "copy-renders")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	image := "ghcr.io/cybermonklabs/legion/envoy@sha256:" + strings.Repeat("7", 64)
	hex := strings.Repeat("ab", 32)
	up := filepath.Join(dir, "up.json")
	if err := os.WriteFile(up, []byte(copyUpState(image, hex)), 0o600); err != nil {
		return nil, err
	}
	const render = `set -euo pipefail
source cluster/cluster.sh
NS=$1 STATE=$2
jq --arg image "$4" --arg hex "$5" --arg pem "$6" "$7" "$3" >"$STATE"
mapfile -t values < <(manifest_values)
for m in "${@:8}"; do
  printf '=== %s\n' "$m"
  render_manifest "$MANIFESTS/$m" "${values[@]}" MIGRATE_NAME=migrate-dispatch MIGRATE_DEADLINE=1800
done`
	out := map[string]copyRendered{}
	for i, shape := range copyRunShapes {
		args := append([]string{"-c", render, "render", copyTestNamespace, filepath.Join(dir, fmt.Sprintf("state-%d.json", i)), up,
			image, hex, strings.Repeat("A", 120), shape.change}, copyRenderedManifests...)
		text, err := exec.Command("bash", args...).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("render the copy's manifests in shape %s: %v: %s", shape.name, err, text)
		}
		out[shape.name] = copyRendered{}
		for _, part := range strings.Split(string(text), "=== ")[1:] {
			manifest, body, _ := strings.Cut(part, "\n")
			out[shape.name][manifest] = struct {
				names  map[string]bool
				values map[string]string
			}{envNames(body), envValues(body)}
		}
	}
	return out, nil
})

func copyShapesOf(t *testing.T, manifest, setting string) []string {
	t.Helper()
	renders, err := copyRenders()
	if err != nil {
		t.Fatal(err)
	}
	var shapes []string
	for _, shape := range copyRunShapes {
		if renders[shape.name][manifest].names[setting] {
			shapes = append(shapes, shape.name)
		}
	}
	return shapes
}

type copyConditional struct {
	shapes []string
	why    string
}

const (
	whenFake  = "the copy's GitHub is the fake, which runs only under --github-fake: with its throwaway App and production's merge window for production's repositories the fake serves, read once it serves them (cluster.sh github_fake_start); without it the copy has no GitHub App and calls no GitHub"
	whenEmbed = "every replay-mix starts the stub embedder from its own start and rolls Dispatch to it (cluster.sh stub_embed_start), so the window and the pre-window phase embed in production's form; up, seed and copy run with no embedder, so meaning search there reads keywords alone"
)

var copyConditionalSettings = map[string]copyConditional{
	"DATABASE_URL": {[]string{copyUpShape, "--github-fake", "replay-mix", "--legion-sample", "migrate step", "--outbox-lane-window", "access accounts", "version pass"},
		"the copy's Postgres pod's URL, from the run's Secret; under --database cloudsql the container's command composes it from DSN_HOST, DSN_PORT, DSN_USER and DSN_PASSWORD before envoy-dispatch starts, so no env line names it"},
	"DISPATCH_MIGRATE_STEP": {[]string{"migrate step"},
		"only a build whose image carries envoy-dispatch migrate (cluster.sh migrate_probe_result, state.json migrate_step) runs the migrate Job first and its servers with the step on, as production's pod with the migrate step; an older build migrates at boot and gets no line"},
	"DISPATCH_OUTBOX_LANE_WINDOW": {[]string{"--outbox-lane-window"},
		"only a run given up --outbox-lane-window N (state.json outbox_lane_window) gets the line, at N, on every Dispatch Deployment and its migrate Job; without the flag the line is left out and the server's default, 200, applies, as in production, which sets none"},
	"DISPATCH_ACCESS_ACCOUNTS": {[]string{"access accounts"},
		"only a run whose mix holds the membership route or an access/person route (cluster.sh up --mix or replay-mix, state.json access_accounts) gets the line, and only on a build whose envoy-dispatch settings lists it (state.json settings_table): the server answers those routes to a service account the setting names alone"},
	"DISPATCH_VERSION_PASS": {[]string{"version pass"},
		"only a build whose envoy-dispatch settings lists it (cluster.sh migrate_probe_result, state.json settings_table) gets the line, since a build refuses a DISPATCH_* setting it does not define; each run of such a build gets it, whatever its mix"},
	"DISPATCH_APP_CLIENT_ID":           {[]string{"--github-fake"}, whenFake},
	"DISPATCH_APP_ID":                  {[]string{"--github-fake"}, whenFake},
	"DISPATCH_APP_PEM_B64":             {[]string{"--github-fake"}, whenFake},
	"DISPATCH_VERDICT_APP_ID":          {[]string{"--github-fake"}, whenFake},
	"DISPATCH_GITHUB_API_BASE":         {[]string{"--github-fake"}, whenFake},
	"DISPATCH_MERGE_WINDOW_REPOS":      {[]string{"--github-fake"}, whenFake},
	"DISPATCH_MERGE_WINDOW_WORKER_URL": {[]string{"--github-fake"}, whenFake},
	"DISPATCH_MERGE_BOT_MODES":         {[]string{"--github-fake"}, whenFake},
	"DISPATCH_MERGE_BOT_GROUP_SIZES":   {[]string{"--github-fake"}, whenFake},
	"DISPATCH_MERGE_GROUP_CANCELS":     {[]string{"--github-fake"}, whenFake},
	"DISPATCH_CANCEL_APP_CLIENT_ID":    {[]string{"--github-fake"}, whenFake},
	"DISPATCH_CANCEL_APP_ID":           {[]string{"--github-fake"}, whenFake},
	"DISPATCH_CANCEL_APP_PEM_B64":      {[]string{"--github-fake"}, whenFake},
	"DISPATCH_LEGION_STATE_TOKEN_URLS": {[]string{"--legion-sample"},
		"only a run given --legion-sample has Legion bearers to bind, one for each project of the sample (cluster.sh leaves the line out with no sample); replay-mix refuses a run without one"},
	"DISPATCH_EMBEDDER":                      {[]string{"replay-mix"}, whenEmbed},
	"DISPATCH_AZURE_EMBED_ENDPOINT":          {[]string{"replay-mix"}, whenEmbed},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":        {[]string{"replay-mix"}, whenEmbed},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": {[]string{"replay-mix"}, whenEmbed},
	"DISPATCH_AZURE_EMBED_KEY":               {[]string{"replay-mix"}, whenEmbed},
	"ENVOY_WEBHOOKS":                         {[]string{"--github-fake"}, whenFake},
	"ENVOY_GITHUB_WEBHOOK_SECRET":            {[]string{"--github-fake"}, whenFake},
	"ENVOY_REVIEWER_APP_ID":                  {[]string{"--github-fake"}, whenFake},
	"ENVOY_VERDICT_APP_ID":                   {[]string{"--github-fake"}, whenFake},
	"ENVOY_MERGE_WINDOW_APP_ID":              {[]string{"--github-fake"}, whenFake},
	"ENVOY_MERGE_BOT_APP_ID":                 {[]string{"--github-fake"}, whenFake},
	"ENVOY_GITHUB_BODIES":                    {[]string{"--github-fake"}, whenFake},
	"ENVOY_CI_VERIFY":                        {[]string{"--github-fake"}, whenFake},
	"ENVOY_CI_LANE":                          {[]string{"--github-fake"}, whenFake},
}

func copyClassifiedValue(value string) string {
	return strings.NewReplacer("__NAMESPACE__", copyTestNamespace, "__RUN_ID__", copyTestRun).Replace(value)
}

func checkCopyRenders(t *testing.T, manifests []string, want map[string]struct{ copy, why string }) map[string]bool {
	t.Helper()
	renders, err := copyRenders()
	if err != nil {
		t.Fatal(err)
	}
	conditional := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		row := want[name]
		for _, manifest := range manifests {
			shapes := copyShapesOf(t, manifest, name)
			if row.copy == "" {
				if len(shapes) > 0 {
					t.Errorf("%s sets %s in run shapes %v, want it unset: %s", manifest, name, shapes, row.why)
				}
				continue
			}
			if len(shapes) == 0 {
				t.Errorf("no run shape of the copy renders %s in %s, want %q: %s", name, manifest, row.copy, row.why)
				continue
			}
			for _, shape := range shapes {
				if got := renders[shape][manifest].values[name]; got != copyClassifiedValue(row.copy) {
					t.Errorf("%s in run shape %s sets %s to %q, want %q: %s", manifest, shape, name, got, copyClassifiedValue(row.copy), row.why)
				}
			}
			if len(shapes) < len(copyRunShapes) {
				conditional[name] = true
				switch entry, ok := copyConditionalSettings[name]; {
				case !ok:
					t.Errorf("%s renders %s only in run shapes %v: name it in copyConditionalSettings with those shapes and why", manifest, name, shapes)
				case !slices.Equal(entry.shapes, shapes):
					t.Errorf("%s renders %s in run shapes %v, and copyConditionalSettings names %v", manifest, name, shapes, entry.shapes)
				}
			}
		}
	}
	return conditional
}

// TestTheCopysDispatchSetsEachSettingProductionRenders: each setting production's Dispatch can be
// rendered with (infra/gcp's app container, read from its code) is one some run shape of the copy's
// dispatch.yaml and its migrate Job renders (copyRenders, as cluster.sh renders them), at the value
// copyProductionSettings classifies, one the run's layout gives by a line of dispatch.yaml that is
// left out where it gives none (copyLayoutSettings; cluster.test.sh holds a split's lines and that
// the migrate Job takes none), or one copySettingExceptions names with its reason, so a
// setting production adds fails here by name; a setting a run sets only under a condition is in
// copyConditionalSettings, which names no other; and an exception names only a setting production
// renders and no run of the copy sets.
func TestTheCopysDispatchSetsEachSettingProductionRenders(t *testing.T) {
	t.Parallel()
	production := productionDispatchSettings(t)
	if len(production) < 40 {
		t.Fatalf("read %d settings of production's Dispatch, fewer than its app container renders: %v", len(production), slices.Sorted(maps.Keys(production)))
	}
	renders, err := copyRenders()
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range copyRunShapes {
		copied, migrate := renders[shape.name]["dispatch.yaml"].names, renders[shape.name]["dispatch-migrate.yaml"].names
		if !maps.Equal(copied, migrate) {
			t.Errorf("in run shape %s, dispatch-migrate.yaml names the settings %v, dispatch.yaml %v", shape.name, slices.Sorted(maps.Keys(migrate)), slices.Sorted(maps.Keys(copied)))
		}
	}
	template := manifestText(t, "dispatch.yaml")
	want := map[string]struct{ copy, why string }{}
	for _, name := range slices.Sorted(maps.Keys(production)) {
		_, excepted := copySettingExceptions[name]
		if _, ok := copyLayoutSettings[name]; ok {
			if line := fmt.Sprintf(`- {name: %s, value: "__%s__"}`, name, name); excepted || !strings.Contains(template, line) {
				t.Errorf("copyLayoutSettings names %s, which the layout of a run sets by dispatch.yaml's line %s: that line is there %v, copySettingExceptions names it too %v", name, line, strings.Contains(template, line), excepted)
			}
			continue
		}
		row, classified := copyProductionSettings[name]
		set := len(copyShapesOf(t, "dispatch.yaml", name)) > 0
		switch {
		case set && excepted:
			t.Errorf("a run of the copy sets %s, which copySettingExceptions still names", name)
		case !set && !excepted:
			t.Errorf("production's Dispatch renders %s (infra/gcp), and no run of the copy sets it nor copySettingExceptions names it with its reason", name)
		case set && !classified:
			t.Errorf("a run of the copy sets %s, which production's Dispatch renders: name production's value, where it is read and the copy's in copyProductionSettings", name)
		case set:
			want[name] = struct{ copy, why string }{row.copy, row.why}
		}
	}
	for name, row := range copyProductionSettings {
		if row.production == "" || row.source == "" || row.copy == "" || row.why == "" {
			t.Errorf("copyProductionSettings[%s] needs production's value, its source, the copy's value and why", name)
		}
		if _, ok := want[name]; !ok {
			t.Errorf("copyProductionSettings names %s, which production's Dispatch does not render or no run of the copy sets", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(copyLayoutSettings)) {
		if !production[name] {
			t.Errorf("copyLayoutSettings names %s, which production's Dispatch does not render", name)
		}
	}
	conditional := checkCopyRenders(t, []string{"dispatch.yaml", "dispatch-migrate.yaml"}, want)
	for _, name := range slices.Sorted(maps.Keys(copySettingExceptions)) {
		if !production[name] {
			t.Errorf("copySettingExceptions names %s, which production's Dispatch does not render", name)
		}
	}
	t.Logf("production renders %d settings: the copy sets %d, %d of them under a condition, and %d by a run's layout; %d excepted", len(production), len(want), len(conditional), len(copyLayoutSettings), len(copySettingExceptions))
}

// TestEachConditionalSettingIsOneARunSetsUnderItsCondition: copyConditionalSettings names only
// settings that some run shape of the copy's Dispatch, migrate Job or listeners renders and another
// does not, at exactly the shapes it names, each with why.
func TestEachConditionalSettingIsOneARunSetsUnderItsCondition(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(copyConditionalSettings)) {
		entry := copyConditionalSettings[name]
		if entry.why == "" {
			t.Errorf("copyConditionalSettings[%s] gives no reason", name)
		}
		found := false
		for _, manifest := range copyRenderedManifests {
			shapes := copyShapesOf(t, manifest, name)
			if len(shapes) == 0 {
				continue
			}
			found = true
			if !slices.Equal(shapes, entry.shapes) || len(shapes) == len(copyRunShapes) {
				t.Errorf("%s renders %s in run shapes %v, and copyConditionalSettings names %v", manifest, name, shapes, entry.shapes)
			}
		}
		if !found {
			t.Errorf("copyConditionalSettings names %s, which no run shape renders", name)
		}
	}
}

// TestEveryServerSettingIsClassifiedForTheCopy: each setting the server reads (serverSettings) is
// in exactly one class: (a) production's infra/gcp render sets it (productionDispatchSettings,
// which TestTheCopysDispatchSetsEachSettingProductionRenders holds the copy to); (b) another of
// production's renderers sets it (copyOtherRenderedSettings); (c) production sets it nowhere
// (copyUnrenderedSettings). So a setting the server adds fails here by name until it is classified,
// whoever renders it; and each table names only settings the server reads.
func TestEveryServerSettingIsClassifiedForTheCopy(t *testing.T) {
	t.Parallel()
	server, production := serverSettings(t), productionDispatchSettings(t)
	sizes := map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(server)) {
		var classes []string
		if production[name] {
			classes = append(classes, "(a) production's infra/gcp render sets it")
		}
		if _, ok := copyOtherRenderedSettings[name]; ok {
			classes = append(classes, "(b) copyOtherRenderedSettings names it")
		}
		if _, ok := copyUnrenderedSettings[name]; ok {
			classes = append(classes, "(c) copyUnrenderedSettings names it")
		}
		switch len(classes) {
		case 0:
			t.Errorf("the server reads %s (cmd/dispatch's settings table), which is in no class: production's infra/gcp render does not set it, so name it in copyOtherRenderedSettings with production's value and where that is read, or in copyUnrenderedSettings", name)
		case 1:
			sizes[classes[0][:3]]++
		default:
			t.Errorf("%s is in %d classes, where each setting is in one: %s", name, len(classes), strings.Join(classes, "; "))
		}
	}
	t.Logf("the server reads %d settings: (a) %d, (b) %d, (c) %d", len(server), sizes["(a)"], sizes["(b)"], sizes["(c)"])
	for _, table := range []struct {
		name  string
		names []string
	}{
		{"copyOtherRenderedSettings", slices.Sorted(maps.Keys(copyOtherRenderedSettings))},
		{"copyUnrenderedSettings", slices.Sorted(maps.Keys(copyUnrenderedSettings))},
	} {
		for _, name := range table.names {
			if !server[name] {
				t.Errorf("%s names %s, which the server does not read", table.name, name)
			}
		}
	}
}

// TestTheCopySetsTheSettingsOutsideProductionsInfraGCPRenderAsClassified: each run shape of the
// copy's Dispatch and its migrate Job (copyRenders) sets each setting of copyOtherRenderedSettings
// and copyUnrenderedSettings to the value its row gives, some run shape sets each whose row gives a
// value, none sets one whose row gives "", and one set only under a condition is in
// copyConditionalSettings at the shapes that set it.
func TestTheCopySetsTheSettingsOutsideProductionsInfraGCPRenderAsClassified(t *testing.T) {
	t.Parallel()
	want := map[string]struct{ copy, why string }{}
	for name, row := range copyOtherRenderedSettings {
		if row.production == "" || row.source == "" || row.why == "" {
			t.Errorf("copyOtherRenderedSettings[%s] needs production's value, its source and the reason for the copy's value", name)
		}
		want[name] = struct{ copy, why string }{row.copy, row.why}
	}
	for name, row := range copyUnrenderedSettings {
		if row.why == "" {
			t.Errorf("copyUnrenderedSettings[%s] needs a reason for the copy's value", name)
		}
		want[name] = struct{ copy, why string }{row.copy, row.why}
	}
	checkCopyRenders(t, []string{"dispatch.yaml", "dispatch-migrate.yaml"}, want)
}

type otherRendered struct{ production, source, copy, why string }

const agentInfraCommit = "d20bd5f8"

const agentInfra = "theorem-labs/agent-infra@" + agentInfraCommit + " "

const agentInfraNow = "theorem-labs/agent-infra@3cffb692 "

const agentInfraPodView = "theorem-labs/agent-infra@f7fc0ce9 "

const podViewSource = agentInfraPodView + "dispatch/Pulumi.prod.yaml:308 (podView), dispatch/stacktransforms.go:49-51, dispatch/podview.go:14-61, dispatch/podview_test.go:13-19"

const infraGCP = "packages/envoy/infra/gcp/dispatch_kube.go:"

const (
	whyProductions = "production's"
	whyRunsOwn     = "the run's own, random, from the run's Secret"
	whyRUM         = "Datadog browser RUM: unset, the page loads no RUM, and the server answers the replay's POST /api/v2/rum/forward 503 RUM_DISABLED after its sign-in, so no measurement of a load test leaves the copy (internal/dispatch/routes/rum.go)"
	whyPodView     = "the pod view reads production's session pods: their Kubernetes series in production's Google Cloud project and their spend and model calls in production's BigQuery tables, which no copy may reach; unset, the pod routes answer an empty page (cmd/dispatch/settings_pod_view.go)"
)

var copyProductionSettings = map[string]otherRendered{
	"HOME":                 {"/home/envoy", infraGCP + "890", "/home/envoy", whyProductions},
	"DATABASE_URL":         {"the Cloud SQL proxy's address, from production's Secret", infraGCP + "890", "secretKeyRef dispatch-credentials/DATABASE_URL", "the copy's own database, on its Postgres pod (copyConditionalSettings says why not under --database cloudsql)"},
	"DISPATCH_AGENT_TOKEN": {"a token from production's Secret", infraGCP + "897-899, packages/envoy/infra/gcp/dispatch.go:3102 (sharedAgentToken, which production's stack leaves unset: on)", "secretKeyRef dispatch-credentials/DISPATCH_AGENT_TOKEN", whyRunsOwn},
	"DISPATCH_SIGNING_KEY": {"a key from production's Secret", infraGCP + "894", "secretKeyRef dispatch-credentials/DISPATCH_SIGNING_KEY", whyRunsOwn},
	"DISPATCH_PUSH_VAPID_KEY": {"production's Web Push key, 32 random bytes as unpadded base64url, from production's Secret", infraGCP + "518-546,932",
		"secretKeyRef dispatch-credentials/DISPATCH_PUSH_VAPID_KEY", "the run's own, 32 random bytes as unpadded base64url, which up makes beside the run's other throwaway credentials (cluster.sh up_run): " +
			"the key signs a Web Push send, so no copy holds production's, and a restored dump's push endpoints are masked (restore.go restoreTableMaskedColumns), so no push of the copy's reaches a browser"},
	"DISPATCH_SIGNIN_CLIENT_SECRET": {"production's sign-in client secret, from production's Secret", infraGCP + "941 (signInClientSecret)",
		"secretKeyRef dispatch-credentials/SIGN_IN_CLIENT_SECRET", "the run's throwaway client secret, which loadgen stub-identity checks (cluster_signin_test.go)"},
	"DISPATCH_SIGNIN_ISSUER": {"https://accounts.google.com", infraGCP + "936", "https://accounts.google.com",
		"production's, whose host the copy's Dispatch pods alone resolve to loadgen stub-identity (cluster_signin_test.go)"},
	"DISPATCH_SIGNIN_CLIENT_ID": {"production's sign-in client (value at source)", infraGCP + "942 (signInClientId)", "dispatch-copy",
		"the run's throwaway client, which loadgen stub-identity signs the run's people in for"},
	"DISPATCH_SIGNIN_DOMAIN": {"production's Workspace domain (value at source)", infraGCP + "942 (signInDomain)", "example.com",
		"the domain loadgen stub-identity signs the run's people in for"},
	"DISPATCH_OIDC_ISSUER": {"the issuer of one production cluster, by name (value at source)", agentInfraNow + "dispatch/Pulumi.prod.yaml:31 (oidcIssuer); " + infraGCP + "1023-1036", "http://oidc-issuer.__NAMESPACE__.svc:8080",
		"the copy's issuer signs the replay service caller's projected token, which Dispatch verifies through its normal bearer path rather than an identity-header bypass"},
	"DISPATCH_OIDC_AUDIENCE": {"dispatch-session-move", agentInfraNow + "dispatch/Pulumi.prod.yaml:32 (oidcAudience); " + infraGCP + "1035-1036", "envoy-listener-loadtest",
		"the audience of the copy's replay service token, minted for system:serviceaccount:__NAMESPACE__:loadgen-replay; production's audience is that of the session watch and of the reader of membership answers, which call no copy"},
	"DISPATCH_LEGION_STATE_TOKEN_DIR": {"/var/run/secrets/legion-state-tokens", infraGCP + "349,1138 (legionStateTokens)", "/var/run/secrets/legion-state",
		"the run's throwaway bearer of each project the Legion sample names, a file of Secret stub-legion-tokens (copyStandInSettings); with no sample the directory holds none and no binding names it"},
	"DISPATCH_LEGION_STATE_TOKEN_URLS": {"each project's key bound to its Legion daemon's state URL (value at source)", infraGCP + "1139 (legionStateTokens)",
		"LGA=http://stub-legion.__NAMESPACE__.svc:8782", "each project of the run's --legion-sample bound to loadgen stub-legion's Service alone (copyStandInSettings)"},
	"DISPATCH_MERGE_GROUP_CANCELS": {"cybermonklabs/legion/ci.yaml", agentInfra + "dispatch/Pulumi.prod.yaml:392-393 (mergeGroupCancels); " + infraGCP + "1059-1062",
		"cybermonklabs/legion/ci.yaml", "production's entries whose repository the GitHub fake serves (standins.sh MERGE_GROUP_CANCELS_PRODUCTION), here all"},
	"DISPATCH_CANCEL_APP_CLIENT_ID": {"production's cancel App's client id (value at source)", infraGCP + "1071 (mergeGroupCancel's app client id)",
		"secretKeyRef dispatch-credentials/DISPATCH_CANCEL_APP_CLIENT_ID", "the run's throwaway cancel App, which the GitHub fake serves and counts apart"},
	"DISPATCH_CANCEL_APP_ID": {"production's cancelAppId, 5341240", agentInfra + "dispatch/Pulumi.prod.yaml:394 (cancelAppId); " + infraGCP + "1065",
		"5341240", "production's cancelAppId, as manifests/dispatch.yaml names it, under which the fake counts the cancel's calls apart"},
	"DISPATCH_CANCEL_APP_PEM_B64": {"production's cancel App key, from a synced Secret", infraGCP + "1065-1066",
		"secretKeyRef dispatch-credentials/DISPATCH_CANCEL_APP_PEM_B64", "the run's throwaway cancel App key, which the GitHub fake checks no signature of"},
	"DISPATCH_SERVER_URL":     {"production's origin (value at source)", infraGCP + "949", "http://dispatch.__NAMESPACE__.svc:8766", "the copy's Service, the one origin its callers reach"},
	"DISPATCH_LISTEN_HOST":    {"0.0.0.0", infraGCP + "974", "0.0.0.0", whyProductions},
	"NATS_URLS":               {"production's hub in the cluster (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:152; " + infraGCP + "975", "nats://nats.__NAMESPACE__.svc:4222", "the copy's own NATS"},
	"ENVOY_ALLOW_REMOTE_NATS": {"1", infraGCP + "975", "1", whyProductions},
	"DISPATCH_MIGRATE_STEP": {"on where the stack's migrateStep input is set", infraGCP + "994-996", "on",
		"production's, for a build whose image carries envoy-dispatch migrate (copyConditionalSettings says when)"},
	"ENVOY_MACHINE_ID": {"production's host name, the machine id of its NATS grant (value at source)", agentInfraNow + "dispatch/Pulumi.prod.yaml:133 (ownReplyInbox); " + infraGCP + "794-796", "__RUN_ID__",
		"the run's id, one value for every Dispatch pod and migrate Job of the run, as production's one host name for its whole Deployment, so that the outbox sends its events in fast batches: with none it sends one at a time (cmd/dispatch/startup_message_bus.go's outboxReplies); the copy's NATS runs without auth, so the id keys no grant and names only the inbox"},
	"ENVOY_NATS_REPLICAS": {"3", agentInfra + "dispatch/Pulumi.prod.yaml:138-151, dispatch/main.go:1271; " + infraGCP + "981-983", "3",
		"production's, on the copy's three-pod hub"},
	"ENVOY_URL":                {"production's listener (URL at source)", infraGCP + "1001", "http://dispatch-listener.__NAMESPACE__.svc:9020", "the copy's own dispatch-listener, a second listener that serves Dispatch alone, as production's does"},
	"ENVOY_ACCOUNT_TOKEN_FILE": {"/var/run/secrets/envoy-listener/token", infraGCP + "1007, packages/envoy/infra/gcp/dispatch_listener.go:85-86", "/var/run/secrets/envoy-listener/token", "production's path, holding the token cluster.sh up minted for the copy's own issuer"},
	"ENVOY_TOKEN":              {"the listener's token, from production's Secret", infraGCP + "1001", "secretKeyRef listener-credentials/ENVOY_API_TOKEN", "the run's own listener token"},
	"DISPATCH_AGENT_SECRETS_URL": {"production's secrets broker (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:35, dispatch/main.go:3641; " + infraGCP + "1008-1014",
		"http://stub-broker.__NAMESPACE__.svc:8781", "loadgen stub-broker, which cluster.sh up starts on every run, since production's Dispatch called its broker on the named day (broker-calls-2026-11-30.json, TestTheBrokerStandInStandsForTheDaysBrokerCalls)"},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {"/var/run/secrets/dispatch/agent-secrets-account-token", infraGCP + "1014",
		"/var/run/secrets/stub-broker/token", "the run's throwaway token, from the run's Secret, which the stand-in checks: production's is a token the cluster projects for the broker's audience, which no issuer of the copy mints"},
	"DISPATCH_APP_CLIENT_ID":  {"production's App (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:389; " + infraGCP + "1041-1044", "secretKeyRef dispatch-credentials/DISPATCH_APP_CLIENT_ID", "the run's throwaway App, which the GitHub fake serves"},
	"DISPATCH_APP_ID":         {"5341305", agentInfra + "dispatch/Pulumi.prod.yaml:388; " + infraGCP + "1044", "5341305", "production's, which the copy's listener names too"},
	"DISPATCH_APP_PEM_B64":    {"production's App key, from a synced Secret", infraGCP + "1044", "secretKeyRef dispatch-credentials/DISPATCH_APP_PEM_B64", "the run's throwaway App key, which the GitHub fake checks no signature of"},
	"DISPATCH_VERDICT_APP_ID": {"5341240", agentInfra + "dispatch/Pulumi.prod.yaml:566; " + infraGCP + "1047-1049", "5341240", whyProductions},
	"DISPATCH_MERGE_WINDOW_WORKER_URL": {"production's merge-window worker's Service (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:200; " + infraGCP + "895-897",
		"http://stub-merge-window.__NAMESPACE__.svc:8780", "loadgen stub-merge-window, which answers each question clean: production's worker fetches the repositories' commits from GitHub, which the copy cannot reach"},
	"DISPATCH_MERGE_WINDOW_REPOS": {"cybermonklabs/legion,theorem-labs/agent-infra", agentInfra + "dispatch/Pulumi.prod.yaml:201-203; " + infraGCP + "898-900",
		"cybermonklabs/legion,theorem-labs/agent-infra", "production's repositories that the fake serves (standins.sh MERGE_WINDOW_REPOS_PRODUCTION), here both"},
	"DISPATCH_MERGE_BOT_MODES": {"cybermonklabs/legion=stage", agentInfraNow + "dispatch/Pulumi.prod.yaml:172-173; " + infraGCP + "904-906", "cybermonklabs/legion=print",
		"a stated difference: stage builds commits and pushes them through production's secrets broker, which no copy may reach (DISPATCH_BROKER_URL); print makes the bot's reads and records of each judgement and leaves out the staging step's"},
	"DISPATCH_MERGE_BOT_GROUP_SIZES": {"cybermonklabs/legion=8", agentInfra + "dispatch/Pulumi.prod.yaml:220-221; " + infraGCP + "907-909", "cybermonklabs/legion=8", whyProductions},
	"DISPATCH_EMBEDDER":              {"azure", agentInfra + "dispatch/Pulumi.prod.yaml:437; " + infraGCP + "1068-1071", "azure", "production's form, against the stub embedder"},
	"DISPATCH_AZURE_EMBED_ENDPOINT": {"production's Azure AI Foundry endpoint (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:437; " + infraGCP + "1072",
		"https://models.example.test", "the host that made the copy's vectors, which the pod alone resolves to loadgen stub-embed in the runner pod: a server of another host deletes those vectors"},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT": {"production's deployment, embed-v-4-0 where its stack names none", infraGCP + "784-786, packages/envoy/cmd/dispatch/settings_embedder.go",
		"embed-v-4-0", "the deployment that made the copy's vectors, the other half of their identity"},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": {"1000000", agentInfra + "dispatch/Pulumi.prod.yaml:441; " + infraGCP + "1073", "1000000", "production's quota, so the pacer is no kinder than production's"},
	"DISPATCH_PPROF_PORT":                    {"6060", agentInfra + "dispatch/Pulumi.prod.yaml:381; " + infraGCP + "1119-1122", "6060", whyProductions},
	"NATS_SERVICE_TOKEN_FILE": {"/var/run/secrets/envoy/nats-token", liveDispatch, "/var/run/secrets/envoy-listener/token",
		"the token cluster.sh up minted for the copy's own issuer: the copy's NATS asks for no login, and with a token file each Dispatch pod renews its login as production's do (natscred.ServiceLoginRenewBefore)"},
}

var copyLayoutSettings = map[string]otherRendered{
	"DISPATCH_ROLES": {"api,rooms on the Deployment of the web servers and worker on that of the workers", agentInfraNow + "dispatch/roles.go:18-45 (serverRoles); " + infraGCP + "278",
		"api,rooms on dispatch and worker on dispatch-worker under up's --layout split, and none under --layout all", "production's split, which each measured run takes (cloudsql-shapes.md's fleet); --layout all runs every role in each server"},
	"DISPATCH_POOL_SIZE_SHARED":        layoutPool,
	"DISPATCH_POOL_SIZE_ROOMS":         layoutPool,
	"DISPATCH_POOL_SIZE_ROOM_APPENDS":  layoutPool,
	"DISPATCH_POOL_SIZE_COMPACTION":    layoutPool,
	"DISPATCH_POOL_SIZE_EVENT_HORIZON": layoutPool,
	"DISPATCH_POOL_SIZE_OUTBOX":        layoutPool,
	"DISPATCH_POOL_SIZE_TEXT_TREES":    layoutPool,
	"DISPATCH_POOL_SIZE_LEASES":        layoutPool,
}

var layoutPool = otherRendered{"none: its role entries give no poolSizes, so each pool has the server's default size for the entry's roles", agentInfraNow + "dispatch/roles.go:23-45 (serverRoles); packages/envoy/infra/gcp/dispatch_roles.go's dispatchPoolTable",
	"what up's --api-pools and --worker-pools give (cluster.sh POOL_SETTINGS), and none without them", "the measured runs' fleet gives none, so their pools have production's sizes"}

var copyOtherRenderedSettings = map[string]otherRendered{
	"DISPATCH_VERSION_PASS": {"none on 2027-01-02, so the server's default, on; off before, by its stack's versionPass", liveDispatch + "; " + agentInfraNow + "dispatch/Pulumi.prod.yaml:378, dispatch/stacktransforms.go:36-37 (versionPass)", "off",
		"a stated difference since production took the line out: the copy runs no version pass, which production's worker runs; a build that lists the setting gets it on every Dispatch process (copyConditionalSettings)"},
	"DISPATCH_BROKER_SERVICE_ACCOUNT": {"the account of the secrets broker's writer (value at source)", agentInfraNow + "dispatch/component.go:55-59, dispatch/Pulumi.prod.yaml:181-182, shared/dispatchwriter/dispatchwriter.go:5",
		"", "the server reads it only where DISPATCH_BROKER_URL is set (cmd/dispatch/settings_broker.go), which the copy does not set (copySettingExceptions), so its server knows no secrets broker"},
	"DISPATCH_FILE_STORE_BUCKET": {"an external Google Cloud Storage bucket (URI at source)", agentInfra + "dispatch/Pulumi.prod.yaml:493, dispatch/main.go:853-856,2030-2032,2301-2323",
		"gs://dispatch-copy-files", "the bucket of loadgen stub-file-store, which the copy's own Cloud Storage client reaches (copyStandInSettings): each upload's bytes go to it, and each version whose row holds no bytes, given generated bytes of its recorded size by loadgen file-store-rewrite, is read from it, every call after the stated fallback, since production's record of the bucket holds no answer time"},
	"DISPATCH_LARGE_FILE_STORAGE": {"a sentence naming production's store for a file over 25 MiB (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:495-503, dispatch/main.go:857-861,2033-2035,2325-2354",
		"", "it changes only the words of the 413 that refuses an upload over 25 MiB, which then tells the caller to split the file; production's value names a private store, which stays out of this public repository"},
	"DISPATCH_SEARCH_FILL": {"on", agentInfra + "dispatch/Pulumi.prod.yaml:580, dispatch/main.go:2047-2049,2733-2746",
		"", "unset is on, the server's default, so the copy runs the keyword fill as production does"},
	"DISPATCH_PROOF_ORIGINS": {"production's tailnet origin, in-cluster Service origin and central gateway origin (values at source)",
		agentInfra + "dispatch/Pulumi.prod.yaml:6,8,22, dispatch/main.go:362-373,430-437,2119-2123,2671-2700, shared/dispatch/dispatch.go:7,84-89",
		"", "the origins of production's tailnet and of its in-cluster callers, Legion's daemons, which call no copy; the load generator calls the copy at DISPATCH_SERVER_URL's origin, which needs no entry"},
	"DISPATCH_RUM_APPLICATION_ID": {"an optional reference to the production RUM application-id Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:220-223,2131-2135,2614-2636",
		"", whyRUM},
	"DISPATCH_RUM_CLIENT_TOKEN": {"an optional reference to the production RUM client-token Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:220-223,2131-2135,2614-2636",
		"", whyRUM},
	"DISPATCH_RUM_SITE": {"us3.datadoghq.com", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2131-2135,2614-2636",
		"", whyRUM},
	"DISPATCH_RUM_ENV": {"prod", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2131-2135,2614-2636",
		"", whyRUM},
	"DISPATCH_POD_VIEW_PROJECT":          {"production's agent-infra Google Cloud project (value at source)", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_LOCATIONS":        {"the three cluster/namespace pairs production's session pods run in (value at source)", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_EVICTIONS":        {"logging_googleapis_com:user_session_pod_evictions,logging_googleapis_com:user_session_pod_api_evictions,logging_googleapis_com:user_agent_pod_evictions", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_OOM_KILLS":        {"logging_googleapis_com:user_node_container_oom_kills", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_DISK_VOLUME":      {"work", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_GUEST_DISK_USED":  {"the log-based metric of a session pod's used disk (name at source)", agentInfraNow + "dispatch/podview.go:21,61", "", whyPodView},
	"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": {"the log-based metric of a session pod's disk size (name at source)", agentInfraNow + "dispatch/podview.go:22,62", "", whyPodView},
	"DISPATCH_POD_VIEW_SPEND_TABLE":      {"production's BigQuery view of model spend (value at source)", podViewSource, "", whyPodView},
	"DISPATCH_POD_VIEW_CALLS_TABLE":      {"production's BigQuery table of the model gateway's calls (value at source)", podViewSource, "", whyPodView},
	"DISPATCH_COMMAND_BAR_MODEL_KIND": {"anthropic", commandBarSource + "360",
		"anthropic", whyCommandBar},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT": {"the in-cluster model gateway's HTTP endpoint (URL at source)", commandBarSource + "361",
		"https://stub-chat.__NAMESPACE__.svc:8444/command-bar", whyCommandBar},
	"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT": {"claude-opus-5-5", commandBarSource + "362", "claude-opus-5-5", whyCommandBar},
	"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": {"the model gateway's mounted API-key file (path at source)", commandBarSource + "363",
		"/var/run/secrets/stub-chat/token", whyCommandBar},
	"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": {"200000", commandBarSource + "364", "200000", whyCommandBar},
	"DISPATCH_DECISION_MODEL":                      {"jev-latest", decisionModelSource + "339", "", whyDecisionModel},
	"DISPATCH_DECISION_MODEL_ENDPOINT":             {"the model's own HTTP endpoint (URL at source)", decisionModelSource + "345", "", whyDecisionModel},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE":           {"the model's mounted key file (path at source)", decisionModelSource + "339, dispatch/decisionmodel.go:20", "", whyDecisionModel},
	"DISPATCH_ACCESS_ACCOUNTS": {"one service account (identity at source)", agentInfraNow + "dispatch/Pulumi.prod.yaml:38, dispatch/accessaccounts.go:57", "system:serviceaccount:__NAMESPACE__:loadgen-replay",
		"a stated difference: production names the one service account that its membership and access/person routes admit, and the copy names the replay's own, the caller of those routes in the mix (copyConditionalSettings says when the copy sets it)"},
	"DISPATCH_EXCLUSION_ROSTER_READERS": {"service accounts (identities at source)", agentInfraNow + "dispatch/privateprojects.go:50", "", whyAdmitsNoCaller},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND": {"anthropic", agentInfra + "dispatch/Pulumi.prod.yaml:543, dispatch/main.go:2066-2068,2440-2500",
		"anthropic", "production's: Anthropic Messages, which the model gateway and the stand-in serve"},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT": {"the in-cluster model gateway's HTTP endpoint (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:544, dispatch/main.go:2066-2068,2440-2500",
		"https://stub-chat.__NAMESPACE__.svc:8444", "the stand-in's Service, whose /v1/messages stands in for the model gateway's, over https on the certificate SSL_CERT_DIR trusts"},
	"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT": {"claude-opus-5-5", agentInfra + "dispatch/Pulumi.prod.yaml:545, dispatch/main.go:2066-2068,2440-2500",
		"claude-opus-5-5", "production's: every call names it, and the pacer keys the deployment by it"},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": {"the model gateway's mounted API-key file (path at source)", agentInfra + "dispatch/Pulumi.prod.yaml:546, dispatch/main.go:2066-2068,2440-2500",
		"/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, mounted from the run's Secret, which the stand-in takes as the x-api-key"},
	"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": {"200000", agentInfra + "dispatch/Pulumi.prod.yaml:547, dispatch/main.go:2066-2068,2440-2500",
		"200000", "production's ceiling on the group's share, so the pacer is no kinder than production's"},
	"DISPATCH_ASK_COMPARE_MODEL_KIND":              {"anthropic", liveDispatch, "", whyNoAskCompare},
	"DISPATCH_ASK_COMPARE_MODEL_ENDPOINT":          {"the in-cluster model gateway's HTTP endpoint (URL at source)", liveDispatch, "", whyNoAskCompare},
	"DISPATCH_ASK_COMPARE_MODEL_DEPLOYMENT":        {"claude-opus-5-5", liveDispatch, "", whyNoAskCompare},
	"DISPATCH_ASK_COMPARE_MODEL_KEY_FILE":          {"the model gateway's mounted API-key file (path at source)", liveDispatch, "", whyNoAskCompare},
	"DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE": {"325000", liveDispatch, "", whyNoAskCompare},
	"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":             {"one deployment's quota (value at source)", liveDispatch, "", "a stated difference: the copy paces each deployment at the largest share that a group gives it"},
	"DISPATCH_CREATE_HELD_PLAN_FIELDS":             {"on", liveDispatch, "", "a stated difference: off, the server refuses a write that brings role, agent, model, fixes_defect or attests of a plan_task block into a document that holds none of that field, which production takes"},
	"DISPATCH_INVOCATIONS":                         {"on", liveDispatch, "", "a stated difference: off, the served OpenAPI document of /api/v2 declares no invocations, and the server handles a request that names one as it does when on"},
	"DISPATCH_SESSION_COPY_FORM":                   {"on", liveDispatch, "", "a stated difference: off, a message for one session is stored on the session's inbox subject, notifications.agent.<session>, and on, on its project's, notifications.dispatch.agent.<project>.<session>"},
	"DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT":         {"one service account (identity at source)", liveDispatch, "", whyAdmitsNoCaller},
	"DISPATCH_SESSION_MOVE_LEGACY_WATCH":           {"one session watch (identity at source)", liveDispatch, "", whyAdmitsNoCaller},
	"DISPATCH_SEARCH_KEYWORD_LIST":                 {"one", liveDispatch, "", whySetByRun},
	"DISPATCH_SEARCH_KEYWORD_MEAN":                 {"live", liveDispatch, "", whySetByRun},
	"DISPATCH_TEXT_FILL_PAUSE_BACKENDS":            {"12, on the worker", liveDispatch, "", whySetByRun + "; the default, 2, pauses the keyword fill before a batch while two or more other clients of the database are in a transaction, so the load itself holds the fill back"},
	"DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND":      {"8388608, on the worker", liveDispatch, "", whySetByRun},
	"DISPATCH_MEANING_FILL_DUTY":                   {"0.5, on the worker", liveDispatch, "", whySetByRun},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND":   {"33554432, on the worker", liveDispatch, "", whySetByRun},
}

const (
	commandBarSource    = agentInfraNow + "dispatch/writingmodels.go:75,102,168-169, dispatch/Pulumi.prod.yaml:"
	decisionModelSource = agentInfraNow + "dispatch/decisionmodel.go:36-38, dispatch/Pulumi.prod.yaml:"
	whyAdmitsNoCaller   = "a stated difference: it names production's service accounts that one route admits, none of which calls the copy, and the replay sends none of their requests"
	whyNoAskCompare     = "a stated difference: before dispatch ask creates a question, the server asks this outside model whether an answered question settles it, and no stand-in answers for the group, so a question on the copy makes that call less and its record gives the reason off"
	whyDecisionModel    = "a stated difference: the command bar asks this outside model beside its own group, and no stand-in answers for it, so a card on the copy makes that call less; the call reads nothing from the database"
)

type unrendered struct{ copy, why string }

const (
	whyDefault      = "production sets none, so the server's default applies, in production and in the copy alike"
	whyTest         = "a test process's setting, which production sets none of"
	whyLocal        = "a local harness's setting, which no deployment sets"
	whyCommandBar   = "the copy's card calls loadgen stub-chat, at the value and for the reason copyCommandBarSettings gives"
	whyNewer        = "production's infra/gcp render has no input for it, and agentInfra's program, of 2026-12-19, is older than the setting, so production sets none and the server's default applies, in production and in the copy alike"
	whyFileSearch   = "production sets none: infra/gcp's render has no input for it, and production's dispatch and dispatch-worker held none on 2026-12-31, so the server's default, off, applies; a run whose copy records file_search all sets it at run time, with --dispatch-env (README.md)"
	whyNamedNowhere = "production sets none: infra/gcp's render has no input for it, and " + agentInfraNow + "dispatch names it nowhere, so the server's default applies, in production and in the copy alike"
)

var copyUnrenderedSettings = map[string]unrendered{
	"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE": {"", whyNewer},
	"DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR":     {"", whyNewer},
	"DISPATCH_ISSUE_STREAM_BOUND":               {"", whyNewer},
	"DISPATCH_MERGE_WRITER":                     {"", whyNewer + "; this build does not read its value"},

	"DISPATCH_OUTBOX_LANE_WINDOW":                   {"1", whyNamedNowhere + "; the copy runs that default too but for a run given up --outbox-lane-window N, whose every Dispatch process gets N (copyConditionalSettings), as its run shape gets 1, one publish at a time"},
	"DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE": {"", whyNamedNowhere + "; the server refuses it without the broker-backed GitHub reader, which neither runs"},
	"DISPATCH_CONVERSATION_TREE":                    {"", "production sets none: infra/gcp's render has no input for it, and theorem-labs/agent-infra@19068fd1 dispatch names it nowhere, so the server's default, on, applies; off adds one field to GET /auth/whoami's answer, by which the page draws its Conversation tab"},
	"DISPATCH_NATIVE_REMOVAL_STEP":                  {"", "production's infra/gcp render gives it no more, and the server takes any value and reads none of it (cmd/dispatch/settings_storage.go)"},

	"DISPATCH_ADMINS":                           {"", whyNewer},
	"DISPATCH_APP_NAME":                         {"", whyDefault},
	"DISPATCH_APP_SLUG":                         {"", whyDefault},
	"DISPATCH_AZURE_EMBED_KEY":                  {"secretKeyRef dispatch-credentials/STUB_EMBED_KEY", "the stub embedder's throwaway key, from each replay-mix's start (# @stubembed): production's azure embedder takes a key file from Secret Manager (DISPATCH_AZURE_EMBED_KEY_FILE, copySettingExceptions), which the copy has no volume for"},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE":  {"", whyNoEventStore},
	"DISPATCH_CLOSE_PULL_REQUESTS":              {"", whyDefault},
	"DISPATCH_DEPLOY_RECORDER_ROWS":             {"", whyNewer + "; unset, deploy-only credentials have no allowed repository/program row (api.ParseDeployRecorderRows, DeployRecorderRows.allows); the copy's deploy writes use their existing person/session credentials"},
	"DISPATCH_DEV_EMBEDDER":                     {"", whyLocal},
	"DISPATCH_DEV_SIGNIN":                       {"", whyLocal},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":            {"", whyLocal},
	"DISPATCH_GITHUB_API_BASE":                  {"http://github-fake.__NAMESPACE__.svc:9022", "the GitHub fake under --github-fake (# @githubfake), in place of GitHub, which the copy may not call; production sets none and calls GitHub's API"},
	"DISPATCH_GITHUB_READ_BROKER_PROFILE":       {"", whyNewer + "; the server refuses it beside the GitHub App key, which the copy sets as production does (DISPATCH_APP_PEM_B64)"},
	"DISPATCH_GITHUB_READ_BROKER_SERVICE":       {"", whyNewer},
	"DISPATCH_GITHUB_READ_REPOSITORY":           {"", whyNewer},
	"DISPATCH_GITHUB_WEB_ORIGIN":                {"", whyDefault},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":          {"", "header identity is for the local stack (stack.sh, results-load.sh), the VM driver (vm/vm.sh) and the tests that start Dispatch so; the copy signs its people in with Google, as production does"},
	"DISPATCH_INSECURE_COOKIE":                  {"", whyDefault},
	"DISPATCH_LISTEN_FD":                        {"", whyDefault},
	"DISPATCH_MAX_DOC_CONNECTIONS":              {"", whyDefault},
	"DISPATCH_NATS_DISABLED":                    {"", whyDefault},
	"DISPATCH_NEW_ISSUE_LABEL":                  {"", whyDefault},
	"DISPATCH_NEW_ISSUE_SESSION":                {"", whyDefault},
	"DISPATCH_PORT":                             {"", whyDefault},
	"DISPATCH_PRIVACY_STORES":                   {"", "production's infra/gcp render has no input for it, and agentInfra's program, of 2026-12-19, is older than the setting; unset, no caller is a privacy store, so GET /api/v2/projects/{key}/privacy-state and PUT /api/v2/projects/{key}/privacy-state/acks/{store} refuse every caller and record nothing (cmd/dispatch/settings_projects.go:12-13, internal/dispatch/api/project_privacy_state.go:51-73), in production and in the copy alike"},
	"DISPATCH_PROJECT_REPOSITORY_READERS":       {"", whyDefault},
	"DISPATCH_PUSH_ENDPOINT_ORIGINS":            {"", whyNewer},
	"DISPATCH_PUSH_VAPID_KEY_FILE":              {"", whyNewer},
	"DISPATCH_REDELIVERY_HOOK":                  {"", "production sets none: agent-infra's program renders it only for an App other than production's (" + agentInfra + "dispatch/Pulumi.prod.yaml:388, dispatch/main.go:2042-2046, dispatch/oldappsweep.go:59,158-165)"},
	"DISPATCH_REVIEWER_RULES":                   {"", whyDefault},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION": {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":       {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_FILE_SEARCH":                      {"", whyFileSearch},
	"DISPATCH_SEARCH_ADDED_ISSUES":              {"", whyNewer},
	"DISPATCH_SIGNIN_GROUP":                     {"", whyDefault},
	"DISPATCH_SPEC_ROOTS":                       {"", whyDefault},
	"DISPATCH_TEXT_TREE_FILL":                   {"", whyDefault},
	"DISPATCH_WEB_DIST":                         {"", whyDefault},
	"ENVOY_ACCOUNT_GOOGLE_AUDIENCE":             {"", whyDefault},
	"ENVOY_SESSION_GONE_HORIZON":                {"", whyDefault},
	"ENVOY_SESSION_LIVE_WINDOW":                 {"", whyDefault},
	"NATS_NKEY_SEED":                            {"", whyDefault},
	"NATS_SERVICE_GOOGLE_AUDIENCE":              {"", whyDefault},
	"XDG_CONFIG_HOME":                           {"", whyDefault},

	"DISPATCH_TEST_BLOCK_INDEX_WAKE":                   {"", whyTest},
	"DISPATCH_TEST_BOOT_PROBE_TIMEOUT":                 {"", whyTest},
	"DISPATCH_TEST_DB_SAMPLE_INTERVAL":                 {"", whyTest},
	"DISPATCH_TEST_DB_SIZE_INTERVAL":                   {"", whyTest},
	"DISPATCH_TEST_DB_SIZE_RETRY":                      {"", whyTest},
	"DISPATCH_TEST_EXTRA_LEASE_CALLER":                 {"", whyTest},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE":           {"", whyTest},
	"DISPATCH_TEST_LEASE_INTERVAL":                     {"", whyTest},
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT":               {"", whyTest},
	"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD":          {"", whyTest},
	"DISPATCH_TEST_VERSION_PASS_INTERVAL":              {"", whyTest},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY":                  {"", whyTest},
	"DISPATCH_TEST_BROKER_IAM_URL":                     {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_AT_START":              {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":              {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE":         {"", whyTest},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":         {"", whyTest},
	"DISPATCH_TEST_CREDENTIAL_CHECK":                   {"", whyTest},
	"DISPATCH_TEST_CREATE_STAGED":                      {"", whyTest},
	"DISPATCH_TEST_DEFINE_BOUND":                       {"", whyTest},
	"DISPATCH_TEST_DELIVERY_COMMIT":                    {"", whyTest},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":        {"", whyTest},
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS":               {"", whyTest},
	"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS":           {"", whyTest},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET":                  {"", whyTest},
	"DISPATCH_TEST_EMBEDDER_OFF":                       {"", whyTest},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":                {"", whyTest},
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD":         {"", whyTest},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":               {"", whyTest},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":              {"", whyTest},
	"DISPATCH_TEST_HOOKS":                              {"", whyTest},
	"DISPATCH_TEST_HORIZON_STALL_AFTER":                {"", whyTest},
	"DISPATCH_TEST_HORIZON_WARN_EVERY":                 {"", whyTest},
	"DISPATCH_TEST_HTTP_DRAIN":                         {"", whyTest},
	"DISPATCH_TEST_INDEX_BUILD_JOB_OFF":                {"", whyTest},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE":                {"", whyTest},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY":          {"", whyTest},
	"DISPATCH_TEST_INDEX_BUILD_RETRY":                  {"", whyTest},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE":               {"", whyTest},
	"DISPATCH_TEST_LARGE_TABLE_BYTES":                  {"", whyTest},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":           {"", whyTest},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":         {"", whyTest},
	"DISPATCH_TEST_MARK_WAIT":                          {"", whyTest},
	"DISPATCH_TEST_MERGE_BOT_FAST":                     {"", whyTest},
	"DISPATCH_TEST_MIGRATE_RETRY_BUDGET":               {"", whyTest},
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE":                  {"", whyTest},
	"DISPATCH_TEST_MIGRATIONS":                         {"", whyTest},
	"DISPATCH_TEST_MODELS":                             {"", whyTest},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          {"", whyTest},
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          {"", whyTest},
	"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": {"", whyTest},
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION":           {"", whyTest},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              {"", whyTest},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE":                 {"", whyTest},
	"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     {"", whyTest},
	"DISPATCH_TEST_MODEL_URL":                          {"", whyTest},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY":               {"", whyTest},
	"DISPATCH_TEST_OIDC_GIVE_UP":                       {"", whyTest},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY":     {"", whyTest},
	"DISPATCH_TEST_POOL_BUDGET":                        {"", whyTest},
	"DISPATCH_TEST_POOL_IDLE":                          {"", whyTest},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":                  {"", whyTest},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":          {"", whyTest},
	"DISPATCH_TEST_RECONCILE_AT_START":                 {"", whyTest},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":                {"", whyTest},
	"DISPATCH_TEST_RETIRED_INDEXES":                    {"", whyTest},
	"DISPATCH_TEST_ROOM_DROP_LEGACY":                   {"", whyTest},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE":                {"", whyTest},
	"DISPATCH_TEST_ROOM_REREAD":                        {"", whyTest},
	"DISPATCH_TEST_ROSTER_UNCACHED":                    {"", whyTest},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL":                   {"", whyTest},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN":                  {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":           {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":           {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":        {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD":             {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":          {"", whyTest},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":            {"", whyTest},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":                 {"", whyTest},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD":           {"", whyTest},
	"DISPATCH_TEST_SETTLE_DELAY":                       {"", whyTest},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":             {"", whyTest},
	"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET":           {"", whyTest},
	"DISPATCH_TEST_STREAM_KEEP_PERIOD":                 {"", whyTest},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL":                {"", whyTest},
	"DISPATCH_ASK_COMPARE_MODEL_API_VERSION":           {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_ASK_COMPARE_MODEL_SCOPE":                 {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_DEPLOY_RECORDER_ORIGIN":                  {"", whyNotLive},
	"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE":             {"", whyNotLive},
	"DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT":         {"", whyNotLive},
	"DISPATCH_MERGE_BOT_NEW_STAGING_TESTER":            {"", whyNotLive},
	"DISPATCH_OPEN_DOCUMENTS_LIMIT":                    {"", whyNotLive},
	"DISPATCH_PRIVATE_SWITCH":                          {"", whyNotLive},
	"DISPATCH_RECIPIENTS_AT_COMMIT":                    {"", whyNotLive},
	"DISPATCH_SEARCH_INDEX_JOINS":                      {"", whyNotLive},
	"DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED":          {"", whyNotLive},
	"DISPATCH_SEARCH_PAGES_WARM_BYTES":                 {"", whyNotLive},
	"ENVOY_MESSAGE_ID_KEY_FILE":                        {"", whyNotLive},
	"GOMEMLIMIT":                                       {"", whyNotLive},
	"DISPATCH_TEST_APPLICATION_NAME":                   {"", whyTest},
	"DISPATCH_TEST_BROKER_TOKEN_GIVE_UP":               {"", whyTest},
	"DISPATCH_TEST_CI_OVERDUE_AFTER":                   {"", whyTest},
	"DISPATCH_TEST_CI_REPAIR_PASS_LIMIT":               {"", whyTest},
	"DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT":           {"", whyTest},
	"DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND":            {"", whyTest},
	"DISPATCH_TEST_OPENAPI_ON_FIRST_REQUEST":           {"", whyTest},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL":                {"", whyTest},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD":         {"", whyTest},
	"DISPATCH_TEST_STOP_GRACE":                         {"", whyTest},
}
