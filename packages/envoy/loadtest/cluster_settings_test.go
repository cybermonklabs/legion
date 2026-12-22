package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// copySettingExceptions are the settings production's Dispatch renders that no run of the copy
// sets, each with its reason. Every other setting production renders (infra/gcp's app container,
// read by productionDispatchSettings) a run of the copy sets (copyRenders).
var copySettingExceptions = map[string]string{
	// Who a caller is: production's people sign in with Google (DISPATCH_SIGNIN_*, which the copy
	// sets, cluster_signin_test.go), and these are the identity settings production's render can
	// set that its stack does not.
	"DISPATCH_IDENTITY":                   "production's render sets it only for an IAP door (iap), which production's stack (agent-infra dispatch/Pulumi.prod.yaml at 5c695ab4: entrance tailnet, signIn) has not: unset is cookie identity, production's, which the copy runs too",
	"DISPATCH_SIGNIN_OUTSIDE":             "production's stack sets no signInOutside, so production renders none",
	"DISPATCH_SIGNIN_WORKSPACE_DOMAINS":   "production's stack sets no signInWorkspaceDomains, so production renders none",
	"DISPATCH_SIGNIN_PASSKEY":             "production's stack sets no signInPasskey, so production renders none",
	"DISPATCH_IAP_AUDIENCE":               "a stated difference: production's stack has no IAP door, so no request of its day carries an IAP assertion, and one Dispatch takes one identity mode, cookie in production and the copy; IAP's key set is at a fixed address no setting moves (oidc.IAPKeySetURL), and TestTheServersIAPCheckVerifiesAnAssertionOfTheStandInsKey shows the server's IAP check verifying a stand-in key's assertion",
	"DISPATCH_SERVED_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_FORMER_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_OUTSIDE_ORIGIN":             "the copy's callers reach it at its Service alone, from no outside origin",
	"DISPATCH_TRUSTED_PROXY_RANGES":       "the copy's callers reach it at its Service alone, through no proxy",
	"DISPATCH_CONVERSATION_FRAME_ORIGINS": "the copy's callers reach it at its Service alone, framed by no page",
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET":  "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":   "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_OIDC_ISSUER":                "a stated difference: production's stack sets no oidcAudience (agent-infra dispatch/main.go at 5c695ab4), so production renders neither and no request of its day presents a cluster's projected token; TestTheServersServiceTokenCheckVerifiesAProjectedTokenOfTheStandInsKey shows the server's check of one verifying a stand-in key's token",
	"DISPATCH_OIDC_AUDIENCE":              "a stated difference: production's stack sets no oidcAudience (agent-infra dispatch/main.go at 5c695ab4), so production renders neither and no request of its day presents a cluster's projected token; TestTheServersServiceTokenCheckVerifiesAProjectedTokenOfTheStandInsKey shows the server's check of one verifying a stand-in key's token",
	// Production's services, which no copy may reach.
	"DISPATCH_BROKER_URL":                   "production's secrets broker, which no copy may reach; the merge bot needs it only in stage, drain or land mode, which production runs for no repository",
	"DISPATCH_BROKER_PROXY_URL":             "production's secrets broker, which no copy may reach",
	"DISPATCH_BROKER_CA_FILE":               "production's secrets broker, which no copy may reach",
	"DISPATCH_AZURE_CHAT_ENDPOINT":          "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy answers in the endpoint form (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_DEPLOYMENT":        "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy answers in the endpoint form, its DISPATCH_CHAT_MODEL this deployment (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy's DISPATCH_MODEL_DEPLOYMENT_QUOTAS paces the endpoint form at this quota (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_API_VERSION":       "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the endpoint form sends no api-version, which the stand-in does not read",
	"DISPATCH_AZURE_CHAT_SCOPE":             "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the endpoint form asks Entra for no token",
	"DISPATCH_AZURE_TENANT_ID":              "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_CLIENT_ID":              "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":   "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":       "the stub embedder serves one embeddings route, which a deployment name would only select",
	"DISPATCH_AZURE_EMBED_KEY_FILE":         "the copy gives its stub embedder's throwaway key as DISPATCH_AZURE_EMBED_KEY from the run's Secret",
	// The copy's NATS and listener are its own.
	"NATS_SERVICE_TOKEN_FILE": "the copy's NATS runs without auth",
	"NATS_NKEY_SEED_FILE":     "the copy's NATS runs without auth",
	"ENVOY_NATS_SOCKS5_PROXY": "the copy's NATS is a Service of its own namespace, reached through no proxy",
	// Production's stack gives none of these inputs (agent-infra dispatch/Pulumi.prod.yaml at
	// d20bd5f8), so production renders none.
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "production's stack sets no queue cap, so production renders none",
	"DISPATCH_MERGE_BOT_STACKS":        "production's stack proves no stack route, so production renders none",
	"DISPATCH_PARENT_STATUS_RULE":      "production's stack sets no parentStatusRule, so production renders none",
	"DISPATCH_ISSUE_CREATE_SCOPE":      "production's stack sets issueCreateScope false, so production renders none",
	"ENVOY_CONSUMER_NAMES":             "production's stack sets no consumerNames, so production renders none",
	"DISPATCH_PROJECT_OWNER_FALLBACK":  "production's stack sets no projectOwnerFallback, so production renders none",
	"DISPATCH_API_V1_END":              "production's stack sets no apiV1End, so production renders none",
}

// copyAnswererSettings are the copy's answerer's settings that production's infra/gcp render sets,
// each value the copy's Dispatch and its migrate Job set and why: the endpoint form against loadgen
// stub-chat (manifests/stub-chat.yaml), at production's deployment (agent-infra
// dispatch/Pulumi.prod.yaml:469 at d20bd5f8: azureChatDeployment grok-4.7),
// and the certificate that stand-in serves on. copyUnrenderedSettings holds the deployment's quota.
var copyAnswererSettings = []struct{ name, value, why string }{
	{"DISPATCH_ANSWERER", "endpoint", "the stand-in's form: production's azure form signs in at Microsoft Entra, a host no setting points elsewhere, and needs the keyless sign-in, which the stub embedder's key form refuses beside it"},
	{"DISPATCH_CHAT_ENDPOINT", "https://stub-chat.__NAMESPACE__.svc:8444/models", "the stand-in's Service, with the /models base production's azureChatEndpoint has"},
	{"DISPATCH_CHAT_MODEL", "grok-4.7", "production's: its azureChatDeployment, which every call names and the pacer keys the deployment by"},
	{"DISPATCH_CHAT_TOKEN_FILE", "/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, mounted from the run's Secret"},
	{"SSL_CERT_DIR", "/var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store", "the stand-ins' certificates, each its own root: stub-chat's, mounted from ConfigMap stub-chat-cert, the sign-in's, from ConfigMap stub-identity-cert, and the file store's, from ConfigMap stub-file-store-cert"},
}

