//go:build unix

package natsgrant_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	bodycontract "github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// intakeDispatchMachine is the machine id of the Dispatch user that asks the processor which
// repositories it covers.
const intakeDispatchMachine = "example-dispatch"

func intakeTestGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

// intakeSeeds are the seeds of the server's users, each holding the grant it is named for.
type intakeSeeds struct{ receiver, processor, dispatch string }

// intakeTestServer is a NATS server whose users carry the rendered grants of the receiver, the
// processor and Dispatch (as intakeDispatchMachine), with intake's stores made as the provisioning
// makes them: the two interest streams with their durables, the two object stores and the four
// buckets, beside the notification stream and a stream of the CI revisions.
func intakeTestServer(t *testing.T) (*testnats.Granted, nats.JetStreamContext, intakeSeeds) {
	t.Helper()
	var seeds intakeSeeds
	receiverSeed, receiverKey := testnats.User(t)
	processorSeed, processorKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	seeds.receiver, seeds.processor, seeds.dispatch = receiverSeed, processorSeed, dispatchSeed
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: receiverKey, Grant: intakeTestGrant(natsgrant.IntakeReceiver())},
		testnats.GrantedUser{Public: processorKey, Grant: intakeTestGrant(natsgrant.IntakeProcessor())},
		testnats.GrantedUser{Public: dispatchKey, Grant: intakeTestGrant(natsgrant.Dispatch(intakeDispatchMachine))})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.github.>", "notifications.slack.>"}})
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "GRANT_CI_REVISIONS", Subjects: []string{bus.CIRevisionSubjectPrefix + ">"}})
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.IntakeDeliveriesStream, Subjects: []string{bus.IntakeDeliverySubjects + ".>"}, Retention: nats.InterestPolicy, Storage: nats.FileStorage})
	require.NoError(t, err)
	for _, route := range []delivery.Route{delivery.GitHub, delivery.Slack} {
		_, err = js.AddConsumer(bus.IntakeDeliveriesStream, &nats.ConsumerConfig{Durable: delivery.Durable(route), FilterSubject: delivery.Filter(route), AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.IntakeCIPendingStream, Subjects: []string{bus.IntakeCIPendingSubjects + ".>"}, Retention: nats.InterestPolicy, Storage: nats.FileStorage})
	require.NoError(t, err)
	_, err = js.AddConsumer(bus.IntakeCIPendingStream, &nats.ConsumerConfig{Durable: bus.IntakeCIPendingDurable, FilterSubject: intakePendingFilter, AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	for _, bucket := range []string{bus.IntakeBodiesBucket, bus.IntakeCIPendingBodiesBucket} {
		_, err = js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: bucket, Storage: nats.FileStorage})
		require.NoError(t, err)
	}
	for _, bucket := range intakeProcessorBuckets() {
		_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage})
		require.NoError(t, err)
	}
	return server, js, seeds
}

// intakePendingFilter is the pending durable's filter, which the pending fence's subject is outside.
const intakePendingFilter = bus.IntakeCIPendingSubjects + ".github.>"

func intakeProcessorBuckets() []string {
	return []string{bus.IntakeHeldBucket, bus.CIStateBucket, bus.IntakeStateBucket, bus.WebhookRedeliveryBucket}
}

