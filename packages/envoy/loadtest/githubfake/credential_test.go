package githubfake_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// credentialKinds is each credential kind githubrate's counter names the token of a call in its
// native receipts, read from githubrate's code, with where: each string it gives a local or a
// field named credential, or a parameter so named of one of its own functions.
func credentialKinds(code *serverCode) (map[string][]string, error) {
	pkg := code.pkgs[code.module+"/githubrate"]
	if pkg == nil {
		return nil, fmt.Errorf("the server's code holds no githubrate")
	}
	kinds := map[string][]string{}
	add := func(expr ast.Expr) {
		literal, ok := expr.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return
		}
		if kind, err := strconv.Unquote(literal.Value); err == nil {
			kinds[kind] = append(kinds[kind], code.position(literal))
		}
	}
	isCredential := func(expr ast.Expr) bool {
		switch expr := expr.(type) {
		case *ast.Ident:
			return strings.EqualFold(expr.Name, "credential")
		case *ast.SelectorExpr:
			return strings.EqualFold(expr.Sel.Name, "credential")
		}
		return false
	}
	for _, fn := range code.funcs {
		if fn.pkg != pkg {
			continue
		}
		base := &reader{code: code, fn: fn, file: fn.file, frames: []frame{{owner: fn.decl.Type, params: fn.params}}}
		walkBody(fn, base, func(node ast.Node, r *reader) {
			switch node := node.(type) {
			case *ast.AssignStmt:
				if len(node.Lhs) != len(node.Rhs) {
					return
				}
				for i, lhs := range node.Lhs {
					if isCredential(lhs) {
						add(node.Rhs[i])
					}
				}
			case *ast.KeyValueExpr:
				if isCredential(node.Key) {
					add(node.Value)
				}
			case *ast.CallExpr:
				funcs, _ := r.callees(node, map[ast.Node]bool{})
				for _, callee := range funcs {
					for i, arg := range node.Args {
						if index, ok := paramAt(callee, i); ok && callee.pkg == pkg && strings.EqualFold(callee.params[index].name, "credential") {
							add(arg)
						}
					}
				}
			}
		})
	}
	if len(kinds) == 0 {
		return nil, fmt.Errorf("githubrate's code gives a credential no kind this reading finds")
	}
	return kinds, nil
}

// credentialCall is how this test makes a call of one credential kind: the bearer it carries ("":
// none), how the server's counter is told of that token, and whether the token spends counters of
// its own at GitHub, which GitHub names in each answer's X-RateLimit-* headers.
type credentialCall struct {
	bearer   string
	register func(counter *githubrate.Counter, token string)
	spends   bool
}

// Each credential kind githubrate's counter names a call's token (its native receipts'
// credential, read from its code) has a token class of the fake's own: the fake counts the calls
// of each kind under a class no other kind's calls are counted under. To each kind that spends
// counters of its own, an installation's token and a person's user access token, it answers the
// X-RateLimit-* headers of that installation's or that user's counters; to the others, none.
func TestTheFakeCountsEachCredentialKindOfTheServersCounterApart(t *testing.T) {
	t.Parallel()
	kinds, err := credentialKinds(readingOf(t).code)
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)})
	calls := map[string]credentialCall{
		"installation": {bearer: mint(t, base, "acme/widgets"), spends: true,
			register: func(counter *githubrate.Counter, token string) { counter.Register(token, "acme") }},
		"app":     {bearer: appJWT, register: (*githubrate.Counter).RegisterApp},
		"user":    {bearer: userToken, register: (*githubrate.Counter).RegisterUser, spends: true},
		"unknown": {bearer: "ghs_mintedbynofake"},
		"none":    {},
	}
	const class = "GET /repos/{owner}/{repo}"
	counted := map[string]string{}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		call, ok := calls[kind]
		if !ok {
			t.Errorf("githubrate names the credential kind %q (%s), which no call of this test makes: give it a token class of the fake's, and a call here", kind, strings.Join(kinds[kind], ", "))
			continue
		}
		var receipts bytes.Buffer
		counter := githubrate.NewCounter()
		counter.SetReceiptStream(githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "githubfake-test"}, slog.New(slog.NewJSONHandler(&receipts, nil)), nil))
		if call.register != nil {
			call.register(counter, call.bearer)
		}
		client := &http.Client{Transport: counter.Transport(base, testTransport)}
		before := countsOf(t, base)
		first := sendAs(t, client, base+"/repos/acme/widgets", call.bearer)
		second := sendAs(t, client, base+"/repos/acme/widgets", call.bearer)
		for _, named := range attemptCredentials(t, &receipts) {
			if named != kind {
				t.Errorf("the call this test makes as %s is one githubrate names %q", kind, named)
			}
		}
		after := countsOf(t, base)
		var classes []string
		for token, n := range after.Requests[class] {
			if n-before.Requests[class][token] == 2 {
				classes = append(classes, token)
			}
		}
		switch {
		case len(classes) != 1:
			t.Errorf("the fake counted the two %s calls under the token classes %v; want one class", kind, classes)
		case counted[classes[0]] != "":
			t.Errorf("the fake counts githubrate's %s and %s calls alike, under the token class %s", counted[classes[0]], kind, classes[0])
		default:
			counted[classes[0]] = kind
		}
		if !call.spends {
			if resource := first.Get("X-RateLimit-Resource"); resource != "" {
				t.Errorf("a %s call was answered X-RateLimit-* of %s; want none, as its token spends no counters of its own", kind, resource)
			}
			continue
		}
		limit := strconv.Itoa(githubfake.CoreLimit)
		for i, header := range []http.Header{first, second} {
			if used := strconv.Itoa(i + 1); header.Get("X-RateLimit-Resource") != "core" || header.Get("X-RateLimit-Limit") != limit || header.Get("X-RateLimit-Used") != used {
				t.Errorf("%s call %d was answered X-RateLimit-* %v; want core, %s used of %s, on its own counters", kind, i+1, header, used, limit)
			}
		}
	}
	t.Logf("token classes by githubrate's credential kind: %v", counted)
}

// sendAs sends GET url through client with bearer ("": none) and is the answer's header.
func sendAs(t *testing.T, client *http.Client, url, bearer string) http.Header {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d", url, response.StatusCode)
	}
	return response.Header
}

// attemptCredentials is the credential of each attempt receipt in receipts, as githubrate's
// receipt stream logs them.
func attemptCredentials(t *testing.T, receipts io.Reader) []string {
	t.Helper()
	var credentials []string
	lines := bufio.NewScanner(receipts)
	for lines.Scan() {
		var receipt struct {
			Kind       string `json:"kind"`
			Credential string `json:"credential"`
		}
		if err := json.Unmarshal(lines.Bytes(), &receipt); err != nil {
			t.Fatalf("decode the receipt %s: %v", lines.Bytes(), err)
		}
		if receipt.Kind == "attempt" {
			credentials = append(credentials, receipt.Credential)
		}
	}
	if len(credentials) == 0 {
		t.Fatal("githubrate's receipt stream logged no attempt")
	}
	return credentials
}
