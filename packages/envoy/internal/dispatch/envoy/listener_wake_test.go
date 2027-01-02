package envoy

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestDispatchDeliveriesCarryWake sends and publishes through the real listener, as Dispatch's relay
// does, and reads what the receiving session hears: the wake flag Dispatch wrote, true or false,
// and no flag where Dispatch wrote none.
func TestDispatchDeliveriesCarryWake(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	const role = "wake-carrier"
	holder := server.Register(t, "ses_wake_holder", "wake holder", "aside", "btw", "steer")
	server.Claim(t, holder.ID, role)
	client := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t)))
	wakes := map[string]*bool{"false": new(false), "true": new(true), "absent": nil}
	// The listener takes a Dispatch post only by a lower-case UUID.
	posts := map[string]string{
		"false":  "7e3f1c52-0a4b-4c8e-9d21-5b6a7c8d9e01",
		"true":   "7e3f1c52-0a4b-4c8e-9d21-5b6a7c8d9e02",
		"absent": "7e3f1c52-0a4b-4c8e-9d21-5b6a7c8d9e03",
	}
	want := map[string]*bool{}
	var texts []string
	for _, name := range []string{"false", "true", "absent"} {
		wake := wakes[name]
		sent := "a send with wake " + name
		if _, err := client.Send(testwait.Context(t), SendInput{
			TargetSession: holder.ID, Message: sent, Payload: json.RawMessage(`{}`),
			IdempotencyKey: "wake-send-" + name, Wake: wake,
		}); err != nil {
			t.Fatalf("send with wake %s: %v", name, err)
		}
		published := "a role publish with wake " + name
		if _, err := client.PublishToRole(testwait.Context(t), RolePublishInput{
			Role: role, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: posts[name]},
			Message: published, Payload: json.RawMessage(`{}`), IdempotencyKey: "wake-publish-" + name, Wake: wake,
		}); err != nil {
			t.Fatalf("publish for role %s with wake %s: %v", role, name, err)
		}
		want[sent], want[published] = wake, wake
		texts = append(texts, sent, published)
	}
	heard := holder.Heard(t, texts)
	for _, text := range texts {
		frames := heard[text]
		if len(frames) != 1 {
			t.Errorf("%s heard %d copies of %q, want one", holder.ID, len(frames), text)
			continue
		}
		if got, wanted := wakeText(frames[0].Envelope.Wake), wakeText(want[text]); got != wanted {
			t.Errorf("%s heard %q with wake %s, want %s: %s", holder.ID, text, got, wanted, frames[0].Data)
		}
	}
}

func wakeText(wake *bool) string {
	if wake == nil {
		return "absent"
	}
	return fmt.Sprint(*wake)
}
