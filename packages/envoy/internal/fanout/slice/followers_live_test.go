//go:build natslive && unix

package slice

import (
	"cmp"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/followers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASliceSaysWhoFollowsATopicByTheListsAtItsPlace(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	several, elsewhere, ended, replaced, heir, unread := rig.name(0), rig.name(1), rig.name(2), rig.name(3), rig.name(4), rig.name(5)
	rights := rightsOf{context: fanouttest.FixtureContext(several), projects: []string{"BETA"}}
	rig.listWith(several, rights, "notifications.team.*", "notifications.team.alpha", topic)
	rig.list(elsewhere, "notifications.team.alpha")
	for _, session := range []string{ended, replaced, unread, rig.foreign()} {
		rig.list(session, topic)
	}
	rig.list(heir)
	rig.handover(replaced, heir, nil)
	rig.settled(rig.entry(fanouttest.FixtureListEntry{Session: ended, Kind: route.EntryOwnEnd, Change: 1}, nil))
	start, err := rig.takeWith("second", unreadLists{rig, []string{unread}})
	if err != nil {
		t.Fatal(err)
	}
	run := rig.runner(start, nil)
	if run.Listed() || !run.Followers(topic).Unresolved {
		t.Fatal("a slice that has not begun answers for its lists")
	}
	run.begin()
	testwait.Until(t, "the lists to stand at the place", func() (bool, bool) { return false, run.Listed() })
	want := []followers.Follower{{Session: several, Topics: []string{"notifications.team.*", topic}, Projects: rights.projects}}
	if got := run.Followers(topic); got.LogID != rig.logID || got.LogSeq < start.Place.LogSeq || !got.Unresolved || !reflect.DeepEqual(got.Followers, want) {
		t.Fatalf("with one list that cannot be read the slice says %+v, want %+v unresolved at %d or above", got, want, start.Place.LogSeq)
	}

	readable := rig.list(unread, topic)
	got := testwait.Until(t, "the new list to settle the unreadable one", func() (followers.Reading, bool) {
		got := run.Followers(topic)
		return got, !got.Unresolved
	})
	want = append(want, followers.Follower{Session: unread, Topics: []string{topic}})
	slices.SortFunc(want, func(a, b followers.Follower) int { return cmp.Compare(a.Session, b.Session) })
	if got.LogSeq < readable || !reflect.DeepEqual(got.Followers, want) {
		t.Fatalf("with the list at %d the slice says %+v, want %+v", readable, got, want)
	}
}
