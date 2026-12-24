package redeliver

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A13", func(t *testing.T) {
		const guid = "guid-refused-at-zero"
		s := &Sweeper{}
		url, expected := serverRefusingAtZero(t, "$KV."+bus.WebhookRedeliveryBucket+"."+s.recordKey(guid))
		conn := testnats.Connect(t, url)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if s.state, err = OpenState(t.Context(), conn, js, 1); err != nil {
			t.Fatal(err)
		}
		claim := record{InFlight: true, ClaimedAt: time.Now().UTC(), Delivery: githubapp.Delivery{GUID: guid}}
		revision, claimed, err := s.putRecord(guid, claim, 0)
		if claimed || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the first claim refused at sequence 0 answered revision %d, claimed %t, %v; want the bucket unavailable (bus.ErrUnreadableSubject), not claimed elsewhere", revision, claimed, err)
		}
		if header := testwait.Receive(t, "the claim the server refused", expected); header != "0" {
			t.Fatalf("the claim expected the subject's last sequence %q, want 0", header)
		}
	})
}

func serverRefusingAtZero(t *testing.T, subject string) (string, <-chan string) {
	t.Helper()
	const refused = "refused.write"
	_, url := testnats.StartConfig(t, fmt.Sprintf("mappings: {%q: %q}\n", subject, refused), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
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
