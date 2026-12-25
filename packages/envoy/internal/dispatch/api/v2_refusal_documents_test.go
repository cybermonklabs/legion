package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"reflect"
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
	held       int
	took       time.Duration
	mismatches map[string]*v2RefusalMismatch
}{mismatches: map[string]*v2RefusalMismatch{}}

type v2RefusalMismatch struct {
	count int
	first string
}

var v2RefusalContract = sync.OnceValues(loadTourContract)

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
	start := time.Now()
	contract, err := v2RefusalContract()
	if err == nil {
		if openAPIAt(contract.document, "paths", pattern, strings.ToLower(method)) == nil {
			return
		}
		if header.Get("Content-Encoding") == compressedEncoding {
			var reader *gzip.Reader
			reader, err = gzip.NewReader(bytes.NewReader(body))
			if err == nil {
				body, err = io.ReadAll(reader)
				if closed := reader.Close(); err == nil {
					err = closed
				}
			}
		}
		if err == nil {
			err = contract.answerHeld(method, pattern, status, header, body, true)
		}
	}
	took := time.Since(start)
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	heldV2Refusals.held++
	heldV2Refusals.took += took
	if err == nil {
		return
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	key := fmt.Sprintf("%s %s %d %s", method, pattern, status, refusal.Code)
	if mismatch := heldV2Refusals.mismatches[key]; mismatch != nil {
		mismatch.count++
		return
	}
	heldV2Refusals.mismatches[key] = &v2RefusalMismatch{count: 1, first: err.Error()}
}

func takeHeldV2Refusals() (report string, failed bool) {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	var out strings.Builder
	fmt.Fprintf(&out, "api: the /api/v2 refusal guard held %d refusal bodies to their operations' documents in %s\n",
		heldV2Refusals.held, heldV2Refusals.took.Round(time.Millisecond))
	if len(heldV2Refusals.mismatches) == 0 {
		return out.String(), false
	}
	fmt.Fprintf(&out, "FAIL: %d /api/v2 refusal answer(s) hold to no schema their operation's document declares at their status:\n",
		len(heldV2Refusals.mismatches))
	for _, key := range slices.Sorted(maps.Keys(heldV2Refusals.mismatches)) {
		mismatch := heldV2Refusals.mismatches[key]
		fmt.Fprintf(&out, "  %s, %d answer(s); the first: %s\n", key, mismatch.count, strings.ReplaceAll(mismatch.first, "\n", "\n    "))
	}
	out.WriteString("A row declares each refusal body its handler answers in its shape (routeShape.Refusals), at each status it answers it;\n")
	out.WriteString("the documents are regenerated with `go run ./cmd/dispatch openapi` in packages/envoy.\n")
	return out.String(), true
}

func TestEveryV2RowThatAnswersIDAmbiguousListsItsCandidatesAt409(t *testing.T) {
	t.Parallel()
	tree, _ := readOpenAPITreeOf(t, apiV2)
	document, _ := tree.(map[string]any)
	paths, _ := document["paths"].(map[string]any)
	name := openAPISchemaName(reflect.TypeFor[idAmbiguousBody]())
	if openAPIAt(document, "components", "schemas", name, "properties", "candidates") == nil {
		t.Fatalf("the /api/v2 document's %s holds no candidates member", name)
	}
	checked := 0
	for _, route := range (&server{}).routes() {
		if route.Version != apiV2 || !slices.Contains(route.operationCodes(), apicode.IDAmbiguous) {
			continue
		}
		mediaType, want := "application/json", openAPISchemaPrefix+name
		if route.v2Bound() {
			mediaType, want = apirefusal.ProblemContentType, openAPISchemaPrefix+name+"Problem"
		}
		schema := openAPIAt(paths, route.Pattern, strings.ToLower(route.Method), "responses", "409", "content", mediaType, "schema")
		if refs := openAPIAnyOfRefs(schema); !slices.Contains(refs, want) {
			t.Errorf("%s %s answers 409 ID_AMBIGUOUS with its candidates, and its 409 under %s lists %v, not %s",
				route.Method, route.Pattern, mediaType, refs, want)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no /api/v2 row answers ID_AMBIGUOUS, so this test read nothing")
	}
	t.Logf("%d /api/v2 rows answer ID_AMBIGUOUS, each with %s at 409", checked, name)
}
