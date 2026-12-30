package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestZZReplay(t *testing.T) {
	for _, order := range []string{
		"the rights grow; the mailbox store is restored; the new connection stands; a copy is stored; the host puts off the oldest",
		"the page comes; the host call fails; the connection changes; the page ends before a copy that cannot be judged",
		"the host puts off the oldest; a message gets a second number; the live copy arrives; the connection changes",
		"a copy is stored; a message gets a second number; the page comes; the connection changes; the page ends before a copy that cannot be judged",
		"a copy is stored; a message gets a second number; the records are restored; the page comes; the connection changes",
		"the host handles the oldest; the receipt's answer is lost; time passes; a message gets a second number; a receipt answers with a lower place",
		"the host puts off the oldest; a message gets a second number; the live copy arrives; the connection changes; the page ends early without a word",
	} {
		starts := mailStarts()
		for _, name := range slices.Sorted(maps.Keys(starts)) {
			w, happened := replay(starts[name], strings.Split(order, "; "))
			if !happened {
				continue
			}
			wrong := w.wrong
			if wrong == "" {
				wrong = w.heals()
			}
			if wrong != "" {
				t.Logf("%s | %s | %s", name, order, wrong)
			}
		}
	}
	w, _ := replay(mailStarts()["the older copy is handled, and a list answer's gap waits"], nil)
	for _, e := range strings.Split("the host handles the oldest; the receipt's answer is lost; time passes; a message gets a second number; a receipt answers with a lower place", "; ") {
		ok := w.happens(e)
		sent := "none"
		if w.receipt != nil {
			sent = fmt.Sprint(w.receipt.place)
		}
		t.Logf("%-46s %t | the library: answered %d, stands %d, done %v | the service: place %d, receipt out for %s | %s", e, ok, w.box.answered.Seq, w.box.stands.Seq, w.box.done, w.place, sent, w.wrong)
	}
}
