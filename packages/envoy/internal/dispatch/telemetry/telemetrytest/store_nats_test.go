package telemetrytest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The CI stream reserves the topology row's byte limit, 101,265 MiB, in its server's file store,
// and a server refuses a stream whose limit its file store cannot hold. A server whose
// configuration names no limit takes 75% of its store directory's free disk, which on a CI runner
// is far less than the row's limit, so the store's NATS takes natsConfig, whose limit nats-server
// takes as given without writing it: on it ProvisionCI makes the stream, and on a server of a
// 1 GiB file store it is refused with the server's own error.
func TestTheStoresNATSHoldsTheCIStreamsByteLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, config string
		refused      bool
	}{
		{"a 1 GiB file store", "jetstream { max_file_store: 1073741824 }\n", true},
		{"the store's NATS configuration", natsConfig, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, row.config, []string{"-js"}, true)
			settings := testnatsstream.Settings{Environment: testnats.SeedOnly("")}
			if _, err := testnatsstream.ProvisionNotifications([]string{url}, settings); err != nil {
				t.Fatal(err)
			}
			err := testnatsstream.ProvisionCI([]string{url}, settings)
			t.Logf("%s (%q): ProvisionCI answered %v", row.name, strings.TrimSpace(row.config), err)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), "insufficient storage resources")):
				t.Fatalf("ProvisionCI on %s answered %v, want the server's refusal for insufficient storage resources", row.name, err)
			case !row.refused && err != nil:
				t.Fatalf("ProvisionCI on %s: %v", row.name, err)
			}
		})
	}
}
