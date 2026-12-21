package main

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// listenerSettingName is what a name the listener reads from its environment looks like; a
// constant of another shape beside a getter is no setting (a word a parser compares).
var listenerSettingName = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

// listenerRead is one place the listener's code reads a setting whose name this test could not
// resolve to a constant: the file and line, and the function it lies in.
type listenerRead struct {
	at, function string
}

// listenerCode is the parsed non-test Go the listener links: cmd/listener and every package of
// this module it imports, at any depth, and where its code hands os.Getenv or os.LookupEnv on.
type listenerCode struct {
	c     *infraCode
	dirs  []string
	decls map[string][]*ast.FuncDecl
	file  map[*ast.FuncDecl]*ast.File
	// getterParams are, by function, its parameters and local variables some code hands a getter
	// (os.Getenv, os.LookupEnv, or a getter handed on); getterFields the struct fields, by name,
	// and getterVars the package variables, by package directory, that hold one.
	getterParams map[*ast.FuncDecl]map[string]bool
	getterFields map[string]bool
	getterVars   map[string]map[string]bool
}

// newListenerCode reads cmd/listener and, from each file's imports, every package of this module
// it reaches, then follows each getter its code hands on, to every function, field and variable
// that takes one.
func newListenerCode(t *testing.T) *listenerCode {
	l := &listenerCode{c: &infraCode{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}},
		decls: map[string][]*ast.FuncDecl{}, file: map[*ast.FuncDecl]*ast.File{},
		getterParams: map[*ast.FuncDecl]map[string]bool{}, getterFields: map[string]bool{}, getterVars: map[string]map[string]bool{}}
	seen := map[string]bool{}
	var walk func(dir string)
	walk = func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		l.dirs = append(l.dirs, dir)
		for _, file := range l.c.pkg(dir) {
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if rest, ok := strings.CutPrefix(path, "github.com/sjawhar/envoy/"); ok {
					walk(filepath.Join("..", rest))
				} else if path == "github.com/sjawhar/envoy" {
					walk("..")
				}
			}
		}
	}
	walk(filepath.Join("..", "cmd", "listener"))
	slices.Sort(l.dirs)
	for _, dir := range l.dirs {
		l.getterVars[dir] = map[string]bool{}
		for _, file := range l.c.pkg(dir) {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Body != nil {
						l.decls[dir] = append(l.decls[dir], d)
						l.file[d] = file
						l.getterParams[d] = map[string]bool{}
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.VAR {
							for i, name := range vs.Names {
								if i < len(vs.Values) && isEnvGetter(vs.Values[i], file) {
									l.getterVars[dir][name.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}
	l.followGetters()
	return l
}

// followGetters marks, until nothing more is marked, each parameter of a getter's type a call
// hands a getter, each local variable and struct field a getter is assigned to, and each struct
// field a composite literal sets to one.
func (l *listenerCode) followGetters() {
	for changed := true; changed; {
		changed = false
		mark := func(m map[string]bool, name string) {
			if !m[name] {
				m[name] = true
				changed = true
			}
		}
		for _, dir := range l.dirs {
			for _, fn := range l.decls[dir] {
				file := l.file[fn]
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.CallExpr:
						for i, arg := range n.Args {
							if !l.isGetterValue(arg, file, dir, fn) {
								continue
							}
							for _, callee := range l.callees(n.Fun, file, dir) {
								if name, typ := param(callee.Type, i); name != "" && isGetterType(typ) {
									mark(l.getterParams[callee], name)
								}
							}
						}
					case *ast.KeyValueExpr:
						if key, ok := n.Key.(*ast.Ident); ok && l.isGetterValue(n.Value, file, dir, fn) {
							mark(l.getterFields, key.Name)
						}
					case *ast.AssignStmt:
						for i, rhs := range n.Rhs {
							if i >= len(n.Lhs) || !l.isGetterValue(rhs, file, dir, fn) {
								continue
							}
							switch lhs := n.Lhs[i].(type) {
							case *ast.Ident:
								mark(l.getterParams[fn], lhs.Name)
							case *ast.SelectorExpr:
								mark(l.getterFields, lhs.Sel.Name)
							}
						}
					}
					return true
				})
			}
		}
	}
}

// callees are the functions of the listener's code fun may name: a function of the caller's own
// package by its name, one of another package through its import name, or each method of the
// name.
func (l *listenerCode) callees(fun ast.Expr, file *ast.File, dir string) []*ast.FuncDecl {
	var out []*ast.FuncDecl
	switch f := fun.(type) {
	case *ast.Ident:
		for _, fn := range l.decls[dir] {
			if fn.Recv == nil && fn.Name.Name == f.Name {
				out = append(out, fn)
			}
		}
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			if target := importedDir(file, x.Name); target != "" {
				for _, fn := range l.decls[target] {
					if fn.Recv == nil && fn.Name.Name == f.Sel.Name {
						out = append(out, fn)
					}
				}
				return out
			}
		}
		for _, d := range l.dirs {
			for _, fn := range l.decls[d] {
				if fn.Recv != nil && fn.Name.Name == f.Sel.Name {
					out = append(out, fn)
				}
			}
		}
	}
	return out
}

// importedDir is the directory of the package of this module file imports as name, "" for none.
func importedDir(file *ast.File, name string) string {
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		if (spec.Name != nil && spec.Name.Name == name) || (spec.Name == nil && filepath.Base(path) == name) {
			if rest, ok := strings.CutPrefix(path, "github.com/sjawhar/envoy/"); ok {
				return filepath.Join("..", rest)
			}
		}
	}
	return ""
}

