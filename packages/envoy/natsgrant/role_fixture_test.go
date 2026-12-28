package natsgrant_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

const roleFixturePath = "../../contracts/fixtures/role-grants.json"

const roleFixtureSession = "00000000-0000-7000-8000-000000000000"

type fixtureGrant struct {
	Publish       []string `json:"publish"`
	Subscribe     []string `json:"subscribe"`
	PublishDeny   []string `json:"publish_deny,omitempty"`
	SubscribeDeny []string `json:"subscribe_deny,omitempty"`
}

type roleFixture struct {
	SessionID string       `json:"session_id"`
	ContextID string       `json:"context_id"`
	Session   fixtureGrant `json:"session"`
	Service   fixtureGrant `json:"service"`
	Storage   fixtureGrant `json:"storage"`
}

func grantOf(grants ...natsgrant.Permissions) fixtureGrant {
	var all fixtureGrant
	for _, grant := range grants {
		all.Publish = append(all.Publish, grant.Publish...)
		all.Subscribe = append(all.Subscribe, grant.Subscribe...)
		all.PublishDeny = append(all.PublishDeny, grant.PublishDeny...)
		all.SubscribeDeny = append(all.SubscribeDeny, grant.SubscribeDeny...)
	}
	return all
}

func TestTheRoleGrantsFixtureIsWhatNatsgrantWrites(t *testing.T) {
	contextID := strings.Repeat("0", 64)
	session, err := natsgrant.Session(roleFixtureSession)
	require.NoError(t, err)
	holder, err := natsgrant.RoleSession(roleFixtureSession, contextID)
	require.NoError(t, err)
	var want bytes.Buffer
	encoder := json.NewEncoder(&want)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	require.NoError(t, encoder.Encode(roleFixture{
		SessionID: roleFixtureSession,
		ContextID: contextID,
		Session:   grantOf(session, holder),
		Service:   grantOf(natsgrant.RoleService()),
		Storage:   grantOf(natsgrant.RoleStorage()),
	}))
	if *updateSessionFixture {
		require.NoError(t, os.WriteFile(roleFixturePath, want.Bytes(), 0o644))
	}
	committed, err := os.ReadFile(roleFixturePath)
	require.NoError(t, err)
	require.Equal(t, want.String(), string(committed),
		"write %s again with `go test -run TestTheRoleGrantsFixtureIsWhatNatsgrantWrites ./natsgrant/ -update`", roleFixturePath)
}
