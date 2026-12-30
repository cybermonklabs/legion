package nativeclient

import (
	"os"
	"strings"
	"testing"
)

func TestZZSteps(t *testing.T) {
	w := newMailWorld()
	w.checks = false
	show := func(e string, happened bool) {
		t.Logf("%-40s %-5v number %d places %v ends %v here %v answered %d stood %d named %d first %d low %d | receipt %+v | read %v | %s",
			e, happened, w.box.number.Seq, w.box.places, w.pageEnds, w.here, w.box.answered.Seq, w.stood, w.named, w.first, w.low, w.receipt, w.mail != nil, w.wrong)
	}
	for _, e := range strings.Split(os.Getenv("STEPS"), "; ") {
		show(e, w.happens(e))
	}
	for range 12 {
		for _, e := range []string{"the host call succeeds", "the receipt is answered", "the page comes", "the host handles the oldest", "the refusal is answered"} {
			if w.happens(e) {
				show(e, true)
			}
			if w.wrong != "" {
				return
			}
		}
		w.happens("time passes")
	}
}
