//go:build odatrace

package testnats

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// streamRequestHold is how long HoldStreamRequests holds the sends it catches.
const streamRequestHold = 45 * time.Second

// streamRequestHolds is how many sends HoldStreamRequests can hold: more than a start sends in
// streamRequestHold, its first send and each resend, on each connection it opens.
const streamRequestHolds = 200

// HoldStreamRequests arms holds at ClientPublish for every publish of a JetStream API request about
// stream ($JS.API.STREAM.<verb>.<stream>) from a client connection: each send, the first and each
// resend, on whatever connection, parks on a hold of its own as the server takes it, before the
// server routes it. It releases them all streamRequestHold after the first is reached, on its own
// timer, and disarms the rest; it waits for nothing. Call it after the test's own create and settle
// have returned. Each send is printed as it is held; the returned func logs, with what, the time
// since the holds were armed.
func HoldStreamRequests(t testing.TB, stream string) func(what string) {
	t.Helper()
	hooks := Hook(t)
	request := Where("a client's JetStream API request about stream "+stream, func(e Event) bool {
		return e.Kind == "Client" && strings.HasPrefix(e.Subject, "$JS.API.STREAM.") && strings.HasSuffix(e.Subject, "."+stream)
	})
	holds := make([]*Hold, streamRequestHolds)
	for i := range holds {
		holds[i] = hooks.Hold(ClientPublish, request)
	}
	armed := time.Now()
	var mu sync.Mutex
	var first time.Time
	var held int
	var wentOn bool
	var release *time.Timer
	free := func() {
		for _, hold := range holds {
			if hold.wasReached() {
				hold.Release()
			} else {
				hold.Disarm()
			}
		}
	}
	for _, hold := range holds {
		SetOnReached(hold, func() {
			mu.Lock()
			defer mu.Unlock()
			e := hold.event
			if hold.Released() {
				if !wentOn {
					wentOn = true
					fmt.Printf("126-start: after the release, %s from client %q on %s went on unheld, %s after the holds were armed\n",
						e.Subject, e.Client, e.Server, time.Since(armed).Round(time.Millisecond))
				}
				return
			}
			held++
			fmt.Printf("126-start: held send %d, %s from client %q on %s, %s after the holds were armed\n",
				held, e.Subject, e.Client, e.Server, time.Since(armed).Round(time.Millisecond))
			if !first.IsZero() {
				return
			}
			first = time.Now()
			release = time.AfterFunc(streamRequestHold, func() {
				mu.Lock()
				n, since := held, time.Since(first)
				mu.Unlock()
				free()
				fmt.Printf("126-start: released the %d held sends %s after the first was reached, %s after the holds were armed\n",
					n, since.Round(time.Millisecond), time.Since(armed).Round(time.Millisecond))
			})
		})
	}
	t.Cleanup(func() {
		mu.Lock()
		if release != nil {
			release.Stop()
		}
		mu.Unlock()
		free()
	})
	t.Logf("126-start: the settle returned; armed %d holds of the JetStream API requests about %s", len(holds), stream)
	return func(what string) {
		mu.Lock()
		defer mu.Unlock()
		t.Logf("126-start: %s returned %s after the holds were armed, with %d sends held", what, time.Since(armed).Round(time.Millisecond), held)
	}
}
