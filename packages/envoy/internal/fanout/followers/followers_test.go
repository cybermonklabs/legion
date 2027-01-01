package followers

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAPrivateListsAgeIsTheGreaterOfTwoClocks(t *testing.T) {
	t.Parallel()
	start := Instant{Wall: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC), Monotonic: time.Hour}
	for _, row := range []struct {
		name            string
		wall, monotonic time.Duration
		want            string
	}{
		{"60 seconds on both", time.Minute, time.Minute, ""},
		{"longer on both", time.Minute + 1, time.Minute + 1, native.FanoutIncompletePrivateListStale},
		{"a machine that slept, so its monotonic clock stood", time.Minute + 1, time.Second, native.FanoutIncompletePrivateListStale},
		{"a wall clock set back", -time.Hour, time.Minute + 1, native.FanoutIncompletePrivateListStale},
		{"a wall clock set back within the minute", -time.Hour, time.Second, ""},
	} {
		now := Instant{Wall: start.Wall.Add(row.wall), Monotonic: start.Monotonic + row.monotonic}
		if got := (PrivateList{Readable: true, Synced: true, ReadStart: start}).doubt(now); got != row.want {
			t.Errorf("%s: doubt %q, want %q", row.name, got, row.want)
		}
	}
	before := Now()
	time.Sleep(time.Millisecond)
	if after := Now(); !after.Wall.After(before.Wall) || after.Monotonic <= before.Monotonic {
		t.Errorf("Now went from %+v to %+v, want both clocks to move", before, after)
	}
}

func TestMissingNamesEachSliceWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	if got := Missing(nil); !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Errorf("without an answer the result lacks %v, want each slice", got)
	}
	answers := []native.FanoutAnswer{{Refusal: &native.FanoutRefusal{Code: native.FanoutRefusedAnswerTooLarge}}, {Slice: 3}, {Slice: 3}, {Slice: 7}}
	if got := Missing(answers); !slices.Equal(got, []int{0, 1, 2, 4, 5, 6}) {
		t.Errorf("a refusal, slice 3 twice and slice 7: the result lacks %v, want [0 1 2 4 5 6]", got)
	}
}
