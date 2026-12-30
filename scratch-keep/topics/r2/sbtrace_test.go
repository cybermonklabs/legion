package nativeclient

import (
	"os"
	"strings"
	"testing"
)

func TestTrace(t *testing.T) {
	for _, order := range strings.Split(os.Getenv("ORDERS"), "|") {
		w := newFollowWorld()
		show := func(e string) {
			var news []string
			for _, n := range w.core.news {
				s := saveText(n)
				news = append(news, s)
			}
			t.Logf("%-34s calls %q | waits: %s | %s", e, w.calls[max(0, len(w.calls)-1):], strings.ReplaceAll(strings.Join(news, " ; "), "notifications.", ""), w.wrong)
		}
		for _, e := range strings.Split(order, "; ") {
			w.happens(e)
			show(e)
		}
		for i := 0; i < 8 && w.wrong == "" && w.news != nil; i++ {
			w.happens("the host saves")
			show("  the host saves")
		}
		if w.wrong == "" {
			w.settles()
		}
		t.Logf("settled: %q; heard %q", w.wrong, w.heard)
	}
}
