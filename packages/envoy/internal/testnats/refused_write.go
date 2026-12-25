//go:build unix

package testnats

import (
	"fmt"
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