var (
	manifestEnvValue  = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+value: (\S+)$`)
	manifestEnvFlow   = regexp.MustCompile(`(?m)^\s+- \{name: ([A-Z][A-Z0-9_]*), value: "([^"]*)"\}$`)
	manifestEnvSecret = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+valueFrom:\n\s+secretKeyRef:\n\s+name: (\S+)\n\s+key: (\S+)$`)
)

// manifestValues are the values the copy's manifest name sets, as manifestText holds them
// (envValues).
func manifestValues(t *testing.T, name string) map[string]string {
	t.Helper()
	return envValues(manifestText(t, name))
}

// manifestText is the copy's manifest name as its file holds it for a run with no name of its own:
// the prefix placeholder of every object name a run's own name fills (__P__) is empty for it.
func manifestText(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(body), "__P__", "")
}

// envValues are the values a manifest's env lines set, by setting: a plain value as the string it
// sets, YAML's quotes, which a number's value needs, taken off; a value from a Secret as
// "secretKeyRef <secret>/<key>".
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

// TestTheCopysAnswererIsTheStandIn: the copy's Dispatch and its migrate Job set each of
// copyAnswererSettings to its value, and the endpoint names the port the stand-in's Service serves.
func TestTheCopysAnswererIsTheStandIn(t *testing.T) {
	for _, manifest := range []string{"dispatch.yaml", "dispatch-migrate.yaml"} {
		values := manifestValues(t, manifest)
		for _, setting := range copyAnswererSettings {
			if values[setting.name] != setting.value {
				t.Errorf("%s sets %s to %q, want %q: %s", manifest, setting.name, values[setting.name], setting.value, setting.why)
			}
		}
	}
	service, err := os.ReadFile(filepath.Join("cluster", "manifests", "stub-chat.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "\n      port: 8444\n      targetPort: 8444\n") {
		t.Errorf("stub-chat.yaml's Service serves no port 8444, the one DISPATCH_CHAT_ENDPOINT and DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT name:\n%s", service)
	}
}

// copyStandInSettings are the settings by which the copy's Dispatch and its migrate Job reach the
// Legion daemons' and the file store's stand-ins, each value the manifests give and why. Two of
// them production's infra/gcp render sets, and two are the Google client library's own, which the
// server's settings table does not hold; DISPATCH_FILE_STORE_BUCKET is copyOtherRenderedSettings'.
var copyStandInSettings = []struct{ name, value, why string }{
	{"DISPATCH_LEGION_STATE_TOKEN_DIR", "/var/run/secrets/legion-state", "the run's throwaway bearer of each project the Legion sample names, a file of Secret stub-legion-tokens, which loadgen stub-legion holds too"},
	{"DISPATCH_LEGION_STATE_TOKEN_URLS", "__LEGION_STATE_TOKEN_URLS__", "each such project's bearer bound to the stand-in's URL alone, which cluster.sh renders from the sample's projects (and leaves out with no sample); a project's setting that names production's daemon then fails before any request"},
	{"GOOGLE_CLOUD_UNIVERSE_DOMAIN", "__NAMESPACE__.svc.cluster.local", "the universe the store's Cloud Storage client is of, so its endpoint https://storage.<universe>/ is the Service storage in front of loadgen stub-file-store"},
	{"GOOGLE_APPLICATION_CREDENTIALS", "/var/run/secrets/stub-file-store/account.json", "the run's throwaway service account of that universe, from Secret stub-file-store-account, with which the client signs its own token and calls no token endpoint"},
}

// manifestFlowValue is an env line in flow form, - {name: NAME, value: "VALUE"}.
var manifestFlowValue = regexp.MustCompile(`(?m)^\s+- \{name: ([A-Z][A-Z0-9_]*), value: "([^"]*)"\}$`)

// TestTheCopysLegionDaemonsAndFileStoreAreTheStandIns: the copy's Dispatch and its migrate Job set
// each of copyStandInSettings to its value and mount what it names, and the stand-ins' Services
// serve the ports Dispatch dials: the file store's on 443, the port of an https endpoint that names
// none, and the Legion daemons' on the port the bearers are bound to.
func TestTheCopysLegionDaemonsAndFileStoreAreTheStandIns(t *testing.T) {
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

// envExpansions are the entries of production's app env that name no setting where they stand,
// each by the functions whose settings it holds.
var envExpansions = map[string][]string{
	"nats.env":  {"natsTokenCredential", "natsSeedEnv"},
	"brokerEnv": {"dispatchBroker.pod"},
}

// infraCode is the parsed non-test Go of infra/gcp and of the packages its constants come from.
type infraCode struct {
	t    *testing.T
	fset *token.FileSet
	pkgs map[string][]*ast.File
}

func (c *infraCode) dirOf(importPath string) string {
	if rest, ok := strings.CutPrefix(importPath, "github.com/sjawhar/envoy/"); ok {
		return filepath.Join("..", rest)
	}
	c.t.Fatalf("the constant's package %s is outside this module", importPath)
	return ""
}

func (c *infraCode) pkg(dir string) []*ast.File {
	if files, ok := c.pkgs[dir]; ok {
		return files
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		c.t.Fatalf("no Go in %s: %v", dir, err)
	}
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(c.fset, path, nil, 0)
		if err != nil {
			c.t.Fatal(err)
		}
		files = append(files, file)
	}
	c.pkgs[dir] = files
	return files
}

// str is the string constant expr names in file, which lies in dir.
func (c *infraCode) str(expr ast.Expr, file *ast.File, dir string) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			c.t.Fatal(err)
		}
		return s
	case *ast.Ident:
		return c.constant(dir, e.Name)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if (spec.Name != nil && spec.Name.Name == x.Name) || (spec.Name == nil && filepath.Base(path) == x.Name) {
					return c.constant(c.dirOf(path), e.Sel.Name)
				}
			}
		}
	}
	c.t.Fatalf("a setting's name at %s is no constant this test reads", c.fset.Position(expr.Pos()))
	return ""
}

func (c *infraCode) constant(dir, name string) string {
	for _, file := range c.pkg(dir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if n.Name == name && i < len(vs.Values) {
						return c.str(vs.Values[i], file, dir)
					}
				}
			}
		}
	}
	c.t.Fatalf("no constant %s in %s", name, dir)
	return ""
}

// names adds to into the setting each env entry expr names, from file in dir.
func (c *infraCode) names(expr ast.Expr, file *ast.File, dir string, into map[string]bool) {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		c.names(e.X, file, dir, into)
	case *ast.CallExpr:
		if fn, ok := e.Fun.(*ast.Ident); ok && (fn.Name == "valueEnv" || fn.Name == "secretEnv") {
			into[c.str(e.Args[0], file, dir)] = true
			return
		}
		c.t.Errorf("production's app env takes %s at %s, whose setting this test does not read", types(e), c.fset.Position(e.Pos()))
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Name" {
					if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
						into[c.str(call.Args[0], file, dir)] = true
						return
					}
				}
			}
		}
		c.t.Errorf("production's app env takes an EnvVarArgs at %s whose Name this test does not read", c.fset.Position(e.Pos()))
	default:
		text := types(expr)
		funcs, ok := envExpansions[text]
		if !ok {
			c.t.Errorf("production's app env takes %s at %s, whose settings this test does not read: name the functions that make it in envExpansions", text, c.fset.Position(expr.Pos()))
			return
		}
		for _, name := range funcs {
			fn, fnFile := c.function(dir, name)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && (id.Name == "valueEnv" || id.Name == "secretEnv") {
						c.names(n, fnFile, dir, into)
						return false
					}
				case *ast.CompositeLit:
					if sel, ok := n.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "EnvVarArgs" {
						c.names(n, fnFile, dir, into)
						return false
					}
				}
				return true
			})
		}
	}
}

// function is the function or method ("Type.method") name of dir's package.
func (c *infraCode) function(dir, name string) (*ast.FuncDecl, *ast.File) {
	recv, method, isMethod := strings.Cut(name, ".")
	for _, file := range c.pkg(dir) {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if !isMethod && fn.Recv == nil && fn.Name.Name == name {
				return fn, file
			}
			if isMethod && fn.Recv != nil && fn.Name.Name == method && types(fn.Recv.List[0].Type) == recv {
				return fn, file
			}
		}
	}
	c.t.Fatalf("no function %s in %s", name, dir)
	return nil, nil
}

// types is expr's source text, for the few shapes an env entry takes.
func types(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return types(e.X) + "." + e.Sel.Name
	case *ast.StarExpr:
		return types(e.X)
	case *ast.CallExpr:
		return types(e.Fun) + "(...)"
	}
	return "an expression"
}

