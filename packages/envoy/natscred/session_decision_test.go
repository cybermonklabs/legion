package natscred_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/natscred"
)

type reconnects int

func (r *reconnects) ForceReconnect() error {
	*r++
	return nil
}

var landedAt = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)

func renewedAt(token *cipherclient.Token) time.Time {
	return landedAt.Add(token.Expiry.Sub(landedAt) / 2)
}

// The renewal loop trades on its first pass (cipherclient.Client.Run) just after the connection
// presented a token, so while the presented token outlives the first token's renewal a reconnect
// on the first would cut the connection for nothing.
func TestTheSessionKeeperSkipsTheFirstTokenAndReconnectsOnEachLater(t *testing.T) {
	t.Parallel()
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

// A presented token that lapses before the loop's first token is renewed (Client.RenewalAt) would
// be dropped by the server at its own expiry before any later token landed, so the keeper moves
// off it on the first token.
func TestTheSessionKeeperMovesOffAPresentedTokenThatLapsesFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		presented  time.Duration
		reconnects int
	}{
		{"a presented token that lapses before the first token's renewal", 7 * time.Minute, 1},
		{"a presented token that outlives the first token's renewal", 15 * time.Minute, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var conn reconnects
			presented := &cipherclient.Token{AccessToken: "tok-1", Expiry: landedAt.Add(row.presented)}
			onToken := natscred.SessionDecision(renewedAt, presented, &conn)
			require.NoError(t, onToken(t.Context(), &cipherclient.Token{AccessToken: "tok-2", Expiry: landedAt.Add(15 * time.Minute)}))
			require.EqualValues(t, row.reconnects, conn, "the keeper's reconnects on its loop's first token")
		})
	}
}
