package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestWhenAMoveHasDied(t *testing.T) {
	t.Parallel()
	for _, side := range bothSides {
		for _, row := range []struct {
			what         string
			serves, goal rolelease.Side
			startedAt    time.Time
			died         bool
		}{
			{"it began an hour ago", side, other(side), ago(time.Hour), true},
			{"it began a day ago", side, other(side), ago(24 * time.Hour), true},
			{"it began less than an hour ago", side, other(side), ago(time.Hour - 1), false},
			{"its goal serves already", side, side, ago(24 * time.Hour), false},
			{"the group is stopped", "", other(side), ago(24 * time.Hour), false},
			{"nobody knows its goal", side, "", ago(24 * time.Hour), false},
			{"no move runs", side, "", time.Time{}, false},
			{"a goal without a start time", side, other(side), time.Time{}, false},
		} {
			if died := rolelease.MoveDied(row.serves, row.goal, row.startedAt, ago(0)); died != row.died {
				t.Errorf("%s, %s serves: the move has died: %t, want %t", row.what, side, died, row.died)
			}
		}
	}
}
