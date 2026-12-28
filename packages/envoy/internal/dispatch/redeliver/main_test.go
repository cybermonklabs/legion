package redeliver_test

import (
	"os"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	githubtest.WarmKey()
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}

func newHarnessWithoutRateStore(t *testing.T) *harness {
	t.Helper()
	h := newHarnessState(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, h.webhook.URL(),
		githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	h.client = client
	return h
}

func newHarnessState(t *testing.T) *harness {
	t.Helper()
	state := openState(t)
	key, pemText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	fake := clocktest.New(time.Now().UTC().Truncate(time.Second))
	webhook.SetClock(fake.Now)
	return &harness{t: t, webhook: webhook, pemText: pemText, state: state, logs: &lockedBuffer{}, clock: fake}
}