// param is the name and type of fn's parameter at index, "" for none.
func param(fn *ast.FuncType, index int) (string, ast.Expr) {
	i := 0
	for _, field := range fn.Params.List {
		for _, n := range field.Names {
			if i == index {
				return n.Name, field.Type
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
	return "", nil
}

// paramIndex is the position of the parameter name of fn, -1 for none.
func paramIndex(fn *ast.FuncType, name string) int {
	i := 0
	for _, field := range fn.Params.List {
		for _, n := range field.Names {
			if n.Name == name {
				return i
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
	return -1
}

// isGetterType is whether expr is the type of os.Getenv or of os.LookupEnv.
func isGetterType(expr ast.Expr) bool {
	fn, ok := expr.(*ast.FuncType)
	if !ok || fn.Params == nil || len(fn.Params.List) != 1 || len(fn.Params.List[0].Names) > 1 || types(fn.Params.List[0].Type) != "string" || fn.Results == nil {
		return false
	}
	var results []string
	for _, field := range fn.Results.List {
		for range max(len(field.Names), 1) {
			results = append(results, types(field.Type))
		}
	}
	return slices.Equal(results, []string{"string"}) || slices.Equal(results, []string{"string", "bool"})
}

// isEnvGetter is whether expr names os.Getenv or os.LookupEnv in file.
func isEnvGetter(expr ast.Expr, file *ast.File) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv") {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == importName(file, "os")
}

// isGetterValue is whether expr, in fn of dir's file, is a getter: os.Getenv, os.LookupEnv, or a
// parameter, local variable, field or package variable one was handed to.
func (l *listenerCode) isGetterValue(expr ast.Expr, file *ast.File, dir string, fn *ast.FuncDecl) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return l.getterParams[fn][e.Name] || l.getterVars[dir][e.Name]
	case *ast.SelectorExpr:
		if isEnvGetter(e, file) || l.getterFields[e.Sel.Name] {
			return true
		}
		if x, ok := e.X.(*ast.Ident); ok {
			if target := importedDir(file, x.Name); target != "" {
				return l.getterVars[target][e.Sel.Name]
			}
		}
	}
	return false
}

// importName is the name file refers to the package of path by, "" where it imports none.
func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		if p != path {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return filepath.Base(p)
	}
	return ""
}

// constant is the string constant expr names in file of dir, and whether it names one.
func (l *listenerCode) constant(expr ast.Expr, file *ast.File, dir string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		return l.declared(dir, e.Name)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			if target := importedDir(file, x.Name); target != "" {
				return l.declared(target, e.Sel.Name)
			}
		}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		a, okA := l.constant(e.X, file, dir)
		b, okB := l.constant(e.Y, file, dir)
		return a + b, okA && okB
	}
	return "", false
}

