package redeliver

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A13", func(t *testing.T) {
		const guid = "guid-refused-at-zero"
		s := &Sweeper{}
		url, expected := testnats.StartRefusingAtZero(t, "$KV."+envoybustest.WebhookRedeliveryBucket+"."+s.recordKey(guid))
		conn := testnats.Connect(t, url)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := envoybustest.ProvisionWebhookRedelivery(js, 1); err != nil {
			t.Fatalf("provision the redelivery bucket: %v", err)
		}
		if s.state.KeyValue, err = OpenState(t.Context(), conn, js); err != nil {
			t.Fatal(err)
		}
		claim := record{InFlight: true, ClaimedAt: time.Now().UTC(), Delivery: githubapp.Delivery{GUID: guid}}
		revision, claimed, err := s.putRecord(guid, claim, 0)
		if claimed || !errors.Is(err, envoybustest.ErrUnreadableSubject) {
			t.Fatalf("the first claim refused at sequence 0 answered revision %d, claimed %t, %v; want the bucket unavailable (bus.ErrUnreadableSubject), not claimed elsewhere", revision, claimed, err)
		}
		if header := testwait.Receive(t, "the claim the server refused", expected); header != "0" {
			t.Fatalf("the claim expected the subject's last sequence %q, want 0", header)
		}
	})
}
