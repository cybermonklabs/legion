package natscred

import (
	"encoding/base64"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestWithClockSetsTheServiceKeepersClock checks the keeper's clock with no option, nil and a fake.
// On the fake, a connected keeper arms its wait at the token's renewal, does not read a token just
// before then, and reads again at renewal. Its next poll is armed only after that read.
func TestWithClockSetsTheServiceKeepersClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC))
	for _, row := range []struct {
		name    string
		options []ServiceOption
		want    clock.Clock
	}{
		{name: "without the option", want: clock.Real()},
		{name: "with nil", options: []ServiceOption{WithClock(nil)}, want: clock.Real()},
		{name: "with a fake", options: []ServiceOption{WithClock(fake)}, want: fake},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.want == fake {
				checkServiceRenewalOnClock(t, fake, row.options)
				return
			}
			_, keeper := Service(nil, row.options...)
			require.Equal(t, row.want, keeper.(*serviceCredential).clock)
		})
	}
}

// checkServiceRenewalOnClock connects to a server that requires the token as its password. The
// server checks the CONNECT, not the expiry, so the fake can stand far from wall time. The reader
// keeps answering the same token, making the keeper arm a poll once its first renewal read ends.
func checkServiceRenewalOnClock(t *testing.T, fake *clocktest.Fake, options []ServiceOption) {
	t.Helper()
	expiry := fake.Now().Add(time.Hour)
	payload := fmt.Sprintf(`{"exp":%d}`, expiry.Unix())
	token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".unsigned"
	_, url := testnats.StartConfig(t, fmt.Sprintf("authorization { user: %q, password: %q }", ServiceUser, token), nil, false)
	var reads atomic.Int64
	option, keeper := Service(serviceClockReader(func() (string, error) {
		reads.Add(1)
		return token, nil
	}), options...)
	require.Same(t, fake, keeper.(*serviceCredential).clock)

	ctx := testnats.Context(t)
	deadline, _ := ctx.Deadline()
	nc, err := nats.Connect(url, option, nats.Timeout(time.Until(deadline)))
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		keeper.Keep(ctx, nc)
	}()
	t.Cleanup(func() {
		nc.Close()
		testwait.Receive(t, "the keeper to return after its connection closes", done)
	})

	renewal := expiry.Add(-ServiceRenewBefore)
	fake.AwaitArmedAt(t, "the service keeper's renewal", renewal)
	fake.Set(renewal.Add(-time.Nanosecond))
	require.EqualValues(t, 1, reads.Load(), "only CONNECT reads before renewal")
	fake.Set(renewal)
	fake.AwaitArmedAt(t, "the poll after reading at renewal", renewal.Add(servicePoll))
	require.EqualValues(t, 2, reads.Load(), "the keeper reads once at renewal")
}

// serviceClockReader lets the test count each read of the token, from CONNECT or from the keeper.
type serviceClockReader func() (string, error)

// Read calls the test's reader.
func (r serviceClockReader) Read() (string, error) { return r() }
