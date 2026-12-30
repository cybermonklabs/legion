package githubapp

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// queryToday is how the client held a query's answer before the GraphQL hold moved into githubrate
// (graphQLRateLimitAt at 6c433d302b1): whether it held it, for how long, and whether it held it as
// a secondary limit, which holds the installation's REST calls and its queries together.
type queryToday struct {
	held      bool
	wait      time.Duration
	secondary bool
}

// TestEachQueryAnswerIsHeldAtLeastAsBeforeAndWhereverTheRuleReadsARefusal reads each answer to a
// query as the client holds it (graphQLRateLimitAt) and as the refusal rule counts it
// (githubrate.ReadAnswer, the census class). An answer held before is held still, for no shorter a
// wait and in no narrower a scope; an answer the rule reads as a refusal is held, for at least the
// wait GitHub names (githubrate.LimitWait); and an answer neither held before nor read as a refusal
// by the rule is not held. A 422 is the exception the rule's reading does not decide: it is GitHub's
// answer to its caller, as on main (TestAQuerys422IsGitHubsAnswer).
func TestEachQueryAnswerIsHeldAtLeastAsBeforeAndWhereverTheRuleReadsARefusal(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		rateLimited       = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`
		rateLimitedBare   = `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`
		primaryUntyped    = `{"data":null,"errors":[{"message":"API rate limit exceeded for installation ID 7."}]}`
		secondaryErrors   = `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`
		secondaryInside   = `{"data":null,"errors":[{"message":"Slow down: this query met a secondary rate limit."}]}`
		secondaryMessage  = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.github.com/graphql/overview/rate-limits-and-node-limits-for-the-graphql-api#secondary-rate-limits"}`
		forbidden         = `{"data":{"repository":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`
		data              = `{"data":{"repository":{"name":"envoy"}}}`
		notFound          = `{"message":"Not Found","documentation_url":"https://docs.github.com/graphql"}`
		secondsAfterRetry = 90
	)
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		class  string
		today  queryToday
	}{
		{"a 200 with a RATE_LIMITED error", http.StatusOK, http.Header{}, rateLimited, "primary", queryToday{true, time.Minute, false}},
		{"a 200 with a RATE_LIMITED error and a Retry-After", http.StatusOK, http.Header{"Retry-After": {strconv.Itoa(secondsAfterRetry)}}, rateLimited, "secondary", queryToday{true, secondsAfterRetry * time.Second, false}},
		{"a 200 with a RATE_LIMITED error, no request remaining and a reset", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, rateLimited, "primary", queryToday{true, 10 * time.Minute, false}},
		{"a 200 with a RATE_LIMITED error that names no message", http.StatusOK, http.Header{}, rateLimitedBare, "unclassified", queryToday{true, time.Minute, false}},
		{"a 200 with GitHub's primary message in an error of no type", http.StatusOK, http.Header{}, primaryUntyped, "primary", queryToday{}},
		{"a 200 with GitHub's secondary wording in its errors", http.StatusOK, http.Header{}, secondaryErrors, "secondary", queryToday{true, time.Minute, true}},
		{"a 200 with the secondary wording inside an error's message", http.StatusOK, http.Header{}, secondaryInside, "", queryToday{true, time.Minute, true}},
		{"a 200 with GitHub's secondary wording in its top-level message", http.StatusOK, http.Header{}, secondaryMessage, "", queryToday{true, time.Minute, true}},
		{"a 200 with its data, no request remaining and a reset", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, data, "", queryToday{true, 10 * time.Minute, false}},
		{"a 200 with its data and a Retry-After", http.StatusOK, http.Header{"Retry-After": {"30"}}, data, "", queryToday{true, 30 * time.Second, true}},
		{"a 200 with a FORBIDDEN error alone", http.StatusOK, http.Header{}, forbidden, "", queryToday{}},
		{"a 200 with its data and no error", http.StatusOK, http.Header{}, data, "", queryToday{}},
		{"a 403 with a RATE_LIMITED error", http.StatusForbidden, http.Header{}, rateLimited, "primary", queryToday{true, time.Minute, false}},
		{"a 400 with a RATE_LIMITED error", http.StatusBadRequest, http.Header{}, rateLimited, "", queryToday{true, time.Minute, false}},
		{"a 403 with GitHub's secondary wording and a Retry-After", http.StatusForbidden, http.Header{"Retry-After": {"120"}}, secondaryMessage, "secondary", queryToday{true, 2 * time.Minute, true}},
		{"a 502 with a RATE_LIMITED error", http.StatusBadGateway, http.Header{}, rateLimited, "", queryToday{true, time.Minute, false}},
		{"a 404 with a Retry-After", http.StatusNotFound, http.Header{"Retry-After": {"60"}}, notFound, "", queryToday{}},
		{"a 404 with no request remaining and a reset", http.StatusNotFound, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, notFound, "", queryToday{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			class := queryCensusClass(row.status, row.header, row.body)
			if class != row.class {
				t.Errorf("the rule counts the answer as class %q, want %q", class, row.class)
			}
			limited, secondary := graphQLRateLimitAt(row.status, row.header, []byte(row.body), now)
			if row.today.held {
				if limited == nil {
					t.Fatalf("the answer is not held, where the client held it %s (secondary %v)", row.today.wait, row.today.secondary)
				}
				if limited.Wait < row.today.wait {
					t.Errorf("the answer is held %s, shorter than the %s the client held it", limited.Wait, row.today.wait)
				}
				if row.today.secondary && !secondary {
					t.Error("the answer is held as the GraphQL budget's limit alone, where the client held it as a secondary limit, of the REST calls too")
				}
			}
			if class != "" {
				if limited == nil {
					t.Fatalf("the rule reads the answer as a %s refusal, and the client does not hold it", class)
				}
				if wait := githubrate.LimitWait(row.header, now); limited.Wait < wait {
					t.Errorf("the %s refusal is held %s, shorter than the %s GitHub names", class, limited.Wait, wait)
				}
			}
			if !row.today.held && class == "" && limited != nil {
				t.Errorf("the client holds an answer it did not hold and the rule reads as no refusal: %v", limited)
			}
		})
	}
}