func intakeSeedConnection(t *testing.T, uri, seed string, opts ...nats.Option) (*nats.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 32)
	opts = append([]nats.Option{nats.Name(t.Name()), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })}, opts...)
	conn, err := testnats.ConnectSeed(t, uri, seed, opts...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// intakeStartReads makes each program's start check: STREAM.INFO of each store it uses and
// CONSUMER.INFO of each durable it needs present.
func intakeStartReads(t *testing.T, js nats.JetStreamContext, processor bool) {
	t.Helper()
	streams := []string{bus.IntakeDeliveriesStream, "OBJ_" + bus.IntakeBodiesBucket}
	durables := map[string][]string{bus.IntakeDeliveriesStream: {bus.IntakeGitHubDurable, bus.IntakeSlackDurable}}
	if processor {
		streams = append(streams, bus.Stream, bus.IntakeCIPendingStream, "OBJ_"+bus.IntakeCIPendingBodiesBucket)
		for _, bucket := range intakeProcessorBuckets() {
			streams = append(streams, "KV_"+bucket)
		}
		durables[bus.IntakeCIPendingStream] = []string{bus.IntakeCIPendingDurable}
	}
	for _, stream := range streams {
		_, err := js.StreamInfo(stream, nats.Context(testwait.Context(t)))
		require.NoError(t, err, "start reads %s", stream)
	}
	for stream, names := range durables {
		for _, durable := range names {
			_, err := js.ConsumerInfo(stream, durable, nats.Context(testwait.Context(t)))
			require.NoError(t, err, "start reads %s", durable)
		}
	}
}

// intakeConsume takes the one stored message of durable on stream through the durable, as the
// processor pulls it, and acknowledges it, and answers it.
func intakeConsume(t *testing.T, js nats.JetStreamContext, stream, durable, filter string) *nats.Msg {
	t.Helper()
	consumer, err := js.PullSubscribe(filter, durable, nats.Bind(stream, durable))
	require.NoError(t, err)
	messages, err := consumer.Fetch(1, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.NoError(t, messages[0].InProgress())
	require.NoError(t, messages[0].AckSync(nats.Context(testwait.Context(t))))
	require.NoError(t, consumer.Unsubscribe())
	return messages[0]
}

// intakeObjectMeta is the meta subject of name in bucket, as nats.go's object store names it.
func intakeObjectMeta(bucket, name string) string {
	return "$O." + bucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
}

// intakeDeleteObject deletes name from bucket as both programs delete an object: two purges and
// no write, first the chunks its meta record names, then its meta subject below the sequence after
// the meta record it read, and it reads the meta subject empty after.
func intakeDeleteObject(t *testing.T, js nats.JetStreamContext, admin nats.JetStreamContext, bucket, name string) {
	t.Helper()
	store, err := js.ObjectStore(bucket)
	require.NoError(t, err)
	info, err := store.GetInfo(name)
	require.NoError(t, err)
	stream := "OBJ_" + bucket
	meta, err := js.GetLastMsg(stream, intakeObjectMeta(bucket, name), nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.NoError(t, js.PurgeStream(stream, &nats.StreamPurgeRequest{Subject: "$O." + bucket + ".C." + info.NUID}, nats.Context(testwait.Context(t))))
	require.NoError(t, js.PurgeStream(stream, &nats.StreamPurgeRequest{Subject: meta.Subject, Sequence: meta.Sequence + 1}, nats.Context(testwait.Context(t))))
	_, err = admin.GetLastMsg(stream, meta.Subject)
	require.ErrorIs(t, err, nats.ErrMsgNotFound, "the delete of %s wrote nothing under its meta subject", name)
}

// intakeFence sends the reclaim's conditional publish on subject with no body, expecting last
// sequence last on guarded, as the processor sends each fence, and answers the stream's answer.
func intakeFence(t *testing.T, conn *nats.Conn, subject, guarded string, last uint64) error {
	t.Helper()
	streams, err := jetstream.New(conn)
	require.NoError(t, err)
	_, err = streams.PublishMsg(testwait.Context(t), &nats.Msg{Subject: subject, Data: []byte("a fence")}, jetstream.WithExpectLastSequenceForSubject(last, guarded))
	return err
}

// requireWrongLastSequence fails the test unless err is the stream's refusal of a fence whose
// guarded subject holds a message at another sequence than the one it expected.
func requireWrongLastSequence(t *testing.T, err error, what string) {
	t.Helper()
	var refused *jetstream.APIError
	require.ErrorAs(t, err, &refused, what)
	require.Equal(t, jetstream.JSErrCodeStreamWrongLastSequence, refused.ErrorCode, what)
}

// Each program's calls succeed on a NATS server whose users carry the rendered grants, the
// processor's on its first connection and again on a fresh connection after it restarts, the
// stores kept: the start check of each; the receiver's delivery publish and its body put and
// delete; the processor's list, read and two-purge delete of a nonempty body, its message get of a
// stored delivery by subject, both durables consumed, the delivery fence and the held fence each
// acknowledged where its guarded subject holds what it expects and refused where it does not, the
// pending copy published, read by subject and consumed through its durable with the pending fence
// beside it, a pending body put, listed, read and deleted, the four buckets read through stream
// message gets, the held records listed and read from the leader, a watch of each of the two
// watched buckets, on each of those a marked Create over a delete marker, whose write over the
// marker names the revision its read after the refusal answered, and a stale marked DeleteExact
// that returns its conflict and keeps the newer request, the CI revisions and the GitHub and Slack
// envelopes published, and a coverage ask from Dispatch answered on Dispatch's reply family. No
// call of the processor is refused, its subject discovery included.
func TestEachIntakeGrantAllowsEachCallItsProgramMakes(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.intake.deliveries.>",
			"$JS.API.STREAM.INFO.ENVOY_INTAKE_DELIVERIES",
			"$JS.API.CONSUMER.INFO.ENVOY_INTAKE_DELIVERIES.envoy-intake-github",
			"$JS.API.CONSUMER.INFO.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack",
			"$JS.API.STREAM.INFO.OBJ_envoy_intake_bodies",
			"$JS.API.STREAM.MSG.GET.OBJ_envoy_intake_bodies",
			"$JS.API.STREAM.PURGE.OBJ_envoy_intake_bodies",
			"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>",
		},
		Subscribe: []string{"_INBOX_envoy._intake_receiver.>"},
	}, natsgrant.IntakeReceiver(), "receiver must hold exactly its runtime calls")
	server, admin, seeds := intakeTestServer(t)
	receiver, receiverErrs := intakeSeedConnection(t, server.URL(), seeds.receiver, nats.CustomInboxPrefix(bus.IntakeReceiverInbox))
	receiverJS, err := receiver.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	intakeStartReads(t, receiverJS, false)
	bodies, err := receiverJS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	payload := bytes.Repeat([]byte("a nonempty body\n"), 50_000)
	bodyStore, err := bodycontract.Open(receiverJS, bus.IntakeBodiesBucket)
	require.NoError(t, err)
	identity, err := delivery.NewIdentity(delivery.GitHub, "receiver-deletes", strings.Repeat("a", 64))
	require.NoError(t, err)
	bodyName := delivery.ObjectName(identity, "attempt")
	require.NoError(t, bodyStore.Put(testwait.Context(t), bodyName, payload))
	require.NoError(t, bodyStore.Delete(testwait.Context(t), bodyName))
	dispatch, dispatchErrs := intakeSeedConnection(t, server.URL(), seeds.dispatch)

	for pass := range 2 {
		t.Run(fmt.Sprintf("processor start %d", pass+1), func(t *testing.T) {
			// The second connection is a fresh processor on the same server and persisted stores.
			logs := &logtest.Buffer{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			processor, err := bus.Connect([]string{server.URL()}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seeds.processor)), bus.WithInboxPrefix(bus.IntakeProcessorInbox), bus.WithStreamMessageReads(), bus.WithLogger(logger))
			require.NoError(t, err)
			defer processor.Close()
			js, err := processor.Conn.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			intakeStartReads(t, js, true)
			name := fmt.Sprintf("github.sender.digest.attempt-%d", pass)
			_, err = bodies.PutBytes(name, payload)
			require.NoError(t, err)
			readBodies, err := js.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			listed, err := readBodies.List()
			require.NoError(t, err)
			require.Len(t, listed, 1)
			require.Equal(t, name, listed[0].Name)
			body, err := readBodies.Get(name, nats.Context(testwait.Context(t)))
			require.NoError(t, err)
			got, err := io.ReadAll(body)
			require.NoError(t, err)
			require.NoError(t, body.Close())
			require.Equal(t, payload, got)

			for _, route := range []delivery.Route{delivery.GitHub, delivery.Slack} {
				identity, err := delivery.NewIdentity(route, "example-sender", strings.Repeat("a", 64))
				require.NoError(t, err)
				subject := delivery.Subject(identity, fmt.Sprintf("attempt-%d", pass))
				_, err = receiverJS.Publish(subject, []byte(name), nats.Context(testwait.Context(t)))
				require.NoError(t, err)
				requireWrongLastSequence(t, intakeFence(t, processor.Conn, bus.IntakeDeliveryFenceSubject, subject, 0),
					"the delivery fence over an attempt the stream stores")
				require.NoError(t, intakeFence(t, processor.Conn, bus.IntakeDeliveryFenceSubject, delivery.Subject(identity, fmt.Sprintf("unstored-%d", pass)), 0),
					"the delivery fence over an attempt the stream does not store")
				stored, err := js.GetLastMsg(bus.IntakeDeliveriesStream, subject, nats.Context(testwait.Context(t)))
				require.NoError(t, err)
				require.Equal(t, []byte(name), stored.Data)
				taken := intakeConsume(t, js, bus.IntakeDeliveriesStream, delivery.Durable(route), delivery.Filter(route))
				require.Equal(t, subject, taken.Subject)
			}
			intakeDeleteObject(t, js, admin, bus.IntakeBodiesBucket, name)

			copySubject := bus.IntakeCIPendingSubjects + ".github." + bus.SenderToken("example-sender") + fmt.Sprintf(".attempt-%d.copy-%d", pass, pass)
			copied := &nats.Msg{Subject: copySubject, Header: nats.Header{"X-GitHub-Event": {"workflow_job"}}, Data: []byte("a pending copy")}
			_, err = js.PublishMsg(copied, nats.ExpectStream(bus.IntakeCIPendingStream), nats.Context(testwait.Context(t)))
			require.NoError(t, err)
			requireWrongLastSequence(t, intakeFence(t, processor.Conn, bus.IntakeCIPendingFenceSubject, copySubject, 0),
				"the pending fence over a copy the stream stores")
			require.NoError(t, intakeFence(t, processor.Conn, bus.IntakeCIPendingFenceSubject, copySubject+"-unstored", 0),
				"the pending fence over a copy the stream does not store")
			pendingCopy, err := js.GetLastMsg(bus.IntakeCIPendingStream, copySubject, nats.Context(testwait.Context(t)))
			require.NoError(t, err)
			require.Equal(t, copied.Data, pendingCopy.Data)
			require.Equal(t, "workflow_job", pendingCopy.Header.Get("X-GitHub-Event"))
			taken := intakeConsume(t, js, bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, intakePendingFilter)
			require.Equal(t, copySubject, taken.Subject)
			pending, err := js.ObjectStore(bus.IntakeCIPendingBodiesBucket)
			require.NoError(t, err)
			pendingName := name + fmt.Sprintf(".copy-%d", pass)
			_, err = pending.PutBytes(pendingName, payload)
			require.NoError(t, err)
			listed, err = pending.List()
			require.NoError(t, err)
			require.Len(t, listed, 1)
			require.Equal(t, pendingName, listed[0].Name)
			pendingBody, err := pending.GetBytes(pendingName, nats.Context(testwait.Context(t)))
			require.NoError(t, err)
			require.Equal(t, payload, pendingBody)
			intakeDeleteObject(t, js, admin, bus.IntakeCIPendingBodiesBucket, pendingName)

			for _, bucket := range intakeProcessorBuckets() {
				kv, err := bus.OpenKeyValue(testwait.Context(t), processor.Conn, js, bucket)
				require.NoError(t, err)
				if pass > 0 {
					entry, err := kv.Get("kept")
					require.NoError(t, err)
					require.Equal(t, "value", string(entry.Value()), "a restart still reads %s", bucket)
				}
				_, err = kv.Put("kept", []byte("value"))
				require.NoError(t, err)
				entry, err := kv.Get("kept")
				require.NoError(t, err)
				require.Equal(t, "value", string(entry.Value()))
				_, err = kv.Put("deleted", []byte("before"))
				require.NoError(t, err)
				require.NoError(t, kv.Delete("deleted"))
				_, err = kv.Create("deleted", []byte("after"))
				require.NoError(t, err, "an unmarked Create over a delete marker reads %s through MSG.GET", bucket)
				if bucket == bus.IntakeHeldBucket {
					heldKey := string(delivery.GitHub) + "." + bus.SenderToken("example-sender")
					held, err := kv.Put(heldKey, []byte("a held delivery"))
					require.NoError(t, err)
					fence := "$KV." + bucket + "." + bus.IntakeHeldFenceKey
					guarded := "$KV." + bucket + "." + heldKey
					require.NoError(t, intakeFence(t, processor.Conn, fence, guarded, held), "the held fence at the revision the pass read")
					requireWrongLastSequence(t, intakeFence(t, processor.Conn, fence, guarded, 0), "the held fence over a held record the pass did not read")
					keys, err := kv.StoredKeys(testwait.Context(t), ">", 0)
					require.NoError(t, err)
					require.ElementsMatch(t, []string{"kept", "deleted", heldKey, bus.IntakeHeldFenceKey}, keys)
					for _, key := range keys {
						_, err := kv.GetFromLeader(testwait.Context(t), key)
						require.NoError(t, err)
					}
				}
				if bucket == bus.CIStateBucket || bucket == bus.WebhookRedeliveryBucket {
					watch, err := kv.WatchKeys(testwait.Context(t), ">")
					require.NoError(t, err)
					for {
						entry := testwait.Receive(t, "the watch's initial scan", watch.Updates())
						if entry == nil {
							break
						}
					}
					_, err = kv.Put("watched", []byte("a live update"))
					require.NoError(t, err)
					update := testwait.Receive(t, "the watch's live update", watch.Updates())
					require.Equal(t, "watched", update.Key())
					require.Equal(t, "a live update", string(update.Value()))
					require.NoError(t, watch.Stop())

					marked := kv.MarkedBy(bus.IntakeProcessorMark)
					_, err = marked.Put("marked", []byte("before"))
					require.NoError(t, err)
					require.NoError(t, marked.Delete("marked"))
					marker, err := admin.GetLastMsg("KV_"+bucket, "$KV."+bucket+".marked")
					require.NoError(t, err)
					require.Equal(t, "DEL", marker.Header.Get("KV-Operation"))
					created, err := marked.Create("marked", []byte("after"))
					require.NoError(t, err, "a marked Create over a delete marker on %s", bucket)
					written, err := admin.GetMsg("KV_"+bucket, created)
					require.NoError(t, err)
					require.Equal(t, bus.IntakeProcessorMark.String(), written.Header.Get(bus.WriterHeader), "the marked Create's write on %s", bucket)
					require.Equal(t, strconv.FormatUint(marker.Sequence, 10), written.Header.Get(nats.ExpectedLastSubjSeqHdr),
						"the marked Create on %s wrote over the marker at the revision its read after the refusal answered", bucket)

					answered, err := marked.Put("request", []byte("answered"))
					require.NoError(t, err)
					newer, err := marked.Put("request", []byte("newer"))
					require.NoError(t, err)
					err = marked.DeleteExact("request", answered)
					require.True(t, bus.IsCASConflict(err), "a stale DeleteExact on %s = %v, want its conflict", bucket, err)
					require.ErrorIs(t, err, nats.ErrKeyRevisionMismatch)
					kept, err := kv.GetFromLeader(testwait.Context(t), "request")
					require.NoError(t, err)
					require.Equal(t, newer, kept.Revision(), "a stale DeleteExact on %s took the newer request", bucket)
					require.Equal(t, "newer", string(kept.Value()))
				}
			}
			reader := testnats.Connect(t, server.AdminURL)
			for _, subject := range []string{bus.CIRevisionSubjectPrefix + "example.repo.head", contracts.GithubSubject("example", "repo", "pull_request"), contracts.SlackSubject("example", "channel", "message")} {
				sub, err := reader.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, reader.Flush())
				want := []byte("a revision")
				if strings.HasPrefix(subject, bus.CIRevisionSubjectPrefix) {
					_, err = js.Publish(subject, want, nats.Context(testwait.Context(t)))
					require.NoError(t, err)
				} else {
					envelope := contracts.Envelope{
						EventID: fmt.Sprintf("event-%d-%s", pass, subject), Source: "github",
						SourceEventID: "example-delivery", Topic: subject,
						DedupeKey: fmt.Sprintf("delivery-%d-%s", pass, subject),
						IssuedAt:  contracts.NowMillis(), PayloadSummary: "an envelope", TraceID: "example-trace",
					}
					want, err = json.Marshal(envelope)
					require.NoError(t, err)
					called := false
					err = processor.PublishEachWithin(testwait.Context(t), envelope, func(topic string, duplicate, resent bool) {
						require.Equal(t, subject, topic)
						require.False(t, duplicate)
						require.False(t, resent)
						called = true
					})
					require.NoError(t, err)
					require.True(t, called, "the processor's actual envelope path acknowledged its publish")
				}
				msg, err := sub.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				require.Equal(t, want, msg.Data)
			}

			replies, err := dispatch.SubscribeSync(bus.IntakeCoverageReplyPrefix(intakeDispatchMachine) + ".>")
			require.NoError(t, err)
			require.NoError(t, dispatch.Flush())
			asks, err := processor.Conn.SubscribeSync(bus.IntakeCoverageAskSubject)
			require.NoError(t, err)
			require.NoError(t, processor.Conn.Flush())
			reply := bus.IntakeCoverageReplyPrefix(intakeDispatchMachine) + fmt.Sprintf(".nonce-%d", pass)
			require.NoError(t, dispatch.PublishRequest(bus.IntakeCoverageAskSubject, reply, []byte("an ask")))
			ask, err := asks.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			require.Equal(t, reply, ask.Reply)
			require.NoError(t, ask.Respond([]byte("an answer")))
			answer, err := replies.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			require.Equal(t, reply, answer.Subject)
			require.Equal(t, []byte("an answer"), answer.Data)
			require.NoError(t, asks.Unsubscribe())
			require.NoError(t, replies.Unsubscribe())

			require.NoError(t, processor.Conn.FlushWithContext(testwait.Context(t)))
			processor.Close()
			require.NotContains(t, logs.String(), "permissions violation", "every processor request, including subject discovery during construction, must be allowed")
		})
	}
	for name, conn := range map[string]*nats.Conn{"receiver": receiver, "dispatch": dispatch} {
		require.NoError(t, conn.FlushWithContext(testwait.Context(t)), name)
	}
	for name, errs := range map[string]<-chan error{"receiver": receiverErrs, "dispatch": dispatchErrs} {
		select {
		case err := <-errs:
			t.Fatalf("the %s's call was refused: %v", name, err)
		default:
		}
	}
	for stream, durables := range map[string]int{bus.IntakeDeliveriesStream: 2, bus.IntakeCIPendingStream: 1} {
		info, err := admin.StreamInfo(stream)
		require.NoError(t, err)
		require.EqualValues(t, durables, info.State.Consumers, "only the provisioned durables of %s remain", stream)
	}
}

