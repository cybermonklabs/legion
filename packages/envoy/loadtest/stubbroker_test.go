package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/token"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	brokerwire "github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/gosource"
)

// brokerPart is a path part a call builds rather than spells (an escaped id, an encoded query).
const brokerPart = "{id}"

// brokerPathPattern is a broker route with each named path part read as one: the stand-in's mux
// names them, and a client builds them.
var brokerPathPattern = regexp.MustCompile(`\{[^}]*\}`)

// goPackage is a package's non-test files, parsed, and its string constants.
type goPackage struct {
	fset   *token.FileSet
	files  []*ast.File
	consts map[string]string
}

func readGoPackage(t *testing.T, dir string) goPackage {
	t.Helper()
	pkg := goPackage{fset: token.NewFileSet(), consts: map[string]string{}}
	files, err := gosource.ParseDir(pkg.fset, dir, gosource.AllNonTest)
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go in %s: %v", dir, err)
	}
	pkg.files = files
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							pkg.consts[name.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	return pkg
}

// brokerPath is the path expr builds: its literals and constants as they are, each part a call
// builds as brokerPart, and no query.
func (pkg goPackage) brokerPath(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := pkg.consts[e.Name]
		return s, ok
	case *ast.BinaryExpr:
		a, okA := pkg.brokerPath(e.X)
		b, okB := pkg.brokerPath(e.Y)
		return a + b, okA && okB && e.Op == token.ADD
	case *ast.CallExpr:
		return brokerPart, true
	}
	return "", false
}

// httpMethod is the method expr names, http.MethodX as X in capitals.
func httpMethod(expr ast.Expr) (string, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || !isIdent(sel.X, "http") || !strings.HasPrefix(sel.Sel.Name, "Method") {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")), true
}

// brokerRoute is "METHOD /path", its query cut off.
func brokerRoute(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	return method + " " + path
}

// brokerClientRoutes reads Dispatch's broker client (internal/dispatch/cipher): each method of
// *Client with the broker routes it calls through its own do and send, directly or through the
// other methods of *Client it calls.
func brokerClientRoutes(t *testing.T) map[string]map[string]bool {
	t.Helper()
	pkg := readGoPackage(t, filepath.Join("..", "internal", "dispatch", "cipher"))
	direct, calls := map[string]map[string]bool{}, map[string][]string{}
	for _, file := range pkg.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List[0].Names) != 1 || types(fn.Recv.List[0].Type) != "Client" || fn.Body == nil ||
				fn.Name.Name == "do" || fn.Name.Name == "send" {
				continue
			}
			recv := fn.Recv.List[0].Names[0].Name
			direct[fn.Name.Name] = map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !isIdent(sel.X, recv) {
					return true
				}
				if (sel.Sel.Name == "do" || sel.Sel.Name == "send") && len(call.Args) >= 3 {
					method, okM := httpMethod(call.Args[1])
					path, okP := pkg.brokerPath(call.Args[2])
					if !okM || !okP {
						t.Errorf("%s calls the broker at %s with a method or a path this test does not read", fn.Name.Name, pkg.fset.Position(call.Pos()))
						return true
					}
					direct[fn.Name.Name][brokerRoute(method, path)] = true
					return true
				}
				calls[fn.Name.Name] = append(calls[fn.Name.Name], sel.Sel.Name)
				return true
			})
		}
	}
	out := map[string]map[string]bool{}
	for name := range direct {
		routes, seen := map[string]bool{}, map[string]bool{}
		var walk func(string)
		walk = func(m string) {
			if seen[m] {
				return
			}
			seen[m] = true
			maps.Copy(routes, direct[m])
			for _, callee := range calls[m] {
				walk(callee)
			}
		}
		walk(name)
		if len(routes) > 0 && ast.IsExported(name) {
			out[name] = routes
		}
	}
	if len(out) < 10 {
		t.Fatalf("read %d methods of Dispatch's broker client that call the broker, fewer than it has: %v", len(out), out)
	}
	return out
}

