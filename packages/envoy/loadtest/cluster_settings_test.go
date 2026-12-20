package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// copySettingExceptions are the settings production's Dispatch renders that the copy's sets not,
// each with its reason. Every other setting production renders (infra/gcp's app container, read by
// productionDispatchSettings) the copy's dispatch.yaml sets.
var copySettingExceptions = map[string]string{
	// Who a caller is: the copy reads a person from a header the load generator sends
	// (DISPATCH_IDENTITY=header:X-Dispatch-User), as no browser signs in to the copy.
	"DISPATCH_SIGNIN_CLIENT_SECRET":       "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_ISSUER":              "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_CLIENT_ID":           "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_DOMAIN":              "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_OUTSIDE":             "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_WORKSPACE_DOMAINS":   "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with Google",
	"DISPATCH_SIGNIN_PASSKEY":             "the copy reads people from a header (DISPATCH_IDENTITY): no browser signs in with a passkey",
	"DISPATCH_IAP_AUDIENCE":               "the copy reads people from a header (DISPATCH_IDENTITY), behind no IAP door",
	"DISPATCH_SERVED_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_FORMER_ORIGINS":             "the copy's callers reach it at its Service alone, from no browser origin",
	"DISPATCH_OUTSIDE_ORIGIN":             "the copy's callers reach it at its Service alone, from no outside origin",
	"DISPATCH_TRUSTED_PROXY_RANGES":       "the copy's callers reach it at its Service alone, through no proxy",
	"DISPATCH_CONVERSATION_FRAME_ORIGINS": "the copy's callers reach it at its Service alone, framed by no page",
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET":  "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":   "a person links a GitHub account in a browser's OAuth flow, which no copy runs",
	"DISPATCH_OIDC_ISSUER":                "it admits the projected tokens of production's clusters (the secrets broker's judge), which call no copy",
	"DISPATCH_OIDC_AUDIENCE":              "it admits the projected tokens of production's clusters (the secrets broker's judge), which call no copy",
	// Production's services, which no copy may reach.
	"DISPATCH_AGENT_SECRETS_URL":                "production's secrets broker, which no copy may reach",
	"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "production's secrets broker, which no copy may reach",
	"DISPATCH_BROKER_URL":                       "production's secrets broker, which no copy may reach; the merge bot needs it only in stage, drain or land mode, which production runs for no repository",
	"DISPATCH_BROKER_PROXY_URL":                 "production's secrets broker, which no copy may reach",
	"DISPATCH_BROKER_CA_FILE":                   "production's secrets broker, which no copy may reach",
	"DISPATCH_LEGION_STATE_TOKEN_DIR":           "each token is production's, bound to a production Legion daemon's URL, which no copy may call",
	"DISPATCH_LEGION_STATE_TOKEN_URLS":          "each token is production's, bound to a production Legion daemon's URL, which no copy may call",
	"DISPATCH_AZURE_CHAT_ENDPOINT":              "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy answers in the endpoint form (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_DEPLOYMENT":            "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy answers in the endpoint form, its DISPATCH_CHAT_MODEL this deployment (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE":     "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the copy's DISPATCH_MODEL_DEPLOYMENT_QUOTAS paces the endpoint form at this quota (copyAnswererSettings)",
	"DISPATCH_AZURE_CHAT_API_VERSION":           "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the endpoint form sends no api-version, which the stand-in does not read",
	"DISPATCH_AZURE_CHAT_SCOPE":                 "the azure form of the answerer, which signs in keylessly at Microsoft Entra, a host no setting points elsewhere; the endpoint form asks Entra for no token",
	"DISPATCH_AZURE_TENANT_ID":                  "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_CLIENT_ID":                  "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":       "Azure's keyless sign-in at Microsoft Entra, a host no setting points elsewhere; the copy's stub embedder takes a key (DISPATCH_AZURE_EMBED_KEY) and its answerer the endpoint form's token file",
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":           "the stub embedder serves one embeddings route, which a deployment name would only select",
	"DISPATCH_AZURE_EMBED_KEY_FILE":             "the copy gives its stub embedder's throwaway key as DISPATCH_AZURE_EMBED_KEY from the run's Secret",
	// The copy's NATS and listener are its own.
	"NATS_SERVICE_TOKEN_FILE": "the copy's NATS runs without auth",
	"NATS_NKEY_SEED_FILE":     "the copy's NATS runs without auth",
	"ENVOY_NATS_SOCKS5_PROXY": "the copy's NATS is a Service of its own namespace, reached through no proxy",
	// The merge-group cancel acts on merge-group runs, which only a webhook reports.
	"DISPATCH_MERGE_GROUP_CANCELS":  "it acts on the merge-group workflow runs GitHub's webhooks report, and the copy's listener receives no webhook that reports one",
	"DISPATCH_CANCEL_APP_CLIENT_ID": "it acts on the merge-group workflow runs GitHub's webhooks report, and the copy's listener receives no webhook that reports one",
	"DISPATCH_CANCEL_APP_ID":        "it acts on the merge-group workflow runs GitHub's webhooks report, and the copy's listener receives no webhook that reports one",
	"DISPATCH_CANCEL_APP_PEM_B64":   "it acts on the merge-group workflow runs GitHub's webhooks report, and the copy's listener receives no webhook that reports one",
	// Production's stack gives none of these inputs (agent-infra dispatch/Pulumi.prod.yaml at
	// e25fd0b7), so production renders none.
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
// dispatch/Pulumi.prod.yaml at e25fd0b7: azureChatDeployment grok-4.7),
// and the certificate that stand-in serves on. copyUnrenderedSettings holds the deployment's quota.
var copyAnswererSettings = []struct{ name, value, why string }{
	{"DISPATCH_ANSWERER", "endpoint", "the stand-in's form: production's azure form signs in at Microsoft Entra, a host no setting points elsewhere, and needs the keyless sign-in, which the stub embedder's key form refuses beside it"},
	{"DISPATCH_CHAT_ENDPOINT", "https://stub-chat.__NAMESPACE__.svc:8444/models", "the stand-in's Service, with the /models base production's azureChatEndpoint has"},
	{"DISPATCH_CHAT_MODEL", "grok-4.7", "production's: its azureChatDeployment, which every call names and the pacer keys the deployment by"},
	{"DISPATCH_CHAT_TOKEN_FILE", "/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, mounted from the run's Secret"},
	{"SSL_CERT_DIR", "/var/run/stub-chat", "the stand-in's certificate, its own root, mounted from ConfigMap stub-chat-cert"},
}

var (
	manifestEnvValue  = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+value: (\S+)$`)
	manifestEnvSecret = regexp.MustCompile(`(?m)^\s+- name: ([A-Z][A-Z0-9_]*)\n\s+valueFrom:\n\s+secretKeyRef:\n\s+name: (\S+)\n\s+key: (\S+)$`)
)

// manifestValues are the values the copy's manifest name sets, by setting: a plain value as the
// string it sets, YAML's quotes, which a number's value needs, taken off; a value from a Secret as
// "secretKeyRef <secret>/<key>".
func manifestValues(t *testing.T, name string) map[string]string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", name))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, m := range manifestEnvValue.FindAllStringSubmatch(string(body), -1) {
		values[m[1]] = strings.Trim(m[2], `"`)
	}
	for _, m := range manifestEnvSecret.FindAllStringSubmatch(string(body), -1) {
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

// copyDispatchSettings is every setting a manifest of the copy's Dispatch names in any of its
// shapes (its database's, the GitHub fake's, the stub embedder's).
func copyDispatchSettings(t *testing.T, name string) map[string]bool {
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", name))
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]bool{}
	for _, m := range manifestEnvName.FindAllStringSubmatch(string(body), -1) {
		settings[m[1]] = true
	}
	return settings
}

// TestTheCopysDispatchSetsEachSettingProductionRenders: each setting production's Dispatch can be
// rendered with (infra/gcp's app container, read from its code) is one the copy's dispatch.yaml and
// its migrate Job set, or one copySettingExceptions names with its reason, so a setting production
// adds fails here by name; and an exception names only a setting production renders and the copy
// does not set.
func TestTheCopysDispatchSetsEachSettingProductionRenders(t *testing.T) {
	production := productionDispatchSettings(t)
	if len(production) < 40 {
		t.Fatalf("read %d settings of production's Dispatch, fewer than its app container renders: %v", len(production), slices.Sorted(maps.Keys(production)))
	}
	copied := copyDispatchSettings(t, "dispatch.yaml")
	if migrate := copyDispatchSettings(t, "dispatch-migrate.yaml"); !maps.Equal(copied, migrate) {
		t.Errorf("dispatch-migrate.yaml names the settings %v, dispatch.yaml %v", slices.Sorted(maps.Keys(migrate)), slices.Sorted(maps.Keys(copied)))
	}
	for _, name := range slices.Sorted(maps.Keys(production)) {
		_, excepted := copySettingExceptions[name]
		switch {
		case copied[name] && excepted:
			t.Errorf("the copy's Dispatch sets %s, which copySettingExceptions still names", name)
		case !copied[name] && !excepted:
			t.Errorf("production's Dispatch renders %s (infra/gcp), and the copy's dispatch.yaml neither sets it nor copySettingExceptions names it with its reason", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(copySettingExceptions)) {
		if !production[name] {
			t.Errorf("copySettingExceptions names %s, which production's Dispatch does not render", name)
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

// TestTheCopySetsTheSettingsOutsideProductionsInfraGCPRenderAsClassified: the copy's Dispatch and
// its migrate Job set each setting of copyOtherRenderedSettings and copyUnrenderedSettings to the
// value its row gives, and name none whose row gives "".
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
	for _, manifest := range []string{"dispatch.yaml", "dispatch-migrate.yaml"} {
		values, named := manifestValues(t, manifest), copyDispatchSettings(t, manifest)
		for _, name := range slices.Sorted(maps.Keys(want)) {
			row := want[name]
			switch {
			case row.copy == "" && named[name]:
				t.Errorf("%s sets %s, want it unset: %s", manifest, name, row.why)
			case row.copy != "" && values[name] != row.copy:
				t.Errorf("%s sets %s to %q, want %q: %s", manifest, name, values[name], row.copy, row.why)
			}
		}
	}
}

// otherRendered holds production's setting value and source, and the copy's value and reason.
// Deployment-specific endpoints and identifiers stay at the source pointer, not in this public
// test; "" as the copy's value means the copy leaves the setting unset.
type otherRendered struct{ production, source, copy, why string }

// agentInfra is where copyOtherRenderedSettings read production's values: agent-infra's Dispatch
// program at 5c695ab4. Its stackTransforms (dispatch/main.go:2022-2137) add
// each setting to the app container infra/gcp renders, where infra/gcp has no input for it.
const agentInfra = "theorem-labs/agent-infra@5c695ab4 "

// copyOtherRenderedSettings are the settings production's Dispatch takes from agent-infra's own
// program, each with production's value, its source, and the copy's value and why.
var copyOtherRenderedSettings = map[string]otherRendered{
	"DISPATCH_FILE_STORE_BUCKET": {"an external Google Cloud Storage bucket (URI at source)", agentInfra + "dispatch/Pulumi.prod.yaml:493, dispatch/main.go:2030-2032,2312-2317",
		"", "a difference from production, which no stand-in covers: production writes each file or image upload to an object store outside its database and streams from it each download of a version whose row holds no bytes; the copy, with no bucket, keeps each new upload's bytes in its Postgres (artifact_versions.content) and serves them from there, and refuses at once a download of a restored version whose bytes are in production's store (bytelessVersionRefusal), so its upload and download routes spend no store answer time"},
	"DISPATCH_LARGE_FILE_STORAGE": {"a sentence naming production's store for a file over 25 MiB (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:495-503, dispatch/main.go:857-861,2033-2034,2325-2333",
		"", "it changes only the words of the 413 that refuses an upload over 25 MiB, which then tells the caller to split the file; production's value names a private store, which stays out of this public repository"},
	"DISPATCH_REVIEWER_APP_ID": {"production's reviewer GitHub App id (value at source)", agentInfra + "dispatch/Pulumi.prod.yaml:560, dispatch/main.go:2036-2038,2654-2659",
		"", "production's verdict App under its former name, which the server reads only while DISPATCH_VERDICT_APP_ID is unset; it names an App of production's, which the copy's GitHub, the fake, does not serve"},
	"DISPATCH_SEARCH_FILL": {"on", agentInfra + "dispatch/Pulumi.prod.yaml:580, dispatch/main.go:2047-2049,2741-2746",
		"", "unset is on, the server's default, so the copy runs the keyword fill as production does"},
	"DISPATCH_PROOF_ORIGINS": {"production's tailnet origin, in-cluster Service origin and central gateway origin (values at source)",
		agentInfra + "dispatch/Pulumi.prod.yaml:6,8,22, dispatch/main.go:365-373,435,2120-2123,2680-2681, shared/dispatch/dispatch.go:7-8,88-89",
		"", "the origins of production's tailnet and of its in-cluster callers, Legion's daemons, which call no copy; the load generator calls the copy at DISPATCH_SERVER_URL's origin, which needs no entry"},
	"DISPATCH_RUM_APPLICATION_ID": {"an optional reference to the production RUM application-id Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:221-223,2133-2135,2616-2645",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_CLIENT_TOKEN": {"an optional reference to the production RUM client-token Secret key (reference at source)", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:221-223,2133-2135,2616-2645",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_SITE": {"us3.datadoghq.com", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2133-2135,2616-2645",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_RUM_ENV": {"prod", agentInfra + "dispatch/Pulumi.prod.yaml:22, dispatch/main.go:2133-2135,2616-2645",
		"", "Datadog browser RUM, which only a browser's page sends; the copy's callers are the load generator, no browser"},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND": {"anthropic", agentInfra + "dispatch/Pulumi.prod.yaml:543, dispatch/main.go:2066-2068,2478-2498",
		"anthropic", "production's: Anthropic Messages, which the model gateway and the stand-in serve"},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT": {"the in-cluster model gateway's HTTP endpoint (URL at source)", agentInfra + "dispatch/Pulumi.prod.yaml:544, dispatch/main.go:2066-2068,2478-2498",
		"https://stub-chat.__NAMESPACE__.svc:8444", "the stand-in's Service, whose /v1/messages stands in for the model gateway's, over https on the certificate SSL_CERT_DIR trusts"},
	"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT": {"claude-opus-5-5", agentInfra + "dispatch/Pulumi.prod.yaml:545, dispatch/main.go:2066-2068,2478-2498",
		"claude-opus-5-5", "production's: every call names it, and the pacer keys the deployment by it"},
	"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": {"the model gateway's mounted API-key file (path at source)", agentInfra + "dispatch/Pulumi.prod.yaml:546, dispatch/main.go:2066-2068,2478-2498",
		"/var/run/secrets/stub-chat/token", "the stand-in's: the run's throwaway token, mounted from the run's Secret, which the stand-in takes as the x-api-key"},
	"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": {"200000", agentInfra + "dispatch/Pulumi.prod.yaml:547, dispatch/main.go:2066-2068,2478-2498",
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
	"DISPATCH_AZURE_EMBED_KEY":                   {"secretKeyRef dispatch-credentials/STUB_EMBED_KEY", "the stub embedder's throwaway key, under replay-mix --background-multiple (# @stubembed): production's azure embedder takes a key file from Secret Manager (DISPATCH_AZURE_EMBED_KEY_FILE, copySettingExceptions), which the copy has no volume for"},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD":        {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE":   {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":            {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLICKHOUSE_URL":                    {"", "production sets no ClickHouse event store, so the copy has none either"},
	"DISPATCH_CLOSE_PULL_REQUESTS":               {"", whyDefault},
	"DISPATCH_DEV_EMBEDDER":                      {"", whyLocal},
	"DISPATCH_DEV_SIGNIN":                        {"", whyLocal},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY":             {"", whyLocal},
	"DISPATCH_FINAL_METRICS_LOG":                 {"1", "the load test's four series, which each Dispatch pod writes to its log at shutdown and replay-mix reads into judge-input.json"},
	"DISPATCH_GITHUB_API_BASE":                   {"http://github-fake.__NAMESPACE__.svc:9022", "the GitHub fake under --github-fake (# @githubfake), in place of GitHub, which the copy may not call; production sets none and calls GitHub's API"},
	"DISPATCH_GITHUB_WEB_ORIGIN":                 {"", whyDefault},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":           {"1", "acknowledges the copy's header identity (DISPATCH_IDENTITY header:X-Dispatch-User), which reads people from the load generator's header, as no browser signs in to the copy"},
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
	"DISPATCH_REDELIVERY_HOOK":                   {"", "production sets none: agent-infra's program renders it only for an App other than production's (dispatch/Pulumi.prod.yaml:388, dispatch/main.go:2042-2046, dispatch/oldappsweep.go:56-59,160-165 at 5c695ab4)"},
	"DISPATCH_REVIEWER_RULES":                    {"", whyDefault},
	"DISPATCH_REWRITE_DEFINE_MODEL_API_VERSION":  {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_REWRITE_DEFINE_MODEL_SCOPE":        {"", "production sets none, and an anthropic group refuses one"},
	"DISPATCH_SEARCH_HEDGE_AFTER":                {"", "production sets none: agent-infra's program renders it only for its config key searchHedgeAfter, which production's stack sets not (dispatch/main.go:2050-2052 at 5c695ab4)"},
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
