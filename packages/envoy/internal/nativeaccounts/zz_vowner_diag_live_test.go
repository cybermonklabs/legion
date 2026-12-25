//go:build natslive

package nativeaccounts_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestVownerDiagPlantedEmptyLineSize(t *testing.T) {
	expected := "NATS/1.0\r\n" + jetstream.ExpectedLastSubjSeqHeader + ": 0\r\n"
	rows := []struct{ name, block string }{
		{"headers", expected + "\r\n"},
		{"empty", expected + "\r\nX-Planted: 1\r\n\r\n"},
		{"own", "NATS/1.0\r\nNats-Msg-Id: " + fmt.Sprintf("%032x", 0xd007) + "\r\n\r\n"},
		{"own_bare", "NATS/1.0\r\nNats-Msg-Id: " + fmt.Sprintf("%032x", 0xd005) + "\r\n\r\n\r\n"},
		{"own_dup", "NATS/1.0\r\nNats-Msg-Id: " + fmt.Sprintf("%032x", 0xd007) + "\r\n\r\n\r\n"},
		{"empty_raised", expected + "\r\nX-Planted: 1\r\n\r\n"},
	}
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + nativeaccounts.RigOwner + ".ses_diag_" + row.name + native.EndOperatorSuffix
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1, ClientsDirectGet: true, ClientsLiteral: keys})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1})
	ctx := testnats.Context(t)
	js := ops.AccountJetStream(nativeaccounts.StoreAccount)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: nativeaccounts.ClientsHeldStream, Subjects: []string{"clients.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage, Replicas: 3,
	}); err != nil {
		t.Fatalf("make %s: %v", nativeaccounts.ClientsHeldStream, err)
	}
	ends := "KV_" + native.EndsBucket
	stream, err := js.Stream(ctx, ends)
	if err != nil {
		t.Fatalf("read %s: %v", ends, err)
	}
	cfg := stream.CachedInfo().Config
	t.Logf("DIAG %s max_msg_size=%d replicas=%d", ends, cfg.MaxMsgSize, cfg.Replicas)
	sub, err := ops.AccountConn(nativeaccounts.StoreAccount).SubscribeSync("$KV." + native.EndsBucket + ".end.>")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	body, err := native.EncodeMarkEnd(native.MarkEnd{Kind: native.MarkEndCaseB, N: 2, Actor: fanouttest.OwnerActor, BindingGeneration: 1})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	t.Logf("DIAG body=%d bytes %s", len(body), body)
	drain := func(what string) {
		for {
			msg, err := sub.NextMsg(500 * time.Millisecond)
			if err != nil {
				return
			}
			t.Logf("DIAG %s: delivered into STORE on %s hdr+data=%d (data %d) header=%q", what, msg.Subject, msg.Size()-len(msg.Subject)-len(msg.Reply), len(msg.Data), msg.Header)
		}
	}
	longest := native.MarkEnd{Kind: native.MarkEndCaseB, N: 1<<53 - 1, Actor: strings.Repeat("a", native.MarkActorMaxBytes), BindingGeneration: 1<<53 - 1}
	longestValue, err := native.EncodeMarkEnd(longest)
	t.Logf("DIAG longest end (b) value=%d bytes, err %v (MarkEndMaxBytes %d)", len(longestValue), err, native.MarkEndMaxBytes)
	seq, opErr := fanouttest.NewOperator(t, rig, 0, ops).End(ctx, nativeaccounts.RigOwner, "ses_diag_opmax", longest.N, longest.Actor, longest.BindingGeneration)
	t.Logf("DIAG the operator's longest end (b) through ENDTOOL's import: seq %d, err %v", seq, opErr)
	drain("operator longest")
	seq, opErr = fanouttest.NewOperator(t, rig, 0, ops).End(ctx, nativeaccounts.RigOwner, "ses_diag_opshort", 2, fanouttest.OwnerActor, 1)
	t.Logf("DIAG the operator's short end (b) through ENDTOOL's import: seq %d, err %v", seq, opErr)
	drain("operator short")
	longest.Kind = native.MarkEndCaseA
	ownerValue, err := native.EncodeMarkEnd(longest)
	t.Logf("DIAG longest end (a) value=%d bytes, err %v", len(ownerValue), err)
	ownerJS, err := jetstream.New(rig.Connect(t, 0, rig.Owner))
	if err != nil {
		t.Fatalf("owner JetStream: %v", err)
	}
	for _, probe := range []struct {
		what string
		js   jetstream.JetStream
		sid  string
		id   int
	}{{"the owner's longest end (a) through its import", ownerJS, "ses_diag_ownmax", 0xe001}, {"the same put by STORE's operator, no import", js, "ses_diag_storemax", 0xe002}} {
		key, err := native.MarkEndKey(nativeaccounts.RigOwner, probe.sid, false)
		if err != nil {
			t.Fatalf("key: %v", err)
		}
		ack, err := probe.js.PublishMsg(ctx, &natsgo.Msg{Subject: "$KV." + native.EndsBucket + "." + key, Header: natsgo.Header{jetstream.MsgIDHeader: []string{fmt.Sprintf("%032x", probe.id)}}, Data: ownerValue})
		t.Logf("DIAG %s: ack %+v, err %v", probe.what, ack, err)
		drain(probe.what)
	}
	fanoutConn, _ := rig.ConnectFanout(t, 0)
	fanoutJS, err := jetstream.New(fanoutConn)
	if err != nil {
		t.Fatalf("fan-out JetStream: %v", err)
	}
	marksStream := "KV_" + native.MarksBucket
	if ms, err := js.Stream(ctx, marksStream); err == nil {
		t.Logf("DIAG %s max_msg_size=%d replicas=%d", marksStream, ms.CachedInfo().Config.MaxMsgSize, ms.CachedInfo().Config.Replicas)
	}
	marksValue := bytes.Repeat([]byte("x"), 6335-len("NATS/1.0\r\nNats-Expected-Stream: "+marksStream+"\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"))
	for _, probe := range []struct {
		what string
		js   jetstream.JetStream
		sid  string
	}{{"a put of exactly the marks limit through FANOUT's import", fanoutJS, "ses_diag_marksfanout"}, {"the same put by STORE's operator, no import", js, "ses_diag_marksstore"}} {
		ack, err := probe.js.PublishMsg(ctx, &natsgo.Msg{Subject: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + probe.sid, Header: natsgo.Header{
			jetstream.ExpectedStreamHeader: []string{marksStream}, jetstream.ExpectedLastSubjSeqHeader: []string{"0"},
		}, Data: marksValue})
		t.Logf("DIAG %s (value %d B): ack %+v, err %v", probe.what, len(marksValue), ack, err)
	}
	client := rig.ConnectClients(t, 0, "daemon/host-d")
	for i, row := range rows {
		if row.name == "empty_raised" {
			cfg.MaxMsgSize = -1
			if _, err := js.UpdateStream(ctx, cfg); err != nil {
				t.Fatalf("raise %s's max_msg_size: %v", ends, err)
			}
			t.Logf("DIAG raised %s's max_msg_size to -1", ends)
		}
		held := fmt.Sprintf("clients.held.%d", i+1)
		isHeld := false
		for until := time.Now().Add(5 * time.Second); !isHeld && time.Now().Before(until); {
			testnats.PublishHeaderBlock(t, rig.Servers[0].URL(), rig.OperatorSeed(nativeaccounts.ClientsHeldStream), held, []byte(row.block), body)
			time.Sleep(300 * time.Millisecond)
			msg, err := ops.Leader(nativeaccounts.ClientsHeldStream).LastBySubject(ctx, nativeaccounts.ClientsHeldStream, held)
			isHeld = err == nil && bytes.Equal(msg.Data, body)
		}
		if !isHeld {
			t.Logf("DIAG %s: %s never held the planted message", row.name, held)
			continue
		}
		stored := false
		for until := time.Now().Add(8 * time.Second); !stored && time.Now().Before(until); {
			if err := client.PublishRequest("$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream+"."+held, keys[i], nil); err != nil {
				t.Fatalf("aim: %v", err)
			}
			time.Sleep(500 * time.Millisecond)
			msg, err := ops.Leader(ends).LastBySubject(ctx, ends, keys[i])
			stored = err == nil && bytes.Equal(msg.Data, body)
		}
		seen := 0
		for {
			msg, err := sub.NextMsg(200 * time.Millisecond)
			if err != nil {
				break
			}
			if msg.Subject != keys[i] {
				continue
			}
			if seen == 0 {
				t.Logf("DIAG %s: delivered into STORE hdr+data=%d (data %d) header=%q", row.name, msg.Size()-len(msg.Subject)-len(msg.Reply), len(msg.Data), msg.Header)
			}
			seen++
		}
		t.Logf("DIAG %s: deliveries=%d stored=%t", row.name, seen, stored)
	}
}