// brokerTokenCheckRoutes reads the token check Dispatch runs on a caller that presents a broker's
// token (internal/ciphertoken): each request it builds on the broker's URL and one of its route
// constants. Every request the package builds is read: its URL, or what a variable of its function
// was assigned, is the broker's URL field plus a route constant, or a request to another host whose
// base holds a package constant naming an absolute URL; one built any other way fails by name, as
// does one sent through http.Get, Head, Post or PostForm.
func brokerTokenCheckRoutes(t *testing.T) []string {
	t.Helper()
	pkg := readGoPackage(t, filepath.Join("..", "internal", "ciphertoken"))
	var out []string
	for _, file := range pkg.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			assigned := map[string]ast.Expr{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
					for i, lhs := range as.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							assigned[id.Name] = as.Rhs[i]
						}
					}
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				at := pkg.fset.Position(call.Pos())
				var method, target ast.Expr
				switch types(call.Fun) {
				case "http.NewRequestWithContext":
					if len(call.Args) == 4 {
						method, target = call.Args[1], call.Args[2]
					}
				case "http.NewRequest":
					if len(call.Args) == 3 {
						method, target = call.Args[0], call.Args[1]
					}
				case "http.Get", "http.Head", "http.Post", "http.PostForm":
					t.Errorf("%s sends a request at %s through %s, which this test does not read", fn.Name.Name, at, types(call.Fun))
					return true
				default:
					return true
				}
				if id, ok := target.(*ast.Ident); ok && assigned[id.Name] != nil {
					target = assigned[id.Name]
				}
				m, okM := httpMethod(method)
				route, toBroker, okT := pkg.requestTarget(target)
				switch {
				case target == nil || !okM || !okT:
					t.Errorf("%s builds a request at %s whose method or URL this test does not read", fn.Name.Name, at)
				case toBroker:
					out = append(out, brokerRoute(m, route))
				default:
					t.Logf("%s builds a request at %s to %s, no host of the broker", fn.Name.Name, at, route)
				}
				return true
			})
		}
	}
	if len(out) == 0 {
		t.Fatal("read no request of the broker token check, which introspects each token on the broker")
	}
	return out
}

// requestTarget reads a request's URL: the broker's URL field plus a route constant, as that route
// and true; or a URL whose leftmost operand holds a package constant naming an absolute URL, as
// that URL and false. ok is false for any other expression.
func (pkg goPackage) requestTarget(expr ast.Expr) (route string, toBroker, ok bool) {
	if sum, isSum := expr.(*ast.BinaryExpr); isSum && sum.Op == token.ADD {
		if sel, isSel := sum.X.(*ast.SelectorExpr); isSel && strings.Contains(strings.ToLower(sel.Sel.Name), "broker") {
			if id, isID := sum.Y.(*ast.Ident); isID && strings.HasPrefix(pkg.consts[id.Name], "/") {
				return pkg.consts[id.Name], true, true
			}
			return "", false, false
		}
		return pkg.requestTarget(sum.X)
	}
	base := ""
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, isID := n.(*ast.Ident); isID {
			if v := pkg.consts[id.Name]; strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://") {
				base = v
			}
		}
		return base == ""
	})
	return base, false, base != ""
}

