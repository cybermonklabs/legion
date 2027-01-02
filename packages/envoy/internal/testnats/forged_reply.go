package testnats

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
)

// ReplyForger has the server deliver copies of one stored message on a client's reply address, each under the subject
// that it is stored under.
type ReplyForger struct {
	attacker       *nats.Conn
	bucket, target string
	asked          int
	created        *nats.Subscription
}

// ForgeReplies stores copies of body in bucket as attacker, for Deliver to have them delivered on target. The server
// delivers for a push consumer only while a client subscribes its deliver subject to the letter, so the attacker does.
func ForgeReplies(t testing.TB, attacker *nats.Conn, bucket, target string, body []byte, copies int) *ReplyForger {
	t.Helper()
	ctx := Context(t)
	for index := range copies {
		answer, err := attacker.RequestWithContext(ctx, fmt.Sprintf("$KV.%s.forged-%d", bucket, index), body)
		if err != nil {
			t.Fatal(err)
		}
		var stored struct {
			Sequence uint64 `json:"seq"`
		}
		if err := json.Unmarshal(answer.Data, &stored); err != nil || stored.Sequence == 0 {
			t.Fatalf("the server did not store a forger's message: %s", answer.Data)
		}
	}
	if _, err := attacker.Subscribe(target, func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	created, err := attacker.SubscribeSync(attacker.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	if err := attacker.Flush(); err != nil {
		t.Fatal(err)
	}
	return &ReplyForger{attacker: attacker, bucket: bucket, target: target, created: created}
}

// Deliver asks for one more delivery of each copy and does not wait for them. It publishes the consumer's create itself,
// since a client's AddConsumer first asks for the consumer's info, which a listener's grant refuses.
func (f *ReplyForger) Deliver(t testing.TB) {
	t.Helper()
	stream, filter, name := "KV_"+f.bucket, "$KV."+f.bucket+".>", fmt.Sprintf("forger-%d", f.asked)
	f.asked++
	create := fmt.Sprintf(`{"stream_name":%q,"config":{"name":%q,"deliver_subject":%q,"filter_subject":%q,"ack_policy":"none","deliver_policy":"all","mem_storage":true,"inactive_threshold":500000000}}`,
		stream, name, f.target, filter)
	if err := f.attacker.PublishRequest("$JS.API.CONSUMER.CREATE."+stream+"."+name+"."+filter, f.created.Subject, []byte(create)); err != nil {
		t.Fatal(err)
	}
}

// RequireAccepted fails unless the server made every consumer that Deliver asked for.
func (f *ReplyForger) RequireAccepted(t testing.TB) {
	t.Helper()
	ctx := Context(t)
	for index := range f.asked {
		answer, err := f.created.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the server's answer %d of %d to a forger's consumer: %v", index+1, f.asked, err)
		}
		var made struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(answer.Data, &made); err != nil || made.Name == "" {
			t.Fatalf("the server refused a forger's consumer: %s", answer.Data)
		}
	}
}
