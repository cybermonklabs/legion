//go:build unix

package natsgrant_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The server must refuse a direct CI-lane subscription, not merely omit it from a list.
func TestCipherCannotSubscribeDirectlyToTheCILane(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.Cipher())})
	cipher, refusals := streamNamesConnection(t, server.URL(), seed, "cipher")
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	messages := make(chan *natsgo.Msg, 1)
	if _, err := cipher.ChanSubscribe(subject, messages); err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	if err := cipher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := admin.Publish(subject, []byte("a CI delivery")); err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-messages:
		t.Fatalf("cipher received %q directly from %s", msg.Data, subject)
	case err := <-refusals:
		if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), subject) {
			t.Fatalf("cipher's subscription error = %v, want a permission refusal for %s", err, subject)
		}
	case <-ctx.Done():
		t.Fatalf("cipher received neither the delivery nor a subscription refusal: %v", ctx.Err())
	}
}