// TestStubBrokerServesEveryRouteDispatchCalls: each route Dispatch's broker client and its token
// check call, read from their code, is one the stand-in answers in JSON, as the broker does, never
// the mux's plain 404; and the stand-in serves no route Dispatch does not call.
func TestStubBrokerServesEveryRouteDispatchCalls(t *testing.T) {
	t.Parallel()
	called := map[string]string{}
	for method, routes := range brokerClientRoutes(t) {
		for route := range routes {
			called[route] = "cipher.Client." + method
		}
	}
	for _, route := range brokerTokenCheckRoutes(t) {
		called[route] = "ciphertoken's token check"
	}
	served := map[string]bool{}
	for route := range stubBrokerRoutes {
		served[brokerPathPattern.ReplaceAllString(route, brokerPart)] = true
	}
	server := httptest.NewServer((&stubBroker{token: "dispatch-account", latency: time.Millisecond, lg: log.New(io.Discard, "", 0)}).handler())
	t.Cleanup(server.Close)
	for _, route := range slices.Sorted(maps.Keys(called)) {
		if !served[route] {
			t.Errorf("Dispatch calls %s (%s), which stubBrokerRoutes does not hold", route, called[route])
		}
		method, path, _ := strings.Cut(route, " ")
		request, err := http.NewRequest(method, server.URL+strings.ReplaceAll(path, brokerPart, "r1"), strings.NewReader(url.Values{"token": {"t"}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Authorization", "Bearer dispatch-account")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if got := response.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Dispatch calls %s (%s), and the stand-in answers it %d %s, not the broker's JSON", route, called[route], response.StatusCode, got)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(served)) {
		if called[route] == "" {
			t.Errorf("the stand-in serves %s, which neither Dispatch's broker client nor its token check calls", route)
		}
	}
}

// apiClientReach reads the server's api package: for each function and method of it, the methods
// of a client of Deps (clientMethods) it calls or takes as a value, directly or through the api
// functions and the methods of *server it calls. A method is the client's where its receiver is
// s.deps.<field>, a parameter of the client's type (typeName, or a pointer to it), or a variable
// assigned from either or from the result of that type of an api function or a method of *server
// (s.readingBrokerCaller's second, say).
func apiClientReach(t *testing.T, field, typeName string, clientMethods map[string]map[string]bool) func(handler string) map[string]bool {
	t.Helper()
	pkg := readGoPackage(t, apiPackageDir)
	isType := func(expr ast.Expr) bool {
		if star, ok := expr.(*ast.StarExpr); ok {
			expr = star.X
		}
		return types(expr) == typeName
	}
	clientAt := map[string]int{}
	for _, file := range pkg.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Type.Results == nil || fn.Recv != nil && serverReceiver(fn) == "" {
				continue
			}
			place := 0
			for _, result := range fn.Type.Results.List {
				if isType(result.Type) {
					clientAt[fn.Name.Name] = place
				}
				place += max(len(result.Names), 1)
			}
		}
	}
	callee := func(call *ast.CallExpr) string {
		switch f := call.Fun.(type) {
		case *ast.Ident:
			return f.Name
		case *ast.SelectorExpr:
			return f.Sel.Name
		}
		return ""
	}
	direct, calls := map[string]map[string]bool{}, map[string][]string{}
	for _, file := range pkg.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			recv := serverReceiver(fn)
			if fn.Recv != nil && recv == "" {
				continue
			}
			clients := map[string]bool{}
			for _, param := range fn.Type.Params.List {
				if isType(param.Type) {
					for _, name := range param.Names {
						clients[name.Name] = true
					}
				}
			}
			isClient := func(expr ast.Expr) bool {
				switch e := expr.(type) {
				case *ast.Ident:
					return clients[e.Name]
				case *ast.SelectorExpr:
					return e.Sel.Name == field
				}
				return false
			}
			name := fn.Name.Name
			direct[name] = map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					if len(n.Rhs) != 1 {
						break
					}
					place := -1
					if isClient(n.Rhs[0]) {
						place = 0
					} else if call, ok := n.Rhs[0].(*ast.CallExpr); ok {
						if at, ok := clientAt[callee(call)]; ok {
							place = at
						}
					}
					if place >= 0 && place < len(n.Lhs) {
						if id, ok := n.Lhs[place].(*ast.Ident); ok {
							clients[id.Name] = true
						}
					}
				case *ast.SelectorExpr:
					if _, ok := clientMethods[n.Sel.Name]; ok && isClient(n.X) {
						direct[name][n.Sel.Name] = true
					}
				case *ast.CallExpr:
					switch f := n.Fun.(type) {
					case *ast.Ident:
						calls[name] = append(calls[name], f.Name)
					case *ast.SelectorExpr:
						if recv != "" && isIdent(f.X, recv) {
							calls[name] = append(calls[name], f.Sel.Name)
						}
					}
				}
				return true
			})
		}
	}
	return func(handler string) map[string]bool {
		reached, seen := map[string]bool{}, map[string]bool{}
		var walk func(string)
		walk = func(fn string) {
			if seen[fn] {
				return
			}
			seen[fn] = true
			for method := range direct[fn] {
				maps.Copy(reached, clientMethods[method])
			}
			for _, callee := range calls[fn] {
				walk(callee)
			}
		}
		walk(handler)
		return reached
	}
}

