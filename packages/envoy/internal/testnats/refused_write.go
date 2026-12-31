//go:build unix

package testnats

import (
	"fmt"
	"math"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// StartRefusingAtZero starts a server that answers every publish to subject as nats-server answers a
// write whose check cannot read the subject's last message: 10071, naming sequence 0. The channel
// holds the Nats-Expected-Last-Subject-Sequence of one refused publish until the test takes it.
func StartRefusingAtZero(t testing.TB, subject string) (string, <-chan string) {
	t.Helper()
	const refused = "refused.write"
	_, url := StartConfig(t, fmt.Sprintf("mappings: {%q: %q}\n", subject, refused), []string{"-js"}, true)
	conn := Connect(t, url)
	expected := make(chan string, 1)
	if _, err := conn.Subscribe(refused, func(msg *natsgo.Msg) {
		select {
		case expected <- msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr):
		default:
		}
		_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
	}); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	return url, expected
}

// LookupFailed is the store's error in LookupFailedAnswer.
const LookupFailed = "store is closed"

// LookupFailedAnswer refuses a write at a known revision because the server's lookup of the subject's
// last sequence failed: 503 with error code 10077, where 10071 is another writer's win. A nats-server
// without that rule answers 10071 naming sequence 0 (StartRefusingAtZero).
const LookupFailedAnswer = `{"error":{"code":503,"err_code":10077,"description":"` + LookupFailed + `"}}`

// FailedLookups relays to a server and, from Fail to Mend, has each write to one subject answered
// LookupFailedAnswer. Such a write does not reach the stream.
type FailedLookups struct {
	relay   *UnansweredRelay
	answers string
}

// StartFailedLookups relays to target, and passes each write to subject until Fail.
func StartFailedLookups(t testing.TB, target, subject string) *FailedLookups {
	t.Helper()
	conn := Connect(t, target)
	t.Cleanup(conn.Close)
	lookups := &FailedLookups{relay: StartUnansweredRelayOn(t, target, subject), answers: natsgo.NewInbox()}
	RespondOn(t, conn, lookups.answers, LookupFailedAnswer)
	return lookups
}

// URL is the address of the relay.
func (f *FailedLookups) URL() string { return f.relay.URL() }

// Fail has each write to the subject answered LookupFailedAnswer from now on.
func (f *FailedLookups) Fail() { f.relay.Misdirect(0, math.MaxInt, f.answers) }

// Mend passes the writes again. It fails the test if no write was refused since Fail.
func (f *FailedLookups) Mend(t testing.TB) {
	t.Helper()
	refused := f.relay.Sent()
	f.relay.Misdirect(0, 0, "")
	if refused == 0 {
		t.Fatalf("nothing wrote to %s while its lookups failed", f.relay.Subject())
	}
}
