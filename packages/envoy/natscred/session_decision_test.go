package natscred_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/natscred"
)

// reconnects is the connection the session keeper's decision acts on, with no server behind it: it
// counts each reconnect the decision asks of it.
type reconnects int

func (r *reconnects) ForceReconnect() error {
	*r++
	return nil
}

// landedAt is when the decision tests' renewal loop lands its tokens. The decision compares
// expiries with renewal moments alone, so any fixed moment serves.
var landedAt = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)

// renewedAt is each token's renewal moment in the decision tests: DefaultRenewBefore ahead of its
// expiry, as cipherclient.Client.RenewalAt answers for a token that lands with 15 minutes to live.
func renewedAt(token *cipherclient.Token) time.Time {
	return token.Expiry.Add(-cipherclient.DefaultRenewBefore)
}

// A session's keeper reconnects on each token its renewal loop lands after the first, decided with
// no server: the loop trades on its first pass (cipherclient.Client.Run) just after the connection
// presented a live token, so the first is no renewal while the presented token outlives its
// renewal, and a reconnect on it would cut the connection for nothing. A later token the
// connection did not present is a renewal; one it did present is not. The control is the keeper
// without the skip of the first, which reconnects on it.
func TestTheSessionKeeperSkipsTheFirstTokenAndReconnectsOnEachLater(t *testing.T) {
	presented := &cipherclient.Token{AccessToken: "presented-not-a-secret", Expiry: landedAt.Add(15 * time.Minute)}
	var conn reconnects
	onToken := natscred.SessionDecision(renewedAt, presented, &conn)
	land := func(token string) {
		t.Helper()
		require.NoError(t, onToken(t.Context(), &cipherclient.Token{AccessToken: token, Expiry: landedAt.Add(15 * time.Minute)}))
	}

	land("tok-first")
	require.Zero(t, conn, "the keeper reconnected on the first token its loop landed")
	land("tok-second")
	require.EqualValues(t, 1, conn, "the keeper did not reconnect on the second token")
	land("tok-third")
	require.EqualValues(t, 2, conn, "the keeper did not reconnect on the third token")
	land("presented-not-a-secret")
	require.EqualValues(t, 2, conn, "the keeper reconnected on the token the connection presented")
}

// A session's keeper moves its connection off a presented token that lapses before the renewal
// loop's first token is renewed, decided with no server. The connection presents the token the
// client holds until that token's renewal moment (cipherclient.Client.Token, Client.RenewalAt),
// and the loop trades at once and renews the token it traded only at that token's
// Client.RenewalAt (Client.Run), so a presented token that lapses before then would be dropped by
// the server at its own expiry before any later token landed. The keeper reconnects on the first
// token then, and skips the first only when the presented token outlives that token's renewal.
// The control is the keeper that skips the first token whatever the presented one has left,
// which leaves the connection on the token that lapses first.
func TestTheSessionKeeperMovesOffAPresentedTokenThatLapsesFirst(t *testing.T) {
	for _, row := range []struct {
		name string
		// presented is the life of the token the connection presents; the loop's first token lives
		// 15 minutes and is renewed 5 minutes (DefaultRenewBefore) ahead of its expiry.
		presented  time.Duration
		reconnects int
	}{
		{"a presented token that lapses before the first token's renewal", 7 * time.Minute, 1},
		{"a presented token that outlives the first token's renewal", 15 * time.Minute, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var conn reconnects
			presented := &cipherclient.Token{AccessToken: "tok-1", Expiry: landedAt.Add(row.presented)}
			onToken := natscred.SessionDecision(renewedAt, presented, &conn)
			require.NoError(t, onToken(t.Context(), &cipherclient.Token{AccessToken: "tok-2", Expiry: landedAt.Add(15 * time.Minute)}))
			require.EqualValues(t, row.reconnects, conn, "the keeper's reconnects on its loop's first token")
		})
	}
}