func intakePublishRefused(t *testing.T, conn *nats.Conn, errs <-chan error, subject string, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, conn.Publish(subject, body))
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	for {
		err := testwait.Receive(t, "a publish violation for "+subject, errs)
		if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
			return
		}
	}
}

// Neither intake grant may create or update any stream or bucket, so neither can copy a stream it
// reads into one by a source, a mirror or a republish, and neither may create a consumer on either
// interest stream: its allow list holds none of those calls, and on a real server each is refused,
// as is a direct get of each bucket the processor reads.
func TestNeitherIntakeGrantCreatesOrChangesAStream(t *testing.T) {
	t.Parallel()
	server, admin, seeds := intakeTestServer(t)
	interest := map[string]string{bus.IntakeDeliveriesStream: delivery.Filter(delivery.GitHub), bus.IntakeCIPendingStream: intakePendingFilter}
	for _, row := range []struct {
		name, seed, inbox string
		grant             natsgrant.Permissions
	}{
		{"receiver", seeds.receiver, bus.IntakeReceiverInbox, natsgrant.IntakeReceiver()},
		{"processor", seeds.processor, bus.IntakeProcessorInbox, natsgrant.IntakeProcessor()},
	} {
		t.Run(row.name, func(t *testing.T) {
			forbidden := []string{"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>"}
			for stream := range interest {
				forbidden = append(forbidden, "$JS.API.CONSUMER.CREATE."+stream, "$JS.API.CONSUMER.CREATE."+stream+".>", "$JS.API.CONSUMER.DURABLE.CREATE."+stream+".>")
			}
			for _, call := range forbidden {
				for _, allow := range row.grant.Publish {
					require.False(t, natsserver.SubjectsCollide(allow, call), "%s allows %s", call, allow)
				}
			}
			conn, errs := intakeSeedConnection(t, server.URL(), row.seed, nats.CustomInboxPrefix(row.inbox))
			for _, operation := range []string{"CREATE", "UPDATE"} {
				for _, copyKind := range []string{"source", "mirror", "republish"} {
					name := "COPY_" + row.name + "_" + copyKind
					if operation == "UPDATE" {
						_, err := admin.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"example.copy." + row.name + "." + copyKind}})
						require.NoError(t, err)
					}
					cfg := nats.StreamConfig{Name: name}
					switch copyKind {
					case "source":
						cfg.Sources = []*nats.StreamSource{{Name: bus.IntakeDeliveriesStream}}
					case "mirror":
						cfg.Mirror = &nats.StreamSource{Name: bus.IntakeDeliveriesStream}
					case "republish":
						cfg.Subjects = []string{"example.copy." + row.name + "." + copyKind}
						cfg.RePublish = &nats.RePublish{Source: ">", Destination: bus.IntakeDeliverySubjects + ".github.copied.attempt"}
					}
					intakePublishRefused(t, conn, errs, "$JS.API.STREAM."+operation+"."+name, cfg)
					info, err := admin.StreamInfo(name)
					if operation == "CREATE" {
						require.ErrorIs(t, err, nats.ErrStreamNotFound)
					} else {
						require.NoError(t, err)
						require.Empty(t, info.Config.Sources)
						require.Nil(t, info.Config.Mirror)
						require.Nil(t, info.Config.RePublish)
					}
				}
			}
			for stream, filter := range interest {
				for _, suffix := range []string{"CONSUMER.CREATE." + stream, "CONSUMER.CREATE." + stream + ".stolen", "CONSUMER.CREATE." + stream + ".stolen." + filter, "CONSUMER.DURABLE.CREATE." + stream + ".stolen"} {
					intakePublishRefused(t, conn, errs, "$JS.API."+suffix, map[string]any{"stream_name": stream, "config": nats.ConsumerConfig{DeliverSubject: conn.NewInbox(), FilterSubject: filter}})
				}
			}
			for _, bucket := range intakeProcessorBuckets() {
				intakePublishRefused(t, conn, errs, "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+".kept", nil)
			}
			intakePublishRefused(t, conn, errs, "$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.kept", nil)
			for stream, durables := range map[string]int{bus.IntakeDeliveriesStream: 2, bus.IntakeCIPendingStream: 1} {
				info, err := admin.StreamInfo(stream)
				require.NoError(t, err)
				require.EqualValues(t, durables, info.State.Consumers, "only the provisioned durables of %s remain", stream)
			}
		})
	}
}
