//go:build natslive

package nativeaccounts_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// layout is a layout whose users are fresh nkeys and whose fan-out's users sit in fanout.
func layout(t *testing.T, fanout string) nativeaccounts.Layout {
	t.Helper()
	key := func() string {
		_, public := testnats.User(t)
		return public
	}
	operators := map[string]string{}
	for _, account := range nativeaccounts.StoreAccounts {
		operators[account] = key()
	}
	return nativeaccounts.Layout{
		FanoutAccount: fanout, Fanout: []string{key()}, RoleService: key(), Writer: key(), Operators: operators, Ready: key(),
	}
}

// A layout that puts fan-out's users in any store account, each of which has JetStream, renders no
// configuration: Accounts refuses it (nativeaccounts.ErrFanoutWithJetStream), so a rig or harness
// built on it refuses to start. One that puts them beside another identity, the writer's, is
// refused as well; the layout of fan-out's own account renders it with JetStream disabled.
func TestALayoutThatPutsFanoutInAJetStreamAccountIsRefused(t *testing.T) {
	for _, account := range nativeaccounts.StoreAccounts {
		if accounts, err := nativeaccounts.Accounts(layout(t, account)); !errors.Is(err, nativeaccounts.ErrFanoutWithJetStream) {
			t.Errorf("fan-out's users in %s rendered %q, %v; want the refusal of an account with JetStream", account, accounts, err)
		}
	}
	if accounts, err := nativeaccounts.Accounts(layout(t, nativeaccounts.ServingAccount)); err == nil || !strings.Contains(err.Error(), "holds another identity") {
		t.Errorf("fan-out's users beside the writer in %s rendered %q, %v; want the refusal of an account that holds another identity", nativeaccounts.ServingAccount, accounts, err)
	}
	accounts, err := nativeaccounts.Accounts(layout(t, nativeaccounts.FanoutAccount))
	if err != nil {
		t.Fatalf("the layout with fan-out's users in %s: %v", nativeaccounts.FanoutAccount, err)
	}
	if want := `"` + nativeaccounts.FanoutAccount + "\" {\n    jetstream: disabled\n"; !strings.Contains(accounts, want) {
		t.Fatalf("the layout renders %s without JetStream disabled: %s", nativeaccounts.FanoutAccount, accounts)
	}
}

// Fan-out's storage user confirms a registration as store.Owner.ConfirmRegistration does, across
// its account's imports: it reads envoy_context_records' stream information, from which the
// head-record adapter reads the bucket source's recovery records, reads the head key at the
// stream's leader, and writes the confirmed head on the head key, conditional on the registration's
// revision. The grant holds no other key of the bucket: a write of the context's topic key is
// refused.
func TestTheFanoutUserMayWriteTheRegistrationConfirmation(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	heads := fanouttest.ContextHeads(t, ops)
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

func TestOnlyFanoutMayReadTheLivenessMessageAtItsLeader(t *testing.T) {
	const request = "$JS.API.STREAM.MSG.GET.KV_envoy_fanout_liveness"
	bucketName := "envoy_fanout_liveness"

	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	ctx := testnats.Context(t)
	bucket, err := ops.JetStream(fanouttest.LivenessStream).KeyValue(ctx, bucketName)
	if err != nil {
		t.Fatalf("open the liveness bucket: %v", err)
	}
	conn, proxy := rig.ConnectFanout(t, 1)
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			key := "marker_" + operation
			if _, err := bucket.Put(ctx, key, []byte("live")); err != nil {
				t.Fatalf("store the liveness key: %v", err)
			}
			var err error
			if operation == "DEL" {
				err = bucket.Delete(ctx, key)
			} else {
				err = bucket.Purge(ctx, key)
			}
			if err != nil {
				t.Fatalf("store the %s marker: %v", operation, err)
			}
			subject := fanouttest.LivenessSubject(key)
			recorded := proxy.RecordAnswers(request, fanouttest.LastRead(subject))
			msg, err := (&bus.Client{Conn: conn}).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, subject)
			if err != nil {
				t.Fatalf("fan-out's leader read of the %s marker: %v", operation, err)
			}
			if got := natsgo.Header(msg.Header).Get("KV-Operation"); got != operation {
				t.Fatalf("fan-out's leader read returned operation %q, want %s", got, operation)
			}
			if len(recorded.Answers()) != 1 {
				t.Fatalf("the proxy recorded %d leader answers, want one", len(recorded.Answers()))
			}
		})
	}

	for _, row := range []struct {
		name    string
		user    testnats.CatchupUser
		subject string
	}{
		{"wrong stream", rig.Fanout, "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"},
		{"consumer API", rig.Fanout, "$JS.API.CONSUMER.INFO.KV_envoy_fanout_liveness.any"},
		{"writer identity", rig.Writer, request},
		{"role-service identity", rig.RoleService, request},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := rig.Connect(t, 1, row.user)
			if err := conn.Publish(row.subject, []byte("{}")); err != nil {
				t.Fatalf("send the disallowed request: %v", err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the disallowed request: %v", err)
			}
			if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) ||
				!strings.Contains(err.Error(), `Publish to "`+row.subject+`"`) {
				t.Fatalf("the request on %s answered %v, want its permissions refusal", row.subject, err)
			}
		})
	}
}
