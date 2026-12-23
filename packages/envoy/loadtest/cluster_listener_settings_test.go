package main

import (
	"go/ast"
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
	"ConnectsAsStaticUser internal/bus/credential.go": {[]string{"NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE"},
		"its lookup reads the two seed variables and the service token's two variables, natscred's constants"},
	"FromEnvironment natscred/environment.go": {[]string{"NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED"},
		"its lookup reads the service token's two variables and the two seed variables, its own constants"},
	"Renamed internal/envconf/envconf.go": {[]string{"ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID"},
		"it reads the current name and the former one it is given, and the listener's one call gives these (webhook.loadGitHub)"},
	"LoadWebhookConfig internal/webhook/config.go": {[]string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET"},
		"it reads the secret each enabled provider requires (webhook.providers' Required)"},
	"loadGitHub internal/webhook/config.go": {[]string{"ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID"},
		"it reads the verdict App under the name envconf.Renamed answers, the current or the former one"},
}

// Production's renderer is private, so tests use its names and public values without a network read.
const productionListenerFile = "testdata/production-listener-env.txt"

type productionListener struct {
	commit string
	env    map[string]string
	shown  map[string]bool
}

var productionListenerCommit = regexp.MustCompile(`^commit ([0-9a-f]{40})$`)

func readProductionListener(t *testing.T) productionListener {
	t.Helper()
	body, err := os.ReadFile(productionListenerFile)
	if err != nil {
		t.Fatal(err)
	}
	p := productionListener{env: map[string]string{}, shown: map[string]bool{}}
	for i, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := productionListenerCommit.FindStringSubmatch(line); m != nil {
			if p.commit != "" {
				t.Fatalf("%s:%d names commit %s beside %s, where the file is read at one", productionListenerFile, i+1, m[1], p.commit)
			}
			p.commit = m[1]
			continue
		}
		name, value, shown := strings.Cut(line, "=")
		if !listenerSettingName.MatchString(name) {
			t.Fatalf("%s:%d is no comment, no commit and no setting: %q", productionListenerFile, i+1, line)
		}
		if _, twice := p.env[name]; twice {
			t.Fatalf("%s:%d names %s a second time", productionListenerFile, i+1, name)
		}
		p.env[name], p.shown[name] = value, shown
	}
	if p.commit == "" {
		t.Fatalf("%s names no agent-infra commit it is read at", productionListenerFile)
	}
	if !strings.HasPrefix(p.commit, agentInfraCommit) {
		t.Errorf("%s is read at agent-infra %s and production's Dispatch values at %s (agentInfra): read both at one commit", productionListenerFile, p.commit, agentInfraCommit)
	}
	return p
}

const (
	whyCopyNATS      = "the copy's NATS runs without auth, so the listener presents no credential"
	whyNoBrokerToken = "the listener's broker check, set as one with ENVOY_AGENT_SECRETS_URL or not at all: the copy's callers present the listener's API token (ENVOY_API_TOKEN), never a broker token, so the listener asks no broker"
	whyGitHubRoute   = "production's GitHub route, which the copy's listener runs under --github-fake (# @githubfake), checking each webhook's signature against the run's own secret"
	whyCopyIdentity  = "the copy's Dispatch presents the namespace's default account's token, which the copy's own issuer signs (manifests/oidc-issuer.yaml), and the listener takes a send's role mark from that account alone; production renders none of these"
	whyRenderedNot   = "production's stack does not set the input the component renders it from, so production renders none"
)

var copyListenerAsProduction = []string{
	"ENVOY_LISTEN_HOST",
	"ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION",
	"ENVOY_ALLOW_REMOTE_NATS",
	"ENVOY_SENDER_MESSAGES_PER_MINUTE",
	"ENVOY_SENDER_MESSAGE_BURST",
	"ENVOY_SESSION_MAX_AGE",
	"ENVOY_REVIEWER_APP_ID",
	"ENVOY_VERDICT_APP_ID",
	"ENVOY_MERGE_WINDOW_APP_ID",
	"ENVOY_CI_VERIFY",
	"ENVOY_CI_LANE",
}

