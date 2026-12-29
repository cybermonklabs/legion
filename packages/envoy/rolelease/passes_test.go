package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestTheServiceHasRunWithoutABreak(t *testing.T) {
	for what, c := range map[string]struct {
		passes   rolelease.Passes
		unbroken bool
		next     rolelease.Passes
	}{
		"no pass was noted":                         {next: rolelease.Passes{Since: now, Last: now}},
		"passes for one live window":                {rolelease.Passes{Since: ago(live), Last: ago(minute)}, true, rolelease.Passes{Since: ago(live), Last: now}},
		"passes for a second less":                  {rolelease.Passes{Since: ago(live - time.Second), Last: ago(minute)}, false, rolelease.Passes{Since: ago(live - time.Second), Last: now}},
		"the last one three minutes ago":            {rolelease.Passes{Since: ago(time.Hour), Last: ago(3 * minute)}, true, rolelease.Passes{Since: ago(time.Hour), Last: now}},
		"the last one a second longer ago":          {rolelease.Passes{Since: ago(time.Hour), Last: ago(3*minute + time.Second)}, false, rolelease.Passes{Since: now, Last: now}},
		"the last one by a clock that is ahead":     {rolelease.Passes{Since: ago(time.Hour), Last: ago(-10 * time.Second)}, true, rolelease.Passes{Since: ago(time.Hour), Last: ago(-10 * time.Second)}},
		"the last one by a clock that is far ahead": {rolelease.Passes{Since: ago(time.Hour), Last: ago(-4 * minute)}, false, rolelease.Passes{Since: now, Last: now}},
	} {
		t.Run(what, func(t *testing.T) {
			if got := c.passes.Unbroken(now); got != c.unbroken {
				t.Errorf("they go on without a break: %t, want %t", got, c.unbroken)
			}
			if got := c.passes.Next(now); got != c.next {
				t.Errorf("the next note is %+v, want %+v", got, c.next)
			}
		})
	}
}

func TestTheNoteOfThePassesReadsBackAsWritten(t *testing.T) {
	codec(t, rolelease.EncodePasses, rolelease.DecodePasses, []rolelease.Passes{{Since: ago(time.Hour), Last: now}, {Since: now, Last: now}}, map[string]rolelease.Passes{
		"no time": {}, "no last pass": {Since: now}, "no first pass": {Last: now}, "a last pass before the first": {Since: now, Last: ago(minute)},
	})
}
