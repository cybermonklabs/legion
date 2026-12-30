package nativeclient

import (
	"os"
	"slices"
	"strings"
	"testing"
)

var showStep func(w *followWorld, event string)

func TestSteps(t *testing.T) {
	for _, order := range strings.Split(os.Getenv("STEPS"), "|") {
		if order == "" {
			continue
		}
		w := newFollowWorld()
		calls, heard := 0, 0
		short := func(topics []string) string { return "[" + shortTopics(topics...) + "]" }
		showStep = func(w *followWorld, event string) {
			var pending []string
			for t, c := range w.disk.pending {
				pending = append(pending, map[bool]string{false: "+", true: "-"}[c.ends]+shortTopics(t))
			}
			slices.Sort(pending)
			t.Logf("%-40s sends %q; host hears %q | host has %s waits %v | service %s", event, w.calls[calls:], w.heard[heard:], short(w.disk.saved.topics), pending, map[bool]string{false: "no list", true: short(w.topics)}[w.has])
			calls, heard = len(w.calls), len(w.heard)
		}
		for _, e := range strings.Split(order, "; ") {
			w.happens(e)
		}
		t.Log("-- settles")
		w.settles()
		showStep = nil
		t.Logf("end: judge %q", w.wrong)
	}
}
