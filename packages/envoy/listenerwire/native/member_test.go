package native_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	personRights  = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:alex@example.com"`
	plainRights   = personRights + `}`
	fullRights    = personRights + `,"member":"full"}`
	limitedRights = personRights + `,"member":"limited"}`
)

var sessionRights = []struct{ name, text, contextID string }{
	{
		name:      "no_member",
		text:      plainRights,
		contextID: "0a2a7e82dbe06cfc1feb954b0f5d9d77e57f4406d5737e9f4a0c76960b3a6491",
	},
	{
		name:      "full",
		text:      fullRights,
		contextID: "1e60495568f76317c8ec64bc4859c219b8b765fe2d06b6cd60fbe6eff93ec690",
	},
	{
		name:      "limited",
		text:      limitedRights,
		contextID: "e77b23a0c4cde8bad9f6f6afe29a0207673a3de7997ebd24d8d2ba600a8c546b",
	},
}

func sessionUnder(contextID string) native.RoleServiceCaller {
	return native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: "ses_a", ContextID: contextID}
}

func TestTheWordEntersTheHashOnlyWhereItIsGiven(t *testing.T) {
	t.Parallel()
	for _, row := range sessionRights {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rights, err := native.DecodeTokenAnswer([]byte(row.text))
			require.NoError(t, err)
			contextID, err := rights.ContextID("ses_a")
			require.NoError(t, err)
			require.Equal(t, row.contextID, contextID)
		})
	}
}

func TestStatedRightsWithAnotherWordDoNotFitTheSubject(t *testing.T) {
	t.Parallel()
	for _, stated := range sessionRights {
		for _, granted := range sessionRights {
			t.Run(stated.name+"/under_"+granted.name, func(t *testing.T) {
				t.Parallel()
				authority, err := native.DecodeRoleRequestAuthority([]byte(`{"scope":` + stated.text + `}`))
				require.NoError(t, err)
				verified, _, err := native.ValidateRoleAuthority(sessionUnder(granted.contextID), authority, nil)
				if stated.name != granted.name {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				text, err := native.EncodeTokenAnswer(verified.Scope)
				require.NoError(t, err)
				require.Equal(t, stated.text, string(text))
			})
		}
	}
}

func TestAListenersRightsWithTheWordAreRefused(t *testing.T) {
	t.Parallel()
	const (
		ceiling   = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA","LEGION"],"binding_generation":0,"on_behalf_of":"listener:edge-a"`
		delegated = `,"delegated":{"kind":"session","identity":"ses_a","session":"ses_a","process":"","scope":`
	)
	listener := native.RoleServiceCaller{Kind: native.RoleCallerListener, Identity: "edge-a", ContextID: "e07832425a6a186ca4665be934cee8791101c3d700f477ef8a5a3265865ef4e3"}
	for _, row := range []struct {
		name, text string
		taken      bool
	}{
		{name: "no_member", text: `{"ceiling":` + ceiling + `}` + delegated + plainRights + `}}`, taken: true},
		{name: "full_ceiling", text: `{"ceiling":` + ceiling + `,"member":"full"}}`},
		{name: "limited_ceiling", text: `{"ceiling":` + ceiling + `,"member":"limited"}}`},
		{name: "full_delegated", text: `{"ceiling":` + ceiling + `}` + delegated + fullRights + `}}`},
		{name: "limited_delegated", text: `{"ceiling":` + ceiling + `}` + delegated + limitedRights + `}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var authority native.RoleRequestAuthority
			require.NoError(t, json.Unmarshal([]byte(row.text), &authority))
			_, _, err := native.ValidateRoleAuthority(listener, authority, nil)
			require.Equal(t, row.taken, err == nil, "%v", err)
			_, err = native.DecodeRoleRequestAuthority([]byte(row.text))
			require.Equal(t, row.taken, err == nil, "%v", err)
		})
	}
}

func TestATrustedServiceStatesTheWordOfItsConfiguredRights(t *testing.T) {
	t.Parallel()
	caller := native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-a"}
	configured, err := native.DecodeTokenAnswer([]byte(limitedRights))
	require.NoError(t, err)
	for _, stated := range sessionRights {
		t.Run(stated.name, func(t *testing.T) {
			t.Parallel()
			authority, err := native.DecodeRoleRequestAuthority([]byte(`{"scope":` + stated.text + `}`))
			require.NoError(t, err)
			_, _, err = native.ValidateRoleAuthority(caller, authority, &configured)
			require.Equal(t, stated.text == limitedRights, err == nil, "%v", err)
		})
	}
}

func TestAPassTakesASessionWhoseRightsHaveTheWord(t *testing.T) {
	t.Parallel()
	for _, row := range sessionRights {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			authority, err := native.DecodeRoleRequestAuthority([]byte(`{"scope":` + row.text + `}`))
			require.NoError(t, err)
			caller, _, err := native.ValidateRoleAuthority(sessionUnder(row.contextID), authority, nil)
			require.NoError(t, err)
			request := native.RolePassRequest{
				PublicationID: "publish.publication-a",
				Envelope:      []byte(`{"event_id":"event-a","source":"agent","source_event_id":"source-a","topic":"notifications.role.INFRA.controller","dedupe_key":"publish.publication-a","issued_at":1,"payload_summary":"a","trace_id":"trace-a"}`),
				DeliveryMode:  native.RoleDeliveryOrdinary,
				Caller:        caller,
			}
			body, err := native.EncodeRolePassRequest(request)
			require.NoError(t, err)
			passed, err := native.DecodeRolePassRequest(body)
			require.NoError(t, err)
			require.Equal(t, request, passed)
		})
	}
}
