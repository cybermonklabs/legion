//go:build testhooks

package conversations_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type activeThread struct {
	first   string
	active  time.Time
	replies []string
}

func (f *listedComments) activeThreads(t *testing.T, items []map[string]any) []activeThread {
	t.Helper()
	threads := make([]activeThread, len(items))
	for index, item := range items {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(item["last_activity_at"]))
		if err != nil {
			t.Fatalf("the last activity of %v: %v", item["id"], err)
		}
		threads[index] = activeThread{first: f.names[fmt.Sprint(item["id"])], active: at.UTC(), replies: []string{}}
		for _, reply := range item["replies"].([]any) {
			threads[index].replies = append(threads[index].replies, f.names[fmt.Sprint(reply.(map[string]any)["id"])])
		}
	}
	return threads
}

// TestTheCommentListGivesTheTwoViewsOfAnIssuesThreads reads each view page after page, the thread with the newest comment first, and
// compares it with the threads that GET /api/v2/issues/{key}/comment-threads gives for it.
func TestTheCommentListGivesTheTwoViewsOfAnIssuesThreads(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.say(t, "an agent's alone", "session-of-the-shop", map[string]any{"body": "The brushes are clean."})
	f.say(t, "an agent's that a person answers", "session-of-the-shop", map[string]any{"body": "The ladder is gone."})
	f.say(t, "an agent's on the text", "session-of-the-shop", map[string]any{"body": "This is the old colour.", "anchor": map[string]any{"artifact": f.document, "quote": "green"}})
	f.say(t, "the daemon's", core.LegionDaemonSessionOf(f.issue), map[string]any{"body": "The worker stopped."})
	f.write(t, "a person's answer", "ben", map[string]any{"body": "I have it.", "reply_to": f.ids["an agent's that a person answers"]})
	f.say(t, "the newest", "session-of-the-shop", map[string]any{"body": "And dry.", "reply_to": f.ids["an agent's"]})
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	for _, view := range []struct {
		among, person string
		has, lacks    []string
	}{
		{"people", "in", []string{"on the text", "the edited one", "an agent's that a person answers", "an agent's on the text"}, []string{"an agent's", "an agent's alone", "the daemon's", "under the question"}},
		{"agents", "none", []string{"an agent's", "an agent's alone"}, []string{"on the text", "an agent's that a person answers", "the daemon's", "under the question"}},
	} {
		old := f.activeThreads(t, f.page(t, "/api/v2/issues/"+f.issue+"/comment-threads?limit=50&person="+view.person).Items)
		slices.SortFunc(old, func(a, b activeThread) int { return b.active.Compare(a.active) })
		items, total := []map[string]any{}, 0
		for address := f.address("&ask=none&reply_to=none&include=replies&sort=-last_activity_at&limit=2&among=" + view.among); address != ""; {
			page := f.page(t, address)
			items, total, address = append(items, page.Items...), page.Total, ""
			if page.Next != nil {
				address = *page.Next
			}
		}
		got := f.activeThreads(t, items)
		if !reflect.DeepEqual(got, old) || total != len(old) {
			t.Errorf("among=%s gives\n%v, %d in all, want the threads of person=%s\n%v", view.among, got, total, view.person, old)
		}
		names := []string{}
		for _, thread := range got {
			names = append(names, thread.first)
		}
		for _, name := range view.has {
			if !slices.Contains(names, name) {
				t.Errorf("among=%s gives %q, want %q among them", view.among, names, name)
			}
		}
		for _, name := range view.lacks {
			if slices.Contains(names, name) {
				t.Errorf("among=%s gives %q, and %q belongs to no such thread", view.among, names, name)
			}
		}
	}
}

// TestTheCommentListLeavesOutWhatStandsUnderAQuestion: ask=none drops the comments of the questions' threads, from the rows and from total.
func TestTheCommentListLeavesOutWhatStandsUnderAQuestion(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	whole, without := f.page(t, f.address("")), f.page(t, f.address("&ask=none"))
	want := slices.DeleteFunc(f.named(whole.Items), func(name string) bool { return strings.Contains(name, "question") })
	if got := f.named(without.Items); !slices.Equal(got, want) || without.Total != len(want) || len(want) != len(whole.Items)-1 {
		t.Errorf("the list without the questions' comments is %q, %d in all, want %q", got, without.Total, want)
	}
}
