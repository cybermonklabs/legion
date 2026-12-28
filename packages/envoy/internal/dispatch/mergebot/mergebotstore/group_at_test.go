package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestGroupAtOrBeforeKeepsTheNewestRepositoryGroupAtTheInclusiveCut(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	repo := "cybermonklabs/legion"
	cut := day.Add(time.Hour)
	before := group(t, pool, repo, cut.Add(-time.Minute))
	at := group(t, pool, repo, cut)
	record(t, s, before)
	record(t, s, at)
	record(t, s, group(t, pool, repo, cut.Add(time.Microsecond)))
	record(t, s, group(t, pool, "cybermonklabs/other", cut))
	got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, nil, nil)
	if err != nil || !found || !sameGroup(got, at) {
		t.Fatalf("at cut: %+v, %t, %v; want %+v", got, found, err, at)
	}
	got, found, err = s.GroupAtOrBefore(t.Context(), repo, cut.Add(-time.Microsecond), nil, nil)
	if err != nil || !found || !sameGroup(got, before) {
		t.Fatalf("before cut: %+v, %t, %v; want %+v", got, found, err, before)
	}
	for _, r := range []string{repo, "cybermonklabs/none"} {
		if got, found, err := s.GroupAtOrBefore(t.Context(), r, day, nil, nil); err != nil || found {
			t.Fatalf("empty cut: %+v, %t, %v", got, found, err)
		}
	}
}

func TestGroupAtOrBeforeKeepsQueueReadableJudgementsInsideTheEntry(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	repo := "cybermonklabs/legion"
	cut := day.Add(time.Hour)
	oldest := group(t, pool, repo, day)
	readable := group(t, pool, repo, cut)
	blocked := group(t, pool, repo, cut)
	blocked.LeftOut = []mergebot.LeftOut{{Number: 7, Reason: mergebot.LeftOutFactNotRead, Fact: "queue"}}
	blocked.Members = nil
	readable.ID, blocked.ID = blocked.ID, readable.ID
	record(t, s, oldest)
	record(t, s, readable)
	record(t, s, blocked)
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, nil, []int{7}); err != nil || !found || !sameGroup(got, readable) {
		t.Fatalf("equal PassAt must retain the newest readable judgement: %+v %t %v; want %+v", got, found, err, readable)
	}
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, nil, []int{8}); err != nil || !found || !sameGroup(got, blocked) {
		t.Fatalf("another member's queue place must not exclude a group: %+v %t %v", got, found, err)
	}
	after := cut.Add(-time.Microsecond)
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, &after, []int{7}); err != nil || !found || !sameGroup(got, readable) {
		t.Fatalf("readable group within the entry = %+v %t %v", got, found, err)
	}
	after = cut
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, &after, []int{7}); err != nil || found {
		t.Fatalf("must not cross the strict removal boundary: %+v %t %v", got, found, err)
	}
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut.Add(-time.Microsecond), nil, []int{7}); err != nil || !found || !sameGroup(got, oldest) {
		t.Fatalf("a nil lower bound must permit the oldest retained group: %+v %t %v", got, found, err)
	}
}

func TestGroupAtOrBeforeDoesNotHideOtherUnreadFacts(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	repo := "cybermonklabs/legion"
	cut := day.Add(time.Hour)
	g := group(t, pool, repo, cut)
	g.LeftOut = []mergebot.LeftOut{{Number: 7, Reason: mergebot.LeftOutFactNotRead, Fact: "checks"}}
	g.Members = nil
	record(t, s, g)
	if got, found, err := s.GroupAtOrBefore(t.Context(), repo, cut, nil, []int{7}); err != nil || !found || !sameGroup(got, g) {
		t.Fatalf("only unread queue places are excluded: %+v %t %v", got, found, err)
	}
}
