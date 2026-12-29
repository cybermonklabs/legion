package rolegeneration_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/rolegeneration"
	"github.com/cybermonklabs/legion/packages/envoy/rolegeneration/rolegenerationtest"
)

const (
	testBucket = "role-generation-test"
	testName   = "roles/generation.json"
)

type rig struct {
	server *rolegenerationtest.Server
	object *rolegeneration.Object
}

func newRig(t *testing.T) rig {
	t.Helper()
	server := rolegenerationtest.NewServer(t)
	return rig{server: server, object: rolegeneration.New(server.Client(t), testBucket, testName)}
}

func (r rig) put(t *testing.T, b rolegeneration.Body) int64 {
	t.Helper()
	return r.server.Put(testBucket, testName, encode(t, b))
}

func (r rig) stored(t *testing.T) ([]byte, int64) {
	t.Helper()
	raw, generation, ok := r.server.Get(testBucket, testName)
	if !ok {
		t.Fatalf("the fake holds no object %s/%s", testBucket, testName)
	}
	return raw, generation
}

func (r rig) storedBody(t *testing.T) rolegeneration.Body {
	t.Helper()
	raw, _ := r.stored(t)
	b, err := rolegeneration.Decode(raw)
	if err != nil {
		t.Fatalf("the stored body %s does not decode: %v", raw, err)
	}
	return b
}

func (r rig) requestsSince(n int) []string {
	return requestLines(r.server.Requests()[n:])
}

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

func landedUploads(requests []rolegenerationtest.Request) int {
	n := 0
	for _, req := range requests {
		if req.Kind == rolegenerationtest.KindUpload && req.Status == http.StatusOK {
			n++
		}
	}
	return n
}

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

func moving(generation int64, recoveryID string) rolegeneration.Body {
	return rolegeneration.Body{Generation: generation, RecoveryID: recoveryID, State: rolegeneration.Moving}
}
