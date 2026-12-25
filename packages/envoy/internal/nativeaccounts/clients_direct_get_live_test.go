//go:build natslive

package nativeaccounts_test

import (
	"bytes"
	"fmt"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A rig whose case sets RigConfig.ClientsDirectGet gives a CLIENTS client the direct gets of
// nativeaccounts.ClientsHeldStream, a stream of the case's own in STORE: the client reads a held
// message by its subject with its headers and by a request with no_hdr, and its direct get's answer
// aimed at a mark subject or an operator's end key that RigConfig.ClientsLiteral has CLIENTS import
// by name is stored in ENVOY_NOTIFICATIONS or envoy_session_ends. On the default layout the server
// refuses that client both direct gets.
func TestOnlyACaseLayoutGivesAClientsClientTheHeldStreamsDirectGets(t *testing.T) {
	const held, sid = "clients.held.1", "ses_clients_held"
	getBySubject := "$JS.API.DIRECT.GET." + nativeaccounts.ClientsHeldStream + "." + held
	getByRequest := "$JS.API.DIRECT.GET." + nativeaccounts.ClientsHeldStream
	noHeaders := []byte(`{"last_by_subj":"` + held + `","no_hdr":true}`)
	mark, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject: %v", err)
	}
	opKey := "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + nativeaccounts.RigOwner + "." + sid + native.EndOperatorSuffix

	t.Run("a case's layout", func(t *testing.T) {
		rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1, ClientsDirectGet: true, ClientsLiteral: []string{mark, opKey}})
		ops := rig.ConnectOperators(t, 0)
		fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1})
		ctx := testnats.Context(t)
		// A replica on every member answers each direct get on the client's own member: nats-server
		// carries an answer that came over a route into no further service import (processServiceImport
		// returns for a ROUTER client unless the import is the answer's own), so it stores none.
		if _, err := ops.AccountJetStream(nativeaccounts.StoreAccount).CreateStream(ctx, jetstream.StreamConfig{
			Name: nativeaccounts.ClientsHeldStream, Subjects: []string{"clients.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage, Replicas: 3,
		}); err != nil {
			t.Fatalf("make %s in %s: %v", nativeaccounts.ClientsHeldStream, nativeaccounts.StoreAccount, err)
		}
		body := []byte(`{"held":1}`)
		ack := stored(t, ops.AccountConn(nativeaccounts.StoreAccount), held, natsgo.Header{"X-Held": []string{"1"}}, body)

		client := rig.ConnectClients(t, 0, "agent/forger")
		var answer *natsgo.Msg
		testwait.Until(t, "a CLIENTS client's direct get of "+held, func() (string, bool) {
			msg, err := client.Request(getBySubject, nil, 2*time.Second)
			if err != nil {
				return err.Error(), false
			}
			answer = msg
			return fmt.Sprintf("%v %s", msg.Header, msg.Data), bytes.Equal(msg.Data, body)
		})
		if got := answer.Header.Get(jetstream.SequenceHeader); got != strconv.FormatUint(ack.Sequence, 10) || answer.Header.Get("X-Held") != "1" {
			t.Fatalf("the direct get by subject answered the headers %v, want the held message's own and its sequence %d", answer.Header, ack.Sequence)
		}
		if msg, err := client.Request(getByRequest, noHeaders, 10*time.Second); err != nil || !bytes.Equal(msg.Data, body) || msg.Header.Get("X-Held") != "" {
			t.Fatalf("the no_hdr direct get answered %v, %v; want the held body with no header of its own", msg, err)
		}

		for _, target := range []struct{ stream, subject string }{{bus.Stream, mark}, {"KV_" + native.EndsBucket, opKey}} {
			var sent time.Time
			testwait.Until(t, target.stream+" to store the direct get's answer aimed at "+target.subject, func() (bus.SubjectMessage, bool) {
				msg, err := ops.Leader(target.stream).LastBySubject(ctx, target.stream, target.subject)
				if err == nil && bytes.Equal(msg.Data, body) {
					return msg, true
				}
				if time.Since(sent) >= 500*time.Millisecond {
					if err := client.PublishRequest(getBySubject, target.subject, nil); err != nil {
						t.Fatalf("aim the direct get at %s: %v", target.subject, err)
					}
					sent = time.Now()
				}
				return msg, false
			})
		}
	})

	t.Run("the default layout", func(t *testing.T) {
		rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1})
		refused(t, rig.ConnectClients(t, 0, "agent/forger"), getBySubject)
		refused(t, rig.ConnectClients(t, 0, "agent/forger"), getByRequest)
	})
}
