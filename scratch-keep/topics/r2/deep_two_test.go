package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestDeepTwo(t *testing.T) {
	start := followStarts()["a topic is away behind a slow save"]
	for _, more := range [][]string{
		{"the agent follows C", "another program follows C", "the list is answered", "the agent ends C"},
		{"another program follows C", "the list is answered", "the agent follows C", "the host puts it off"},
	} {
		w := newFollowWorld()
		for _, e := range append(slices.Clone(start), more...) {
			calls := len(w.calls)
			w.happens(e)
			t.Logf("%-30s | calls %q | the service %v at %d", e, w.calls[calls:], w.topics, w.seq)
		}
		for i, n := range w.core.news {
			t.Logf("  waiting save %d: list %v at %d, answered %+v, back %v", i, n.list.topics, n.list.at.ListSeq, n.answered, n.back)
		}
		for range 6 {
			if w.news == nil {
				break
			}
			t.Logf("  the host is given: %s", saveText(w.news))
			w.happens("the host saves")
		}
		t.Logf("  wrong: %q; heard %q; pending %v", w.wrong, w.heard, strings.ReplaceAll(fmt.Sprint(w.disk.pending), "notifications.", ""))
	}
}
