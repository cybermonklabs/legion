package pace_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/pace"
)

func TestARepeatLeavesNoGapLongerThanAMinuteUnlessThePassesDo(t *testing.T) {
	t.Parallel()
	const second = time.Second
	start := time.Date(2026, 9, 22, 12, 0, 50, 0, time.UTC)
	for _, row := range []struct {
		name   string
		passes []time.Duration
		ends   time.Duration
		want   []time.Duration
	}{
		{name: "passes shorter than a minute", passes: []time.Duration{0, 20 * second, 40 * second, 60 * second, 80 * second, 100 * second, 120 * second}, want: []time.Duration{0, 60 * second, 120 * second}},
		{name: "passes that do not divide a minute", passes: []time.Duration{0, 25 * second, 50 * second, 75 * second, 100 * second, 125 * second}, want: []time.Duration{0, 50 * second, 100 * second}},
		{name: "passes longer than a minute", passes: []time.Duration{0, 120 * second, 240 * second}, want: []time.Duration{0, 120 * second, 240 * second}},
		{name: "a state that ends and begins again", passes: []time.Duration{0, 20 * second, 40 * second}, ends: 20 * second, want: []time.Duration{0, 40 * second}},
	} {
		repeat := pace.Repeat{}
		var written []time.Duration
		for i, pass := range row.passes {
			if row.ends > 0 && pass == row.ends {
				repeat.End()
				continue
			}
			next := row.passes[1] - row.passes[0]
			if i+1 < len(row.passes) {
				next = row.passes[i+1] - pass
			}
			if repeat.Due(start.Add(pass), next) {
				written = append(written, pass)
			}
		}
		if !slices.Equal(written, row.want) {
			t.Errorf("%s: lines at %v, want %v", row.name, written, row.want)
		}
	}
}
