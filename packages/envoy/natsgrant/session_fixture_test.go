package natsgrant_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

var updateSessionFixture = flag.Bool("update", false, "rewrite packages/contracts/fixtures/session-grant.json from natsgrant.Session")

const sessionFixturePath = "../../contracts/fixtures/session-grant.json"

const sessionFixtureID = "ses_fixture_placeholder"

type sessionFixture struct {
	SessionID     string   `json:"session_id"`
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

<<<<<<< ours
// The committed fixture is natsgrant.Session of its placeholder id, element for element, so the Bun
// rows that start a server from it hold a session to the grant the auth service gives one, and it
// is the bytes renderSessionFixture writes. A change to the grant, or a hand edit of the file, is
// red here until the fixture is written again: go test -tags testhooks -run
// TestTheSessionGrantFixtureIsNatsgrantSession ./natsgrant/ -update.
||||||| base
// The committed fixture is natsgrant.Session of its placeholder id, element for element, so the Bun
// rows that start a server from it hold a session to the grant the auth service gives one, and it
// is the bytes renderSessionFixture writes. A change to the grant, or a hand edit of the file, is
// red here until the fixture is written again: go test -run
// TestTheSessionGrantFixtureIsNatsgrantSession ./natsgrant/ -update.
=======
// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestTheSessionGrantFixtureIsNatsgrantSession(t *testing.T) {
	grant, err := natsgrant.Session(sessionFixtureID)
	require.NoError(t, err)
	want := sessionFixture{SessionID: sessionFixtureID, Publish: grant.Publish, Subscribe: grant.Subscribe,
		PublishDeny: grant.PublishDeny, SubscribeDeny: grant.SubscribeDeny}
	rendered := renderSessionFixture(t, want)
	if *updateSessionFixture {
		require.NoError(t, os.WriteFile(sessionFixturePath, rendered, 0o644))
	}
	var committed sessionFixture
	readJSON(t, sessionFixturePath, &committed)
	require.NotEmpty(t, committed.Publish, "%s holds no publish list, so it says nothing about the grant", sessionFixturePath)
	const rewrite = "write it again with `go test -tags testhooks -run TestTheSessionGrantFixtureIsNatsgrantSession ./natsgrant/ -update`"
	require.Equal(t, want, committed,
		"%s is not natsgrant.Session(%q): "+rewrite+", and run the Bun rows that read it (packages/envoy-client/test/nats-server.ts, sessionGrantConfig)",
		sessionFixturePath, sessionFixtureID)
	raw, err := os.ReadFile(sessionFixturePath)
	require.NoError(t, err)
	require.Equal(t, string(rendered), string(raw),
		"%s holds the grant but not the bytes the -update run writes: "+rewrite, sessionFixturePath)
}
