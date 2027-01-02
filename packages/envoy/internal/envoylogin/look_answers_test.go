package envoylogin

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

const lookAccount = "system:serviceaccount:example-ns:example-broker"

func TestOnlyRightAnswersPass(t *testing.T) {
	t.Parallel()
	cuts := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": "https://issuer.example", "BROKER_K8S_OIDC_AUDIENCE": "broker", "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
		"BROKER_NATS_SERVICES": "connection-cut/-/*=" + lookAccount, "BROKER_NATS_SERVER_NAMES": "hub-0",
	}
	onLegacy, onNative, notTold := sessionpath.Told{Path: sessionpath.Legacy}, sessionpath.Told{Path: sessionpath.Native}, sessionpath.Told{Problem: sessionpath.TryAgain}
	for name, row := range map[string]struct {
		settings         map[string]string
		told             sessionpath.Told
		onlyReads        bool
		change           func(*answers)
		service, session string
	}{
		"right":                          {told: onLegacy},
		"right, and it cuts connections": {settings: cuts, told: onLegacy},
		"right, on native":               {settings: startsOnNative, told: onNative},
		"right, in a restore":            {settings: map[string]string{"BROKER_NATS_SESSION_PROFILES": "restore"}, told: notTold},
		"the broker names no path":       {settings: startsOnNative, told: notTold, session: errPathNotTold.Error()},
		"a database user who only reads": {told: onLegacy, onlyReads: true, session: "read-only transaction"},
		"the account's token is not verified": {settings: cuts, told: onLegacy, service: "service token not verified", change: func(a *answers) {
			a.today.ServiceToken = func(context.Context, string) (identity.Caller, error) {
				return identity.Caller{}, errors.New("the token did not verify")
			}
		}},
		"it lets in an account of no list": {settings: cuts, told: onLegacy, service: errCutNotListed.Error(), change: func(a *answers) { a.nats.ServerNames = nil }},
		"the broker gives no token": {told: onLegacy, session: "no token: the broker is away", change: func(a *answers) {
			a.trade = func(context.Context) (signIn, error) { return signIn{}, errors.New("the broker is away") }
		}},
		"the session signed for another nonce": {told: onLegacy, session: "proof invalid", change: func(a *answers) {
			trade := a.trade
			a.trade = func(ctx context.Context) (signIn, error) {
				in, err := trade(ctx)
				in.nonce = "another"
				return in, err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, row.settings)
			s.told.Store(&row.told)
			var onlyReads []func(map[string]string)
			if row.onlyReads {
				onlyReads = append(onlyReads, readingOnly)
			}
			asked := s.copy(t, onlyReads...).answers
			if row.change != nil {
				row.change(asked)
			}
			for range 2 {
				requireSays(t, row.service, asked.asService(t.Context()))
				requireSays(t, row.session, asked.asSession(t.Context()))
			}
		})
	}
}

func requireSays(t *testing.T, want string, err error) {
	t.Helper()
	if want == "" {
		require.NoError(t, err)
		return
	}
	require.ErrorContains(t, err, want)
}
