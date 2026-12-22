package runner

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Every Event field crosses the bus in the kind that carries it: a field the codec misses comes
// back zero for every kind, and a field no kind carries fails, so an event has no field outside
// the three kinds' groups (INFRA-6469 root plan v301: there is no published event). Each kind's
// payload holds the common keys and its own group's, the group written even when zero, and a
// payload read as another kind is refused by its identity.
func TestEventPayloadCarriesEveryFieldAndOnlyItsKindsKeys(t *testing.T) {
	t.Parallel()
	full := Event{}
	fields := reflect.ValueOf(&full).Elem()
	for i := range fields.NumField() {
		f, name := fields.Field(i), fields.Type().Field(i).Name
		switch {
		case name == "OccurredAt":
			full.OccurredAt = time.Date(2026, 12, 20, 9, 0, 0, 1, time.FixedZone("UTC+1", 3600))
		case f.Kind() == reflect.String:
			f.SetString(name)
		case f.Kind() == reflect.Int:
			f.SetInt(int64(i + 1))
		default:
			t.Fatalf("Event.%s is a %s, which this test cannot fill", name, f.Kind())
		}
	}
	common := []string{"source_event_id", "run_id", "repository", "staging_id", "push", "sha", "arch", "occurred_at"}
	groups := map[EventKind][]string{
		EventStarted:     {"executor_service", "requested_targets", "selection_digest"},
		EventFinished:    {"verdict", "cause", "failed_targets", "failed_targets_digest"},
		EventUnavailable: {"reason", "detail", "failures_seen", "failures_seen_digest"},
	}
	carried := make([]bool, fields.NumField())
	for _, kind := range slices.Sorted(maps.Keys(groups)) {
		sent := full
		sent.Kind = kind
		data, err := sent.MarshalPayload()
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalPayload(kind, data)
		if err != nil {
			t.Fatalf("%s: read back its own payload: %v", kind, err)
		}
		if !got.OccurredAt.Equal(sent.OccurredAt) || got.OccurredAt.Location() != time.UTC {
			t.Errorf("%s: occurred_at came back as %v, want %v in UTC", kind, got.OccurredAt, sent.OccurredAt.UTC())
		}
		got.OccurredAt = sent.OccurredAt
		gotFields, sentFields := reflect.ValueOf(got), reflect.ValueOf(sent)
		for i := range fields.NumField() {
			switch {
			case gotFields.Field(i).Equal(sentFields.Field(i)):
				carried[i] = true
			case !gotFields.Field(i).IsZero():
				t.Errorf("%s: Event.%s came back as %v, want %v or zero", kind, fields.Type().Field(i).Name, gotFields.Field(i), sentFields.Field(i))
			}
		}
		if _, err := UnmarshalPayload(EventUnavailable, data); kind != EventUnavailable && err == nil {
			t.Errorf("%s's payload read as unavailable was accepted, want its identity refused", kind)
		}

		zero, err := Event{Kind: kind}.MarshalPayload()
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]any
		if err := json.Unmarshal(zero, &keys); err != nil {
			t.Fatal(err)
		}
		want := append(slices.Clone(common), groups[kind]...)
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
			t.Errorf("%s's zero payload has keys %v, want %v", kind, got, want)
		}
	}
	for i, ok := range carried {
		if !ok {
			t.Errorf("Event.%s does not cross the bus in any kind", fields.Type().Field(i).Name)
		}
	}
}
