package rolegeneration_test

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
)

const (
	testBucket = "role-generation-test"
	testName   = "roles/generation.json"
)

type rig struct {
	server    *rolegenerationtest.Server
	object    *rolegeneration.Object
	authority *rolegeneration.Authority
}

func newRig(t *testing.T) rig {
	t.Helper()
	server := rolegenerationtest.NewServer(t)
	object := rolegeneration.New(server.Client(t), testBucket, testName)
	return rig{server: server, object: object, authority: rolegeneration.NewAuthority(object)}
}

func (r rig) put(t *testing.T, b rolegeneration.Body) int64 {
	t.Helper()
	return r.server.Put(testBucket, testName, encode(t, b))
}

func (r rig) requestsSince(n int) []string {
	lines := []string{}
	for _, req := range r.server.Requests()[n:] {
		line := req.Method + " " + req.Kind
		if req.Generation != "" {
			line += " generation=" + req.Generation
		}
		if req.Kind == rolegenerationtest.KindUpload {
			line += " ifGenerationMatch=" + req.IfGenerationMatch
		}
		lines = append(lines, line+" "+strconv.Itoa(req.Status))
	}
	return lines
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
