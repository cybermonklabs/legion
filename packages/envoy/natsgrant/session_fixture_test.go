package natsgrant_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var updateSessionFixture = flag.Bool("update", false, "rewrite the session grants in packages/contracts/fixtures from natsgrant")

const (
	sessionFixturePath       = "../../contracts/fixtures/session-grant.json"
	nativeSessionFixturePath = "../../contracts/fixtures/native-session-grant.json"
)

const sessionFixtureID = "ses_fixture_placeholder"

type sessionFixture struct {
	SessionID     string   `json:"session_id"`
	ContextID     string   `json:"context_id,omitempty"`
	Publish       []string `json:"publish"`
	Subscribe     []string `json:"subscribe"`
	PublishDeny   []string `json:"publish_deny,omitempty"`
	SubscribeDeny []string `json:"subscribe_deny,omitempty"`
}

func renderSessionFixture(t *testing.T, fixture sessionFixture) []byte {
	t.Helper()
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	require.NoError(t, encoder.Encode(fixture))
	return written.Bytes()
}

// If this test fails because it is brittle, delete it.
func TestTheSessionGrantFixtureIsNatsgrantSession(t *testing.T) {
	grant, err := natsgrant.Session(sessionFixtureID)
	require.NoError(t, err)
	requireSessionFixture(t, sessionFixturePath, "packages/envoy-client/test/nats-server.ts (sessionGrantConfig)", sessionFixture{SessionID: sessionFixtureID,
		Publish: grant.Publish, Subscribe: grant.Subscribe, PublishDeny: grant.PublishDeny, SubscribeDeny: grant.SubscribeDeny})
}

func TestTheNativeSessionGrantFixtureIsNatsgrantNativeSession(t *testing.T) {
	const sessionID = "00000000-0000-7000-8000-000000000000"
	contextID := strings.Repeat("0", 64)
	grant, err := natsgrant.NativeSession(sessionID, contextID)
	require.NoError(t, err)
	requireSessionFixture(t, nativeSessionFixturePath, "packages/envoy/nativeclient/wire_live_test.go and packages/envoy-client/src/__tests__/native-roles-hub.test.ts",
		sessionFixture{SessionID: sessionID, ContextID: contextID, Publish: grant.Publish, Subscribe: grant.Subscribe,
			PublishDeny: grant.PublishDeny, SubscribeDeny: grant.SubscribeDeny})
}

func requireSessionFixture(t *testing.T, path, readers string, want sessionFixture) {
	t.Helper()
	rendered := renderSessionFixture(t, want)
	if *updateSessionFixture {
		require.NoError(t, os.WriteFile(path, rendered, 0o644))
	}
	var committed sessionFixture
	readJSON(t, path, &committed)
	require.NotEmpty(t, committed.Publish, "%s holds no publish list, so it says nothing about the grant", path)
	rewrite := "write it again with `go test -run " + t.Name() + " ./natsgrant/ -update`"
	require.Equal(t, want, committed,
		"%s is not what natsgrant builds for %q: "+rewrite+", and run the tests that read it: %s",
		path, want.SessionID, readers)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(rendered), string(raw),
		"%s holds the grant but not the bytes the -update run writes: "+rewrite, path)
}
