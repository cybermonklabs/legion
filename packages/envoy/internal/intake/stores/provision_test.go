//go:build unix

package stores_test

//ci:reads packages/envoy/internal/intake/stores/testdata/provision/** TestTheProvisioningDriverKeepsExistingStoresWithoutReservingThemAgain cmdtest builds the real provisioning command

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheProvisioningDriverKeepsExistingStoresWithoutReservingThemAgain(t *testing.T) {
	// Not parallel: the driver uses the exact declared reservations on its own server.
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "intake-provision", Target: "./testdata/provision"})
	// The server holds one declared set's reservations, each positive byte limit of
	// stores.Declared(1), and a margin below any one of them, so a rerun that reserved a store
	// again would be refused for want of storage.
	const margin = 1 << 20
	capacity, resources := int64(margin), 0
	for _, store := range stores.Declared(1) {
		if reserved := declaredBytes(store); reserved > 0 {
			require.Greater(t, reserved, int64(margin), "%s's reservation fits in the margin, so a rerun could reserve it again unrefused", store.Name)
			capacity += reserved
		}
		resources += 1 + len(store.Consumers)
	}
	_, url := testnats.StartConfig(t, fmt.Sprintf("jetstream {\n max_file_store: %d\n max_memory_store: 16777216\n}\n", capacity), nil, true)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	t.Cleanup(conn.Close)
	require.NoError(t, err)
	a := account{js: js}
	run := func() (string, error) {
		command := exec.CommandContext(testwait.Context(t), binary, "-url", url, "-copies", "1")
		out, err := command.CombinedOutput()
		return string(out), err
	}
	first, err := run()
	require.NoError(t, err, "%s", first)
	require.Len(t, strings.Split(strings.TrimSpace(first), "\n"), resources, "%s", first)
	held := a.held(t)
	second, err := run()
	require.NoError(t, err, "%s", second)
	require.Equal(t, first, second)
	require.Equal(t, held, a.held(t), "the rerun changed existing settings")

	for _, row := range []struct {
		setting string
		change  func(*natsgo.ConsumerConfig)
	}{
		{"filter_subject", func(c *natsgo.ConsumerConfig) {
			identity := intaketest.Identity(t, delivery.GitHub, "sender", strings.Repeat("a", 64))
			c.FilterSubject = delivery.Subject(identity, "attempt")
		}},
		{"inactive_threshold", func(c *natsgo.ConsumerConfig) { c.InactiveThreshold = time.Hour }},
		{"ack_wait", func(c *natsgo.ConsumerConfig) { c.AckWait += time.Second }},
	} {
		t.Run(row.setting, func(t *testing.T) {
			info, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable)
			require.NoError(t, err)
			original := info.Config
			changed := original
			row.change(&changed)
			_, err = js.UpdateConsumer(bus.IntakeDeliveriesStream, &changed)
			require.NoError(t, err)
			before := a.held(t)
			out, err := run()
			require.Error(t, err, "%s", out)
			require.Contains(t, out, bus.IntakeGitHubDurable)
			require.Contains(t, out, row.setting)
			require.Equal(t, before, a.held(t), "the refused rerun changed the durable")
			_, err = js.UpdateConsumer(bus.IntakeDeliveriesStream, &original)
			require.NoError(t, err)
		})
	}
}