type listenerCopy struct{ copy, why string }

var copyListenerProductionSettings = map[string]listenerCopy{
	"ENVOY_MACHINE_ID":                       {"loadtest", "the copy's own"},
	"NATS_URLS":                              {"nats://nats.__NAMESPACE__.svc:4222", "the copy's own NATS"},
	"NATS_SERVICE_TOKEN_FILE":                {"", whyCopyNATS},
	"ENVOY_API_TOKEN":                        {"secretKeyRef listener-credentials/ENVOY_API_TOKEN", "the run's own random token, from the run's Secret"},
	"ENVOY_AGENT_SECRETS_URL":                {"", whyNoBrokerToken},
	"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {"", whyNoBrokerToken},
	"ENVOY_PUBLIC_URL":                       {"", whyNoBrokerToken},
	"ENVOY_GITHUB_WEBHOOK_SECRET":            {"secretKeyRef listener-credentials/ENVOY_GITHUB_WEBHOOK_SECRET", "the run's own throwaway secret, for " + whyGitHubRoute},
	"ENVOY_SLACK_SIGNING_SECRET":             {"", "the Slack route, which no Slack reaches on the copy"},
	"ENVOY_WEBHOOKS":                         {"github", whyGitHubRoute + "; the Slack route stays off"},
	"GOMEMLIMIT": {"", "production's limit sits under its listener's 3Gi container; the copy's listener has production's dispatch-listener's 512Mi, " +
		"under which a limit of 2560MiB would never bind, so it runs with none, collecting at Go's default GOGC=100"},
}

