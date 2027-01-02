package natscred_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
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

func TestTheSessionKeeperMovesNoConnectionOntoATokenToTryAgain(t *testing.T) {
	t.Parallel()
	land := func(t *testing.T, onToken func(context.Context, *cipherclient.Token) error, name, problem string) {
		t.Helper()
		require.NoError(t, onToken(t.Context(), &cipherclient.Token{AccessToken: name, PathProblem: problem, Expiry: landedAt.Add(15 * time.Minute)}))
	}
	presented := &cipherclient.Token{AccessToken: "presented-not-a-secret", Expiry: landedAt.Add(15 * time.Minute)}

	t.Run("in the place of a later token", func(t *testing.T) {
		t.Parallel()
		var conn reconnects
		onToken := natscred.SessionDecision(renewedAt, presented, &conn)
		land(t, onToken, "tok-first", "")
		land(t, onToken, "tok-second", "try_again")
		require.Zero(t, conn, "the keeper cut a live connection for a token that the hub refuses")
		land(t, onToken, "tok-third", "")
		require.EqualValues(t, 1, conn, "the keeper did not reconnect on the token without the problem")
	})
	t.Run("in the place of the first token", func(t *testing.T) {
		t.Parallel()
		var conn reconnects
		onToken := natscred.SessionDecision(renewedAt, presented, &conn)
		land(t, onToken, "tok-first", "try_again")
		land(t, onToken, "tok-second", "")
		require.Zero(t, conn, "the keeper reconnected on the first token that the hub admits, which the presented one outlives")
		land(t, onToken, "tok-third", "not_moved")
		require.EqualValues(t, 1, conn)
	})
}

func TestTheSessionKeeperLeavesARunningConnectionWhileAnotherListIsHeld(t *testing.T) {
	t.Parallel()
	presented := &cipherclient.Token{AccessToken: "presented-not-a-secret", Expiry: landedAt.Add(15 * time.Minute)}
	var conn reconnects
	onToken := natscred.SessionDecision(renewedAt, presented, &conn)
	for _, row := range []struct {
		name, problem string
		reconnects    int
	}{{"tok-first", "", 0}, {"tok-second", "another_list", 0}, {"tok-third", "another_list", 0}, {"tok-fourth", "", 1}} {
		require.NoError(t, onToken(t.Context(), &cipherclient.Token{AccessToken: row.name, PathProblem: row.problem, Expiry: landedAt.Add(15 * time.Minute)}))
		require.EqualValues(t, row.reconnects, conn, "the keeper's reconnects once %s landed with the problem %q", row.name, row.problem)
	}
}
