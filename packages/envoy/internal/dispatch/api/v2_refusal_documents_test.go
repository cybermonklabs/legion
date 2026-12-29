package api

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var heldV2Refusals = struct {
	sync.Mutex
	bodies map[heldV2Refusal]int
}{bodies: map[heldV2Refusal]int{}}

type heldV2Refusal struct {
	method, pattern       string
	status                int
	contentType, encoding string
	body                  string
}

type v2RefusalMismatch struct {
	count int
	first string
}

func holdV2Answers(w http.ResponseWriter, r *http.Request, route apiRoute) (http.ResponseWriter, func()) {
	if r.Method == http.MethodHead {
		return w, func() {}
	}
	seen := &refusalSeen{ResponseWriter: w}
	return seen, func() {
		if seen.refusal != nil && seen.code != http.StatusNoContent && seen.code != http.StatusNotModified {
			holdV2RefusalBody(route.Method, route.Pattern, seen.code, seen.Header(), seen.refusal.Bytes())
		}
	}
}

type refusalSeen struct {
	http.ResponseWriter
	code    int
	refusal *bytes.Buffer
}

func (s *refusalSeen) WriteHeader(code int) {
	s.seen(code)
	s.ResponseWriter.WriteHeader(code)
}

func (s *refusalSeen) Write(body []byte) (int, error) {
	s.seen(http.StatusOK)
	if s.refusal != nil {
		s.refusal.Write(body)
	}
	return s.ResponseWriter.Write(body)
}

func (s *refusalSeen) seen(code int) {
	if s.code != 0 {
		return
	}
	s.code = code
	if code >= http.StatusBadRequest || strings.HasPrefix(s.Header().Get("Content-Type"), apirefusal.ProblemContentType) {
		s.refusal = &bytes.Buffer{}
	}
}

func (s *refusalSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *refusalSeen) Flush() { _ = http.NewResponseController(s.ResponseWriter).Flush() }

func (s *refusalSeen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}

func holdV2RefusalBody(method, pattern string, status int, header http.Header, body []byte) {
	refusal := heldV2Refusal{method, pattern, status, header.Get("Content-Type"), header.Get("Content-Encoding"), string(body)}
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	heldV2Refusals.bodies[refusal]++
}

