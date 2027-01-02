package slice

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
)

func TestWhenTheOwnerMayWriteThePlace(t *testing.T) {
	now := moment{wall: time.UnixMilli(1_790_000_000_000), run: 200 * time.Hour}
	ago := func(age time.Duration) *moment { at := now.ago(age); return &at }
	halted := now.ago(time.Minute)
	halted.wall = halted.wall.Add(-time.Hour)
	setBack := now.ago(time.Hour)
	setBack.wall = now.wall
	for _, c := range []struct {
		name   string
		change func(*leave)
		want   bool
	}{
		{"everything-done", func(*leave) {}, true},
		{"the-eight-times-never-read", func(l *leave) { l.ages = nil }, false},
		{"the-eight-times-read-an-hour-ago", func(l *leave) { l.ages = ago(time.Hour) }, false},
		{"an-hour-by-the-wall-clock-alone", func(l *leave) { l.ages = &halted }, false},
		{"an-hour-by-the-other-clock-alone", func(l *leave) { l.ages = &setBack }, false},
		{"a-look-half-an-hour-ago", func(l *leave) { l.looked = *ago(look.LookHolds) }, true},
		{"a-look-longer-ago", func(l *leave) { l.looked = *ago(look.LookHolds + time.Millisecond) }, false},
		{"a-session-still-untold", func(l *leave) { l.untold = true }, false},
		{"old-mail-above-the-start", func(l *leave) { l.old = true }, false},
		{"old-mail-after-a-look-under-this-lead", func(l *leave) { l.old, l.led = true, true }, true},
		{"on-a-number-that-ended-unread", func(l *leave) { l.onEnded = true }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := leave{now: now, ages: ago(time.Hour - time.Second), looked: *ago(time.Minute)}
			c.change(&l)
			if got := l.given(); got != c.want {
				t.Fatalf("%s: the owner may write the place: %t, want %t", c.name, got, c.want)
			}
		})
	}
}