// TestAQuerys422IsGitHubsAnswer reads a query's 422, whole and cut off, as the client reads it
// (graphQLRateLimitAt, cutOffGraphQLRateLimitAt). A 422 goes back to the caller as GitHub gave it,
// as on main, whatever the rule reads it as: its Retry-After holds nothing, and nor does wording that
// mentions a rate limit outside a documented message. Only authoritative rate headers,
// X-RateLimit-Remaining 0 and a reset, record a hold, of the queries after it until the reset, and
// that hold does not replace the caller's answer (Answered). An envelope typed RATE_LIMITED is the
// limit at any status, as the client held it before.
func TestAQuerys422IsGitHubsAnswer(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		validation  = `{"message":"Validation Failed","errors":[{"message":"the input is not valid"}]}`
		mentions    = `{"message":"Validation Failed","errors":[{"message":"rate limit is not a field of this input"}]}`
		rateLimited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`
	)
	exhausted := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	for _, row := range []struct {
		name     string
		header   http.Header
		body     string
		cut      bool
		limit    bool
		answered time.Duration
	}{
		{"a whole 422 with a Retry-After", http.Header{"Retry-After": {"60"}}, validation, false, false, 0},
		{"a 422 cut off with a Retry-After", http.Header{"Retry-After": {"60"}}, validation, true, false, 0},
		{"a whole 422 whose errors mention a rate limit", http.Header{}, mentions, false, false, 0},
		{"a 422 cut off whose errors mention a rate limit", http.Header{}, mentions, true, false, 0},
		{"a whole 422 with no request remaining and a reset", exhausted, validation, false, false, 10 * time.Minute},
		{"a 422 cut off with no request remaining and a reset", exhausted, validation, true, false, 10 * time.Minute},
		{"a whole 422 with a RATE_LIMITED error", http.Header{}, rateLimited, false, true, 0},
		{"a 422 cut off with a RATE_LIMITED error", http.Header{}, rateLimited, true, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := []byte(row.body)
			limited, _ := graphQLRateLimitAt(http.StatusUnprocessableEntity, row.header, body, now)
			if row.cut {
				// Cut just after the body's last string, so the part that arrives keeps every message.
				limited, _ = cutOffGraphQLRateLimitAt(http.StatusUnprocessableEntity, row.header, body[:bytes.LastIndexByte(body, '"')+1], now)
			}
			switch {
			case row.limit && (limited == nil || limited.Answered):
				t.Errorf("the 422 reads %+v; want the limit", limited)
			case row.answered > 0 && (limited == nil || !limited.Answered || limited.Wait != row.answered):
				t.Errorf("the 422 reads %+v; want GitHub's answer, with a hold of %s recorded behind it", limited, row.answered)
			case !row.limit && row.answered == 0 && limited != nil:
				t.Errorf("the 422 reads %+v; want GitHub's answer and no hold", limited)
			}
		})
	}
}

// queryCensusClass is the class the refusal rule counts a query's answer under (githubrate.ReadAnswer
// of a GraphQL answer), read from the whole body at once.
func queryCensusClass(status int, header http.Header, body string) string {
	answer := wholeQueryAnswer{Reader: strings.NewReader(body), body: []byte(body)}
	read, reading := githubrate.ReadAnswer(status, header, answer, true)
	_, _ = io.Copy(io.Discard, read)
	_ = read.Close()
	class, _ := reading.Class()
	return class
}

// wholeQueryAnswer is a body the rule reads whole where it lies (QuotaBodySnapshot), as it does a
// body its transport buffered, so the reading is done when ReadAnswer returns.
type wholeQueryAnswer struct {
	io.Reader
	body []byte
}

func (wholeQueryAnswer) Close() error { return nil }

func (a wholeQueryAnswer) QuotaBodySnapshot() ([]byte, bool) { return a.body, true }

// graphQLLimitReading names the functions that decide whether a query's answer is a limit, how long
// it holds and in which scope. Each decides by the shared rule's hold of a query
// (githubrate.QueryHoldOf) alone.
var graphQLLimitReading = []string{"GraphQLRateLimit", "graphQLRateLimitAt", "pacingLimit", "readGraphQLLimitEvidence", "graphQLAs"}

// graphQLLimitReadingMustHave are the functions of graphQLLimitReading the package must declare,
// so a check that finds none of them fails rather than passes.
var graphQLLimitReadingMustHave = []string{"GraphQLRateLimit", "graphQLRateLimitAt", "graphQLAs"}

// ownGraphQLLimitReading is what a function of graphQLLimitReading may not do: read a rate header
// by name, compare a status with net/http's constants, parse a body as JSON, or decide by
// githubrate's parts of a hold rather than its hold of a query.
func ownGraphQLLimitReading(fset *token.FileSet, files []*ast.File, names []string) (found map[string]bool, findings []string) {
	scoped := map[string]bool{}
	for _, name := range names {
		scoped[name] = true
	}
	found = map[string]bool{}
	ruleParts := map[string]bool{"ClassifyGraphQLError": true, "NamesSecondaryLimit": true, "GraphQLRateLimitedType": true, "HoldOf": true, "LimitWait": true, "ReadBody": true}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !scoped[fn.Name.Name] {
				continue
			}
			found[fn.Name.Name] = true
			note := func(at token.Pos, what string) {
				findings = append(findings, fmt.Sprintf("%s: %s %s", fset.Position(at), fn.Name.Name, what))
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					selector, ok := node.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if (selector.Sel.Name == "Get" || selector.Sel.Name == "Values") && len(node.Args) == 1 {
						if literal, ok := node.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
							name, _ := strconv.Unquote(literal.Value)
							if lower := strings.ToLower(name); strings.HasPrefix(lower, "x-ratelimit-") || lower == "retry-after" {
								note(node.Pos(), "reads the header "+name)
							}
						}
					}
					if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "json" && (selector.Sel.Name == "Unmarshal" || selector.Sel.Name == "NewDecoder") {
						note(node.Pos(), "parses a body with json."+selector.Sel.Name)
					}
				case *ast.SelectorExpr:
					pkg, ok := node.X.(*ast.Ident)
					if !ok {
						return true
					}
					switch {
					case pkg.Name == "http" && strings.HasPrefix(node.Sel.Name, "Status"):
						note(node.Pos(), "compares a status with http."+node.Sel.Name)
					case pkg.Name == "githubrate" && ruleParts[node.Sel.Name]:
						note(node.Pos(), "decides by githubrate."+node.Sel.Name)
					}
				}
				return true
			})
		}
	}
	return found, findings
}

// TestTheClientReadsAQuerysLimitByTheSharedRuleAlone checks the package's own files: no function
// that decides a query's limit (graphQLLimitReading) reads a rate header, tests a status, parses
// the envelope or decides by githubrate's parts of a hold. The decision is githubrate's
// (QueryHoldOf), so the census and the hold read each answer alike.
func TestTheClientReadsAQuerysLimitByTheSharedRuleAlone(t *testing.T) {
	t.Run("a planted reading of its own is found", func(t *testing.T) {
		const planted = `package p

import (
	"encoding/json"
	"net/http"
)

func graphQLRateLimitAt(status int, header http.Header, body []byte) bool {
	var envelope struct{ Message string }
	_ = json.Unmarshal(body, &envelope)
	return status == http.StatusOK && header.Get("X-Ratelimit-Remaining") == "0"
}

func limitWording(header http.Header, name string) string { return header.Get(name) + header.Get("Retry-After") }
`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "planted.go", planted, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		found, findings := ownGraphQLLimitReading(fset, []*ast.File{file}, graphQLLimitReading)
		if !found["graphQLRateLimitAt"] || len(findings) != 3 {
			t.Fatalf("the check found %v and %d findings in a planted reading of three, want graphQLRateLimitAt and 3: %v", found, len(findings), findings)
		}
	})
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(source, []byte("package githubapp")) && !bytes.Contains(source, []byte("\npackage githubapp")) {
			continue
		}
		file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	found, findings := ownGraphQLLimitReading(fset, files, graphQLLimitReading)
	for _, name := range graphQLLimitReadingMustHave {
		if !found[name] {
			t.Errorf("the check could not read %s among the package's %d source files, so it read nothing it must", name, len(files))
		}
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}
