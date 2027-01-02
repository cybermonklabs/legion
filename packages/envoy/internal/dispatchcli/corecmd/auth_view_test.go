package corecmd

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestAuthViewReportsIdentityAndReplacesRights(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, session string
		rights              []clikit.Right
	}{
		{"broker identity", `{"kind":"agent","person":"ada@example.test","session":"broker-session","service":null,"project":null,"project_scope":null,"scopes":["person","settings"],"cut":null,"member_kind":"full","sign_in_required":false,"admin":false}`, "broker-session", []clikit.Right{"person", "settings"}},
		{"credential without a session", `{"kind":"agent","person":null,"session":null,"service":null,"project":null,"project_scope":null,"scopes":[],"cut":null,"member_kind":null,"sign_in_required":false,"admin":false}`, "local-session", nil},
		{"read-only person credential", `{"kind":"agent","person":"ada@example.test","session":"broker-session","service":null,"project":null,"project_scope":null,"scopes":["person","read"],"cut":null,"member_kind":"full","sign_in_required":false,"admin":false}`, "broker-session", []clikit.Right{"read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{
				Identity: dispatchcli.Identity{Session: "local-session", Source: dispatchcli.Terminal},
				Replies:  map[string][]cmdtest.Reply{"read-identity": {{Status: http.StatusOK, Body: []byte(tc.body)}}},
				Held:     []clikit.Right{"approve"}, HeldKnown: true,
			}
			if err := runAuthView(context.Background(), x, nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(x.Names(), []string{"read-identity"}) || len(x.RawCalls) != 0 || x.SessionReads != 1 {
				t.Errorf("steps = %v, raw requests = %d, identity reads = %d", x.Names(), len(x.RawCalls), x.SessionReads)
			}
			if !x.HeldKnown || !slices.Equal(x.Held, tc.rights) {
				t.Errorf("held rights = %v (known %t), want %v", x.Held, x.HeldKnown, tc.rights)
			}
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Resource || string(x.Printed[0].Body) != tc.body || !strings.Contains(x.Printed[0].Text, tc.session) {
				t.Fatalf("output = %#v", x.Printed)
			}
			for _, right := range tc.rights {
				if !strings.Contains(x.Printed[0].Text, string(right)) {
					t.Errorf("output does not name right %s: %s", right, x.Printed[0].Text)
				}
			}
		})
	}
}

func TestAuthViewLeavesRightsOnRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		sessionErr error
		reply      cmdtest.Reply
		steps      int
	}{
		{name: "identity conflict", sessionErr: errors.New("conflicting sessions local and launcher")},
		{name: "server refusal", reply: cmdtest.Reply{Err: &dispatchclient.Error{Sent: true}}, steps: 1},
		{name: "malformed identity", reply: cmdtest.Reply{Status: http.StatusOK, Body: []byte(`null`)}, steps: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{
				SessionErr: tc.sessionErr,
				Replies:    map[string][]cmdtest.Reply{"read-identity": {tc.reply}},
				Held:       []clikit.Right{"settings"}, HeldKnown: true,
			}
			if err := runAuthView(context.Background(), x, nil); err == nil {
				t.Fatal("wanted a refusal")
			}
			if x.SessionReads != 1 || len(x.Calls) != tc.steps || len(x.RawCalls) != 0 || len(x.Printed) != 0 || !slices.Equal(x.Held, []clikit.Right{"settings"}) {
				t.Errorf("identity reads = %d, steps = %v, raw requests = %d, output = %v, held rights = %v", x.SessionReads, x.Names(), len(x.RawCalls), x.Printed, x.Held)
			}
		})
	}
}