var copyListenerUnsetSettings = map[string]unrendered{
	"NATS_NKEY_SEED_FILE": {"", "production's stack runs its listener in the token mode (webhookListenerToken on), which renders NATS_SERVICE_TOKEN_FILE in place of the seed's file; " + whyCopyNATS},
	"ENVOY_NATS_REPLICAS": {"3", "production renders it only where its hub has no tailnet entrance and this listener is the one session listener, one replica on each hub server; " +
		"production's hub has the entrance, and its own session listener makes ENVOY_NOTIFICATIONS on three replicas. " +
		"The copy's listener is the copy's one session listener, so it makes the stream, on the three pods of the copy's hub"},
	"ENVOY_STREAM_MAX_BYTES":                {"", "production renders it only where its hub has no tailnet entrance, and production's hub has one"},
	"ENVOY_NOTIFICATIONS_RETENTION":         {"", "production's listener is rendered with none, so production's stream keeps limits retention, the default; the copy's listener sets none, so its stream keeps the same retention, beside the retention durable the session listener makes whatever this setting"},
	"ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL":     {"", whyDefault},
	"ENVOY_CONSUMER_NAMES":                  {"", whyRenderedNot + " (consumerNames)"},
	"ENVOY_STREAMS_OPERATOR_MADE":           {"", whyRenderedNot + " (streamsOperatorMade)"},
	"ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE":   {"", "the listener's other identity at the broker, beside which production renders the account token file; " + whyNoBrokerToken},
	"CIPHER_POLICY_STALE_RETRY_BUDGET":      {"", "production's listener is rendered with none, and the copy's sets none: it bounds an account session's retries of a grant's request and release after the broker's 503 POLICY_STALE, 5m where unset (internal/cipherclient/policy_retry.go:15-18,45-48, accountsession.go:359-361,406-411), and the listener links that package through natscred but makes no account session"},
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
	"ENVOY_GITHUB_CI_COPIES":                {"", whyDefault},
	"ENVOY_GITHUB_BODIES":                   {"", whyDefault},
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

// The runtime reads these without a getter in the listener's code (runtime's Environment Variables).
var goRuntimeSettings = []string{"GOGC", "GODEBUG", "GOMAXPROCS", "GOMEMLIMIT", "GOTRACEBACK"}

func TestEveryListenerSettingIsClassifiedForTheCopy(t *testing.T) {
	t.Parallel()
	read := listenerSettings(t)
	production := readProductionListener(t)
	asProduction := map[string]bool{}
	for _, name := range copyListenerAsProduction {
		if asProduction[name] {
			t.Errorf("copyListenerAsProduction names %s twice", name)
		}
		asProduction[name] = true
	}
	names := maps.Clone(read)
	for _, name := range slices.Sorted(maps.Keys(production.env)) {
		names[name] = true
		if !read[name] && !slices.Contains(goRuntimeSettings, name) {
			t.Errorf("production's listener is rendered with %s (%s), which neither the listener's code nor the Go runtime reads", name, productionListenerFile)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		_, rendered := production.env[name]
		_, own := copyListenerProductionSettings[name]
		_, unset := copyListenerUnsetSettings[name]
		switch {
		case rendered && unset:
			t.Errorf("production's listener is rendered with %s (%s, agent-infra %s), which copyListenerUnsetSettings holds as one it is not: "+
				"move it to copyListenerAsProduction, or to copyListenerProductionSettings with the copy's value and why", name, productionListenerFile, production.commit)
		case rendered && asProduction[name] && own:
			t.Errorf("%s is in both copyListenerAsProduction and copyListenerProductionSettings, where each setting is in one", name)
		case rendered && !asProduction[name] && !own:
			t.Errorf("production's listener is rendered with %s (%s, agent-infra %s), which is in no class: "+
				"name it in copyListenerAsProduction, or in copyListenerProductionSettings with the copy's value and why", name, productionListenerFile, production.commit)
		case !rendered && (asProduction[name] || own):
			t.Errorf("%s is classed as a setting production's listener is rendered with, which %s does not hold: move it to copyListenerUnsetSettings with the copy's value and why", name, productionListenerFile)
		case !rendered && !unset:
			t.Errorf("the listener reads %s, which production's listener is not rendered with (%s) and no class holds: name it in copyListenerUnsetSettings with the copy's value and why", name, productionListenerFile)
		}
	}
	t.Logf("the listener reads %d settings and production's listener is rendered with %d (agent-infra %s): the copy sets %d as production, %d its own way, %d production renders not",
		len(read), len(production.env), production.commit, len(copyListenerAsProduction), len(copyListenerProductionSettings), len(copyListenerUnsetSettings))
	for table, held := range map[string][]string{
		"copyListenerAsProduction":       copyListenerAsProduction,
		"copyListenerProductionSettings": slices.Sorted(maps.Keys(copyListenerProductionSettings)),
		"copyListenerUnsetSettings":      slices.Sorted(maps.Keys(copyListenerUnsetSettings)),
	} {
		for _, name := range held {
			if !names[name] {
				t.Errorf("%s names %s, which the listener does not read and production's listener is not rendered with", table, name)
			}
		}
	}
}

func TestTheCopysListenerSetsEachSettingAsClassified(t *testing.T) {
	t.Parallel()
	production := readProductionListener(t)
	want := map[string]struct{ copy, why string }{}
	for _, name := range copyListenerAsProduction {
		if !production.shown[name] {
			t.Errorf("copyListenerAsProduction names %s, whose value %s does not show, so no value holds the copy's to production's", name, productionListenerFile)
			continue
		}
		want[name] = struct{ copy, why string }{production.env[name], "production's (" + productionListenerFile + ")"}
	}
	for name, row := range copyListenerProductionSettings {
		if row.why == "" {
			t.Errorf("copyListenerProductionSettings[%s] needs a reason for the copy's value", name)
		}
		if production.shown[name] && row.copy == production.env[name] {
			t.Errorf("copyListenerProductionSettings sets %s to production's own value %q (%s): name it in copyListenerAsProduction", name, row.copy, productionListenerFile)
		}
		want[name] = struct{ copy, why string }{row.copy, row.why}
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
