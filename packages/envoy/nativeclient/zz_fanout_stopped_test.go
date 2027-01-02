//go:build natslive

package nativeclient_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/nativeclient"
)

func TestStoppedFanoutWhileARunningAgentGoesBack(t *testing.T) { goesBack(t, 0, true) }

func TestStoppedNothingWhileARunningAgentGoesBack(t *testing.T) { goesBack(t, 0, false) }

func TestStoppedFanoutForSixMinutesBeforeTheAgentGoesBack(t *testing.T) {
	goesBack(t, 6*time.Minute, true)
}

func goesBack(t *testing.T, stoppedFor time.Duration, stopsFanout bool) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })
	stop := make(chan struct{})
	beats := make(chan struct{})
	go func() {
		defer close(beats)
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-beats })
	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	w.comments("ACME", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	w.comments("ACME", "unread on native")
	p.gets("finished on native", "unread on native")

	stopped := time.Now()
	if stopsFanout {
		w.noFanout.Store(true)
		w.fanout.(*sliceFanout).stop()
		t.Log("RESULT FAN-OUT IS STOPPED")
	} else {
		t.Log("RESULT FAN-OUT GOES ON, THE COMPARISON")
	}
	w.comments("ACME", "waits, on a topic 1")
	w.writesTo(mySession, "waits, sent to it 1")
	time.Sleep(stoppedFor)
	w.comments("ACME", "waits, on a topic 2")
	w.writesTo(mySession, "waits, sent to it 2")
	time.Sleep(5 * time.Second)
	t.Logf("RESULT with fan-out stopped for %s native has given %q", time.Since(stopped).Round(time.Second), p.host.texts())

	dry, dryErr, code := w.command("--to", "legacy", "--check")
	t.Logf("RESULT the check ends with %d and says:\n%s%s", code, dry, dryErr)
	began := time.Now()
	left := make(chan struct{})
	go func() {
		defer close(left)
		time.Sleep(10 * time.Second)
		ending, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		end := p.ends(ending, false)
		select {
		case <-end.over:
		case <-ending.Done():
		}
		t.Logf("RESULT the program has left native %s after the start of the command, with %q", time.Since(began).Round(time.Second), p.host.texts())
	}()
	out, _, code := w.command("--to", "legacy")
	<-left
	t.Logf("RESULT the way back with fan-out stopped ends with %d after %s and says:\n%s", code, time.Since(began).Round(time.Second), out)
	if code != 0 || !strings.Contains(out, "handed back") {
		t.Errorf("the way back with fan-out stopped ended with %d and\n%s", code, out)
	}
	waiting := []string{"unread on native", "waits, on a topic 1", "waits, sent to it 1", "waits, on a topic 2", "waits, sent to it 2"}
	mail := func() []string {
		return slices.DeleteFunc(w.hears(), func(text string) bool { return strings.HasPrefix(text, letterSummary) })
	}
	for deadline := time.Now().Add(time.Minute); len(mail()) < 1+len(waiting) && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("RESULT %s after the start of the command the old side has delivered %q", time.Since(began).Round(time.Second), mail())
	w.comments("ACME", "live on a topic, fan-out still stopped")
	w.writesTo(mySession, "live, sent to it, fan-out still stopped")
	time.Sleep(90 * time.Second)
	want := slices.Concat([]string{"before the move"}, waiting, []string{"live on a topic, fan-out still stopped", "live, sent to it, fan-out still stopped"})
	if got := mail(); !slices.Equal(got, want) {
		t.Errorf("the old side delivered %q, want %q", got, want)
	}
	letters := len(w.hears()) - len(mail())
	again, _, code := w.command("--to", "legacy")
	t.Logf("RESULT the agent got %d letters; the same command again ends with %d and says:\n%s", letters, code, again)

	if stopsFanout {
		w.noFanout.Store(false)
		w.fanout = startSliceFanout(w.realMail)
		t.Log("RESULT FAN-OUT RUNS AGAIN")
	}
	w.comments("ACME", "live, fan-out runs again")
	time.Sleep(20 * time.Second)
	if got := mail(); !slices.Equal(got, append(want, "live, fan-out runs again")) {
		t.Errorf("once fan-out runs again the old side has delivered %q", got)
	}
	t.Logf("RESULT at the end the old side has delivered %q, and native %q", mail(), p.host.texts())
	onNative := p.host.texts()
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the second move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 3
	second := w.program(w.mine)
	second.start()
	w.comments("ACME", "after the second move")
	second.gets("after the second move")
	time.Sleep(20 * time.Second)
	t.Logf("RESULT after a second move native gives %q; before it had given %q", second.host.texts(), onNative)
	second.host.got("after the second move")
	for i, record := range w.records {
		t.Logf("RECORD %d: %.300s", i, record)
	}
}
