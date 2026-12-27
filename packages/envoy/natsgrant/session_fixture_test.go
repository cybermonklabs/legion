package natsgrant_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

var updateSessionFixture = flag.Bool("update", false, "rewrite packages/contracts/fixtures/session-grant.json and internal/testnats/testdata's listener and host grants from natsgrant")

const sessionFixturePath = "../../contracts/fixtures/session-grant.json"

const sessionFixtureID = "ses_fixture_placeholder"

type sessionFixture struct {
	SessionID     string   `json:"session_id"`
	Publish       []string `json:"publish"`
	Subscribe     []string `json:"subscribe"`
	PublishDeny   []string `json:"publish_deny,omitempty"`
	SubscribeDeny []string `json:"subscribe_deny,omitempty"`
}

func renderSessionFixture(t *testing.T, fixture any) []byte {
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
	want := sessionFixture{SessionID: sessionFixtureID, Publish: grant.Publish, Subscribe: grant.Subscribe,
		PublishDeny: grant.PublishDeny, SubscribeDeny: grant.SubscribeDeny}
	rendered := renderSessionFixture(t, want)
	if *updateSessionFixture {
		require.NoError(t, os.WriteFile(sessionFixturePath, rendered, 0o644))
	}
	var committed sessionFixture
	readJSON(t, sessionFixturePath, &committed)
	require.NotEmpty(t, committed.Publish, "%s holds no publish list, so it says nothing about the grant", sessionFixturePath)
	const rewrite = "write it again with `go test -run TestTheSessionGrantFixtureIsNatsgrantSession ./natsgrant/ -update`"
	require.Equal(t, want, committed,
		"%s is not natsgrant.Session(%q): "+rewrite+", and run the Bun rows that read it (packages/envoy-client/test/nats-server.ts, sessionGrantConfig)",
		sessionFixturePath, sessionFixtureID)
	raw, err := os.ReadFile(sessionFixturePath)
	require.NoError(t, err)
	require.Equal(t, string(rendered), string(raw),
		"%s holds the grant but not the bytes the -update run writes: "+rewrite, sessionFixturePath)
}

func TestTheStoredMachineGrantsAreNatsgrants(t *testing.T) {
	for name, grant := range map[string]natsgrant.Permissions{
		testnats.ListenerGrantFixture: natsgrant.Listener(testnats.MachinePlaceholder),
		testnats.HostGrantFixture:     natsgrant.Host(testnats.MachinePlaceholder),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("../internal/testnats/testdata", name)
			want := testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}
			rendered := renderSessionFixture(t, want)
			if *updateSessionFixture {
				require.NoError(t, os.WriteFile(path, rendered, 0o644))
			}
			var stored testnats.Grant
			readJSON(t, path, &stored)
			const rewrite = "write it again with `go test -run TestTheStoredMachineGrantsAreNatsgrants ./natsgrant/ -update`"
			require.Equal(t, want, stored, "%s is not the grant it copies: "+rewrite, path)
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, string(rendered), string(raw), "%s holds the grant but not the bytes the -update run writes: "+rewrite, path)
		})
	}
}
