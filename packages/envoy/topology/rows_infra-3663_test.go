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
	if config.Duplicates != 6*time.Hour {
		add("a duplicate window of %s, want 6h", config.Duplicates)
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

func TestTheCIEventsStreamKeepsItsDuplicatesForSixHoursAndRefusesANewMessageWhenFull(t *testing.T) {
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
		{"a 48-hour age", func(c *nats.StreamConfig) { c.MaxAge = 48 * time.Hour }},
		{"a duplicate window as long as its age", func(c *nats.StreamConfig) { c.Duplicates = 72 * time.Hour }},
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

// Each stream that keeps its ids longer than nats-server's own 2 minutes states how many one window
// holds, since every server keeps them in memory: the CI streams the ids of their busiest 6 hours
// at ten times, by the part measured on ENVOY_CI_EVENTS, whose own count is the census model's.
// ENVOY_NOTIFICATIONS' count follows its byte limit. The breaks it catches: a stream with a long window and no count, and a count over a
// stream's whole age.
func TestEachStreamWithALongDuplicateWindowStatesTheIDsItHolds(t *testing.T) {
	t.Parallel()
	type ids struct {
		count      string
		characters int
	}
	want := map[string]ids{
		topology.CIEventsStream:    {"18683902", 36},
		topology.CICopiesStream:    {"21065083", 137},
		topology.CIReceiptsStream:  {"0", 0},
		topology.KeptNoticesStream: {"4387920", 81},
	}
	windows := map[string]time.Duration{topology.KeptNoticesStream: 72 * time.Hour}
	for _, store := range topology.Declared() {
		name, stated := store.Name(), store.MessageIDs
		if stated == nil {
			if store.Stream != nil && store.Config().Duplicates > 2*time.Minute && name != topology.Stream {
				t.Errorf("%s keeps its message ids for %s and states no count of them", name, store.Config().Duplicates)
			}
			continue
		}
		held := stated.InWindow()
		if got := (ids{held.Value, stated.Characters}); got != want[name] {
			t.Errorf("%s states %+v, want %+v", name, got, want[name])
		}
		window, ok := windows[name]
		if !ok {
			window = 6 * time.Hour
		}
		if held.Source == "" || store.Config().Duplicates != window {
			t.Errorf("%s counts the ids of %s by %q and keeps them for %s", name, window, held.Source, store.Config().Duplicates)
		}
		delete(want, name)
	}
	if len(want) > 0 {
		t.Errorf("no row states the ids of %v", want)
	}
	if held := (&topology.MessageIDs{Messages: topology.Number{Value: "many"}, Share: topology.Number{Value: "1/2"}}).InWindow(); held.Value != "" {
		t.Errorf("a count that is no number gives %s ids, want none", held.Value)
	}
}
