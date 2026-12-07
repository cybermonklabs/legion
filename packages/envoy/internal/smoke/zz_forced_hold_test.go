//go:build smoke

package smoke

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// forcedHoldSpan is how long forcedHold withholds its request: past nats.go's 5 s default wait and
// within the test's deadline, which testnats.MaxWait(t) waits to. The span is the forcing's
// subject, a fixed wait on purpose.
const forcedHoldSpan = 6 * time.Second

// forcedHold is the forcing of dispatch://INFRA-8440 (plan task t-5061, step 6), a commit of its
// side branches only (ci-force.patch). TestSmokeASendWhileTheStreamLacksTheAgentSubjectAnswers503
// passes natsURL, the address of startSmokeStack's NATS container it reads itself, through it, so
// its client dials a Proxy in front of that container. The Proxy withholds the client's first
// $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS, bustest.NarrowStream's js.StreamInfo(bus.Stream), the
// first request on the test's changed JetStream context; that request has no payload, so any
// message on the subject matches. It prints "testnats forced hold: held <subject> <span>" to
// stdout once it holds the request (go test -json keeps the line as test output), and releases it
// forcedHoldSpan later. The listener container dials NATS on the Docker network, not through the
// Proxy, so no request of the listener is held.
func forcedHold(t *testing.T, natsURL string) string {
	t.Helper()
	subject := "$JS.API.STREAM.INFO." + bus.Stream
	proxy := testnats.StartProxy(t, natsURL)
	withheld := proxy.Withhold(subject, "")
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	go func() {
		select {
		case <-withheld.Held():
			fmt.Printf("testnats forced hold: held %s %s\n", subject, forcedHoldSpan)
			time.AfterFunc(forcedHoldSpan, withheld.Release)
		case <-ended:
		}
	}()
	return proxy.URL()
}
