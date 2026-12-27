package topology_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

func ciEventsFaults(row topology.Store) []string {
	config := row.Config()
	var found []string
	add := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	if config.Retention != nats.LimitsPolicy {
		add("%s retention, want limits", config.Retention)
	}
	if config.MaxAge != 72*time.Hour {
		add("an age of %s, want 72h", config.MaxAge)
	}
	if config.Duplicates != config.MaxAge {
		add("a duplicate window of %s, want its age, %s", config.Duplicates, config.MaxAge)
	}
	if config.Discard != nats.DiscardNew {
		add("discard %s, want new", config.Discard)
	}
	if config.Replicas != 3 {
		add("%d copies, want 3", config.Replicas)
	}
	if config.Storage != nats.FileStorage {
		add("%s storage, want file", config.Storage)
	}
	return found
}

func TestTheCIEventsStreamKeepsItsDuplicatesForItsAgeAndRefusesANewMessageWhenFull(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	if found := ciEventsFaults(row); len(found) > 0 {
		t.Fatalf("%s's row holds %v", topology.CIEventsStream, found)
	}
	for _, control := range []struct {
		name   string
		change func(*nats.StreamConfig)
	}{
		{"interest retention", func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }},
		{"a 48-hour age and window", func(c *nats.StreamConfig) { c.MaxAge, c.Duplicates = 48*time.Hour, 48*time.Hour }},
		{"a 2-minute duplicate window", func(c *nats.StreamConfig) { c.Duplicates = 2 * time.Minute }},
		{"discard old", func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }},
		{"one copy", func(c *nats.StreamConfig) { c.Replicas = 1 }},
		{"memory storage", func(c *nats.StreamConfig) { c.Storage = nats.MemoryStorage }},
	} {
		faulted := row
		stream := *row.Stream
		control.change(&stream)
		faulted.Stream = &stream
		if found := ciEventsFaults(faulted); len(found) != 1 {
			t.Errorf("control: with %s the check names %v, want one fault", control.name, found)
		}
	}
}