// TestStubBrokerDrawsEachDispatchRouteFromTheBrokerRouteItCalls: stubBrokerDispatchRoutes names
// each of Dispatch's routes whose handler reaches the broker client, read from the api package's
// code, and nothing else, each with a broker route that handler calls; so a sample's line of that
// route times an answer of a broker route it calls.
func TestStubBrokerDrawsEachDispatchRouteFromTheBrokerRouteItCalls(t *testing.T) {
	t.Parallel()
	reach := apiClientReach(t, "AgentSecrets", "cipher.Client", brokerClientRoutes(t))
	derived := map[string]map[string]bool{}
	for route, decl := range serverDeclarations(t) {
		if routes := reach(decl.handler); len(routes) > 0 {
			derived[route] = routes
		}
	}
	if len(derived) < 10 {
		t.Fatalf("read %d of Dispatch's routes that call the broker, fewer than its credential pages serve: %v", len(derived), derived)
	}
	for _, route := range slices.Sorted(maps.Keys(derived)) {
		calls, ok := stubBrokerDispatchRoutes[route]
		switch {
		case !ok:
			t.Errorf("Dispatch's %s calls the broker (%v), and stubBrokerDispatchRoutes names no broker route for it", route, slices.Sorted(maps.Keys(derived[route])))
		case !derived[route][brokerPathPattern.ReplaceAllString(calls, brokerPart)]:
			t.Errorf("stubBrokerDispatchRoutes times Dispatch's %s by %s, a broker route it does not call (it calls %v)", route, calls, slices.Sorted(maps.Keys(derived[route])))
		}
	}
	for _, route := range slices.Sorted(maps.Keys(stubBrokerDispatchRoutes)) {
		if derived[route] == nil {
			t.Errorf("stubBrokerDispatchRoutes names %s, which calls no broker route", route)
		}
	}
}

