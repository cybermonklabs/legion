package mergebotstore_test

import (
	"testing"
	"time"
)

func TestGroupAtOrBeforeKeepsTheNewestRepositoryGroupAtTheInclusiveCut(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	repo := "cybermonklabs/legion"
	cut := day.Add(time.Hour)
	before := group(t, repo, cut.Add(-time.Minute))
	at := group(t, repo, cut)
	for _, g := range []struct {
		repo string
		at   time.Time
	}{{repo, cut.Add(time.Microsecond)}, {"cybermonklabs/other", cut}} {
		record(t, s, group(t, g.repo, g.at))
	}
	record(t, s, at)
	record(t, s, before)
	got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut)
	if err != nil || !found || !sameGroup(got, at) {
		t.Fatalf("at cut: %+v, %t, %v; want %+v", got, found, err, at)
	}
	got, found, err = s.GroupAtOrBefore(t.Context(), repo, cut.Add(-time.Microsecond))
	if err != nil || !found || !sameGroup(got, before) {
		t.Fatalf("before cut: %+v, %t, %v; want %+v", got, found, err, before)
	}
	for _, r := range []string{repo, "cybermonklabs/none"} {
		if got, found, err := s.GroupAtOrBefore(t.Context(), r, day); err != nil || found {
			t.Fatalf("empty cut: %+v, %t, %v", got, found, err)
		}
	}
}