// declared is the string constant name declares in dir's package.
func (l *listenerCode) declared(dir, name string) (string, bool) {
	for _, file := range l.c.pkg(dir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if n.Name == name && i < len(vs.Values) {
						return l.constant(vs.Values[i], file, dir)
					}
				}
			}
		}
	}
	return "", false
}

// reads is every setting the listener reads, and each read whose name no constant gives: each
// call of a getter, and each constant handed beside a getter to a helper that reads it
// (envconf.Duration(logger, os.LookupEnv, "ENVOY_X", d)). A read of a parameter is followed to
// every call of its function, up to three calls deep.
func (l *listenerCode) reads() (map[string]bool, []listenerRead) {
	names := map[string]bool{}
	var unresolved []listenerRead
	add := func(name string) {
		if listenerSettingName.MatchString(name) {
			names[name] = true
		}
	}
	var resolve func(arg ast.Expr, dir string, fn *ast.FuncDecl, depth int)
	resolve = func(arg ast.Expr, dir string, fn *ast.FuncDecl, depth int) {
		if name, ok := l.constant(arg, l.file[fn], dir); ok {
			add(name)
			return
		}
		if id, ok := arg.(*ast.Ident); ok && depth < 3 {
			if index := paramIndex(fn.Type, id.Name); index >= 0 {
				found := false
				for _, callerDir := range l.dirs {
					for _, caller := range l.decls[callerDir] {
						ast.Inspect(caller.Body, func(n ast.Node) bool {
							call, ok := n.(*ast.CallExpr)
							if !ok || index >= len(call.Args) || !slices.Contains(l.callees(call.Fun, l.file[caller], callerDir), fn) {
								return true
							}
							found = true
							resolve(call.Args[index], callerDir, caller, depth+1)
							return true
						})
					}
				}
				if found {
					return
				}
			}
		}
		unresolved = append(unresolved, listenerRead{at: l.at(arg.Pos()), function: fn.Name.Name})
	}
	for _, dir := range l.dirs {
		for _, fn := range l.decls[dir] {
			file := l.file[fn]
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if l.isGetterValue(call.Fun, file, dir, fn) && len(call.Args) == 1 {
					resolve(call.Args[0], dir, fn, 0)
				}
				for _, arg := range call.Args {
					if !l.isGetterValue(arg, file, dir, fn) {
						continue
					}
					for _, other := range call.Args {
						if name, ok := l.constant(other, file, dir); ok {
							add(name)
						}
					}
				}
				return true
			})
		}
	}
	return names, unresolved
}

// at is pos as a path under packages/envoy and a line.
func (l *listenerCode) at(pos token.Pos) string {
	p := l.c.fset.Position(pos)
	rel, err := filepath.Rel("..", p.Filename)
	if err != nil {
		rel = p.Filename
	}
	return filepath.ToSlash(rel) + ":" + strconv.Itoa(p.Line)
}

