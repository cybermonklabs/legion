package onesource_test

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheRequestsOfAListGoToItsItemsInTheirShares(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		items int
		want  []int
		apart int
	}{
		{4, []int{1, 3, 7, 14}, 12},
		{3, []int{1, 3, 21}, 12},
		{1, []int{25}, 0},
	} {
		turns := onesource.Pattern(c.items)
		counts := make([]int, c.items)
		for _, item := range turns {
			counts[item]++
		}
		if !slices.Equal(counts, c.want) {
			t.Errorf("%d items get %v of each 25 requests; want %v", c.items, counts, c.want)
		}
		last := -1
		for turn, item := range append(slices.Clone(turns), turns...) {
			if item != 1 || c.items == 1 {
				continue
			}
			if last >= 0 && turn-last > c.apart {
				t.Errorf("with %d items the second one waits %d turns; want them spread", c.items, turn-last)
			}
			last = turn
		}
	}
}

func TestAnHourNamesWhatEndedItButNotTheStopOfTheProgram(t *testing.T) {
	t.Parallel()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	failed := onesource.Refuse("it ended")
	for _, c := range []struct {
		name   string
		ctx    context.Context
		before string
		failed error
		want   string
	}{
		{"nothing failed", t.Context(), "", nil, ""},
		{"the load failed", t.Context(), "", failed, "the load: it ended"},
		{"the load failed in an hour that had broken off", t.Context(), "earlier", failed, "earlier"},
		{"the program was stopped, and its load with it", stopped, "", failed, ""},
	} {
		hour := onesource.Hour{Broken: c.before}
		if onesource.EndedBy(c.ctx, &hour, "the load", c.failed); hour.Broken != c.want {
			t.Errorf("%s: the hour broke off by %q; want %q", c.name, hour.Broken, c.want)
		}
	}
}

type loadThatEnds struct {
	onesource.Nobody
	judged onesource.Judged
	failed error
}

func (l loadThatEnds) Finish(context.Context) (onesource.Judged, error) { return l.judged, l.failed }

func TestAnHourWhoseJudgeFailedIsBroken(t *testing.T) {
	t.Parallel()
	judged := onesource.Judged{Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: 200}}}
	for _, c := range []struct {
		failed error
		want   string
	}{{nil, ""}, {onesource.Refuse("it ended"), "the load and its judge: it ended"}} {
		hour := onesource.Hour{}
		onesource.Finished(t.Context(), &hour, onesource.NewLog(io.Discard, time.Now), loadThatEnds{judged: judged, failed: c.failed})
		if hour.Broken != c.want || len(hour.Numbers) != 1 {
			t.Errorf("the judge ends with %v, and the hour has %d numbers and is broken by %q; want %q", c.failed, len(hour.Numbers), hour.Broken, c.want)
		}
	}
}
