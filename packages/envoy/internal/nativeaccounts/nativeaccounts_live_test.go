//go:build natslive

package nativeaccounts_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Fan-out's storage user confirms a registration as store.Owner.ConfirmRegistration does: it reads
// envoy_context_records' stream information, from which the head-record adapter reads the bucket
// source's recovery records, reads the head key at the stream's leader, and writes the confirmed
// head on the head key, conditional on the registration's revision. The grant holds no other key
// of the bucket: a write of the context's topic key is refused.
func TestTheFanoutUserMayWriteTheRegistrationConfirmation(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	operator := rig.Connect(t, 0, rig.Operator)
	fanouttest.Stores(t, operator, fanouttest.Options{})
	heads := fanouttest.ContextHeads(t, operator)
	context := heads.Context("ses_confirm", "infra", false, "INFRA")
	const topic = "notifications.team.alpha"
	cut := context.Register(topic)

	conn, _ := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	ctx := testnats.Context(t)
	if _, err := client.StreamStatus(ctx, store.ContextRecordsStream, ""); err != nil {
		t.Fatalf("read %s's information as fan-out's storage user: %v", store.ContextRecordsStream, err)
	}
	subject, err := native.ContextHeadKeySubject(context.SID, context.Ctx)
	if err != nil {
		t.Fatalf("the head key subject: %v", err)
	}
	stored, err := client.LastBySubject(ctx, store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read the head key at the leader as fan-out's storage user: %v", err)
	}
	head := context.Head()
	stream, err := native.RegistrationStream("confirming-stream")
	if err != nil {
		t.Fatalf("the registration stream: %v", err)
	}
	head.Registration.Seq, head.Registration.Stream = &cut, stream
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("encode the confirmed head: %v", err)
	}
	if _, err := client.PublishIfLastSubjectSequence(ctx, store.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, "", stored.Sequence); err != nil {
		t.Fatalf("write the confirmation on the head key's revision %d as fan-out's storage user: %v", stored.Sequence, err)
	}

	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatalf("the topic digest: %v", err)
	}
	topicKey, err := native.ContextTopicKeySubject(context.SID, context.Ctx, digest)
	if err != nil {
		t.Fatalf("the topic key subject: %v", err)
	}
	if err := conn.Publish(topicKey, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", topicKey, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush after the publish on %s: %v", topicKey, err)
	}
	// The server refuses a publish outside the grant before it answers the flush after it, and
	// nats.go keeps that refusal as the connection's last error.
	if last := conn.LastError(); last == nil || !strings.Contains(last.Error(), "Publish to \""+topicKey+"\"") {
		t.Fatalf("the publish on %s as fan-out's storage user: last error %v, want the server's permissions refusal", topicKey, last)
	}
}
