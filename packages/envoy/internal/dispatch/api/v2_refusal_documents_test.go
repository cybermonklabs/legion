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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var heldV2Refusals = struct {
	sync.Mutex
	held   int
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
	refusal := heldV2Refusal{method, pattern, status, header.Get("Content-Type"), header.Get("Content-Encoding"), string(body)}
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	heldV2Refusals.held++
	heldV2Refusals.bodies[refusal]++
}

func (refusal heldV2Refusal) holds(contract *tourContract) error {
	if openAPIAt(contract.document, "paths", refusal.pattern, strings.ToLower(refusal.method)) == nil {
		return nil
	}
	body := []byte(refusal.body)
	if refusal.encoding == compressedEncoding {
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return err
		}
		body, err = io.ReadAll(reader)
		if closed := reader.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return err
		}
	}
	header := http.Header{"Content-Type": {refusal.contentType}}
	return contract.answerHeld(refusal.method, refusal.pattern, refusal.status, header, body, true)
}

func takeHeldV2Refusals() (report string, failed bool) {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	start := time.Now()
	contract, loadErr := v2RefusalContract()
	mismatches := map[string]*v2RefusalMismatch{}
	for refusal, count := range heldV2Refusals.bodies {
		err := loadErr
		if err == nil {
			err = refusal.holds(contract)
		}
		if err == nil {
			continue
		}
		var named struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(refusal.body), &named)
		key := fmt.Sprintf("%s %s %d %s", refusal.method, refusal.pattern, refusal.status, named.Code)
		if mismatch := mismatches[key]; mismatch != nil {
			mismatch.count += count
			continue
		}
		mismatches[key] = &v2RefusalMismatch{count: count, first: err.Error()}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "api: the /api/v2 refusal guard held %d refusal bodies, %d distinct, to their operations' documents in %s\n",
		heldV2Refusals.held, len(heldV2Refusals.bodies), time.Since(start).Round(time.Millisecond))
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
