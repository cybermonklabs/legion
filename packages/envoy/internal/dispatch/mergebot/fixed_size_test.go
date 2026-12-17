package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// readyPulls is #1 to #n, each ready by readyPull at one priority, so their board ranks order
// them by number.
func readyPulls(n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		prs[i] = readyPull(i+1, 1)
	}
	return prs
}

// leftOutPast is a row for each of prs from the room-th on, with reason and fact.
func leftOutPast(prs []mergewindow.PullRequest, room int, reason mergebot.LeftOutReason, fact string) []mergebot.LeftOut {
	var rows []mergebot.LeftOut
	for _, p := range prs[room:] {
		rows = append(rows, mergebot.LeftOut{Number: p.Number, Head: p.Head, Rank: p.Rank, Reason: reason, Fact: fact})
	}
	return rows
}

// A group holds at most the bot's own N, and never more than either queue setting of the ruleset
// as it stands: with N = 8, eleven ready heads make a group of 8 while the ruleset allows 50
// entries to build and 50 to merge, of 5 while it allows 5 to build and 10 to merge, and of 8
// while it allows 50 to build and 10 to merge; with N = 12, thirteen heads make a group of 10 at
// 50 to build and 10 to merge. Every ready head past the group's room has a beyond_size row, and
// the group records N as its size. A size taken from either setting, a bot that ignores
// max_entries_to_build or max_entries_to_merge, a size of 4 or 10, and a head left out with no
// beyond_size row each fail a case.
func TestMergeBotGroupSizeHoldsWithinNAndBothQueueSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		n, heads     int
		build, merge int
		room         int
	}{
		{"N 8 at 50 to build and 50 to merge", 8, 11, 50, 50, 8},
		{"N 8 at 5 to build and 10 to merge", 8, 11, 5, 10, 5},
		{"N 8 at 50 to build and 10 to merge", 8, 11, 50, 10, 8},
		{"N 12 at 50 to build and 10 to merge", 12, 13, 50, 10, 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := readyPulls(row.heads)
			in := botInput(prs, row.n)
			in.QueueSettings = mergebot.QueueSettings{Build: row.build, Merge: row.merge}
			g := mergebot.Build(in)
			want := make([]int, row.room)
			for i := range want {
				want[i] = i + 1
			}
			if g.Size != row.n || !slices.Equal(botMembers(g), want) {
				t.Fatalf("group size=%d members=%v; want N=%d and %v", g.Size, botMembers(g), row.n, want)
			}
			if rows := leftOutPast(prs, row.room, mergebot.LeftOutBeyondSize, ""); !leftOutEqual(g.LeftOut, rows) {
				t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(rows))
			}
		})
	}
}

// A merge_queue rule that the window's last read of the rules did not record builds no group at
// that pass: no member, and each ready head left out with the queue settings not read, so no
// staging starts from a group the ruleset may not allow. A bot that builds a group of N, or of the
// one setting it did read, fails.
func TestMergeBotGroupSizeBuildsNoGroupWhileAQueueSettingIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		settings mergebot.QueueSettings
	}{
		{"no merge_queue rule", mergebot.QueueSettings{}},
		{"max_entries_to_build not read", mergebot.QueueSettings{Merge: 10}},
		{"max_entries_to_merge not read", mergebot.QueueSettings{Build: 5}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := readyPulls(11)
			in := botInput(prs, 8)
			in.QueueSettings = row.settings
			requireLeftOut(t, mergebot.Build(in), leftOutPast(prs, 0, mergebot.LeftOutFactNotRead, mergebot.LeftOutFactQueueSettings)...)
		})
	}
}
