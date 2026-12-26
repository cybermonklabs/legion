//go:build natslive

package listenerwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The block nats-server writes on a request that the operator entry, admitted by the broker's auth
// callout into CLIENTS, sends across CLIENTS' shared import of envoy.fanout.v1.moveback has the form
// of capturedOperatorBlock: the same keys, and a Nats-Request-Info with the same account, service
// import's account, user, name tag, kind and client type, which the check accepts at the block's
// raw length. A server whose block changes that form fails here. The callout grants the entry
// natsgrant.Operator's released phase and the publish of the subject, which that grant does not
// hold.
func TestTheServerWritesTheMoveBackBlockInTheCapturedForm(t *testing.T) {
	const (
		subject         = "envoy.fanout.v1.moveback"
		operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
		operatorToken   = "operator-token"
	)
	keys := testnats.NewCalloutKeys(t)
	receiverSeed, receiverKey := testnats.User(t)
	url := testnats.StartWithCalloutAccounts(t, keys, testnats.CalloutAccounts{
		JetStream: "FANOUT", Clients: "CLIENTS", Services: []string{subject}, Shared: []string{subject},
		Exporters: []testnats.StaticUser{{NKey: receiverKey, Publish: []string{"_R_.>"}, Subscribe: []string{subject}}},
	})

	dir := t.TempDir()
	seedFile := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	entry := config.NATSService{Kind: config.NATSOperator, Account: identity.Account{Kind: kubernetes.Kind, Address: operatorAccount}, AllProjects: true}
	issued := time.Now()
	deps := natscallout.Deps{ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
		if raw != operatorToken {
			return identity.Caller{}, errors.New("the token did not verify")
		}
		return identity.Caller{Account: entry.Account, IssuedAt: issued, Expiry: issued.Add(time.Hour)}, nil
	}}
	decide := func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		decision, err := natscallout.Decide(ctx, deps, services, req)
		if err != nil {
			return decision, err
		}
		decision.Grant.Publish = append(decision.Grant.Publish, subject)
		return decision, nil
	}
	service, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs:           []string{url},
		SeedFile:       seedFile("service.seed", keys.ServiceSeed),
		IssuerSeedFile: seedFile("issuer.seed", keys.IssuerSeed),
		XKeySeedFile:   seedFile("xkey.seed", keys.XKeySeed),
		Services:       []config.NATSService{entry},
		Account:        "CLIENTS",
	}, deps, decide)
	if err != nil {
		t.Fatalf("start the broker's auth callout: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth callout's subscription never reached the server: %v", err)
	}

	receiver, err := testnats.ConnectSeed(t, url, receiverSeed)
	if err != nil {
		t.Fatalf("connect the receiver in FANOUT: %v", err)
	}
	t.Cleanup(receiver.Close)
	requests, err := receiver.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.Flush(); err != nil {
		t.Fatal(err)
	}
	requester, err := natsgo.Connect(url, natsgo.UserInfo(natscred.ServiceUser, operatorToken),
		natsgo.CustomInboxPrefix(natsgrant.OperatorInbox), natsgo.NoReconnect(), natsgo.Timeout(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("the callout did not admit the operator entry: %v", err)
	}
	t.Cleanup(requester.Close)
	inbox := requester.NewInbox()
	answers, err := requester.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	if err := requester.PublishRequest(subject, inbox, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	request, err := requests.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the request did not reach FANOUT: %v", err)
	}
	rawHeaderLen := request.Size() - len(request.Subject) - len(request.Reply) - len(request.Data)
	if err := listenerwire.CheckMoveBackSender(request.Header, rawHeaderLen); err != nil {
		t.Fatalf("the check refused the live block %v of %d bytes: %v", request.Header, rawHeaderLen, err)
	}
	if err := request.Respond([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := answers.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the answer did not return through the import: %v", err)
	}

	captured, err := natsgo.DecodeHeadersMsg([]byte(capturedOperatorBlock))
	if err != nil {
		t.Fatal(err)
	}
	if live, want := slices.Sorted(maps.Keys(request.Header)), slices.Sorted(maps.Keys(captured)); !slices.Equal(live, want) {
		t.Fatalf("the live block holds the keys %q, and the captured block %q", live, want)
	}
	identityOf := func(header natsgo.Header) map[string]any {
		var info map[string]any
		if err := json.Unmarshal([]byte(header.Get("Nats-Request-Info")), &info); err != nil {
			t.Fatalf("decode the Nats-Request-Info %q: %v", header.Get("Nats-Request-Info"), err)
		}
		fields := map[string]any{}
		for _, field := range []string{"acc", "svc", "user", "name_tag", "kind", "client_type"} {
			fields[field] = info[field]
		}
		return fields
	}
	if live, want := identityOf(request.Header), identityOf(captured); !maps.Equal(live, want) {
		t.Fatalf("the live block names %v, and the captured block %v", live, want)
	}
}