// productionDispatchSettings is every setting production's Dispatch container can be rendered
// with: each entry infra/gcp appends to the app container's env (appEnv), whatever input renders it.
func productionDispatchSettings(t *testing.T) map[string]bool {
	c := &infraCode{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}}
	dir := filepath.Join("..", "infra", "gcp")
	settings := map[string]bool{}
	found := false
	for _, file := range c.pkg(dir) {
		ast.Inspect(file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			if id, ok := assign.Lhs[0].(*ast.Ident); !ok || id.Name != "appEnv" {
				return true
			}
			found = true
			switch rhs := assign.Rhs[0].(type) {
			case *ast.CompositeLit:
				for _, elt := range rhs.Elts {
					c.names(elt, file, dir, settings)
				}
			case *ast.CallExpr:
				if fn, ok := rhs.Fun.(*ast.Ident); ok && fn.Name == "append" {
					for _, arg := range rhs.Args[1:] {
						c.names(arg, file, dir, settings)
					}
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("infra/gcp builds no appEnv, the app container's env this test reads")
	}
	return settings
}

var manifestEnvName = regexp.MustCompile(`(?m)^\s+- \{?name: ([A-Z][A-Z0-9_]*)\b`)

// envNames is every setting a manifest's env lines name.
func envNames(body string) map[string]bool {
	names := map[string]bool{}
	for _, m := range manifestEnvName.FindAllStringSubmatch(body, -1) {
		names[m[1]] = true
	}
	return names
}

// copyUpShape is the shape every run of the copy starts from: up's, on the copy's Postgres pod,
// with no GitHub fake and no stub embedder.
const copyUpShape = "up"

// copyRunShapes are up's shape and each condition of a run that changes what render_manifest
// renders of the copy's Dispatch and listener (a # @cloudsql, # @githubfake or # @stubembed block,
// and the optional placeholders a run fills), each as the change it makes to up's state.json.
var copyRunShapes = []struct{ name, change string }{
	{copyUpShape, "."},
	{"--database cloudsql", `.database = "cloudsql" | .cloudsql = {host: "10.20.0.5", port: "5432", login_secret: "dispatch-db-login", instance: "dispatch-copy"}`},
	{"--github-fake", `.github_fake = {latency: "sample", image: $image, client_id: "Iv1.0123456789abcdef", cancel_client_id: "Iv1.fedcba9876543210", repos: "cybermonklabs/legion,theorem-labs/agent-infra",
		merge_window: {repos: "cybermonklabs/legion,theorem-labs/agent-infra", bot_modes: "cybermonklabs/legion=off", bot_group_sizes: "cybermonklabs/legion=8"},
		merge_group_cancels: "cybermonklabs/legion/ci.yaml"}
		| .secrets.github_app_pem_b64 = $pem | .secrets.cancel_app_pem_b64 = $pem | .secrets.github_webhook_secret = $hex
		| .stub_merge_window = {answer_time: "fallback", latency: "1s", why: "a test"}`},
	{"replay-mix", `.stub_embed = {answer_time: "fallback", latency: "300ms", why: "a test"} | .secrets.stub_embed_key = $hex`},
	{"--legion-sample", `.stub_legion_projects = [{project: "LGA"}]`},
}

// copyTestNamespace is the namespace the run shapes render in; a classified value's
// __NAMESPACE__ reads as it.
const copyTestNamespace = "loadtest"

// copyUpState is up's state.json for copyRunShapes, of the fields manifest_values reads.
func copyUpState(image, hex string) string {
	return fmt.Sprintf(`{"namespace": %[3]q, "run": "lt-20261220t000000-abcd", "storage_class": "premium-rwo",
  "oidc_issuer": "http://oidc-issuer.%[3]s.svc:8080", "database": "incluster", "migrate_step": false, "session": null, "sign_in_issuer_ip": "10.96.0.77", "file_store_ip": "10.96.0.78",
  "images": {"dispatch": %[1]q, "listener": %[1]q, "postgres": %[1]q, "socat": %[1]q, "runner": %[1]q},
  "postgres": {"tier": "db-custom-16-61440", "cpu": "16", "memory": "60Gi", "volume": "100Gi",
    "settings": {"max_connections": "1000", "shared_buffers": "20480MB", "effective_cache_size": "45GB", "work_mem": "4MB",
      "maintenance_work_mem": "1GB", "max_wal_size": "4GB"}},
  "oidc_key": {"kid": %[4]q, "x": %[4]q, "y": %[4]q},
  "secrets": {"account_token": "header.claims.signature", "pg_password": %[2]q, "dispatch_token": %[2]q, "listener_token": %[2]q,
    "signing_key": %[2]q, "stub_chat_token": %[2]q, "stub_broker_token": %[2]q, "sign_in_client_secret": %[2]q}}`,
		image, hex, copyTestNamespace, strings.Repeat("k", 43))
}

// copyRendered is what one run shape renders of the copy's manifests, by manifest: each setting
// its env lines name, and their values (envValues).
type copyRendered map[string]struct {
	names  map[string]bool
	values map[string]string
}

// copyRenderedManifests are the manifests copyRenders renders: the copy's Dispatch, its migrate
// Job and its listener.
var copyRenderedManifests = []string{"dispatch.yaml", "dispatch-migrate.yaml", "listener.yaml"}

// copyRenders renders copyRenderedManifests in each run shape as cluster.sh does
// (manifest_values and render_manifest of a state.json of that shape), by shape.
var copyRenders = sync.OnceValues(func() (map[string]copyRendered, error) {
	dir, err := os.MkdirTemp("", "copy-renders")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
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

// copyShapesOf are the run shapes whose render of manifest names setting, in copyRunShapes' order.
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

// copyConditional is a setting the copy renders in some run shapes and not in others: the shapes
// it renders in, in copyRunShapes' order, and why it renders only there.
type copyConditional struct {
	shapes []string
	why    string
}

// The reasons several conditional settings share.
const (
	whenFake  = "the copy's GitHub is the fake, which runs only under --github-fake: with its throwaway App and production's merge window for production's repositories the fake serves, read once it serves them (cluster.sh github_fake_start); without it the copy has no GitHub App and calls no GitHub"
	whenEmbed = "every replay-mix starts the stub embedder from its own start and rolls Dispatch to it (cluster.sh stub_embed_start), so the window and the pre-window phase embed in production's form; up, seed and copy run with no embedder, so meaning search there reads keywords alone"
)

// copyConditionalSettings are the settings production renders, or that the server reads and the
// copy sets (copyOtherRenderedSettings, copyUnrenderedSettings, the listener's tables), which some
// run shapes of the copy render and others do not: each with the shapes it renders in and why.
var copyConditionalSettings = map[string]copyConditional{
	"DATABASE_URL": {[]string{copyUpShape, "--github-fake", "replay-mix", "--legion-sample"},
		"the copy's Postgres pod's URL, from the run's Secret; under --database cloudsql the container's command composes it from DSN_HOST, DSN_PORT, DSN_USER and DSN_PASSWORD before envoy-dispatch starts, so no env line names it"},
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
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": {[]string{"replay-mix"}, whenEmbed},
	"DISPATCH_AZURE_EMBED_KEY":               {[]string{"replay-mix"}, whenEmbed},
	"ENVOY_WEBHOOKS":                         {[]string{"--github-fake"}, whenFake},
	"ENVOY_GITHUB_WEBHOOK_SECRET":            {[]string{"--github-fake"}, whenFake},
	"ENVOY_REVIEWER_APP_ID":                  {[]string{"--github-fake"}, whenFake},
	"ENVOY_VERDICT_APP_ID":                   {[]string{"--github-fake"}, whenFake},
	"ENVOY_MERGE_WINDOW_APP_ID":              {[]string{"--github-fake"}, whenFake},
	"ENVOY_CI_VERIFY":                        {[]string{"--github-fake"}, whenFake},
	"ENVOY_CI_LANE":                          {[]string{"--github-fake"}, whenFake},
}

// copyClassifiedValue is a classified copy value as a render of copyTestNamespace holds it.
func copyClassifiedValue(value string) string {
	return strings.ReplaceAll(value, "__NAMESPACE__", copyTestNamespace)
}

// checkCopyRenders holds each manifest of manifests, in every run shape, to the classified copy
// values of want ("" for a setting no shape may render), and each setting a shape renders but
// another does not to its copyConditionalSettings entry. It answers the settings it found
// conditional.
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
// copyProductionSettings classifies, or one copySettingExceptions names with its reason, so a
// setting production adds fails here by name; a setting a run sets only under a condition is in
// copyConditionalSettings, which names no other; and an exception names only a setting production
// renders and no run of the copy sets.
func TestTheCopysDispatchSetsEachSettingProductionRenders(t *testing.T) {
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
	want := map[string]struct{ copy, why string }{}
	for _, name := range slices.Sorted(maps.Keys(production)) {
		_, excepted := copySettingExceptions[name]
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
	conditional := checkCopyRenders(t, []string{"dispatch.yaml", "dispatch-migrate.yaml"}, want)
	for _, name := range slices.Sorted(maps.Keys(copySettingExceptions)) {
		if !production[name] {
			t.Errorf("copySettingExceptions names %s, which production's Dispatch does not render", name)
		}
	}
	t.Logf("production renders %d settings: the copy sets %d, %d of them under a condition; %d excepted", len(production), len(want), len(conditional), len(copySettingExceptions))
}

// TestEachConditionalSettingIsOneARunSetsUnderItsCondition: copyConditionalSettings names only
// settings that some run shape of the copy's Dispatch, migrate Job or listener renders and another
// does not, at exactly the shapes it names, each with why.
func TestEachConditionalSettingIsOneARunSetsUnderItsCondition(t *testing.T) {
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

// serverSettings is every setting the Dispatch server reads, from its source: the Name of each row
// of the setting groups cmd/dispatch declares (declareSettingGroup in its settings_<feature>.go
// files), and NAME_FILE beside each row whose File is true.
func serverSettings(t *testing.T) map[string]bool {
	c := &infraCode{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}}
	dir := filepath.Join("..", "cmd", "dispatch")
	settings := map[string]bool{}
	for _, file := range c.pkg(dir) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || types(call.Fun) != "declareSettingGroup" {
				return true
			}
			group, ok := call.Args[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("declareSettingGroup at %s takes no settingGroup literal, whose rows this test reads", c.fset.Position(call.Pos()))
			}
			for _, field := range group.Elts {
				kv, ok := field.(*ast.KeyValueExpr)
				if !ok || types(kv.Key) != "Settings" {
					continue
				}
				rows, ok := kv.Value.(*ast.CompositeLit)
				if !ok {
					t.Fatalf("the settings group at %s holds no literal list of rows", c.fset.Position(kv.Pos()))
				}
				for _, row := range rows.Elts {
					name, withFile := "", false
					for _, element := range row.(*ast.CompositeLit).Elts {
						kv := element.(*ast.KeyValueExpr)
						switch types(kv.Key) {
						case "Name":
							name = c.str(kv.Value, file, dir)
						case "File":
							withFile = types(kv.Value) == "true"
						}
					}
					if name == "" {
						t.Fatalf("the setting row at %s names no setting", c.fset.Position(row.Pos()))
					}
					settings[name] = true
					if withFile {
						settings[name+"_FILE"] = true
					}
				}
			}
			return false
		})
	}
	if len(settings) == 0 {
		t.Fatalf("read no setting row in %s", dir)
	}
	return settings
}

// TestEveryServerSettingIsClassifiedForTheCopy: each setting the server reads (serverSettings) is
// in exactly one class: (a) production's infra/gcp render sets it (productionDispatchSettings,
// which TestTheCopysDispatchSetsEachSettingProductionRenders holds the copy to); (b) another of
// production's renderers sets it (copyOtherRenderedSettings); (c) production sets it nowhere
// (copyUnrenderedSettings). So a setting the server adds fails here by name until it is classified,
// whoever renders it; and each table names only settings the server reads.
func TestEveryServerSettingIsClassifiedForTheCopy(t *testing.T) {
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

// otherRendered holds production's setting value and source, and the copy's value and reason.
// Deployment-specific endpoints and identifiers stay at the source pointer, not in this public
// test; "" as the copy's value means the copy leaves the setting unset.
type otherRendered struct{ production, source, copy, why string }

// agentInfra is where production's values of the copy's Dispatch and listener are read:
// agent-infra at d20bd5f8, its main of 2026-12-19. Its Dispatch program's stackTransforms
// (dispatch/main.go:2022-2137) add each setting of copyOtherRenderedSettings to the app container
// infra/gcp renders, where infra/gcp has no input for it, and its stack file
// (dispatch/Pulumi.prod.yaml) gives infra/gcp's inputs.
const agentInfra = "theorem-labs/agent-infra@d20bd5f8 "

// infraGCP is where production's Dispatch is rendered from its inputs: this module's infra/gcp,
// which agent-infra's Dispatch program runs.
const infraGCP = "packages/envoy/infra/gcp/dispatch_kube.go:"

// The reasons several settings production renders share.
const (
	whyProductions = "production's"
	whyRunsOwn     = "the run's own, random, from the run's Secret"
)

// copyProductionSettings are the settings production's infra/gcp render can set that a run of the
// copy sets, each with the value production renders (read at agentInfra), its source, and the
// copy's value and why.
var copyProductionSettings = map[string]otherRendered{
	"HOME":                 {"/home/envoy", infraGCP + "896", "/home/envoy", whyProductions},
	"DATABASE_URL":         {"the Cloud SQL proxy's address, from production's Secret", infraGCP + "896", "secretKeyRef dispatch-credentials/DATABASE_URL", "the copy's own database, on its Postgres pod (copyConditionalSettings says why not under --database cloudsql)"},
	"DISPATCH_AGENT_TOKEN": {"a token from production's Secret", infraGCP + "897-899, packages/envoy/infra/gcp/dispatch.go:3102 (sharedAgentToken, which production's stack leaves unset: on)", "secretKeyRef dispatch-credentials/DISPATCH_AGENT_TOKEN", whyRunsOwn},
	"DISPATCH_SIGNING_KEY": {"a key from production's Secret", infraGCP + "900", "secretKeyRef dispatch-credentials/DISPATCH_SIGNING_KEY", whyRunsOwn},
	"DISPATCH_SIGNIN_CLIENT_SECRET": {"production's sign-in client secret, from production's Secret", infraGCP + "941 (signInClientSecret)",
		"secretKeyRef dispatch-credentials/SIGN_IN_CLIENT_SECRET", "the run's throwaway client secret, which loadgen stub-identity checks (cluster_signin_test.go)"},
	"DISPATCH_SIGNIN_ISSUER": {"https://accounts.google.com", infraGCP + "942", "https://accounts.google.com",
		"production's, whose host the copy's Dispatch pods alone resolve to loadgen stub-identity (cluster_signin_test.go)"},
	"DISPATCH_SIGNIN_CLIENT_ID": {"production's sign-in client (value at source)", infraGCP + "942 (signInClientId)", "dispatch-copy",
		"the run's throwaway client, which loadgen stub-identity signs the run's people in for"},
	"DISPATCH_SIGNIN_DOMAIN": {"production's Workspace domain (value at source)", infraGCP + "942 (signInDomain)", "example.com",
		"the domain loadgen stub-identity signs the run's people in for"},
	"DISPATCH_LEGION_STATE_TOKEN_DIR": {"/var/run/secrets/legion-state-tokens", infraGCP + "349,1138 (legionStateTokens)", "/var/run/secrets/legion-state",
		"the run's throwaway bearer of each project the Legion sample names, a file of Secret stub-legion-tokens (copyStandInSettings); with no sample the directory holds none and no binding names it"},
	"DISPATCH_LEGION_STATE_TOKEN_URLS": {"each project's key bound to its Legion daemon's state URL (value at source)", infraGCP + "1139 (legionStateTokens)",
		"LGA=http://stub-legion.__NAMESPACE__.svc:8782", "each project of the run's --legion-sample bound to loadgen stub-legion's Service alone (copyStandInSettings)"},
	"DISPATCH_MERGE_GROUP_CANCELS": {"cybermonklabs/legion/ci.yaml", "theorem-labs/agent-infra@d853f370 dispatch/Pulumi.prod.yaml:394-395 (mergeGroupCancels); " + infraGCP + "1065-1068",
		"cybermonklabs/legion/ci.yaml", "production's entries whose repository the GitHub fake serves (cluster.sh MERGE_GROUP_CANCELS_PRODUCTION), here all"},
	"DISPATCH_CANCEL_APP_CLIENT_ID": {"production's cancel App's client id (value at source)", infraGCP + "1071 (mergeGroupCancel's app client id)",
		"secretKeyRef dispatch-credentials/DISPATCH_CANCEL_APP_CLIENT_ID", "the run's throwaway cancel App, which the GitHub fake serves and counts apart"},
	"DISPATCH_CANCEL_APP_ID": {"production's cancelAppId, 5341240", "theorem-labs/agent-infra@d853f370 dispatch/Pulumi.prod.yaml:396 (cancelAppId); " + infraGCP + "1071",
		"5341240", "production's cancelAppId, as manifests/dispatch.yaml names it, under which the fake counts the cancel's calls apart"},
	"DISPATCH_CANCEL_APP_PEM_B64": {"production's cancel App key, from a synced Secret", infraGCP + "1071-1072",
		"secretKeyRef dispatch-credentials/DISPATCH_CANCEL_APP_PEM_B64", "the run's throwaway cancel App key, which the GitHub fake checks no signature of"},
	"DISPATCH_SERVER_URL":     {"production's origin (value at source)", infraGCP + "955", "http://dispatch.__NAMESPACE__.svc:8766", "the copy's Service, the one origin its callers reach"},
	"DISPATCH_LISTEN_HOST":    {"0.0.0.0", infraGCP + "980", "0.0.0.0", whyProductions},
	"NATS_URLS":               {"production's hub in the cluster (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:152; " + infraGCP + "981", "nats://nats.__NAMESPACE__.svc:4222", "the copy's own NATS"},
	"ENVOY_ALLOW_REMOTE_NATS": {"1", infraGCP + "981", "1", whyProductions},
	"ENVOY_NATS_REPLICAS": {"3", agentInfra + "dispatch/Pulumi.prod.yaml:138-151, dispatch/main.go:1271; " + infraGCP + "987-989", "3",
		"production's, on the copy's three-pod hub"},
	"ENVOY_URL":                {"production's listener (URL at source)", infraGCP + "1007", "http://listener.__NAMESPACE__.svc:9020", "the copy's own listener"},
	"ENVOY_ACCOUNT_TOKEN_FILE": {"/var/run/secrets/envoy-listener/token", infraGCP + "1007, packages/envoy/infra/gcp/dispatch_listener.go:85-86", "/var/run/secrets/envoy-listener/token", "production's path, holding the token cluster.sh up minted for the copy's own issuer"},
	"ENVOY_TOKEN":              {"the listener's token, from production's Secret", infraGCP + "1007", "secretKeyRef listener-credentials/ENVOY_API_TOKEN", "the run's own listener token"},
	"DISPATCH_AGENT_SECRETS_URL": {"production's secrets broker (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:35, dispatch/main.go:3641; " + infraGCP + "1014-1020",
		"http://stub-broker.__NAMESPACE__.svc:8781", "loadgen stub-broker, which cluster.sh up starts on every run, since production's Dispatch called its broker on the named day (broker-calls-2026-11-30.json, TestTheBrokerStandInStandsForTheDaysBrokerCalls)"},
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {"/var/run/secrets/dispatch/agent-secrets-account-token", infraGCP + "1020",
		"/var/run/secrets/stub-broker/token", "the run's throwaway token, from the run's Secret, which the stand-in checks: production's is a token the cluster projects for the broker's audience, which no issuer of the copy mints"},
	"DISPATCH_APP_CLIENT_ID":  {"production's App (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:389; " + infraGCP + "1047-1050", "secretKeyRef dispatch-credentials/DISPATCH_APP_CLIENT_ID", "the run's throwaway App, which the GitHub fake serves"},
	"DISPATCH_APP_ID":         {"5341305", agentInfra + "dispatch/Pulumi.prod.yaml:388; " + infraGCP + "1050", "5341305", "production's, which the copy's listener names too"},
	"DISPATCH_APP_PEM_B64":    {"production's App key, from a synced Secret", infraGCP + "1050", "secretKeyRef dispatch-credentials/DISPATCH_APP_PEM_B64", "the run's throwaway App key, which the GitHub fake checks no signature of"},
	"DISPATCH_VERDICT_APP_ID": {"5341240", agentInfra + "dispatch/Pulumi.prod.yaml:566; " + infraGCP + "1053-1055", "5341240", whyProductions},
	"DISPATCH_MERGE_WINDOW_WORKER_URL": {"production's merge-window worker's Service (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:200; " + infraGCP + "901-903",
		"http://stub-merge-window.__NAMESPACE__.svc:8780", "loadgen stub-merge-window, which answers each question clean: production's worker fetches the repositories' commits from GitHub, which the copy cannot reach"},
	"DISPATCH_MERGE_WINDOW_REPOS": {"cybermonklabs/legion,theorem-labs/agent-infra", agentInfra + "dispatch/Pulumi.prod.yaml:201-203; " + infraGCP + "904-906",
		"cybermonklabs/legion,theorem-labs/agent-infra", "production's repositories that the fake serves (cluster.sh MERGE_WINDOW_REPOS_PRODUCTION), here both"},
	"DISPATCH_MERGE_BOT_MODES":       {"cybermonklabs/legion=off", agentInfra + "dispatch/Pulumi.prod.yaml:218-219; " + infraGCP + "910-912", "cybermonklabs/legion=off", whyProductions},
	"DISPATCH_MERGE_BOT_GROUP_SIZES": {"cybermonklabs/legion=8", agentInfra + "dispatch/Pulumi.prod.yaml:220-221; " + infraGCP + "913-915", "cybermonklabs/legion=8", whyProductions},
	"DISPATCH_EMBEDDER":              {"azure", agentInfra + "dispatch/Pulumi.prod.yaml:437; " + infraGCP + "1074-1077", "azure", "production's form, against the stub embedder"},
	"DISPATCH_AZURE_EMBED_ENDPOINT": {"production's Azure AI Foundry endpoint (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:437; " + infraGCP + "1078",
		"https://stub-embed.__NAMESPACE__.svc:8443", "loadgen stub-embed in the runner pod, whose certificate SSL_CERT_FILE names"},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": {"1000000", agentInfra + "dispatch/Pulumi.prod.yaml:441; " + infraGCP + "1079", "1000000", "production's quota, so the pacer is no kinder than production's"},
	"DISPATCH_ANSWERER": {"azure", agentInfra + "dispatch/Pulumi.prod.yaml:449,469; " + infraGCP + "1094-1103", "endpoint",
		"the stand-in's form: production's azure form signs in at Microsoft Entra, a host no setting points elsewhere (copyAnswererSettings)"},
	"DISPATCH_CHAT_ENDPOINT": {"none: production answers in the azure form", agentInfra + "dispatch/Pulumi.prod.yaml:449; " + infraGCP + "1111-1117",
		"https://stub-chat.__NAMESPACE__.svc:8444/models", "the stand-in's Service, in the endpoint form (copyAnswererSettings)"},
	"DISPATCH_CHAT_MODEL": {"none: production names grok-4.7 as its azureChatDeployment", agentInfra + "dispatch/Pulumi.prod.yaml:469; " + infraGCP + "1117",
		"grok-4.7", "production's deployment, which every call names and the pacer keys the deployment by (copyAnswererSettings)"},
	"DISPATCH_CHAT_TOKEN_FILE": {"none: the azure form takes no token", infraGCP + "1119-1125", "/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, from the run's Secret (copyAnswererSettings)"},
	"DISPATCH_PPROF_PORT":      {"6060", agentInfra + "dispatch/Pulumi.prod.yaml:381; " + infraGCP + "1162-1165", "6060", whyProductions},
}

// copyOtherRenderedSettings are the settings production's Dispatch takes from agent-infra's own
// program, each with production's value, its source, and the copy's value and why.
var copyOtherRenderedSettings = map[string]otherRendered{
	"DISPATCH_FILE_STORE_BUCKET": {"an external Google Cloud Storage bucket (URI at source)", agentInfra + "dispatch/Pulumi.prod.yaml:493, dispatch/main.go:853-856,2030-2032,2301-2323",
		"gs://dispatch-copy-files", "the bucket of loadgen stub-file-store, which the copy's own Cloud Storage client reaches (copyStandInSettings): each upload's bytes go to it, and each version whose row holds no bytes, given generated bytes of its recorded size by loadgen file-store-rewrite, is read from it, every call after the stated fallback, since production's record of the bucket holds no answer time"},
	"DISPATCH_LARGE_FILE_STORAGE": {"a sentence naming production's store for a file over 25 MiB (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:495-503, dispatch/main.go:857-861,2033-2035,2325-2354",
		"", "it changes only the words of the 413 that refuses an upload over 25 MiB, which then tells the caller to split the file; production's value names a private store, which stays out of this public repository"},
	"DISPATCH_REVIEWER_APP_ID": {"production's reviewer GitHub App id (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:560, dispatch/main.go:863-866,2036-2038,2646-2660",
		"", "production's verdict App under its former name, which the server reads only while DISPATCH_VERDICT_APP_ID is unset; it names an App of production's, which the copy's GitHub, the fake, does not serve"},
	"DISPATCH_SEARCH_FILL": {"on", agentInfra + "dispatch/Pulumi.prod.yaml:580, dispatch/main.go:2047-2049,2733-2746",
		"", "unset is on, the server's default, so the copy runs the keyword fill as production does"},
	"DISPATCH_PROOF_ORIGINS": {"production's tailnet origin, in-cluster Service origin and central gateway origin (values at source)",
		agentInfra + "dispatch/Pulumi.prod.yaml:6,8,22, dispatch/main.go:362-373,430-437,2119-2123,2671-2700, shared/dispatch/dispatch.go:7,84-89",
		"", "the origins of production's tailnet and of its in-cluster callers, Legion's daemons, which call no copy; the load generator calls the copy at DISPATCH_SERVER_URL's origin, which needs no entry"},
	"DISPATCH_RUM_APPLICATION_ID": {"an optional reference to the production RUM application-id Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:220-223,2131-2135,2614-2636",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_CLIENT_TOKEN": {"an optional reference to the production RUM client-token Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:220-223,2131-2135,2614-2636",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_SITE": {"us3.datadoghq.com", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2131-2135,2614-2636",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_ENV": {"prod", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2131-2135,2614-2636",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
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
}

// unrendered is a setting production sets nowhere: the copy's value, "" where it sets none, and
// why.
type unrendered struct{ copy, why string }

// The reasons many settings production sets nowhere share.
const (
	whyDefault = "production sets none, so the server's default applies, in production and in the copy alike"
	whyTest    = "a test process's setting, which production sets none of"
	whyLocal   = "a local harness's setting, which no deployment sets"
)

// copyUnrenderedSettings are the settings the server reads that neither production's infra/gcp
// render nor another of production's renderers sets.
var copyUnrenderedSettings = map[string]unrendered{
	"DISPATCH_APP_NAME":                          {"", whyDefault},
	"DISPATCH_APP_SLUG":                          {"", whyDefault},
	"DISPATCH_AZURE_EMBED_KEY":                   {"secretKeyRef dispatch-credentials/STUB_EMBED_KEY", "the stub embedder's throwaway key, from each replay-mix's start (# @stubembed): production's azure embedder takes a key file from Secret Manager (DISPATCH_AZURE_EMBED_KEY_FILE, copySettingExceptions), which the copy has no volume for"},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD":        {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE":   {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":            {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_URL":                    {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLOSE_PULL_REQUESTS":               {"", whyDefault},
	"DISPATCH_DEV_EMBEDDER":                      {"", whyLocal},
	"DISPATCH_DEV_SIGNIN":                        {"", whyLocal},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":             {"", whyLocal},
	"DISPATCH_FINAL_METRICS_LOG":                 {"1", "the load test's series, which each Dispatch pod writes to its log at shutdown and replay-mix reads into judge-input.json"},
	"DISPATCH_GITHUB_API_BASE":                   {"http://github-fake.__NAMESPACE__.svc:9022", "the GitHub fake under --github-fake (# @githubfake), in place of GitHub, which the copy may not call; production sets none and calls GitHub's API"},
	"DISPATCH_GITHUB_WEB_ORIGIN":                 {"", whyDefault},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":           {"", "header identity is for the local stack (stack.sh, results-load.sh), the VM driver (vm/vm.sh) and the tests that start Dispatch so; the copy signs its people in with Google, as production does"},
	"DISPATCH_INSECURE_COOKIE":                   {"", whyDefault},
	"DISPATCH_LISTEN_FD":                         {"", whyDefault},
	"DISPATCH_MAX_DOC_CONNECTIONS":               {"", whyDefault},
	"DISPATCH_MAX_LIVE_ROOMS":                    {"", whyDefault},
	"DISPATCH_MEANING_FILL_DUTY":                 {"", whyDefault},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": {"", whyDefault},
	"DISPATCH_MERGE_BOT_RETRY_RECORD":            {"", whyDefault},
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID":      {"", whyDefault},
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":       {"", whyDefault},
	"DISPATCH_MODEL_DEPLOYMENT_QUOTAS":           {"grok-4.7=1000000", "production's quota of the answerer's deployment (azureChatTokensPerMinute), which the copy's endpoint form states no setting of, so the pacer is no kinder than production's"},
	"DISPATCH_NATS_DISABLED":                     {"", whyDefault},
	"DISPATCH_NEW_ISSUE_LABEL":                   {"", whyDefault},
	"DISPATCH_NEW_ISSUE_SESSION":                 {"", whyDefault},
	"DISPATCH_PORT":                              {"", whyDefault},
	"DISPATCH_PROJECT_REPOSITORY_READERS":        {"", whyDefault},
	"DISPATCH_REDELIVERY_HOOK":                   {"", "production sets none: agent-infra's program renders it only for an App other than production's (dispatch/Pulumi.prod.yaml:388, dispatch/main.go:2042-2046, dispatch/oldappsweep.go:59,158-165 at d20bd5f8)"},
	"DISPATCH_REVIEWER_RULES":                    {"", whyDefault},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":  {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":        {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_SEARCH_HEDGE_AFTER":                {"", "production sets none: agent-infra's program renders it only for its config key searchHedgeAfter, which production's stack sets not (dispatch/main.go:2050-2052,2766-2778 at d20bd5f8)"},
	"DISPATCH_SIGNIN_GROUP":                      {"", whyDefault},
	"DISPATCH_SPEC_ROOTS":                        {"", whyDefault},
	"DISPATCH_TEXT_TREE_FILL":                    {"", whyDefault},
	"DISPATCH_WEB_DIST":                          {"", whyDefault},
	"ENVOY_ACCOUNT_GOOGLE_AUDIENCE":              {"", whyDefault},
	"ENVOY_SESSION_GONE_HORIZON":                 {"", whyDefault},
	"ENVOY_SESSION_LIVE_WINDOW":                  {"", whyDefault},
	"NATS_NKEY_SEED":                             {"", whyDefault},
	"NATS_SERVICE_GOOGLE_AUDIENCE":               {"", whyDefault},
	"XDG_CONFIG_HOME":                            {"", whyDefault},

	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START":       {"", whyTest},
	"DISPATCH_TEST_BROKER_IAM_URL":                     {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_AT_START":              {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":              {"", whyTest},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE":         {"", whyTest},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF":              {"", whyTest},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES":             {"", whyTest},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT":              {"", whyTest},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT":         {"", whyTest},
	"DISPATCH_TEST_CREATE_STAGED":                      {"", whyTest},
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL":            {"", whyTest},
	"DISPATCH_TEST_DEFINE_BOUND":                       {"", whyTest},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL":        {"", whyTest},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET":                  {"", whyTest},
	"DISPATCH_TEST_EMBEDDER_OFF":                       {"", whyTest},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE":                {"", whyTest},
	"DISPATCH_TEST_GOING_FROZEN_SEARCH":                {"", whyTest},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":               {"", whyTest},
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":              {"", whyTest},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP":                {"", whyTest},
	"DISPATCH_TEST_HOOKS":                              {"", whyTest},
	"DISPATCH_TEST_HORIZON_STALL_AFTER":                {"", whyTest},
	"DISPATCH_TEST_HORIZON_WARN_EVERY":                 {"", whyTest},
	"DISPATCH_TEST_HTTP_DRAIN":                         {"", whyTest},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":           {"", whyTest},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL":         {"", whyTest},
	"DISPATCH_TEST_MARK_WAIT":                          {"", whyTest},
	"DISPATCH_TEST_MERGE_BOT_FAST":                     {"", whyTest},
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
	"DISPATCH_TEST_PLANT_ITEM":                         {"", whyTest},
	"DISPATCH_TEST_POOL_BUDGET":                        {"", whyTest},
	"DISPATCH_TEST_POOL_IDLE":                          {"", whyTest},
	"DISPATCH_TEST_PROCESS_HEARTBEAT":                  {"", whyTest},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET":          {"", whyTest},
	"DISPATCH_TEST_RECONCILE_AT_START":                 {"", whyTest},
	"DISPATCH_TEST_REDELIVERY_INTERVAL":                {"", whyTest},
	"DISPATCH_TEST_ROSTER_UNCACHED":                    {"", whyTest},
	"DISPATCH_TEST_ROUTE_DELAY":                        {"", whyTest},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL":                   {"", whyTest},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN":                  {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":           {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":           {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":        {"", whyTest},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":          {"", whyTest},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND":            {"", whyTest},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":                 {"", whyTest},
	"DISPATCH_TEST_SETTLE_DELAY":                       {"", whyTest},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":             {"", whyTest},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL":                {"", whyTest},
}

// copyHubSizeExceptions are the copy hub's sizes that do not follow production's rule (infra/gcp
// hubSizing), by production's input, each with its reason. maxFileStoreGb follows the rule
// (TestTheCopysHubFileStoreHoldsTheTopologysStreams), so it is no exception.
var copyHubSizeExceptions = map[string]string{
	"diskSizeGb": "the copy's claims hold the run's own writes, not production's retention, for which production's claim is ⌈maxFileStoreGb / 0.9⌉. " +
		"At multiple 1 the topology's measured loads write revision 84.73/s × 11,652 B, workflow_job 27.01/s × 10,615 B and workflow_run 3.10/s × 24,963 B, 1,351,454 B/s rounded up; " +
		"a run writes them at --background-multiple M over its pre-window phase T and at --rate-multiple R over the window's 30 s warm-up and its --duration W, " +
		"so cluster.sh sizes each claim ⌈1,351,454 × (R × (30 + W) + M × T) / 0.8⌉ bytes in whole GiB under the store watch's 80% stop line, " +
		"never below 20 GiB for NATS's own state, the KV buckets and the Raft logs; up alone makes the 114 GiB default (R = M = 10, T = W = 1 h: 91.0 GiB of writes); " +
		"tenfold sizes the claims from its own inputs, up refuses claims the namespace's quota cannot hold beside the Postgres claim, " +
		"and replay-mix refuses a run its copy's claims cannot hold. " +
		"With max_file_store above the claim the disk can fill before a stream's limit holds, so the store watch stops the run, naming the pod, its use and its claim, once a claim passes 80%",
}

// copyHubRunMultiple and copyHubRunSeconds are the run the default hub claim, the claim of up alone,
// holds: tenfold at --rate-multiple 10 and --background-multiple 10, over a pre-window phase of an
// hour, the window's 30 s warm-up and a window of an hour.
const (
	copyHubRunMultiple = 10
	copyHubRunSeconds  = 3600 + 30 + 3600
)

// copyHubStopShare is the store watch's stop line, the share of a claim past which it stops the run
// (cluster.sh's HUB_STORE_STOP_PCT).
var copyHubStopShare = big.NewRat(4, 5)

var (
	hubMaxFileStore = regexp.MustCompile(`(?m)^\s+"max_file_store": ([0-9]+)Gi,$`)
	hubReplicas     = regexp.MustCompile(`(?m)^kind: StatefulSet\n(?:.*\n)*?  replicas: ([0-9]+)$`)
)

// clusterShInt is cluster.sh's whole-number setting NAME, as its own line `NAME=N` sets it.
func clusterShInt(t *testing.T, script []byte, name string) int64 {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + name + `=([0-9]+)$`).FindSubmatch(script)
	if m == nil {
		t.Fatalf("cluster.sh sets no %s=N", name)
	}
	n, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// copyHub is the copy hub as manifests/nats.yaml renders it, JetStream's max_file_store in GiB and
// its pods, and the default claim cluster.sh fills each pod's claim with (HUB_CLAIM_DEFAULT_GI),
// since the render leaves the claim to cluster.sh (__NATS_CLAIM__).
func copyHub(t *testing.T) (store, claim, pods int64) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", "nats.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		re   *regexp.Regexp
		into *int64
		what string
	}{{hubMaxFileStore, &store, "a max_file_store in Gi"}, {hubReplicas, &pods, "a StatefulSet's replicas"}} {
		m := v.re.FindSubmatch(body)
		if m == nil {
			t.Fatalf("manifests/nats.yaml renders no %s", v.what)
		}
		if *v.into, err = strconv.ParseInt(string(m[1]), 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	if !regexp.MustCompile(`(?m)^\s+storage: __NATS_CLAIM__$`).Match(body) {
		t.Fatal("manifests/nats.yaml renders no claim of __NATS_CLAIM__, which cluster.sh fills with each run's hub claim")
	}
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return store, clusterShInt(t, script, "HUB_CLAIM_DEFAULT_GI"), pods
}

// productionHubStoreRule is production's file store rule (infra/gcp clusteredHubStoreBytes): a
// stream of byte limit L takes L, the Raft log's headroom on L and the KV buckets' budget. It reads
// the headroom and the budget from infra/gcp, so a change of either there moves the copy's need.
func productionHubStoreRule(t *testing.T) (headroom, kv *big.Rat) {
	t.Helper()
	path := filepath.Join("..", "infra", "gcp", "clusteredhub.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]*big.Rat{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if (name.Name == "clusteredHubRaftHeadroom" || name.Name == "clusteredHubKVBytes") && i < len(vs.Values) {
					values[name.Name] = ratOf(t, fset, src, vs.Values[i])
				}
			}
		}
	}
	headroom, kv = values["clusteredHubRaftHeadroom"], values["clusteredHubKVBytes"]
	if headroom == nil || kv == nil {
		t.Fatalf("%s declares no clusteredHubRaftHeadroom or no clusteredHubKVBytes, the two numbers of production's file store rule", path)
	}
	return headroom, kv
}

// ratOf is the big.Rat expr makes, big.NewRat(a, b) or new(big.Rat).SetInt64(n), each argument a
// constant expression.
func ratOf(t *testing.T, fset *token.FileSet, src []byte, expr ast.Expr) *big.Rat {
	t.Helper()
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			switch {
			case sel.Sel.Name == "NewRat" && len(call.Args) == 2:
				return big.NewRat(constantInt(t, fset, src, call.Args[0]), constantInt(t, fset, src, call.Args[1]))
			case sel.Sel.Name == "SetInt64" && len(call.Args) == 1:
				return new(big.Rat).SetInt64(constantInt(t, fset, src, call.Args[0]))
			}
		}
	}
	t.Fatalf("%s is neither big.NewRat nor SetInt64 of constants, which is all this test reads", fset.Position(expr.Pos()))
	return nil
}

// constantInt is the integer constant expression expr, as Go evaluates it.
func constantInt(t *testing.T, fset *token.FileSet, src []byte, expr ast.Expr) int64 {
	t.Helper()
	text := string(src[fset.Position(expr.Pos()).Offset:fset.Position(expr.End()).Offset])
	tv, err := gotypes.Eval(fset, nil, token.NoPos, text)
	if err != nil || tv.Value == nil || tv.Value.Kind() != constant.Int {
		t.Fatalf("%s, %q, is no integer constant: %v", fset.Position(expr.Pos()), text, err)
	}
	n, exact := constant.Int64Val(tv.Value)
	if !exact {
		t.Fatalf("%s, %q, is past an int64", fset.Position(expr.Pos()), text)
	}
	return n
}

// topologyFileLimits is L, the byte limits of the topology's rows on file storage summed: each
// stream's and each bucket's that has one. A bucket with none sits in the KV buckets' budget; a
// stream with none is refused, since no file store holds it to a limit.
func topologyFileLimits(t *testing.T) *big.Rat {
	t.Helper()
	total := new(big.Rat)
	for _, s := range topology.Declared() {
		c := s.Config()
		if c.Storage != natsgo.FileStorage {
			continue
		}
		switch {
		case c.MaxBytes > 0:
			total.Add(total, new(big.Rat).SetInt64(c.MaxBytes))
		case s.Stream != nil:
			t.Errorf("the topology's stream %s has no byte limit, so no file store holds it to production's rule", s.Name())
		}
	}
	return total
}

var gibibyte = big.NewRat(1<<30, 1)

// ceilGi is bytes in whole GiB, rounded up.
func ceilGi(bytes *big.Rat) int64 {
	q := new(big.Rat).Quo(bytes, gibibyte)
	n := new(big.Int).Quo(q.Num(), q.Denom())
	if new(big.Rat).SetInt(n).Cmp(q) < 0 {
		n.Add(n, big.NewInt(1))
	}
	return n.Int64()
}

// TestTheCopysHubFileStoreHoldsTheTopologysStreams: the copy hub's max_file_store is at least what
// production's rule gives the topology's streams on file storage at their byte limits, the streams
// the copy's listener and Dispatch make: S = L + the Raft log's headroom on L + the KV buckets'
// budget. JetStream reserves each stream's limit on every replica against max_file_store, so a
// store below S refuses a stream's placement for want of storage, which production's does not.
func TestTheCopysHubFileStoreHoldsTheTopologysStreams(t *testing.T) {
	headroom, kv := productionHubStoreRule(t)
	limits := topologyFileLimits(t)
	need := new(big.Rat).Mul(limits, new(big.Rat).Add(big.NewRat(1, 1), headroom))
	need.Add(need, kv)
	needGi := ceilGi(need)
	store, _, _ := copyHub(t)
	if store < needGi {
		t.Errorf("manifests/nats.yaml's max_file_store is %dGi, %dGi short of the %dGi production's rule gives the topology's streams on file storage: "+
			"%s GiB of byte limits, the Raft log's %s of them and the KV buckets' %s GiB; set config.jetstream.fileStore.maxSize in cluster/nats-values.yaml and render it again (render-nats.sh)",
			store, needGi-store, needGi, new(big.Rat).Quo(limits, gibibyte).FloatString(2), headroom.FloatString(2), new(big.Rat).Quo(kv, gibibyte).FloatString(2))
	}
}

// TestTheCopysHubClaimsHoldARunAtTenTimes: cluster.sh sizes each run's hub claims, a named exception
// (copyHubSizeExceptions), from the topology's measured loads at multiple 1 (HUB_WRITE_BYTES_PER_SECOND,
// each load's rate times its size, rounded up) and the window's warm-up (HUB_WARMUP_SECONDS, the
// -warmup replay-mix gives loadgen run); its default claim, up alone's, holds the run of
// copyHubRunMultiple over copyHubRunSeconds under the store watch's stop line; and that default is
// not production's ⌈max_file_store / 0.9⌉, or the exception names nothing.
func TestTheCopysHubClaimsHoldARunAtTenTimes(t *testing.T) {
	perSecond := new(big.Rat)
	for _, s := range topology.Declared() {
		if s.Limit == nil {
			continue
		}
		for _, l := range s.Limit.Loads {
			rate, rateOK := new(big.Rat).SetString(l.Rate.Value)
			size, sizeOK := new(big.Rat).SetString(l.Size.Value)
			if !rateOK || !sizeOK {
				t.Fatalf("%s's load %s has a rate %q or a size %q that is no number", s.Name(), l.Kind, l.Rate.Value, l.Size.Value)
			}
			perSecond.Add(perSecond, rate.Mul(rate, size))
		}
	}
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	ceilPerSecond := new(big.Int).Quo(perSecond.Num(), perSecond.Denom())
	if new(big.Rat).SetInt(ceilPerSecond).Cmp(perSecond) < 0 {
		ceilPerSecond.Add(ceilPerSecond, big.NewInt(1))
	}
	if got := clusterShInt(t, script, "HUB_WRITE_BYTES_PER_SECOND"); got != ceilPerSecond.Int64() {
		t.Errorf("cluster.sh's HUB_WRITE_BYTES_PER_SECOND is %d, not the topology's measured loads at multiple 1, %s B/s rounded up, %d", got, perSecond.FloatString(2), ceilPerSecond)
	}
	if warm := clusterShInt(t, script, "HUB_WARMUP_SECONDS"); !strings.Contains(string(script), `warmup=${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}`) ||
		!strings.Contains(string(script), `-warmup "$warmup" ${warmup_end[@]+"${warmup_end[@]}"} -grace 20s`) {
		t.Errorf("cluster.sh's HUB_WARMUP_SECONDS is %d, and replay-mix's loadgen run does not take it as -warmup where --warmup is not given", warm)
	}
	writes := new(big.Rat).Mul(perSecond, big.NewRat(copyHubRunMultiple*copyHubRunSeconds, 1))
	needGi := ceilGi(new(big.Rat).Quo(writes, copyHubStopShare))
	store, claim, _ := copyHub(t)
	if claim < needGi {
		t.Errorf("cluster.sh's default hub claim is %dGi, %dGi short of the %dGi a run writes at %d times (%s B/s at multiple 1 over %d s, %s GiB) under the store watch's %s stop line: raise HUB_CLAIM_DEFAULT_GI",
			claim, needGi-claim, needGi, copyHubRunMultiple, perSecond.FloatString(0), copyHubRunSeconds, new(big.Rat).Quo(writes, gibibyte).FloatString(2), copyHubStopShare.FloatString(2))
	}
	if _, ok := copyHubSizeExceptions["diskSizeGb"]; !ok {
		t.Error("copyHubSizeExceptions names no diskSizeGb, the hub claim the copy sizes apart from production's rule")
	}
	if production := (store*10 + 8) / 9; claim == production {
		t.Errorf("the default hub claim is production's %dGi, ⌈max_file_store / 0.9⌉, so copyHubSizeExceptions names a size the copy does not set apart", production)
	}
}

// TestTheStoreWatchReadsEachHubPodAtTheClaimsStopLine: cluster.sh's store watch reads each pod of
// the hub manifests/nats.yaml renders, the pods the judge's hub_store lines name, and stops the run
// past the stop line the claims are sized under.
func TestTheStoreWatchReadsEachHubPodAtTheClaimsStopLine(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, pods := copyHub(t)
	want := make([]string, pods)
	for i := range want {
		want[i] = fmt.Sprintf("nats-%d", i)
	}
	if got := regexp.MustCompile(`(?m)^HUB_PODS=\((.*)\)$`).FindSubmatch(script); got == nil || string(got[1]) != strings.Join(want, " ") {
		t.Errorf("cluster.sh's HUB_PODS is %q, not the %d pods of manifests/nats.yaml's StatefulSet, %v", got, pods, want)
	}
	if !slices.Equal(hubStorePods, want) {
		t.Errorf("the judge's hub_store lines name %v, not the %d pods of manifests/nats.yaml's StatefulSet, %v", hubStorePods, pods, want)
	}
	pct := new(big.Rat).Mul(copyHubStopShare, big.NewRat(100, 1))
	if got := regexp.MustCompile(`(?m)^HUB_STORE_STOP_PCT=([0-9]+)$`).FindSubmatch(script); got == nil || string(got[1]) != pct.RatString() {
		t.Errorf("cluster.sh's HUB_STORE_STOP_PCT is %q, not the %s%% stop line the hub claims are sized under", got, pct.RatString())
	}
}
