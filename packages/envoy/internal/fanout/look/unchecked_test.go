package look

import (
	"testing"
	"time"
)

func TestUnchecked(t *testing.T) {
	now := time.UnixMilli(1_790_000_000_000)
	ago := func(age time.Duration) time.Time { return now.Add(-age) }
	for _, c := range []struct {
		name    string
		written []time.Time
		oldest  time.Duration
		asks    bool
	}{
		{"all-written-today", []time.Time{ago(time.Second), ago(24*time.Hour - time.Second)}, 24*time.Hour - time.Second, false},
		{"another-places-age", []time.Time{ago(0), ago(24 * time.Hour)}, 24 * time.Hour, true},
		{"the-oldest-counts", []time.Time{ago(30 * time.Hour), ago(41 * time.Hour), ago(25 * time.Hour)}, 41 * time.Hour, true},
		{"a-missing-place", []time.Time{ago(0), {}}, 24 * time.Hour, true},
		{"a-missing-place-beside-an-older-one", []time.Time{{}, ago(50 * time.Hour)}, 50 * time.Hour, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			asked, asks := Unchecked(c.written, now)
			want := Asked{Since: uint64(ago(c.oldest + 120*time.Hour).UnixMilli()), Written: uint64(ago(c.oldest).UnixMilli())}
			if asked != want || asks != c.asks {
				t.Fatalf("%s: the places ask for %+v: %t, want %+v: %t", c.name, asked, asks, want, c.asks)
			}
		})
	}
}

func TestSpares(t *testing.T) {
	now := time.UnixMilli(1_790_000_000_000)
	ms := func(age time.Duration) uint64 { return uint64(now.Add(-age).UnixMilli()) }
	asked := Asked{Since: ms(150 * time.Hour), Written: ms(30 * time.Hour)}
	for _, c := range []struct {
		name  string
		since uint64
		age   time.Duration
		want  bool
	}{
		{"the-gap-that-was-asked-for", ms(150 * time.Hour), time.Hour, true},
		{"an-earlier-since", ms(151 * time.Hour), time.Hour, true},
		{"a-later-since", ms(150*time.Hour - time.Millisecond), time.Hour, false},
		{"from-before-the-write", ms(151 * time.Hour), 31 * time.Hour, false},
		{"less-than-ten-minutes-after-the-write", ms(151 * time.Hour), 30*time.Hour - 10*time.Minute + time.Millisecond, false},
		{"ten-minutes-after-the-write", ms(151 * time.Hour), 30*time.Hour - 10*time.Minute, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Spares(c.since, now.Add(-c.age), asked, now); got != c.want {
				t.Fatalf("%s: the gap spares its session: %t, want %t", c.name, got, c.want)
			}
		})
	}
	old := Asked{Since: ms(200 * time.Hour), Written: ms(80 * time.Hour)}
	for age, want := range map[time.Duration]bool{40*time.Hour - time.Millisecond: true, 40 * time.Hour: false} {
		if got := Spares(old.Since, now.Add(-age), old, now); got != want {
			t.Errorf("a gap of %s spares its session: %t, want %t", age, got, want)
		}
	}
}
