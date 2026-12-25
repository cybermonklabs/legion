package envoyload

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

func TestServiceConsumerEligibilityUsesPhaseBoundedObservations(t *testing.T) {
	t.Parallel()
	minute := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	storedAt := minute.Add(30 * time.Second)
	from, until := minute.Add(-time.Minute), minute.Add(2*time.Minute)
	created := from.Add(-time.Minute)
	const subject = "notifications.github.acme.widgets.push"
	type consumerRead struct {
		at   time.Time
		info jetstream.ConsumerInfo
	}
	read := func(at, born time.Time, name string, delivered uint64, filters ...string) consumerRead {
		return consumerRead{at: at, info: jetstream.ConsumerInfo{
			Stream:  bus.Stream,
			Name:    name,
			Created: born,
			Config: jetstream.ConsumerConfig{
				Durable:        name,
				FilterSubjects: filters,
			},
			Delivered: jetstream.SequenceInfo{Stream: delivered},
		}}
	}
	matching := read(minute.Add(5*time.Second), created, "dispatch-ci", 40, "notifications.github.>")
	witness := read(minute.Add(time.Minute), created, "dispatch-ci", 41, "notifications.slack.>")
	freshSession := read(minute.Add(5*time.Second), created, "session-fresh-generation", 41, "notifications.github.>")
	freshSession.info.Config.Metadata = map[string]string{consumernames.SessionIDMetadataKey: "ses_fresh"}
	observer := read(minute.Add(5*time.Second), created, "load-observer", 41, "notifications.github.>")
	observer.info.Config.Durable = ""
	singleFilter := read(minute.Add(5*time.Second), created, "dispatch-ci", 41)
	singleFilter.info.Config.FilterSubject = "notifications.github.*.*.push"
	for _, row := range []struct {
		name     string
		reads    []consumerRead
		want     []string
		excluded []Exclusion
	}{
		{
			name:     "matching unread durable",
			reads:    []consumerRead{matching},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "unread"}},
		},
		{
			name:  "later same-window delivered witness",
			reads: []consumerRead{matching, witness},
			want:  []string{"dispatch-ci"},
		},
		{
			name: "current retention despite matching filter and delivered sequence",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, bus.RetentionDurable, 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, bus.RetentionDurable, "retention_consumer"}},
		},
		{
			name: "another retention generation",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "keep-to-max-age-g999", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "keep-to-max-age-g999", "retention_consumer"}},
		},
		{
			name: "creation after stored message",
			reads: []consumerRead{
				read(minute.Add(40*time.Second), storedAt.Add(time.Nanosecond), "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "created_after_message"}},
		},
		{
			name: "creation at stored message",
			reads: []consumerRead{
				read(minute.Add(40*time.Second), storedAt, "dispatch-ci", 41, "notifications.github.>"),
			},
			want: []string{"dispatch-ci"},
		},
		{
			name: "filter only in previous UTC minute",
			reads: []consumerRead{
				read(minute.Add(-time.Second), created, "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "no_same_minute_filter"}},
		},
		{
			name: "later filter cannot replace message-minute filter",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "dispatch-ci", 40, "notifications.slack.>"),
				read(minute.Add(time.Minute), created, "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "no_same_minute_filter"}},
		},
		{
			name: "past filter cannot replace message-minute filter",
			reads: []consumerRead{
				read(minute.Add(-time.Second), created, "dispatch-ci", 41, "notifications.github.>"),
				read(minute.Add(5*time.Second), created, "dispatch-ci", 41, "notifications.slack.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "no_same_minute_filter"}},
		},
		{
			name: "read after phase cut cannot witness delivery",
			reads: []consumerRead{
				matching,
				read(until.Add(time.Nanosecond), created, "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "unread"}},
		},
		{
			name: "read before phase cannot witness delivery",
			reads: []consumerRead{
				read(from.Add(-time.Nanosecond), created, "dispatch-ci", 41, "notifications.github.>"),
				matching,
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "unread"}},
		},
		{
			name: "only observation after phase",
			reads: []consumerRead{
				read(until.Add(time.Nanosecond), created, "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "outside_phase_window"}},
		},
		{
			name: "delivered witness at phase end",
			reads: []consumerRead{
				matching,
				read(until, created, "dispatch-ci", 41, "notifications.slack.>"),
			},
			want: []string{"dispatch-ci"},
		},
		{
			name: "delivered witness at phase start",
			reads: []consumerRead{
				read(from, created, "dispatch-ci", 41, "notifications.slack.>"),
				matching,
			},
			want: []string{"dispatch-ci"},
		},
		{
			name: "later generation cannot witness old generation",
			reads: []consumerRead{
				matching,
				read(minute.Add(time.Minute), storedAt.Add(time.Nanosecond), "dispatch-ci", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{
				{RecipientServiceDurable, "dispatch-ci", "unread"},
				{RecipientServiceDurable, "dispatch-ci", "created_after_message"},
			},
		},
		{
			name: "creation instants within one minute stay distinct",
			reads: []consumerRead{
				read(storedAt.Add(-2*time.Nanosecond), storedAt.Add(-2*time.Nanosecond), "dispatch-ci", 40, "notifications.github.>"),
				read(minute.Add(time.Minute), storedAt.Add(-time.Nanosecond), "dispatch-ci", 41, "notifications.slack.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "recreated_consumer"}},
		},
		{
			name: "recreated consumer cannot borrow former generation filter",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "dispatch-ci", 41, "notifications.github.>"),
				read(minute.Add(40*time.Second), storedAt.Add(-time.Nanosecond), "dispatch-ci", 41, "notifications.slack.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "dispatch-ci", "recreated_consumer"}},
		},
		{
			name:  "repeated and out-of-order reads count one durable",
			reads: []consumerRead{witness, matching, matching, witness},
			want:  []string{"dispatch-ci"},
		},
		{
			name:     "fresh session metadata is not service work",
			reads:    []consumerRead{freshSession},
			excluded: []Exclusion{{RecipientServiceDurable, "session-fresh-generation", "session_consumer"}},
		},
		{
			name: "fixed session name is not service work",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "s-ses_fixed", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "s-ses_fixed", "session_consumer"}},
		},
		{
			name:     "named observer without durable is ephemeral",
			reads:    []consumerRead{observer},
			excluded: []Exclusion{{RecipientServiceDurable, "load-observer", "ephemeral"}},
		},
		{
			name: "passed-over observer is not service work",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "p-0001", 41, "notifications.github.>"),
			},
			excluded: []Exclusion{{RecipientServiceDurable, "p-0001", "passed_over_consumer"}},
		},
		{
			name: "unfiltered durable takes every stream subject",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "dispatch-ci", 41),
			},
			want: []string{"dispatch-ci"},
		},
		{
			name:  "single NATS filter subject",
			reads: []consumerRead{singleFilter},
			want:  []string{"dispatch-ci"},
		},
		{
			name: "one of several NATS filters matches",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "dispatch-ci", 41, "notifications.slack.>", "notifications.github.*.*.push"),
			},
			want: []string{"dispatch-ci"},
		},
		{
			name: "unrelated observed consumer is no candidate",
			reads: []consumerRead{
				read(minute.Add(5*time.Second), created, "slack-only", 41, "notifications.slack.>"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ledger := NewRecipientLedger()
			for _, observation := range row.reads {
				ledger.ObserveServiceConsumer(observation.at, &observation.info)
			}
			control := read(minute.Add(10*time.Second), created, "listener-control", 41, "notifications.github.>")
			ledger.ObserveServiceConsumer(control.at, &control.info)
			got := ledger.EligibleRecipientsInWindow(StoredMessage{
				StreamSeq: 41,
				Subject:   subject,
				StoredAt:  storedAt,
			}, from, until)
			want := append(slices.Clone(row.want), "listener-control")
			slices.Sort(want)
			var recipients []string
			for _, recipient := range got.Recipients {
				if recipient.Kind != RecipientServiceDurable {
					t.Errorf("unexpected recipient kind: %+v", recipient)
				}
				recipients = append(recipients, recipient.ID)
			}
			if !slices.Equal(recipients, want) {
				t.Errorf("recipients = %q, want %q", recipients, want)
			}
			if got.ByKind[RecipientServiceDurable] != len(want) {
				t.Errorf("service durable count = %d, want %d", got.ByKind[RecipientServiceDurable], len(want))
			}
			if !slices.Equal(got.Exclusions, row.excluded) {
				t.Errorf("Exclusions = %+v, want %+v", got.Exclusions, row.excluded)
			}
		})
	}
}

func TestServiceConsumerObservationsKeepTheirSnapshot(t *testing.T) {
	t.Parallel()
	minute := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	info := jetstream.ConsumerInfo{
		Stream:  bus.Stream,
		Name:    "dispatch-ci",
		Created: minute.Add(-time.Minute),
		Config: jetstream.ConsumerConfig{
			Durable:        "dispatch-ci",
			FilterSubjects: []string{"notifications.github.>"},
			Metadata:       map[string]string{},
		},
		Delivered: jetstream.SequenceInfo{Stream: 41},
	}
	ledger := NewRecipientLedger()
	ledger.ObserveServiceConsumer(minute.Add(5*time.Second), &info)
	info.Config.FilterSubjects[0] = "notifications.slack.>"
	info.Config.Metadata[consumernames.SessionIDMetadataKey] = "ses_later"
	info.Created = minute.Add(time.Minute)
	info.Delivered.Stream = 0
	inventory := ledger.ServiceConsumerInventory(minute, minute.Add(time.Minute))
	if len(inventory) != 1 || inventory[0].Name != "dispatch-ci" || !inventory[0].Created.Equal(minute.Add(-time.Minute)) ||
		len(inventory[0].Observations) != 1 || inventory[0].Observations[0].FilterSubjects[0] != "notifications.github.>" ||
		inventory[0].Observations[0].DeliveredStreamSeq != 41 || len(inventory[0].Observations[0].Metadata) != 0 {
		t.Fatalf("inventory after caller mutation = %+v", inventory)
	}
	inventory[0].Observations[0].FilterSubjects[0] = "notifications.slack.>"
	inventory[0].Observations[0].Metadata[consumernames.SessionIDMetadataKey] = "ses_inventory"
	inventory[0].Observations[0].DeliveredStreamSeq = 0
	got := ledger.EligibleRecipientsInWindow(StoredMessage{
		StreamSeq: 41,
		Subject:   "notifications.github.acme.widgets.push",
		StoredAt:  minute.Add(30 * time.Second),
	}, minute, minute.Add(time.Minute))
	want := []Recipient{{Kind: RecipientServiceDurable, ID: "dispatch-ci"}}
	if !slices.Equal(got.Recipients, want) || got.ByKind[RecipientServiceDurable] != 1 || len(got.Exclusions) != 0 {
		t.Errorf("eligibility after caller mutation = %+v, want %+v without exclusions", got, want)
	}
}

func TestServiceConsumerInventoryKeepsExactLifetimeIdentity(t *testing.T) {
	t.Parallel()
	minute := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ledger := NewRecipientLedger()
	for _, created := range []time.Time{minute.Add(-time.Nanosecond), minute.Add(-2 * time.Nanosecond)} {
		info := jetstream.ConsumerInfo{
			Name:      "dispatch-ci",
			Created:   created,
			Config:    jetstream.ConsumerConfig{Durable: "dispatch-ci", FilterSubject: "notifications.github.>"},
			Delivered: jetstream.SequenceInfo{Stream: 41},
		}
		ledger.ObserveServiceConsumer(minute.Add(5*time.Second), &info)
	}
	inventory := ledger.ServiceConsumerInventory(minute, minute.Add(time.Minute))
	if len(inventory) != 2 || !inventory[0].Created.Equal(minute.Add(-2*time.Nanosecond)) ||
		!inventory[1].Created.Equal(minute.Add(-time.Nanosecond)) {
		t.Fatalf("inventory = %+v, want two creation instants in order", inventory)
	}
	if got := ledger.ServiceConsumerInventory(minute.Add(time.Minute), minute.Add(2*time.Minute)); len(got) != 0 {
		t.Errorf("inventory outside observation window = %+v, want none", got)
	}
	got := ledger.EligibleRecipientsInWindow(StoredMessage{
		StreamSeq: 41,
		Subject:   "notifications.github.acme.widgets.push",
		StoredAt:  minute.Add(30 * time.Second),
	}, minute, minute.Add(time.Minute))
	want := []ServiceConsumerEligibility{
		{Name: "dispatch-ci", Created: minute.Add(-2 * time.Nanosecond), Reason: "recreated_consumer"},
		{Name: "dispatch-ci", Created: minute.Add(-time.Nanosecond), Eligible: true},
	}
	if !slices.Equal(got.ServiceConsumers, want) {
		t.Errorf("lifetime eligibility = %+v, want %+v", got.ServiceConsumers, want)
	}
}