// TestDispatchsBrokerClientTakesTheStandInsAnswers: Dispatch's own broker client, presenting the
// token file's bearer, reads each list the stand-in answers as an empty list, each decision on a
// record and a machine-login lookup as the broker's refusal it relays, and the metadata; the
// introspection answers what -introspections names; and a client presenting another bearer is
// refused, each refusal counted.
//
//nolint:paralleltest // it sends on http.DefaultTransport (Dispatch's broker client, cipher.New), whose idle connections another test's httptest.Server.Close closes.
func TestDispatchsBrokerClientTakesTheStandInsAnswers(t *testing.T) {
	dir := t.TempDir()
	tokenFile, introspections := filepath.Join(dir, "token"), filepath.Join(dir, "introspections.json")
	if err := os.WriteFile(tokenFile, []byte("dispatch-account\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(introspections, []byte(`{"known": {"active": true, "session": "s1", "person": "ada"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := stubBrokerArgs([]string{"-token-file", tokenFile, "-introspections", introspections, "-no-record", "no line of the day", "-latency", "1ms"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&stubBroker{token: opts.token, introspections: opts.introspections, latency: opts.latency, lg: log.New(io.Discard, "", 0)}).handler())
	t.Cleanup(server.Close)
	client := cipher.New(server.URL, tokenFile)
	ctx := context.Background()
	for name, list := range map[string]struct {
		call func() (json.RawMessage, error)
		want any
	}{
		"Pending": {func() (json.RawMessage, error) { return client.Pending(ctx, "ada") },
			brokerwire.PendingResponse{Pending: []brokerwire.PendingEntry{}}},
		"Grants": {func() (json.RawMessage, error) { return client.Grants(ctx, "ada") },
			brokerwire.ApproverGrantsResponse{Grants: []brokerwire.ApproverGrantResp{}}},
		"MachineLogins": {func() (json.RawMessage, error) { return client.MachineLogins(ctx, "ada") },
			brokerwire.LauncherCredentialsResponse{Credentials: []brokerwire.LauncherCredentialResp{}}},
		"SignIns": {func() (json.RawMessage, error) { return client.SignIns(ctx, "ada") },
			brokerwire.PersonSignInsResponse{SignIns: []brokerwire.PersonSignInResp{}}},
	} {
		body, err := list.call()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want, err := json.Marshal(list.want)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bytes.TrimSpace(body), want) {
			t.Errorf("%s answered %s; want the broker's empty answer as its wire type encodes it, %s", name, body, want)
		}
	}
	for name, decide := range map[string]struct {
		call func() (json.RawMessage, error)
		code string
	}{
		"Approve": {func() (json.RawMessage, error) {
			return client.Approve(ctx, "r1", cipher.Decision{Approver: "ada"}, true)
		}, "NOT_FOUND"},
		"Deny":             {func() (json.RawMessage, error) { return client.Deny(ctx, "r1", cipher.Decision{Approver: "ada"}, true) }, "NOT_FOUND"},
		"Dismiss":          {func() (json.RawMessage, error) { return client.Dismiss(ctx, "r1", "ada") }, "NOT_FOUND"},
		"RevokeByApprover": {func() (json.RawMessage, error) { return client.RevokeByApprover(ctx, "g1", "ada") }, "NOT_FOUND"},
		"RevokeSignIn":     {func() (json.RawMessage, error) { return client.RevokeSignIn(ctx, "s1", "ada") }, "NOT_FOUND"},
		"MachineLookup": {func() (json.RawMessage, error) {
			return client.MachineLookup(ctx, json.RawMessage(`{"code":"ABCD-EFGH"}`), true)
		}, "NO_SUCH_CODE"},
	} {
		_, err := decide.call()
		var refusal *cipher.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound || refusal.Code != decide.code {
			t.Errorf("%s gave %v, want the broker's 404 %s, which Dispatch relays", name, err, decide.code)
		}
	}
	client.Capabilities(ctx)
	introspect := func(token string) oauthwire.Introspection {
		request, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Authorization", "Bearer dispatch-account")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		var answer oauthwire.Introspection
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	if got := introspect("known"); !got.Active || got.Session != "s1" || got.Person != "ada" {
		t.Errorf("the introspection of a token -introspections names answered %+v", got)
	}
	if got := introspect("unknown"); got.Active {
		t.Errorf("the introspection of a token no one issued answered %+v, want inactive", got)
	}
	otherToken := filepath.Join(dir, "other")
	if err := os.WriteFile(otherToken, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	var refusal *cipher.Error
	if _, err := cipher.New(server.URL, otherToken).Pending(ctx, "ada"); !errors.As(err, &refusal) || refusal.Status != http.StatusUnauthorized {
		t.Errorf("a call presenting another bearer gave %v, want the broker's 401", err)
	}
	response, err := http.Get(server.URL + standInServedRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var counts map[string]standInServed
	if err := json.NewDecoder(response.Body).Decode(&counts); err != nil {
		t.Fatal(err)
	}
	if want := (standInServed{Alive: true, Answered: 4 + 1 + 2, Refused: 6 + 1}); counts[stubBrokerKey] != want {
		t.Errorf("the stand-in counts %+v, want %+v: 4 lists, the metadata and 2 introspections answered; 6 decisions and 1 bad bearer refused", counts[stubBrokerKey], want)
	}
}

// brokerRequestLine is one of Dispatch's request lines as a sample holds it: the fields of the line
// its access log writes that a stand-in reads (stubRequestLineFields).
func brokerRequestLine(at, method, route string, status, elapsed, db, dbWait, rosterWait int) string {
	return "time=" + at + ` msg="dispatch: request" method=` + method + " route=" + route + " status=" + strconv.Itoa(status) +
		" elapsed_ms=" + strconv.Itoa(elapsed) + " db_ms=" + strconv.Itoa(db) + " db_wait_ms=" + strconv.Itoa(dbWait) +
		" roster_wait_ms=" + strconv.Itoa(rosterWait)
}

// TestStubBrokerDrawsItsAnswerTimesFromTheDaysRequestLines: a sample of Dispatch's request lines
// of routes that call the broker gives each line's time outside Dispatch's database and roster
// waits, by the broker route its Dispatch route calls, and each answer waits one of its route's;
// a line of a route that calls no broker, one answered with no 2xx, and one of another day are
// refused by number.
func TestStubBrokerDrawsItsAnswerTimesFromTheDaysRequestLines(t *testing.T) {
	t.Parallel()
	day := "2026-11-30"
	sample := writeStubSample(t, day, "a test",
		brokerRequestLine("2026-11-30T10:00:00Z", "GET", "/api/v1/credential-requests", 200, 156, 2, 76, 0),
		brokerRequestLine("2026-11-30T10:00:01Z", "GET", "/api/v1/credential-requests", 200, 300, 40, 10, 50),
		brokerRequestLine("2026-11-30T10:00:02Z", "GET", "/api/v1/credentials/capabilities", 200, 30, 0, 0, 0))
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-account"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := stubBrokerArgs([]string{"-token-file", tokenFile, "-sample", sample})
	if err != nil {
		t.Fatal(err)
	}
	want := standIn{AnswerTime: standInSample, Day: day, Source: "a test", Answers: 3, P50Seconds: 0.078, P95Seconds: 0.2}
	if opts.answerTime != want {
		t.Errorf("the sample's answer time is %+v, want %+v: outside times 78ms, 200ms and 30ms", opts.answerTime, want)
	}
	server := httptest.NewServer((&stubBroker{token: opts.token, draws: opts.draws, lg: log.New(io.Discard, "", 0)}).handler())
	t.Cleanup(server.Close)
	for route, least := range map[string]time.Duration{"/v1/pending?approver=ada": 78 * time.Millisecond, "/.well-known/oauth-authorization-server": 30 * time.Millisecond} {
		request, _ := http.NewRequest(http.MethodGet, server.URL+route, nil)
		request.Header.Set("Authorization", "Bearer dispatch-account")
		started := time.Now()
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if took := time.Since(started); took < least {
			t.Errorf("GET %s answered after %s, before the least of its route's sampled times, %s", route, took, least)
		}
	}
	for name, c := range map[string]struct {
		line, refusal string
	}{
		"a route that calls no broker": {brokerRequestLine("2026-11-30T10:00:00Z", "GET", "/api/v1/issues", 200, 10, 1, 0, 0), "line 1 is a request of GET /api/v1/issues, which calls no broker route"},
		"an answer with no 2xx":        {brokerRequestLine("2026-11-30T10:00:00Z", "GET", "/api/v1/credential-requests", 503, 10, 1, 0, 0), "line 1 answered 503"},
		"another day":                  {brokerRequestLine("2026-12-01T00:00:01Z", "GET", "/api/v1/credential-requests", 200, 10, 1, 0, 0), "line 1 was logged on 2026-12-01"},
	} {
		_, err := stubBrokerArgs([]string{"-token-file", tokenFile, "-sample", writeStubSample(t, day, "a test", c.line)})
		if err == nil || !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("a sample holding %s gave %v, want %q", name, err, c.refusal)
		}
	}
}

// brokerCallsFile is production's count of Dispatch's broker calls on the named day: the request
// lines of each route that calls the broker, by status, and the requests of a broker token's
// callers, each of which the token check asks the broker about at most once.
const brokerCallsFile = "broker-calls-2026-11-30.json"

// brokerCalls is brokerCallsFile.
type brokerCalls struct {
	Day                 string                    `json:"day"`
	From                string                    `json:"from"`
	To                  string                    `json:"to"`
	Commands            []string                  `json:"commands"`
	Routes              map[string]map[string]int `json:"routes"`
	BrokerTokenRequests int                       `json:"broker_token_requests"`
}

// TestTheBrokerStandInStandsForTheDaysBrokerCalls: a stand-in stays out only where the named day
// holds no call of its service. Production's Dispatch called the broker from each route
// brokerCallsFile counts, so the copy sets the broker's settings to the stand-in, and each route
// of the day's calls is one stubBrokerDispatchRoutes times.
func TestTheBrokerStandInStandsForTheDaysBrokerCalls(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(brokerCallsFile)
	if err != nil {
		t.Fatal(err)
	}
	var calls brokerCalls
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls.Commands) == 0 || calls.Day == "" {
		t.Fatalf("%s names no day and no command that read it", brokerCallsFile)
	}
	total := 0
	for _, route := range slices.Sorted(maps.Keys(calls.Routes)) {
		for _, n := range calls.Routes[route] {
			total += n
		}
		if _, ok := stubBrokerDispatchRoutes[route]; !ok {
			t.Errorf("production's Dispatch called the broker from %s on %s, which stubBrokerDispatchRoutes does not time", route, calls.Day)
		}
	}
	t.Logf("%s: %d request lines of routes that call the broker, %d requests of a broker token's callers", calls.Day, total, calls.BrokerTokenRequests)
	values := manifestValues(t, "dispatch.yaml")
	if total > 0 && values["DISPATCH_AGENT_SECRETS_URL"] != "http://stub-broker.__NAMESPACE__.svc:8781" {
		t.Errorf("production's Dispatch called the broker %d times on %s, and the copy's DISPATCH_AGENT_SECRETS_URL is %q, not the stand-in", total, calls.Day, values["DISPATCH_AGENT_SECRETS_URL"])
	}
}
