package rolegeneration_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
)

// The object every fake-backed test reads and writes. Its name holds slashes, so each request
// path-escapes it as Cloud Storage's JSON API needs.
const (
	testBucket = "role-generation-test"
	testName   = "roles/generation.json"
)

// rig is one test's fake Cloud Storage and the object rolegeneration reaches through it.
type rig struct {
	server *rolegenerationtest.Server
	object *rolegeneration.Object
}

func newRig(t *testing.T) rig {
	t.Helper()
	server := rolegenerationtest.NewServer(t)
	return rig{server: server, object: rolegeneration.New(server.Client(t), testBucket, testName)}
}

// put stores b's encoding as the object, as an unconditional write, and answers its object
// generation.
func (r rig) put(t *testing.T, b rolegeneration.Body) int64 {
	t.Helper()
	return r.server.Put(testBucket, testName, encode(t, b))
}

// stored answers the object's bytes and object generation, failing the test where none exists.
func (r rig) stored(t *testing.T) ([]byte, int64) {
	t.Helper()
	raw, generation, ok := r.server.Get(testBucket, testName)
	if !ok {
		t.Fatalf("the fake holds no object %s/%s", testBucket, testName)
	}
	return raw, generation
}

// storedBody decodes the object's bytes.
func (r rig) storedBody(t *testing.T) rolegeneration.Body {
	t.Helper()
	raw, _ := r.stored(t)
	b, err := rolegeneration.Decode(raw)
	if err != nil {
		t.Fatalf("the stored body %s does not decode: %v", raw, err)
	}
	return b
}

// requestsSince is the fake's log after its first n requests, one line for each request.
func (r rig) requestsSince(n int) []string {
	return requestLines(r.server.Requests()[n:])
}

// requestLines writes each logged request as "GET read 200" or "POST upload
// ifGenerationMatch=<n> 412", so a test compares the sequence of calls in one line.
func requestLines(requests []rolegenerationtest.Request) []string {
	lines := make([]string, 0, len(requests))
	for _, req := range requests {
		lines = append(lines, requestLine(req.Method, req.Kind, req.IfGenerationMatch, strconv.Itoa(req.Status)))
	}
	return lines
}

func requestLine(method, kind, match, outcome string) string {
	line := method + " " + kind
	if kind == rolegenerationtest.KindUpload || match != "" {
		line += " ifGenerationMatch=" + match
	}
	return line + " " + outcome
}

// landedUploads counts the uploads the fake answered 200 among requests.
func landedUploads(requests []rolegenerationtest.Request) int {
	n := 0
	for _, req := range requests {
		if req.Kind == rolegenerationtest.KindUpload && req.Status == http.StatusOK {
			n++
		}
	}
	return n
}

// uploads counts the upload attempts among requests, whatever their answer.
func uploads(requests []rolegenerationtest.Request) int {
	n := 0
	for _, req := range requests {
		if req.Kind == rolegenerationtest.KindUpload {
			n++
		}
	}
	return n
}

func encode(t *testing.T, b rolegeneration.Body) []byte {
	t.Helper()
	raw, err := b.Encode()
	if err != nil {
		t.Fatalf("encode %+v: %v", b, err)
	}
	return raw
}

// moving is the body an advance or a creation writes: generation, id, state moving, from and stamp
// null.
func moving(generation int64, recoveryID string) rolegeneration.Body {
	return rolegeneration.Body{Generation: generation, RecoveryID: recoveryID, State: rolegeneration.Moving}
}
