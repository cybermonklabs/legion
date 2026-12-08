package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMergeBotReadySurvivesMainMovingAfterThePullRequestPush(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	base := w.h.Origin.SHA("main")
	requireRecordedBase := func(want string) {
		t.Helper()
		var got string
		if err := w.h.Store.Pool.QueryRow(t.Context(), `select mergeable_base_sha from pull_request_window_facts where repo = $1 and number = 1`, mergewindowtest.Repo).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("recorded GitHub baseRefOid = %s, want the base at the pull request's last push, %s", got, want)
		}
	}
	requireRecordedBase(base)

	nextBase := w.h.Commit(base, "main adds an unrelated file", map[string]string{"base-advance.txt": "main\n"})
	w.h.PushMain(base, nextBase)
	w.h.Reconcile()
	requireRecordedBase(base)
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) || groups[0].BaseSHA != nextBase || len(groups[0].LeftOut) != 0 {
		t.Fatalf("after main moved, groups = %+v; want ready #1 on current main, %s", groups, nextBase)
	}

	// A new push refreshes GitHub's baseRefOid; moving main alone did not.
	nextHead := w.h.Commit(w.head, "push another change to the pull request", map[string]string{"p.txt": "p2\n"})
	w.h.Push(1, nextHead)
	w.h.Approve(1, nextHead)
	w.h.Settle(1, nextHead)
	w.h.Reconcile()
	requireRecordedBase(nextBase)
	w.h.Pass()
	w.bot.Step(t.Context())
	groups = w.groups(t)
	if last := groups[len(groups)-1]; len(last.Members) != 1 || last.Members[0].Number != 1 || last.Members[0].Head != nextHead || len(last.LeftOut) != 0 {
		t.Fatalf("after the pull request was pushed, last group = %+v; want ready #1 at %s", last, nextHead)
	}
}
