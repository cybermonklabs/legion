package envoylogin

import (
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestTheCopiesTellEachOtherWhenTheBrokerAnswered(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	require.NoError(t, Migrate(t.Context(), from(map[string]string{"BROKER_NATS_LOGIN_DATABASE_URL": address}), io.Discard))
	pool, err := pgxpool.New(t.Context(), address)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	own := contacts{pool: pool, table: "login_contacts", broker: "http://broker.example"}
	other := contacts{pool: pool, table: "login_contacts", broker: "http://other.example"}
	reads := func(of contacts, known, answering bool) {
		t.Helper()
		gotKnown, err := of.known(t.Context())
		require.NoError(t, err)
		gotAnswering, err := of.answersAny(t.Context())
		require.NoError(t, err)
		require.Equal(t, []bool{known, answering}, []bool{gotKnown, gotAnswering}, "the address passed before, and the broker answered a copy")
	}
	passedAt := func() (at time.Time) {
		t.Helper()
		require.NoError(t, pool.QueryRow(t.Context(), `select passed_at from login_contacts where broker_url = $1`, own.broker).Scan(&at))
		return at
	}

	reads(own, false, false)
	require.NoError(t, own.passed(t.Context()))
	reads(own, false, false)
	require.NoError(t, other.answered(t.Context()))
	reads(own, false, true)
	require.NoError(t, other.passed(t.Context()))
	reads(own, false, true)
	require.NoError(t, own.answered(t.Context()))
	require.NoError(t, own.passed(t.Context()))
	reads(own, true, true)

	first := passedAt()
	require.NoError(t, own.passed(t.Context()))
	require.Equal(t, first, passedAt(), "the first time stays")
	_, err = pool.Exec(t.Context(), `update login_contacts set answered_at = answered_at - interval '11 seconds'`)
	require.NoError(t, err)
	reads(own, true, false)
	require.NoError(t, own.answered(t.Context()))
	reads(other, true, true)
}