// listenerSettings is every setting the listener reads from its environment, from its own code
// (listenerCode.reads), with the names listenerReadsByHand gives for each read whose name is no
// constant; a read neither resolves nor names fails the test, naming the read.
func listenerSettings(t *testing.T) map[string]bool {
	l := newListenerCode(t)
	names, unresolved := l.reads()
	used := map[string]bool{}
	for _, read := range unresolved {
		key := read.function + " " + strings.Split(read.at, ":")[0]
		row, ok := listenerReadsByHand[key]
		if !ok {
			t.Errorf("the listener reads a setting at %s (%s) whose name is no constant this test resolves: name what it reads in listenerReadsByHand[%q], with why", read.at, read.function, key)
			continue
		}
		used[key] = true
		for _, name := range row.names {
			names[name] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(listenerReadsByHand)) {
		if !used[key] {
			t.Errorf("listenerReadsByHand names %q, where the listener's code holds no read this test cannot resolve", key)
		}
	}
	if len(names) < 20 {
		t.Fatalf("read %d settings of the listener, fewer than its code reads: %v", len(names), slices.Sorted(maps.Keys(names)))
	}
	return names
}

// listenerHandRead names what one read of the listener's whose name is no constant reads, and why
// it reads those.
type listenerHandRead struct {
	names []string
	why   string
}

// listenerReadsByHand is each read of the listener's whose name no constant gives, by its function
// and file, with the settings it reads.
var listenerReadsByHand = map[string]listenerHandRead{
	"credential internal/bus/credential.go": {[]string{"NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED"},
		"its set reads each name its two calls hand it: the service token's two variables and the two seed variables"},
	"Renamed internal/envconf/envconf.go": {[]string{"ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID"},
		"it reads the current name and the former one it is given, and the listener's one call gives these (webhook.loadGitHub)"},
	"LoadWebhookConfig internal/webhook/config.go": {[]string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET"},
		"it reads the secret each enabled provider requires (webhook.providers' Required)"},
	"loadGitHub internal/webhook/config.go": {[]string{"ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID"},
		"it reads the verdict App under the name envconf.Renamed answers, the current or the former one"},
}

// listenerInfra is where copyListenerProductionSettings read production's values: agent-infra's
// listener component (envoy-cluster/listener.go), which renders production's listener.
const listenerInfra = agentInfra + "envoy-cluster/listener.go:"

// The reasons several of the listener's settings share.
const (
	whyCopyNATS      = "the copy's NATS runs without auth, so the listener presents no credential"
	whyNoBrokerToken = "the listener's broker check, set as one with ENVOY_AGENT_SECRETS_URL or not at all: the copy's callers present the listener's API token (ENVOY_API_TOKEN), never a broker token, so the listener asks no broker"
	whyGitHubRoute   = "production's GitHub route, which the copy's listener runs under --github-fake (# @githubfake), checking each webhook's signature against the run's own secret"
	whyCopyIdentity  = "the copy's Dispatch presents the namespace's default account's token, which the copy's own issuer signs (manifests/oidc-issuer.yaml), and the listener takes a send's role mark from that account alone; production renders none of these"
	whyRenderedNot   = "production's stack does not set the input the component renders it from, so production renders none"
)

// copyListenerProductionSettings are the settings production's listener is rendered with, each with
// production's value, its source, and the copy's value and why ("" as the copy's value: unset).
var copyListenerProductionSettings = map[string]otherRendered{
	"ENVOY_LISTEN_HOST":                      {"0.0.0.0", listenerInfra + "534", "0.0.0.0", "production's"},
	"ENVOY_MACHINE_ID":                       {"production's machine id (value at source)", listenerInfra + "535", "loadtest", "the copy's own"},
	"ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION": {"1", listenerInfra + "536", "1", "production's"},
	"NATS_URLS":                              {"production's hub Service (URL at source)", listenerInfra + "537", "nats://nats.__NAMESPACE__.svc:4222", "the copy's own NATS"},
	"ENVOY_ALLOW_REMOTE_NATS":                {"1", listenerInfra + "538", "1", "production's"},
	"ENVOY_API_TOKEN":                        {"a token from production's Secret", listenerInfra + "540", "secretKeyRef listener-credentials/ENVOY_API_TOKEN", "the run's own random token, from the run's Secret"},
	"ENVOY_AGENT_SECRETS_URL":                {"production's secrets broker (URL at source)", listenerInfra + "544", "", whyNoBrokerToken},
	"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {"the listener's projected account token (path at source)", listenerInfra + "545", "", whyNoBrokerToken},
	"ENVOY_PUBLIC_URL":                       {"production's public origin of the listener (URL at source)", listenerInfra + "546", "", whyNoBrokerToken},
	"ENVOY_SENDER_MESSAGES_PER_MINUTE":       {"4", listenerInfra + "554", "4", "production's"},
	"ENVOY_SENDER_MESSAGE_BURST":             {"8", listenerInfra + "555", "8", "production's"},
	"ENVOY_SESSION_MAX_AGE":                  {"2h", listenerInfra + "579", "2h", "production's"},
	"ENVOY_GITHUB_WEBHOOK_SECRET":            {"a secret from production's Secret", listenerInfra + "613", "secretKeyRef listener-credentials/ENVOY_GITHUB_WEBHOOK_SECRET", "the run's own throwaway secret, for " + whyGitHubRoute},
	"ENVOY_REVIEWER_APP_ID":                  {"production's reviewer App id", listenerInfra + "614", "5341243", whyGitHubRoute},
	"ENVOY_VERDICT_APP_ID":                   {"production's verdict App id", listenerInfra + "619", "5341240", whyGitHubRoute},
	"ENVOY_MERGE_WINDOW_APP_ID":              {"production's merge-window App id", listenerInfra + "632", "5341305", whyGitHubRoute},
	"ENVOY_SLACK_SIGNING_SECRET":             {"a secret from production's Secret", listenerInfra + "644", "", "the Slack route, which no Slack reaches on the copy"},
	"ENVOY_WEBHOOKS":                         {"production's enabled routes (value at source)", listenerInfra + "647", "github", whyGitHubRoute + "; the Slack route stays off"},
	"ENVOY_NATS_REPLICAS":                    {"production's stream replicas (value at source)", listenerInfra + "650", "3", "the copy's three-pod hub, on which the listener makes ENVOY_NOTIFICATIONS with three replicas"},
	"ENVOY_CI_VERIFY":                        {"on", listenerInfra + "687", "on", whyGitHubRoute},
	"ENVOY_CI_LANE":                          {"on", listenerInfra + "697", "on", whyGitHubRoute},
	"NATS_SERVICE_TOKEN_FILE":                {"production's NATS service token file (path at source)", listenerInfra + "400", "", whyCopyNATS},
	"NATS_NKEY_SEED_FILE":                    {"production's NATS seed file (path at source)", listenerInfra + "453", "", whyCopyNATS},
}

// copyListenerUnsetSettings are the settings the listener reads that production's listener is not
// rendered with: the copy's value, "" where it sets none, and why.
var copyListenerUnsetSettings = map[string]unrendered{
	"ENVOY_STREAM_MAX_BYTES":                {"", "production renders it only for a hub with no tailnet entrance (" + listenerInfra + "658-660), and production's hub has one"},
	"ENVOY_NOTIFICATIONS_RETENTION":         {"", "production's listener is rendered with none (" + agentInfra + "envoy-cluster/listener.go names no retention), so production's stream keeps limits retention, the default; the copy's listener sets none, so its stream keeps the same retention, beside the retention durable the session listener makes whatever this setting"},
	"ENVOY_CONSUMER_NAMES":                  {"", whyRenderedNot + " (consumerNames, " + listenerInfra + "665-667)"},
	"ENVOY_STREAMS_OPERATOR_MADE":           {"", whyRenderedNot + " (streamsOperatorMade, " + listenerInfra + "673-675)"},
	"ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE":   {"", "the listener's other identity at the broker, beside which production renders the account token file; " + whyNoBrokerToken},
	"ENVOY_OIDC_ISSUER":                     {"http://oidc-issuer.__NAMESPACE__.svc:8080", whyCopyIdentity},
	"ENVOY_OIDC_AUDIENCE":                   {"envoy-listener-loadtest", whyCopyIdentity},
	"ENVOY_OIDC_ACCOUNTS":                   {"system:serviceaccount:__NAMESPACE__:default", whyCopyIdentity},
	"ENVOY_DISPATCH_PRINCIPAL":              {"system:serviceaccount:__NAMESPACE__:default", whyCopyIdentity},
	"PORT":                                  {"9020", "the port of the copy's Service and its readiness probe; production sets none and listens on the default"},
	"ENVOY_ABSENCE_CENSUS":                  {"", whyDefault},
	"ENVOY_ALLOWED_HOSTS":                   {"", whyDefault},
	"ENVOY_API_ALLOW_UNAUTHENTICATED":       {"", whyDefault},
	"ENVOY_CI_DEBOUNCE":                     {"", whyDefault},
	"ENVOY_EDGE_PROJECTS":                   {"", whyDefault},
	"ENVOY_GITHUB_MENTION_TRIGGER":          {"", whyDefault},
	"ENVOY_GITHUB_REPOSITORY_RENAMES":       {"", whyDefault},
	"ENVOY_HOST_BRIDGE":                     {"", whyDefault},
	"ENVOY_INSTANCE_ID":                     {"", whyDefault},
	"ENVOY_LISTENER_ROLE":                   {"", whyDefault},
	"ENVOY_LISTEN_FD":                       {"", whyDefault},
	"ENVOY_MERGE_BOT_APP_ID":                {"", whyDefault},
	"ENVOY_NATS_SOCKS5_PROXY":               {"", whyDefault},
	"ENVOY_OIDC_GOOGLE_ACCOUNTS":            {"", whyDefault},
	"ENVOY_OIDC_GOOGLE_AUDIENCE":            {"", whyDefault},
	"ENVOY_PROOF_ORIGINS":                   {"", whyDefault},
	"ENVOY_PROXY_PORT":                      {"", whyDefault},
	"ENVOY_ROLE_CLAIM_REAP_INTERVAL":        {"", whyDefault},
	"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL": {"", whyDefault},
	"ENVOY_SESSION_GONE_HORIZON":            {"", whyDefault},
	"ENVOY_SESSION_LIVE_WINDOW":             {"", whyDefault},
	"ENVOY_SESSION_REAP_INTERVAL":           {"", whyDefault},
	"ENVOY_SUBSCRIBE_ALL_TOPICS":            {"", whyDefault},
	"ENVOY_TRUSTED_PROXY_RANGES":            {"", whyDefault},
	"ENVOY_UNPLACEABLE_RETRY_WINDOW":        {"", whyDefault},
	"ENVOY_WEBHOOK_BODY_BUDGET":             {"", whyDefault},
	"GCE_METADATA_HOST":                     {"", whyDefault},
	"GOOGLE_APPLICATION_CREDENTIALS":        {"", whyDefault},
	"NATS_NKEY_SEED":                        {"", whyDefault},
	"NATS_SERVICE_GOOGLE_AUDIENCE":          {"", whyDefault},
}

// goRuntimeSettings are the environment variables the Go runtime itself reads in every Go
// program, the listener's among them (package runtime's documentation, "Environment Variables"),
// which no read of the listener's own code names.
var goRuntimeSettings = []string{"GOGC", "GODEBUG", "GOMAXPROCS", "GOMEMLIMIT", "GOTRACEBACK"}

// copyListenerRuntimeSettings are the settings of goRuntimeSettings production's listener is
// rendered with, each with production's value, its source, and the copy's value and why.
var copyListenerRuntimeSettings = map[string]otherRendered{
	"GOMEMLIMIT": {"2560MiB", listenerInfra + "139-161,699-700", "",
		"production's limit sits under its listener's 3Gi container; the copy's listener has production's dispatch-listener's 512Mi, under which a limit of 2560MiB would never bind, so it runs with none, collecting at Go's default GOGC=100"},
}

// TestEveryListenerSettingIsClassifiedForTheCopy: each setting the listener reads from its
// environment (listenerSettings, from cmd/listener and every package of this module it links) is in
// exactly one class: production's listener is rendered with it (copyListenerProductionSettings), or
// not (copyListenerUnsetSettings). So a setting the listener adds fails here by name until it is
// classified; and each table names only settings the listener reads. A setting production renders
// for the Go runtime (copyListenerRuntimeSettings) is one the runtime reads and the listener's own
// code does not.
func TestEveryListenerSettingIsClassifiedForTheCopy(t *testing.T) {
	read := listenerSettings(t)
	for _, name := range slices.Sorted(maps.Keys(read)) {
		_, production := copyListenerProductionSettings[name]
		_, unset := copyListenerUnsetSettings[name]
		switch {
		case !production && !unset:
			t.Errorf("the listener reads %s, which is in no class: name it in copyListenerProductionSettings with production's value and where that is read, or in copyListenerUnsetSettings", name)
		case production && unset:
			t.Errorf("%s is in both copyListenerProductionSettings and copyListenerUnsetSettings, where each setting is in one", name)
		}
	}
	t.Logf("the listener reads %d settings: production sets %d, %d not", len(read), len(copyListenerProductionSettings), len(copyListenerUnsetSettings))
	for table, names := range map[string][]string{
		"copyListenerProductionSettings": slices.Sorted(maps.Keys(copyListenerProductionSettings)),
		"copyListenerUnsetSettings":      slices.Sorted(maps.Keys(copyListenerUnsetSettings)),
	} {
		for _, name := range names {
			if !read[name] {
				t.Errorf("%s names %s, which the listener does not read", table, name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(copyListenerRuntimeSettings)) {
		switch {
		case !slices.Contains(goRuntimeSettings, name):
			t.Errorf("copyListenerRuntimeSettings names %s, which the Go runtime does not read: classify it by the listener's code that reads it", name)
		case read[name]:
			t.Errorf("copyListenerRuntimeSettings names %s, which the listener's own code reads: classify it in copyListenerProductionSettings", name)
		}
	}
}

// TestTheCopysListenerSetsEachSettingAsClassified: every run shape of the copy's listener.yaml
// (copyRenders) sets each setting of copyListenerProductionSettings, copyListenerUnsetSettings and
// copyListenerRuntimeSettings to the value its row gives, names none whose row gives "", and names
// no setting that no table holds; one set only under a condition is in copyConditionalSettings; a
// production row states production's value, its source and why the copy's differs or matches.
func TestTheCopysListenerSetsEachSettingAsClassified(t *testing.T) {
	want := map[string]struct{ copy, why string }{}
	for _, table := range []map[string]otherRendered{copyListenerProductionSettings, copyListenerRuntimeSettings} {
		for name, row := range table {
			if row.production == "" || row.source == "" || row.why == "" {
				t.Errorf("the listener's production row %s needs production's value, its source and the reason for the copy's value", name)
			}
			want[name] = struct{ copy, why string }{row.copy, row.why}
		}
	}
	for name, row := range copyListenerUnsetSettings {
		if row.why == "" {
			t.Errorf("copyListenerUnsetSettings[%s] needs a reason for the copy's value", name)
		}
		want[name] = struct{ copy, why string }{row.copy, row.why}
	}
	checkCopyRenders(t, []string{"listener.yaml"}, want)
	renders, err := copyRenders()
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range copyRunShapes {
		for _, name := range slices.Sorted(maps.Keys(renders[shape.name]["listener.yaml"].names)) {
			if _, ok := want[name]; !ok {
				t.Errorf("listener.yaml in run shape %s sets %s, which no table of the listener's settings holds", shape.name, name)
			}
		}
	}
}
