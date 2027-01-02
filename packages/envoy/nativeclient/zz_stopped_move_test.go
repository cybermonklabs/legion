//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestStoppedBeforeItsMoveWithTheRealReadService(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	w.comments("ACME", "before the stop")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the stop"}) })
	time.Sleep(65 * time.Second)

	w.client.Close()
	t.Log("THE SESSION IS STOPPED")
	w.comments("ACME", "away 1")
	w.comments("ACME", "away 2")
	time.Sleep(5 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	w.comments("ACME", "away 3, after the move")
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(string) *nativeclient.Answer { return &nativeclient.Handled })
	p.start()
	t.Log("THE SESSION IS BACK, ON NATIVE")
	p.follows(acmeTopic)
	t.Logf("ITS LIST names the start %+v, and it came by the change %v", w.list(mySession).From, *w.list(mySession).CameBy)
	p.gets("away 1", "away 2", "away 3, after the move")
	w.comments("ACME", "live on native")
	p.gets("away 1", "away 2", "away 3, after the move", "live on native")
	p.confirms(p.gotAsStored("live on native"))

	p.Stop(testnats.Context(t))
	t.Log("THE SESSION IS STOPPED AGAIN")
	w.comments("ACME", "away 4")
	w.comments("ACME", "away 5")
	time.Sleep(5 * time.Second)
	if out, _, _ := w.command("--to", "legacy", "--check"); !strings.Contains(out, "could go back") {
		t.Errorf("the check of the way back says %s", out)
	}
	wentBack, ended := time.Now(), make(chan int, 1)
	go func() {
		_, _, code := w.command("--to", "legacy")
		ended <- code
	}()
	w.awaits("the record of the way back to be closed", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.records) == 0 {
			return false
		}
		last := w.records[len(w.records)-1]
		return strings.Contains(last, `"state":"closed"`) && strings.Contains(last, `"side":"legacy"`)
	})
	t.Logf("RESULT the way back of a stopped session is closed after %s, and its command goes on waiting", time.Since(wentBack).Round(time.Second))
	w.comments("ACME", "away 6, after the way back")
	time.Sleep(5 * time.Second)
	var mu sync.Mutex
	var heard []string
	client := listenertest.StartStandIn(t, w.admin, mySession, listenertest.Done)
	go func() {
		for t.Context().Err() == nil {
			frame := client.Next(t)
			var envelope struct {
				PayloadSummary string `json:"payload_summary"`
			}
			_ = json.Unmarshal(frame.Msg.Data, &envelope)
			mu.Lock()
			heard = append(heard, envelope.PayloadSummary)
			mu.Unlock()
		}
	}()
	hears := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.DeleteFunc(slices.Clone(heard), func(text string) bool { return strings.HasPrefix(text, letterSummary) })
	}
	w.awaits("the old side serves the session again", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	t.Log("THE SESSION IS BACK, ON LEGACY")
	back := time.Now()
	select {
	case code := <-ended:
		t.Logf("RESULT the command of the way back ends with %d, %s after the program is back", code, time.Since(back).Round(time.Second))
		if code != 0 {
			t.Errorf("the move back ended with %d", code)
		}
	case <-time.After(3 * time.Minute):
		t.Errorf("the command of the way back still waits 3 minutes after the program is back")
	}
	w.awaits("the old side delivers what came while it was away", func() bool { return len(hears()) >= 3 })
	w.comments("ACME", "live on legacy")
	w.awaits("the old side delivers what comes then", func() bool { return slices.Contains(hears(), "live on legacy") })
	time.Sleep(20 * time.Second)
	if got, want := hears(), []string{"away 4", "away 5", "away 6, after the way back", "live on legacy"}; !slices.Equal(got, want) {
		t.Errorf("the old side delivered %q, want %q", got, want)
	}
	if first := w.hears(); !slices.Equal(first, []string{"before the stop"}) {
		t.Errorf("before its move the session got %q", first)
	}
	p.host.got("away 1", "away 2", "away 3, after the move", "live on native")
	t.Logf("RESULT the new side delivered %q, and the old side %q", p.host.texts(), hears())
	for i, record := range w.records {
		t.Logf("RECORD %d: %s", i, record)
	}
}
