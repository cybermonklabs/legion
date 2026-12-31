package delivery

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func deniedIntakeServer(t *testing.T, deny ...string) (uri string, admin *envoybustest.Client, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	uri = testnats.StartNkeyDenied(t, public, deny...)
	urls := []string{uri}
	adminEnv := testnats.SeedOnly("")
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: adminEnv})
	admin, err := envoybustest.Connect(urls, envoybustest.WithEnvironment(adminEnv))
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, admin) })
	return uri, admin, seed
}

// If this test fails because it is brittle, delete it.
func TestATakeOverStepTheGrantRefusesGivesUpAtOnce(t *testing.T) {
	t.Parallel()
	create := "$JS.API.CONSUMER.CREATE." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable
	for _, row := range []struct {
		name, step string
		deny       []string
		unbound    bool
	}{
		{"the create", "create NATS consumer", []string{create, create + ".>", "$JS.API.CONSUMER.DURABLE.CREATE." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable}, false},
		{"the delete", "delete NATS consumer to take it over", []string{"$JS.API.CONSUMER.DELETE." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			uri, admin, seed := deniedIntakeServer(t, row.deny...)
			if row.unbound {
				unbound := deliveryConsumerConfig(tuningFor(t))
				if _, err := admin.JS().AddConsumer(testnatsstream.NotificationsStream, &unbound); err != nil {
					t.Fatalf("the admin creates the unbound durable: %v", err)
				}
			}
			takeOverClock := fakeIntakeClock()
			startIntakeProcessWith(t, pool, uri, nil, func(intake *Intake) { intake.holdClock = takeOverClock },
				envoybustest.WithEnvironment(testnats.SeedOnly(seed)))

			given := testwait.Until(t, fmt.Sprintf("the refused step %q to be given up at ERROR or tried again", row.step), func() (loggedStep, bool) {
				records := logs()
				for index, record := range records {
					if record["name"] != consumernames.DispatchDeliveryDurable {
						continue
					}
					gaveUp := record["level"] == "ERROR" && record["msg"] == "dispatch delivery: "+row.step
					retried := record["msg"] == takeOverStepRetried && record["step"] == row.step
					if gaveUp || retried {
						return loggedStep{records: records, index: index}, true
					}
				}
				return loggedStep{records: records, index: -1}, false
			})
			step := given.records[given.index]
			if step["msg"] == takeOverStepRetried {
				t.Fatalf("the refused step was tried again rather than given up at its first try: %v", step)
			}
			if errText := fmt.Sprint(step["error"]); !strings.Contains(errText, `Permissions Violation for Publish to "`) {
				t.Fatalf("the step's ERROR carries %q, want the server's refusal", errText)
			}
			tookHold := false
			for _, record := range given.records[:given.index] {
				if record["msg"] == "dispatch delivery: took the intake's hold" {
					tookHold = true
				}
			}
			retries := 0
			for _, record := range logs() {
				if record["msg"] == takeOverStepRetried && record["step"] == row.step {
					retries++
				}
			}
			if retries != 0 || !tookHold {
				t.Fatalf("the refused step was tried again %d times (hold taken before its ERROR: %t), want the hold taken before the ERROR and no retry",
					retries, tookHold)
			}
		})
	}
}

type loggedStep struct {
	records []map[string]any
	index   int
}

func (l loggedStep) String() string {
	messages := make([]string, 0, len(l.records))
	for _, record := range l.records {
		messages = append(messages, fmt.Sprint(record["msg"]))
	}
	return fmt.Sprintf("the step's ERROR or retry at %d of %d records logged: %q", l.index, len(l.records), messages)
}