func (refusal heldV2Refusal) plain() ([]byte, error) {
	body := []byte(refusal.body)
	if refusal.encoding != compressedEncoding {
		return body, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	body, err = io.ReadAll(reader)
	if closed := reader.Close(); err == nil {
		err = closed
	}
	return body, err
}

func (refusal heldV2Refusal) holds(contract *tourContract, body []byte) error {
	if openAPIAt(contract.document, "paths", refusal.pattern, strings.ToLower(refusal.method)) == nil {
		return nil
	}
	header := http.Header{"Content-Type": {refusal.contentType}}
	return contract.answerHeld(refusal.method, refusal.pattern, refusal.status, header, body, true)
}

func (refusal heldV2Refusal) compare(other heldV2Refusal) int {
	return cmp.Or(
		strings.Compare(refusal.method, other.method), strings.Compare(refusal.pattern, other.pattern),
		cmp.Compare(refusal.status, other.status), strings.Compare(refusal.contentType, other.contentType),
		strings.Compare(refusal.encoding, other.encoding), strings.Compare(refusal.body, other.body),
	)
}

func takeHeldV2Refusals() (report string, failed bool) {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	return heldV2Report(heldV2Refusals.bodies, loadTourContract)
}

func takeHeldV2RefusalsOf(method, pattern string) map[heldV2Refusal]int {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	taken := map[heldV2Refusal]int{}
	for refusal, count := range heldV2Refusals.bodies {
		if refusal.method == method && refusal.pattern == pattern {
			taken[refusal] = count
			delete(heldV2Refusals.bodies, refusal)
		}
	}
	return taken
}

func heldV2Report(bodies map[heldV2Refusal]int, load func() (*tourContract, error)) (report string, failed bool) {
	start := time.Now()
	held := 0
	for _, count := range bodies {
		held += count
	}
	mismatches := map[string]*v2RefusalMismatch{}
	if held > 0 {
		contract, err := load()
		if err != nil {
			return fmt.Sprintf("FAIL: the /api/v2 refusal guard held %d refusal bodies and read no document to hold them to: %v\n", held, err), true
		}
		for _, refusal := range slices.SortedFunc(maps.Keys(bodies), heldV2Refusal.compare) {
			body, err := refusal.plain()
			if err == nil {
				err = refusal.holds(contract, body)
			}
			if err == nil {
				continue
			}
			var named struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(body, &named)
			key := fmt.Sprintf("%s %s %d %s", refusal.method, refusal.pattern, refusal.status, named.Code)
			if mismatch := mismatches[key]; mismatch != nil {
				mismatch.count += bodies[refusal]
				continue
			}
			mismatches[key] = &v2RefusalMismatch{count: bodies[refusal], first: err.Error()}
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "api: the /api/v2 refusal guard held %d refusal bodies, %d distinct, to their operations' documents in %s\n",
		held, len(bodies), time.Since(start).Round(time.Millisecond))
	if len(mismatches) == 0 {
		return out.String(), false
	}
	fmt.Fprintf(&out, "FAIL: %d /api/v2 refusal group(s) hold to no schema their operation's document declares at their status:\n",
		len(mismatches))
	for _, key := range slices.Sorted(maps.Keys(mismatches)) {
		mismatch := mismatches[key]
		fmt.Fprintf(&out, "  %s, %d answer(s); the first: %s\n", key, mismatch.count, strings.ReplaceAll(mismatch.first, "\n", "\n    "))
	}
	out.WriteString("A row declares each refusal body its handler answers in its shape (routeShape.Refusals), at each status it answers it;\n")
	out.WriteString("the documents are regenerated with `go run ./cmd/dispatch openapi` in packages/envoy.\n")
	return out.String(), true
}

// TestTheV2GuardHoldsAProblemFormRoutesRefusalToItsDocument: the guard the test binary puts around
// every /api/v2 route (heldV2Answers) keeps each refusal body a route in the problem form answers,
// and the check that ends the run (takeHeldV2Refusals) fails on a body that holds to no schema the
// route's operation declares at its status, naming the route, its status and its code, and passes
// a body that holds to one. A route in the plain form is not held, so its body is kept nowhere.
// The probe routes copy a bound GET row at paths of their own, the document is rendered with the
// problem-form probe in it, and the test takes the probes' bodies back so the run's own check never
// sees them.
func TestTheV2GuardHoldsAProblemFormRoutesRefusalToItsDocument(t *testing.T) {
	t.Parallel()
	routes := openAPIRoutes(apiV2)
	index := slices.IndexFunc(routes, func(route apiRoute) bool {
		return route.decoded() && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("the /api/v2 table has no bound GET row without a path parameter to copy")
	}
	problem, plain := routes[index], routes[index]
	problem.Pattern, problem.RefusalForm = "/api/v2/refusal-guard-probe", RefusalProblem
	plain.Pattern, plain.RefusalForm = "/api/v2/refusal-guard-probe-plain", RefusalPlain
	rendered, err := renderV2OpenAPIDocument([]apiRoute{problem})
	if err != nil {
		t.Fatal(err)
	}
	contract, err := tourContractOf("https://dispatch.test/refusal-guard-probe.json", rendered)
	if err != nil {
		t.Fatal(err)
	}
	const malformed = `{"code":"INTERNAL","error":"the probe's malformed problem"}`
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("body") == "malformed" {
			w.Header().Set("Content-Type", apirefusal.ProblemContentType)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(malformed))
			return
		}
		writeError(w, r, apicode.InternalError, "the probe's own fault")
	}
	for _, route := range []apiRoute{problem, plain} {
		served := withMountedRoute(route, loneCRWarner{}, answer)
		for _, body := range []string{"malformed", "well-formed"} {
			served(httptest.NewRecorder(), httptest.NewRequest(route.Method, route.Pattern+"?body="+body, nil))
		}
	}
	if kept := takeHeldV2RefusalsOf(plain.Method, plain.Pattern); len(kept) != 0 {
		t.Errorf("the guard kept %d bodies of a route in the plain form, want none", len(kept))
	}
	held := takeHeldV2RefusalsOf(problem.Method, problem.Pattern)
	if len(held) != 2 {
		t.Fatalf("the guard kept %d bodies of the route in the problem form, want its two", len(held))
	}
	load := func() (*tourContract, error) { return contract, nil }
	for refusal, count := range held {
		report, failed := heldV2Report(map[heldV2Refusal]int{refusal: count}, load)
		named := fmt.Sprintf("%s %s %d INTERNAL", problem.Method, problem.Pattern, http.StatusInternalServerError)
		switch {
		case refusal.body == malformed && (!failed || !strings.Contains(report, named)):
			t.Errorf("the guard's check of the malformed problem failed=%t, want a failure naming %q:\n%s", failed, named, report)
		case refusal.body != malformed && failed:
			t.Errorf("the guard's check of the well-formed problem %s failed:\n%s", refusal.body, report)
		}
	}
}
