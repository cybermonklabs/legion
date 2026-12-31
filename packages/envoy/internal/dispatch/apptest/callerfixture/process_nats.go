//go:build testhooks

package callerfixture

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

type memberBus struct {
	url    string
	stream *agentstream.NATS
	client *bus.Client
	stamps memberCIStamps
}

func newMemberBus(t *testing.T) memberBus {
	t.Helper()
	address := testnats.URL(t)
	bustest.ProvisionStream(t, []string{address}, testnatsstream.Settings{})
	bustest.ProvisionURL(t, address, 1)
	connection := testnats.Connect(t, address)
	for _, session := range []string{apitest.PlannerSessionID, apitest.InterruptTestSession} {
		if _, err := connection.Subscribe(contracts.AgentStreamControlSubject(session), func(message *natsgo.Msg) {
			var request struct {
				Version int    `json:"v"`
				Type    string `json:"type"`
			}
			if json.Unmarshal(message.Data, &request) != nil || request.Version != contracts.AgentStreamProtocol || message.Reply == "" {
				return
			}
			var frame []byte
			switch request.Type {
			case "history":
				frame = []byte(fmt.Sprintf(`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, session))
			case "replay":
				frame = []byte(fmt.Sprintf(`{"v":%d,"session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, session))
			case "interrupt":
				frame = []byte(`{"v":1,"outcome":"nothing_to_stop"}`)
			default:
				return
			}
			if err := message.Respond(frame); err != nil {
				t.Errorf("answer %s of %s: %v", request.Type, session, err)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := connection.Flush(); err != nil {
		t.Fatal(err)
	}
	client := bustest.Client(t, address, bus.WithEnvironment(testnats.SeedOnly("")))
	return memberBus{url: address, stream: agentstream.NewNATS(connection), client: client, stamps: memberCIStamps{records: cistore.NewClientReader(client)}}
}

// verifyHead stores the CI record of the head that the CI verification's read names in the repository.
func (members memberBus) verifyHead(t *testing.T, owner, repo string) {
	t.Helper()
	head := apitest.CiVerificationHead()
	head.Owner, head.Repo = owner, repo
	record, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode the CI record of a verified head: %v", err)
	}
	bucket, err := members.client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	if _, err := bucket.Put(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), record); err != nil {
		t.Fatalf("store the CI record of a verified head: %v", err)
	}
}

type memberCIStamps struct{ records *cistore.ClientReader }

func (reader memberCIStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (core.CIStamp, bool, error) {
	record, found, err := reader.records.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return core.CIStamp{}, false, err
	}
	return core.CIStamp{VerifiedRev: record.VerifiedRev, VerifiedStream: record.VerifiedStream}, true, nil
}
