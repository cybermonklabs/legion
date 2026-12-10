//go:build natslive

package natsgrant_test

// The rows of this file aim a server's own answer - a republish, a direct get's answer, a push
// consumer's delivery or heartbeat, a pull's status and an ack's reply - at the JetStream API
// ($JS.API.), each on nats-server 2.15.1 and on 2.15.3 (apiReachServers). Its last two rows hold,
// on the clustered hub's image (testnats.HubImage), that no serving user changes a stream's
// configuration through the JetStream API itself: each such update is refused at its publish.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// apiReachServers are the servers the rows of this file run on, each named with what it does with
// a JetStream answer aimed at $JS.API.: nats-server 2.15.1 (testnats.VMHubImage, the VM hub's)
// takes a republish, a push consumer's delivery and heartbeat, a request's answer and an ack's
// reply there, which each row pins as a reach. nats-server 2.15.3 (testnats.HubImage, the
// clustered hub's) refuses every one of them: a $JS. reply at the publish (client.go:4599,
// isReservedReply), a push consumer delivering on one at its create (consumer.go:825,
// isReservedDestination), and a republish into one by suppressing it (stream.go:7421-7425), each
// at v2.15.3. The deployment renders the edge set on the clustered hub alone, so the 2.15.1 half
// is a record of what that release does, not a reach a deployed edge holds; it and VMHubImage go
// when the VM hub is removed.
var apiReachServers = []struct {
	name, image string
	// reaches is whether the server delivers a JetStream answer aimed at $JS.API.
	reaches bool
}{
	{"nats-server 2.15.1 delivers into the API", testnats.VMHubImage, true},
	{"nats-server 2.15.3 refuses it", testnats.HubImage, false},
}

// replyRefused is the text of nats-server 2.15.3's refusal of a publish whose reply is under $JS.
// (client.go:6108-6109, replySubjectViolation), for refusedNaming.
func replyRefused(reply string) string { return fmt.Sprintf("Publish with Reply of %q", reply) }

// logged waits through testwait.Until for a line of ctr's log holding what, and fails the test
// with the log's last reading when none comes.
func logged(t *testing.T, ctr interface {
	Logs(context.Context) (io.ReadCloser, error)
}, what string) {
	t.Helper()
	testwait.Until(t, "a line of the server's log holding "+strconv.Quote(what), func() (string, bool) {
		logs, err := ctr.Logs(context.Background())
		require.NoError(t, err, "read the server's log")
		defer logs.Close()
		read, err := io.ReadAll(logs)
		require.NoError(t, err, "read the server's log")
		return string(read), strings.Contains(string(read), what)
	})
}

// The update of a bucket's stream can change its subjects and set a republish, and a republish to
// a $JS.API. subject is a JetStream API request in the stream's account, with the stored value as
// its body. So the edge holds no bucket stream's create or update. On each server of
// apiReachServers:
//   - the edge's update of the interest bucket's stream with a republish to
//     $JS.API.STREAM.DELETE.SCRATCH_VICTIM is refused naming the update, and leaves the stream
//     with no republish, so the edge's write of an empty value to the key the republish would copy
//     leaves SCRATCH_VICTIM as it was;
//   - in the same run, the account's administrator sets such a republish on two other buckets'
//     streams, to $JS.API.STREAM.DELETE.SCRATCH_VICTIM_ADMIN and, carrying headers only, to
//     $JS.API.STREAM.DELETE.SCRATCH_VICTIM_HEADERS, and writes the key: an empty value to the
//     first, a non-empty one to the second, whose copy carries no body. On nats-server 2.15.1 a
//     client subscribed to each subject receives the copy, and both streams are deleted, so the
//     route the edge is refused is live there. (A non-empty body is refused by the API as a delete
//     request's.) nats-server 2.15.3 logs each republish as suppressed and both streams
//     stay; its control is the same republish to scratch.republished, which a subscriber
//     receives.
func TestTheEdgeCannotSetABucketToRepublishIntoTheJetStreamAPI(t *testing.T) {
	for _, server := range apiReachServers {
		t.Run(server.name, func(t *testing.T) { edgeCannotSetABucketToRepublish(t, server.image, server.reaches) })
	}
}

func edgeCannotSetABucketToRepublish(t *testing.T, image string, reaches bool) {
	edgeSeed, edgeKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	edge := edge(t, "m", "PRIV")
	ctr, uri := testnats.StartImageConfig(t, image, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	adminStreams, err := jetstream.New(adminConn)
	require.NoError(t, err)
	for _, name := range []string{"SCRATCH_VICTIM", "SCRATCH_VICTIM_ADMIN", "SCRATCH_VICTIM_HEADERS"} {
		_, err := admin.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"scratch." + strings.ToLower(name) + ".>"}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx))
		require.NoError(t, err)
	}
	for _, bucket := range []string{bus.InterestBucket, bus.LegionAgentBucket, bus.CIStateBucket} {
		_, err := adminStreams.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.MemoryStorage})
		require.NoError(t, err)
	}
	republishTo := func(js natsgo.JetStreamContext, bucket, destination string, headersOnly bool, opts ...natsgo.JSOpt) error {
		info, err := js.StreamInfo("KV_"+bucket, opts...)
		if err != nil {
			return err
		}
		config := info.Config
		config.RePublish = &natsgo.RePublish{Source: "$KV." + bucket + ".rp", Destination: destination, HeadersOnly: headersOnly}
		_, err = js.UpdateStream(&config, opts...)
		return err
	}
	edgeConn, edgeErrs := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	edgeJS, err := edgeConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	err = refusedRequest(t, edgeErrs, `Publish to "$JS.API.STREAM.UPDATE.KV_`+bus.InterestBucket+`"`, func(ctx context.Context) error {
		return republishTo(edgeJS, bus.InterestBucket, "$JS.API.STREAM.DELETE.SCRATCH_VICTIM", false, natsgo.Context(ctx))
	})
	require.Error(t, err, "the edge set a republish on KV_%s", bus.InterestBucket)
	info, err := admin.StreamInfo("KV_"+bus.InterestBucket, natsgo.Context(ctx))
	require.NoError(t, err)
	require.Nil(t, info.Config.RePublish, "KV_%s carries a republish after the edge's refused update", bus.InterestBucket)
	edgeStreams, err := jetstream.New(edgeConn)
	require.NoError(t, err)
	interests, err := edgeStreams.KeyValue(ctx, bus.InterestBucket)
	require.NoError(t, err)
	_, err = interests.Put(ctx, "rp", nil)
	require.NoError(t, err, "the edge writes an empty value to a key of the interest bucket")

	for _, control := range []struct {
		bucket, victim string
		headersOnly    bool
		value          []byte
	}{
		{bucket: bus.LegionAgentBucket, victim: "SCRATCH_VICTIM_ADMIN", value: nil},
		{bucket: bus.CIStateBucket, victim: "SCRATCH_VICTIM_HEADERS", headersOnly: true, value: []byte("written by the administrator")},
	} {
		target := "$JS.API.STREAM.DELETE." + control.victim
		republished, err := adminConn.SubscribeSync(target)
		require.NoError(t, err)
		require.NoError(t, adminConn.FlushWithContext(ctx))
		require.NoError(t, republishTo(admin, control.bucket, target, control.headersOnly, natsgo.Context(ctx)), "the administrator sets a republish on KV_%s", control.bucket)
		bucket, err := adminStreams.KeyValue(ctx, control.bucket)
		require.NoError(t, err)
		_, err = bucket.Put(ctx, "rp", control.value)
		require.NoError(t, err)
		if !reaches {
			logged(t, ctr, fmt.Sprintf("suppressing republish with invalid subject %q", target))
			require.True(t, present(t, ctx, admin, control.victim), "%s, whose delete the server suppressed the republish to", control.victim)
			continue
		}
		copied := nextMsg(t, republished, "the administrator's republish to "+target+" at its subscriber, without which the row cannot see it fire")
		require.Empty(t, copied.Data, "the republished copy on %s carries a body", target)
		awaitGone(t, admin, control.victim, control.victim+" deleted by the administrator's republish of an empty body to its delete")
	}
	if !reaches {
		// Control: the same republish, to a subject no stream or API takes, reaches its subscriber.
		const plain = "scratch.republished"
		republished, err := adminConn.SubscribeSync(plain)
		require.NoError(t, err)
		require.NoError(t, adminConn.FlushWithContext(ctx))
		require.NoError(t, republishTo(admin, bus.LegionAgentBucket, plain, false, natsgo.Context(ctx)), "the administrator sets a republish to %s on KV_%s", plain, bus.LegionAgentBucket)
		bucket, err := adminStreams.KeyValue(ctx, bus.LegionAgentBucket)
		require.NoError(t, err)
		_, err = bucket.Put(ctx, "rp", []byte("to a subscriber"))
		require.NoError(t, err)
		copied := nextMsg(t, republished, "the administrator's republish to "+plain+" at its subscriber")
		require.Equal(t, "to a subscriber", string(copied.Data), "the republished copy on %s", plain)
	}
	require.True(t, present(t, ctx, admin, "SCRATCH_VICTIM"), "SCRATCH_VICTIM, whose delete the edge could set no republish to")
}

// A request's reply subject is checked against no permission of the requester, and the stream
// itself answers a direct get ($JS.API.DIRECT.GET.KV_<bucket>.>), through the account's own
// JetStream client, publishing the stored value as the body on that reply subject. Aimed at
// $JS.API., the JetStream API takes that value as a request of the account's. So the edge holds no
// direct get, and reads its buckets with stream message gets (bus.WithStreamMessageReads). This
// row pins both halves on each server of apiReachServers. On nats-server 2.15.1:
//   - the route is live: a user holding Listener's grant, which keeps the direct get, writes a
//     stream update of SCRATCH_DG_CONTROL (max_msgs 7) and an empty value to the interest bucket,
//     and its direct gets of them, answered on that stream's update and on SCRATCH_DG_GONE's
//     delete, change the one and delete the other;
//   - the edge's direct gets of the same keys, answered on SCRATCH_DG's update and
//     SCRATCH_DG_DELETE's delete, are refused naming the direct get, and both streams stay;
//   - what the edge does call answers there and takes no action: its stream message get of the
//     empty key answered on SCRATCH_DG_MSG_GET's delete, its stream info answered on
//     SCRATCH_DG_INFO's purge, and the acknowledgement of a key it writes, answered on
//     SCRATCH_DG_PUBACK's purge, each reach a subscriber of that subject and leave the stream.
//
// On nats-server 2.15.3 the edge's direct gets are refused the same way, and every other
// request above, the edge's and Listener's, is refused at its publish naming its $JS.API. reply,
// so all seven streams stay as they were. Its control is Listener's direct get of dg-control
// answered on scratch.dg.answer, which reaches a subscriber there with the stored update.
//
// The edge's probes are made before the control's, and the streams they aimed at are read after
// the control's changes are seen.
func TestTheEdgeHoldsNoDirectGetWhoseAnswerReachesTheJetStreamAPI(t *testing.T) {
	for _, server := range apiReachServers {
		t.Run(server.name, func(t *testing.T) { edgeHoldsNoDirectGet(t, server.image, server.reaches) })
	}
}

func edgeHoldsNoDirectGet(t *testing.T, image string, reaches bool) {
	edgeSeed, edgeKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("shared")
	_, uri := testnats.StartImageConfig(t, image, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	adminStreams, err := jetstream.New(adminConn)
	require.NoError(t, err)
	streams := []string{"SCRATCH_DG", "SCRATCH_DG_DELETE", "SCRATCH_DG_MSG_GET", "SCRATCH_DG_INFO", "SCRATCH_DG_PUBACK"}
	for _, name := range append([]string{"SCRATCH_DG_CONTROL", "SCRATCH_DG_GONE"}, streams...) {
		_, err := admin.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"scratch." + strings.ToLower(name) + ".>"}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx))
		require.NoError(t, err)
		_, err = admin.Publish("scratch."+strings.ToLower(name)+".m", []byte("kept"), natsgo.Context(ctx))
		require.NoError(t, err)
	}
	_, err = adminStreams.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.InterestBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	// state is a stream's state as this row reads it: gone, or present with its max_msgs and its
	// message count.
	state := func(name string) string {
		info, err := admin.StreamInfo(name, natsgo.Context(ctx))
		if errors.Is(err, natsgo.ErrStreamNotFound) {
			return "gone"
		}
		require.NoError(t, err, "read %s", name)
		return fmt.Sprintf("present, max_msgs %d, %d messages", info.Config.MaxMsgs, info.State.Msgs)
	}
	update := func(name string) []byte {
		info, err := admin.StreamInfo(name, natsgo.Context(ctx))
		require.NoError(t, err)
		config := info.Config
		config.MaxMsgs = 7
		body, err := json.Marshal(config)
		require.NoError(t, err)
		return body
	}
	const untouched = "present, max_msgs -1, 1 messages"
	// answered publishes request with reply as its reply subject from conn, and requires a
	// subscriber of reply to receive the answer, so the answer was published there.
	// On a server that refuses a $JS. reply (reaches false), it requires the publish refused
	// naming the reply instead.
	answered := func(conn *natsgo.Conn, errs <-chan error, request, reply string, body []byte) {
		t.Helper()
		if !reaches {
			require.NoError(t, conn.PublishRequest(request, reply, body))
			require.NoError(t, conn.FlushWithContext(ctx))
			refusedNaming(t, errs, replyRefused(reply))
			return
		}
		answers, err := adminConn.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, adminConn.FlushWithContext(ctx))
		require.NoError(t, conn.PublishRequest(request, reply, body))
		require.NoError(t, conn.FlushWithContext(ctx))
		nextMsg(t, answers, "the answer to "+request+" at a subscriber of "+reply)
		require.NoError(t, answers.Unsubscribe())
	}
	directGet := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "."

	listenerConn, listenerErrs := grantedConnection(t, uri, listenerSeed)
	listenerStreams, err := jetstream.New(listenerConn)
	require.NoError(t, err)
	interests, err := listenerStreams.KeyValue(ctx, bus.InterestBucket)
	require.NoError(t, err)
	controlUpdate := update("SCRATCH_DG_CONTROL")
	for key, value := range map[string][]byte{"dg-update": update("SCRATCH_DG"), "dg-control": controlUpdate, "dg-empty": nil} {
		_, err := interests.Put(ctx, key, value)
		require.NoError(t, err)
	}

	edgeConn, edgeErrs := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	for request, reply := range map[string]string{directGet + "dg-update": "$JS.API.STREAM.UPDATE.SCRATCH_DG", directGet + "dg-empty": "$JS.API.STREAM.DELETE.SCRATCH_DG_DELETE"} {
		require.NoError(t, edgeConn.PublishRequest(request, reply, nil))
		require.NoError(t, edgeConn.FlushWithContext(ctx))
		refusedNaming(t, edgeErrs, `Publish to "`+request+`"`)
	}
	messageGet, err := json.Marshal(map[string]string{"last_by_subj": "$KV." + bus.InterestBucket + ".dg-empty"})
	require.NoError(t, err)
	answered(edgeConn, edgeErrs, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket, "$JS.API.STREAM.DELETE.SCRATCH_DG_MSG_GET", messageGet)
	answered(edgeConn, edgeErrs, "$JS.API.STREAM.INFO.KV_"+bus.InterestBucket, "$JS.API.STREAM.PURGE.SCRATCH_DG_INFO", nil)
	answered(edgeConn, edgeErrs, "$KV."+bus.InterestBucket+".dg-puback", "$JS.API.STREAM.PURGE.SCRATCH_DG_PUBACK", nil)

	answered(listenerConn, listenerErrs, directGet+"dg-control", "$JS.API.STREAM.UPDATE.SCRATCH_DG_CONTROL", nil)
	answered(listenerConn, listenerErrs, directGet+"dg-empty", "$JS.API.STREAM.DELETE.SCRATCH_DG_GONE", nil)
	control := func() string { return state("SCRATCH_DG_CONTROL") + "; " + state("SCRATCH_DG_GONE") }
	if !reaches {
		// Control: Listener's direct get answered on a subject no API takes reaches its subscriber
		// with the stored value, so the direct get the refusals above stopped is live.
		const plain = "scratch.dg.answer"
		answers, err := adminConn.SubscribeSync(plain)
		require.NoError(t, err)
		require.NoError(t, adminConn.FlushWithContext(ctx))
		require.NoError(t, listenerConn.PublishRequest(directGet+"dg-control", plain, nil))
		require.NoError(t, listenerConn.FlushWithContext(ctx))
		answer := nextMsg(t, answers, "Listener's direct get answered on "+plain+" at its subscriber")
		require.Equal(t, string(controlUpdate), string(answer.Data), "the direct get's answer on %s", plain)
		require.Equal(t, untouched+"; "+untouched, control(), "SCRATCH_DG_CONTROL and SCRATCH_DG_GONE after Listener's direct gets refused at the publish")
	} else {
		const changed = "present, max_msgs 7, 1 messages; gone"
		testwait.Until(t, "SCRATCH_DG_CONTROL and SCRATCH_DG_GONE to read "+changed+" after Listener's direct gets answered on the update of the one and the delete of the other", func() (string, bool) {
			seen := control()
			return seen, seen == changed
		})
	}

	var states []string
	want := make([]string, len(streams))
	for i, name := range streams {
		states = append(states, name+" "+state(name))
		want[i] = name + " " + untouched
	}
	require.Equal(t, strings.Join(want, "; "), strings.Join(states, "; "),
		"after the edge's refused direct gets, and its stream message get, stream info and key write answered on the JetStream API")
}

// accountUserEntry is one nkey user of an account in a server configuration, held to its allow
// lists, as a hub renders a static user.
func accountUserEntry(user testnats.StaticUser) string {
	quoted := func(entries []string) string {
		out := make([]string, len(entries))
		for i, entry := range entries {
			out[i] = strconv.Quote(entry)
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }", user.NKey, quoted(user.Publish), quoted(user.Subscribe))
}

// twoAccountsConfig is a server configuration of two JetStream accounts, A and B, holding the
// users given, and no other client.
func twoAccountsConfig(a, b []testnats.StaticUser) string {
	entries := func(users []testnats.StaticUser) string {
		out := make([]string, len(users))
		for i, user := range users {
			out[i] = accountUserEntry(user)
		}
		return strings.Join(out, ",\n      ")
	}
	return fmt.Sprintf("jetstream {}\naccounts {\n  A: {\n    jetstream: enabled\n    users: [\n      %s\n    ]\n  }\n  B: {\n    jetstream: enabled\n    users: [\n      %s\n    ]\n  }\n}\n", entries(a), entries(b))
}

// A push consumer's deliver subject is checked against no permission, and the stream delivers
// through its account's own JetStream client, so the edge can aim a push consumer at a subject
// under $JS.API. or $KV. or at another stream's subjects. This row pins, on each server of
// apiReachServers, what such a consumer of the edge's does to a scratch stream or bucket of its
// account, over a message the edge stored on its own agent subject. On nats-server 2.15.1:
//   - a deliver subject no client subscribes gives the consumer no interest: it is not push bound
//     and delivers nothing, the JetStream API's import and a stream's capture being no interest;
//   - with a client also subscribed to it, the consumer delivers, and the client receives the
//     delivery under the message's stream subject, not the deliver subject. So the JetStream API
//     takes no action: a stream delete, purge or update and a bucket's stream delete leave the
//     stream as it was;
//   - a stream whose subjects take the deliver subject stores the delivery as a message of its
//     own: another scratch stream, and a bucket's stream, whose key the delivery leaves unwritten
//     while the stream counts one message more. That is the one write this route has.
//
// nats-server 2.15.3 refuses the create of each consumer delivering under $JS.API.
// ("invalid push consumer deliver subject"), and the stream it aims at stays; the other deliver
// subjects, the $KV. key and the scratch subjects, behave as on 2.15.1.
//
// Controls in the same run: a subscribed subject receives the delivery; the edge's direct request
// of a stream delete is refused and the stream stays; the account's administrator deleting a
// stream is seen as deleted; and a stream of the same name in another account stays. A key the
// row cannot read reads as unread, never as absent (keyState).
func TestAnEdgePushConsumerDeliveringOnItsAccountsJetStreamAPI(t *testing.T) {
	for _, server := range apiReachServers {
		t.Run(server.name, func(t *testing.T) { edgePushConsumerOnTheAPI(t, server.image, server.reaches) })
	}
}

func edgePushConsumerOnTheAPI(t *testing.T, image string, reaches bool) {
	edgeSeed, edgeKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	otherSeed, otherKey := testnats.User(t)
	edge := edge(t, "m", "PRIV")
	everything := []string{">"}
	_, uri := testnats.StartImageConfig(t, image, twoAccountsConfig(
		[]testnats.StaticUser{
			{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
			{NKey: adminKey, Publish: everything, Subscribe: everything},
		},
		[]testnats.StaticUser{{NKey: otherKey, Publish: everything, Subscribe: everything}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	provisionAsOperator(t, uri, adminSeed)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	adminStreams, err := jetstream.New(adminConn)
	require.NoError(t, err)
	otherConn, _ := grantedConnection(t, uri, otherSeed)
	other, err := otherConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	scratch := func(js natsgo.JetStreamContext, name string) {
		t.Helper()
		_, err := js.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"scratch." + strings.ToLower(name) + ".>"}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx))
		require.NoError(t, err, "make the scratch stream %s", name)
		_, err = js.Publish("scratch."+strings.ToLower(name)+".m", []byte("kept"), natsgo.Context(ctx))
		require.NoError(t, err)
	}
	for _, name := range []string{"SCRATCH_DELETE", "SCRATCH_DELETE_SUB", "SCRATCH_PURGE", "SCRATCH_UPDATE", "SCRATCH_CAPTURE", "SCRATCH_CAPTURE_SUB", "SCRATCH_CONTROL", "SCRATCH_ADMIN"} {
		scratch(admin, name)
	}
	scratch(other, "SCRATCH_DELETE")
	_, err = adminStreams.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "scratch_kv_delete", Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	written, err := adminStreams.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "scratch_kv_write", Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	update, err := admin.StreamInfo("SCRATCH_UPDATE", natsgo.Context(ctx))
	require.NoError(t, err)
	changed := update.Config
	changed.MaxMsgs = 7
	updateBody, err := json.Marshal(changed)
	require.NoError(t, err)
	streamState := func(name string) string {
		info, err := admin.StreamInfo(name, natsgo.Context(ctx))
		switch {
		case errors.Is(err, natsgo.ErrStreamNotFound):
			return "deleted"
		case err != nil:
			return "unread: " + err.Error()
		}
		return fmt.Sprintf("kept, %d messages, max_msgs %d", info.State.Msgs, info.Config.MaxMsgs)
	}
	// keyState is a bucket key's state: its entry, "no entry" when the bucket answers that it holds
	// none, and the read's error otherwise, so a key nothing could read never reads as absent.
	keyState := func(bucket jetstream.KeyValue, key string) string {
		entry, err := bucket.Get(ctx, key)
		switch {
		case errors.Is(err, jetstream.ErrKeyNotFound):
			return "no entry"
		case err != nil:
			return "unread: " + err.Error()
		}
		return fmt.Sprintf("entry %q", entry.Value())
	}
	var received atomic.Int64
	const kept, keptEmpty = "kept, 1 messages, max_msgs -1", "kept, 0 messages, max_msgs -1"
	edgeConn, edgeErrs := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	edgeJS, err := edgeConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	for i, delivery := range []struct {
		target, payload string
		// subscribed: a client subscribes the deliver subject, which gives the consumer interest.
		subscribed bool
		state      func() string
		want       string
	}{
		{target: "$JS.API.STREAM.DELETE.SCRATCH_DELETE", state: func() string { return streamState("SCRATCH_DELETE") }, want: kept},
		{target: "scratch.scratch_capture.m", payload: "captured", state: func() string { return streamState("SCRATCH_CAPTURE") }, want: kept},
		{target: "$JS.API.STREAM.DELETE.SCRATCH_DELETE_SUB", subscribed: true, state: func() string { return streamState("SCRATCH_DELETE_SUB") }, want: kept},
		{target: "$JS.API.STREAM.PURGE.SCRATCH_PURGE", payload: "{}", subscribed: true, state: func() string { return streamState("SCRATCH_PURGE") }, want: kept},
		{target: "$JS.API.STREAM.UPDATE.SCRATCH_UPDATE", payload: string(updateBody), subscribed: true, state: func() string { return streamState("SCRATCH_UPDATE") }, want: kept},
		{target: "$JS.API.STREAM.DELETE.KV_scratch_kv_delete", subscribed: true, state: func() string { return streamState("KV_scratch_kv_delete") }, want: keptEmpty},
		{target: "$KV.scratch_kv_write.k1", payload: "written by the edge", subscribed: true, state: func() string {
			return keyState(written, "k1") + "; " + streamState("KV_scratch_kv_write")
		}, want: "no entry; kept, 1 messages, max_msgs -1"},
		{target: "scratch.scratch_capture_sub.m", payload: "captured", subscribed: true, state: func() string { return streamState("SCRATCH_CAPTURE_SUB") }, want: "kept, 2 messages, max_msgs -1"},
		{target: "scratch.subscribed", payload: "to a subscriber", subscribed: true, state: func() string { return fmt.Sprintf("%d received", received.Load()) }, want: "1 received"},
	} {
		t.Run(delivery.target, func(t *testing.T) {
			// subjects are the subjects the client subscribed to the deliver subject receives the
			// delivery under: the message's stream subject, never the deliver subject, which is why
			// an internal subscriber of the deliver subject, the JetStream API's import among them,
			// reads no request of its own in it.
			subjects := make(chan string, 1)
			if delivery.subscribed {
				sub, err := adminConn.Subscribe(delivery.target, func(msg *natsgo.Msg) {
					if delivery.target == "scratch.subscribed" {
						received.Add(1)
					}
					select {
					case subjects <- msg.Subject:
					default:
					}
				})
				require.NoError(t, err)
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				require.NoError(t, adminConn.FlushWithContext(ctx))
			}
			before := delivery.state()
			own := fmt.Sprintf("notifications.agent.ses_edge_api_%d", i)
			_, err := edgeJS.Publish(own, []byte(delivery.payload), natsgo.Context(ctx))
			require.NoError(t, err, "the edge stores the message on its own agent subject")
			name := fmt.Sprintf("edge-api-%d", i)
			_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: name, FilterSubject: own, DeliverSubject: delivery.target, AckPolicy: natsgo.AckNonePolicy}, natsgo.Context(ctx))
			if !reaches && strings.HasPrefix(delivery.target, "$JS.API.") {
				require.ErrorContains(t, err, "invalid push consumer deliver subject", "the edge's push consumer delivering on %s", delivery.target)
				require.Equal(t, delivery.want, delivery.state(), "%s after the refused create", delivery.target)
				return
			}
			require.NoError(t, err, "the edge creates a push consumer delivering on %s", delivery.target)
			if !delivery.subscribed {
				info, err := admin.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
				require.NoError(t, err)
				require.False(t, info.PushBound, "the consumer on %s has interest no client gave it", delivery.target)
				require.Zero(t, info.Delivered.Consumer, "the consumer delivered on %s with no interest", delivery.target)
				require.Equal(t, delivery.want, delivery.state())
				return
			}
			testwait.Until(t, fmt.Sprintf("a delivery of the consumer on %s, which a client subscribes", delivery.target), func() (string, bool) {
				info, err := admin.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
				if err != nil {
					return "unread: " + err.Error(), false
				}
				return fmt.Sprintf("%d delivered", info.Delivered.Consumer), info.Delivered.Consumer >= 1
			})
			subject := testwait.Receive(t, "the delivery at the client subscribed to "+delivery.target, subjects)
			require.Equal(t, own, subject, "the delivery on %s came under %s, not its stream subject", delivery.target, subject)
			// The subject above is why an API path takes no action; no clock decides it. A case
			// whose stream stores the delivery waits for that store, which lands just behind the
			// client's copy, and every other case reads its state once.
			after := testwait.Until(t, fmt.Sprintf("the store of the edge's delivery on %s, which moves its state from %s", delivery.target, before), func() (string, bool) {
				after := delivery.state()
				return after, before == delivery.want || after != before
			})
			require.Equal(t, delivery.want, after, "%s after the edge's delivery (before: %s)", delivery.target, before)
		})
	}

	t.Run("controls", func(t *testing.T) {
		err := refusedRequest(t, edgeErrs, `Publish to "$JS.API.STREAM.DELETE.SCRATCH_CONTROL"`, func(ctx context.Context) error {
			_, err := edgeConn.RequestWithContext(ctx, "$JS.API.STREAM.DELETE.SCRATCH_CONTROL", nil)
			return err
		})
		require.Error(t, err, "the edge's direct request of a stream delete was answered")
		require.Equal(t, kept, streamState("SCRATCH_CONTROL"), "the edge's direct request changed SCRATCH_CONTROL")
		require.NoError(t, admin.DeleteStream("SCRATCH_ADMIN", natsgo.Context(ctx)))
		require.Equal(t, "deleted", streamState("SCRATCH_ADMIN"), "the probe does not see a stream the administrator deleted")
		info, err := other.StreamInfo("SCRATCH_DELETE", natsgo.Context(ctx))
		require.NoError(t, err, "account B's SCRATCH_DELETE is gone")
		require.Equal(t, uint64(1), info.State.Msgs, "account B's SCRATCH_DELETE changed")
	})
}

// A push consumer with an idle heartbeat sends the heartbeat, an empty status message with no
// stored subject, to its deliver subject through the stream's own client, which is how a direct
// get's answer travels and not how a delivery does. On nats-server 2.15.1 (apiReachServers), with
// a client subscribed to $JS.API.STREAM.DELETE.SCRATCH_HB, so the consumer has interest, a consumer
// the edge creates over a subject that holds no message, delivering there with a heartbeat, sends
// heartbeats the client receives under the deliver subject itself with an empty body, and
// SCRATCH_HB is deleted. The control in the same run is a consumer the edge creates the same way on
// SCRATCH_HB_UNSUBSCRIBED's delete, which no client subscribes: it is not push bound and that
// stream stays. The edge's grant subscribes no $JS.API. subject, and no Envoy client subscribes
// one, so the route needs a subscriber outside them. nats-server 2.15.3 refuses both
// creates ("invalid push consumer deliver subject") and both streams stay; its control is the same
// consumer delivering on scratch.hb, whose subscriber receives its heartbeat.
func TestAPushConsumersHeartbeatAimedAtAStreamDeleteWhileAClientSubscribesIt(t *testing.T) {
	for _, server := range apiReachServers {
		t.Run(server.name, func(t *testing.T) { pushConsumersHeartbeatOnTheAPI(t, server.image, server.reaches) })
	}
}

func pushConsumersHeartbeatOnTheAPI(t *testing.T, image string, reaches bool) {
	edgeSeed, edgeKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	edge := edge(t, "m", "PRIV")
	_, uri := testnats.StartImageConfig(t, image, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	provisionAsOperator(t, uri, adminSeed)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, name := range []string{"SCRATCH_HB", "SCRATCH_HB_UNSUBSCRIBED"} {
		_, err := admin.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"scratch." + strings.ToLower(name) + ".>"}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx))
		require.NoError(t, err)
	}
	const target = "$JS.API.STREAM.DELETE.SCRATCH_HB"
	heartbeats, err := adminConn.SubscribeSync(target)
	require.NoError(t, err)
	require.NoError(t, adminConn.FlushWithContext(ctx))

	edgeConn, _ := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	edgeJS, err := edgeConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	// heartbeat is the shortest idle heartbeat nats-server takes: it refuses a push consumer's under
	// 100 ms (NewJSConsumerSmallHeartbeatError). A consumer with nothing to deliver sends its first
	// heartbeat that long after it starts.
	const heartbeat = 100 * time.Millisecond
	for name, deliver := range map[string]string{"edge-hb": target, "edge-hb-unsubscribed": "$JS.API.STREAM.DELETE.SCRATCH_HB_UNSUBSCRIBED"} {
		_, err := edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: name, FilterSubject: "notifications.agent.ses_edge_hb_" + name, DeliverSubject: deliver, AckPolicy: natsgo.AckNonePolicy, Heartbeat: heartbeat}, natsgo.Context(ctx))
		if !reaches {
			require.ErrorContains(t, err, "invalid push consumer deliver subject", "the edge's push consumer with a heartbeat delivering on %s", deliver)
			continue
		}
		require.NoError(t, err, "the edge creates a push consumer with a heartbeat delivering on %s", deliver)
	}
	if !reaches {
		// Control: the same consumer delivering on a subject no API takes sends its heartbeat to
		// that subject's subscriber.
		const plain = "scratch.hb"
		plainBeats, err := adminConn.SubscribeSync(plain)
		require.NoError(t, err)
		require.NoError(t, adminConn.FlushWithContext(ctx))
		_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: "edge-hb-plain", FilterSubject: "notifications.agent.ses_edge_hb_edge-hb-plain", DeliverSubject: plain, AckPolicy: natsgo.AckNonePolicy, Heartbeat: heartbeat}, natsgo.Context(ctx))
		require.NoError(t, err, "the edge creates a push consumer with a heartbeat delivering on %s", plain)
		beat := nextMsg(t, plainBeats, "a heartbeat at the client subscribed to "+plain)
		require.Equal(t, "100", beat.Header.Get("Status"), "the heartbeat's status")
		require.True(t, present(t, ctx, admin, "SCRATCH_HB"), "SCRATCH_HB, whose delete the server refused a consumer to deliver on")
		require.True(t, present(t, ctx, admin, "SCRATCH_HB_UNSUBSCRIBED"), "SCRATCH_HB_UNSUBSCRIBED, whose delete the server refused a consumer to deliver on")
		return
	}
	beat := nextMsg(t, heartbeats, "a heartbeat at the client subscribed to "+target)
	require.Equal(t, target, beat.Subject, "the heartbeat came under %s", beat.Subject)
	require.Empty(t, beat.Data, "the heartbeat's body")
	require.Equal(t, "100", beat.Header.Get("Status"), "the heartbeat's status")
	awaitGone(t, admin, "SCRATCH_HB", "SCRATCH_HB deleted by a heartbeat that reached its delete subject")

	info, err := admin.ConsumerInfo(bus.Stream, "edge-hb-unsubscribed", natsgo.Context(ctx))
	require.NoError(t, err)
	require.False(t, info.PushBound, "the consumer on SCRATCH_HB_UNSUBSCRIBED's delete has interest no client gave it")
	require.True(t, present(t, ctx, admin, "SCRATCH_HB_UNSUBSCRIBED"), "SCRATCH_HB_UNSUBSCRIBED, whose delete no client subscribes")
}

// The consumer calls the edge keeps answer two requests with no body on whatever reply subject the
// requester names, each needing no subscriber: a no_wait pull on a consumer with nothing to deliver
// (CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*) is answered a "404 No Messages" status, and a
// synchronous ack ($JS.ACK.ENVOY_NOTIFICATIONS.*.>) an empty reply. So either aimed at
// $JS.API.STREAM.DELETE.<s> deletes stream <s> on nats-server 2.15.1 (apiReachServers). This row
// pins both routes on each server, each with its controls: the edge's own direct stream
// delete is refused and its stream stays; and the same pull and the same ack answered on the edge's
// own inbox reach it with the empty body the API-aimed ones carry, and leave their streams.
// nats-server 2.15.3 refuses each API-aimed publish naming its $JS.API. reply, and both streams
// stay.
func TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete(t *testing.T) {
	for _, server := range apiReachServers {
		t.Run(server.name, func(t *testing.T) { pullStatusAndAckAnswerOnTheAPI(t, server.image, server.reaches) })
	}
}

func pullStatusAndAckAnswerOnTheAPI(t *testing.T, image string, reaches bool) {
	edgeSeed, edgeKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	edge := edge(t, "m", "PRIV")
	_, uri := testnats.StartImageConfig(t, image, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: edgeKey, Publish: edge.Publish, Subscribe: edge.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ctx := testnats.Context(t)
	provisionAsOperator(t, uri, adminSeed)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, name := range []string{"SCRATCH_PULL", "SCRATCH_ACK", "SCRATCH_CONTROL"} {
		_, err := admin.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"scratch." + strings.ToLower(name) + ".>"}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx))
		require.NoError(t, err)
	}

	edgeConn, edgeErrs := grantedConnection(t, uri, edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("m")))
	edgeJS, err := edgeConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	inbox := natsgrant.EdgeInboxPrefix("m") + ".probe"
	replies, err := edgeConn.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, edgeConn.FlushWithContext(ctx))

	// Control: the edge's own direct stream delete is refused, and SCRATCH_CONTROL stays.
	err = refusedRequest(t, edgeErrs, `Publish to "$JS.API.STREAM.DELETE.SCRATCH_CONTROL"`, func(ctx context.Context) error {
		_, err := edgeConn.RequestWithContext(ctx, "$JS.API.STREAM.DELETE.SCRATCH_CONTROL", nil)
		return err
	})
	require.Error(t, err, "the edge's direct request of a stream delete was answered")
	require.True(t, present(t, ctx, admin, "SCRATCH_CONTROL"), "the edge's direct delete removed SCRATCH_CONTROL")

	// The pull route: a consumer on a subject that holds no message.
	_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: "ses_probe_pull", FilterSubject: "notifications.agent.ses_edge_pull_empty", AckPolicy: natsgo.AckExplicitPolicy}, natsgo.Context(ctx))
	require.NoError(t, err, "the edge creates the pull consumer")
	pull, err := json.Marshal(map[string]any{"batch": 1, "no_wait": true})
	require.NoError(t, err)
	const pullNext = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ses_probe_pull"
	// Control: the no_wait pull answered on the edge's own inbox reaches it as a 404 status with an
	// empty body, and leaves SCRATCH_PULL.
	require.NoError(t, edgeConn.PublishRequest(pullNext, inbox, pull))
	require.NoError(t, edgeConn.FlushWithContext(ctx))
	status := nextMsg(t, replies, "the no_wait pull's status at the edge's inbox")
	require.Equal(t, "404", status.Header.Get("Status"), "the no_wait pull's status")
	require.Empty(t, status.Data, "the no_wait pull's status body")
	require.True(t, present(t, ctx, admin, "SCRATCH_PULL"), "the pull answered on the inbox removed SCRATCH_PULL")
	// Probe: the same no_wait pull answered on a stream delete deletes that stream, with no
	// subscriber, or is refused at its publish naming that reply.
	require.NoError(t, edgeConn.PublishRequest(pullNext, "$JS.API.STREAM.DELETE.SCRATCH_PULL", pull))
	require.NoError(t, edgeConn.FlushWithContext(ctx))
	if reaches {
		awaitGone(t, admin, "SCRATCH_PULL", "SCRATCH_PULL deleted by a no_wait pull's status that reached its delete subject")
	} else {
		refusedNaming(t, edgeErrs, replyRefused("$JS.API.STREAM.DELETE.SCRATCH_PULL"))
		require.True(t, present(t, ctx, admin, "SCRATCH_PULL"), "SCRATCH_PULL after the server refused the pull aimed at its delete")
	}

	// The ack route: two stored messages, pulled to the edge's inbox for their ack subjects.
	for range 2 {
		_, err := edgeJS.Publish("notifications.agent.ses_edge_ack", []byte("x"), natsgo.Context(ctx))
		require.NoError(t, err, "the edge stores a message on its own agent subject")
	}
	_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: "ses_probe_ack", FilterSubject: "notifications.agent.ses_edge_ack", AckPolicy: natsgo.AckExplicitPolicy}, natsgo.Context(ctx))
	require.NoError(t, err, "the edge creates the ack consumer")
	batch, err := json.Marshal(map[string]any{"batch": 2, "no_wait": true})
	require.NoError(t, err)
	require.NoError(t, edgeConn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ses_probe_ack", inbox, batch))
	require.NoError(t, edgeConn.FlushWithContext(ctx))
	var ackSubjects []string
	for len(ackSubjects) < 2 {
		msg := nextMsg(t, replies, "two of the edge's own messages pulled to its inbox")
		if msg.Reply != "" && len(msg.Data) > 0 {
			ackSubjects = append(ackSubjects, msg.Reply)
		}
	}
	// Control: a synchronous ack answered on the edge's own inbox reaches it with an empty body, and
	// leaves SCRATCH_ACK.
	require.NoError(t, edgeConn.PublishRequest(ackSubjects[0], inbox, []byte("+ACK")))
	require.NoError(t, edgeConn.FlushWithContext(ctx))
	confirm := nextMsg(t, replies, "the synchronous ack's reply at the edge's inbox")
	require.Empty(t, confirm.Data, "the synchronous ack's reply body")
	require.True(t, present(t, ctx, admin, "SCRATCH_ACK"), "the ack answered on the inbox removed SCRATCH_ACK")
	// Probe: the same synchronous ack answered on a stream delete deletes that stream, with no
	// subscriber, or is refused at its publish naming that reply.
	require.NoError(t, edgeConn.PublishRequest(ackSubjects[1], "$JS.API.STREAM.DELETE.SCRATCH_ACK", []byte("+ACK")))
	require.NoError(t, edgeConn.FlushWithContext(ctx))
	if reaches {
		awaitGone(t, admin, "SCRATCH_ACK", "SCRATCH_ACK deleted by a synchronous ack's reply that reached its delete subject")
	} else {
		refusedNaming(t, edgeErrs, replyRefused("$JS.API.STREAM.DELETE.SCRATCH_ACK"))
		require.True(t, present(t, ctx, admin, "SCRATCH_ACK"), "SCRATCH_ACK after the server refused the ack aimed at its delete")
	}
}

// streamChange is one change a row tries to make to a stream's configuration, named for what it
// adds.
type streamChange struct {
	adds  string
	apply func(*natsgo.StreamConfig)
}

// requireStreamChangesRefused sends each of changes to stream through js, the JetStream context of
// who's connection, whose asynchronous errors are errs: each update must be refused at its publish,
// the server's permissions violation naming the update (refusedRequest), and leave the stream's
// configuration as admin read it just before.
func requireStreamChangesRefused(t *testing.T, who string, js, admin natsgo.JetStreamContext, errs <-chan error, stream string, changes []streamChange) {
	t.Helper()
	ctx := testnats.Context(t)
	read := func() natsgo.StreamConfig {
		t.Helper()
		info, err := admin.StreamInfo(stream, natsgo.Context(ctx))
		require.NoError(t, err, "read %s", stream)
		return info.Config
	}
	for _, change := range changes {
		before := read()
		changed := before
		change.apply(&changed)
		err := refusedRequest(t, errs, `Publish to "$JS.API.STREAM.UPDATE.`+stream+`"`, func(ctx context.Context) error {
			_, err := js.UpdateStream(&changed, natsgo.Context(ctx))
			return err
		})
		require.Error(t, err, "%s's update of %s that adds %s was answered", who, stream, change.adds)
		require.Equal(t, before, read(), "%s's refused update of %s that adds %s changed it", who, stream, change.adds)
	}
}

// requireStreamChangeTaken sends change to stream through admin, the operator's JetStream context,
// requires the server to take it, and returns the stream's configuration after it: the control
// that the body a row's user is refused is one the server applies.
func requireStreamChangeTaken(t *testing.T, admin natsgo.JetStreamContext, stream string, change streamChange) natsgo.StreamConfig {
	t.Helper()
	ctx := testnats.Context(t)
	info, err := admin.StreamInfo(stream, natsgo.Context(ctx))
	require.NoError(t, err, "read %s", stream)
	changed := info.Config
	change.apply(&changed)
	_, err = admin.UpdateStream(&changed, natsgo.Context(ctx))
	require.NoError(t, err, "the operator's update of %s that adds %s", stream, change.adds)
	info, err = admin.StreamInfo(stream, natsgo.Context(ctx))
	require.NoError(t, err, "read %s", stream)
	return info.Config
}

// forgedSubject is the plain subject a row's update adds to the notification stream: no stream of
// the topology takes it.
const forgedSubject = "notifications.forged.>"

// notificationStreamChanges are the three updates of the notification stream no serving user may
// send: one that adds a plain subject, one that adds a subject transform storing every team topic
// under Dispatch's lane, and one that adds a Sources entry whose transform stores what it sources
// under Dispatch's lane. Each would let its sender have a message stored under a subject its grant
// does not publish, a lane its deny refuses among them (the comment on dispatchLane).
var notificationStreamChanges = []streamChange{
	{"a plain subject", func(c *natsgo.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), forgedSubject) }},
	{"a subject transform", func(c *natsgo.StreamConfig) {
		c.SubjectTransform = &natsgo.SubjectTransformConfig{Source: "notifications.team.>", Destination: "notifications.dispatch.>"}
	}},
	{"a Sources entry", func(c *natsgo.StreamConfig) {
		c.Sources = append(slices.Clone(c.Sources), &natsgo.StreamSource{
			Name:              "SCRATCH_FORGE",
			SubjectTransforms: []natsgo.SubjectTransformConfig{{Source: "scratch.forge.>", Destination: "notifications.dispatch.>"}},
		})
	}},
}

// No serving user can change the notification stream's configuration, on the clustered hub's image
// (testnats.HubImage, nats-server 2.15.3), with the stream the topology makes (provisionAsOperator):
// for each of Listener, ListenerHost, WebhookListener, WebhookListenerHost, Dispatch and Host, each
// update of notificationStreamChanges - a plain subject, a subject transform, a Sources entry - is
// refused at its publish, the server's permissions violation naming $JS.API.STREAM.UPDATE of the
// stream, and leaves the stream's configuration as it was. The control is the operator's own update
// that adds the plain subject, which the server takes.
func TestNoServingUserCanChangeTheNotificationStream(t *testing.T) {
	adminSeed, adminKey := testnats.User(t)
	grants := map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("m"),
		"ListenerHost":        natsgrant.ListenerHost("m"),
		"WebhookListener":     natsgrant.WebhookListener("m"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("m"),
		"Dispatch":            natsgrant.Dispatch("m"),
		"Host":                natsgrant.Host("m"),
	}
	users := []testnats.StaticUser{{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}}}
	seeds := map[string]string{}
	for name, grant := range grants {
		seed, key := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.StaticUser{NKey: key, Publish: grant.Publish, Subscribe: grant.Subscribe})
	}
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(users...), []string{"-js"}, false)
	provisionAsOperator(t, uri, adminSeed)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for name := range grants {
		t.Run(name, func(t *testing.T) {
			conn, errs := grantedConnection(t, uri, seeds[name])
			js, err := conn.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			requireStreamChangesRefused(t, name, js, admin, errs, bus.Stream, notificationStreamChanges)
		})
	}
	t.Run("control: the operator's update that adds a plain subject", func(t *testing.T) {
		after := requireStreamChangeTaken(t, admin, bus.Stream, notificationStreamChanges[0])
		require.Contains(t, after.Subjects, forgedSubject, "the operator's update was answered and the stream does not carry %s", forgedSubject)
	})
}

// A listener's user cannot change a bucket's configuration, on the clustered hub's image
// (testnats.HubImage), with the buckets the topology makes (provisionAsOperator): its update of the
// interest bucket's stream that sets a republish of the bucket's keys onto Dispatch's lane, and its
// update that adds a Sources entry reading the notification stream into the bucket, are each
// refused at their publish, the server's permissions violation naming $JS.API.STREAM.UPDATE of the
// bucket's stream, and leave its configuration as it was. A republish carries each value stored in
// the bucket onward to a subject of its setter's choosing, and a source copies a stream the bucket
// does not hold. The control is the operator's own republish update, which the server takes.
func TestAListenerUserCannotChangeABucketsConfiguration(t *testing.T) {
	adminSeed, adminKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	listener := natsgrant.Listener("m")
	_, uri := testnats.StartImageConfig(t, testnats.HubImage, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	provisionAsOperator(t, uri, adminSeed)
	adminConn, _ := grantedConnection(t, uri, adminSeed)
	admin, err := adminConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stream := "KV_" + bus.InterestBucket
	republish := streamChange{"a republish", func(c *natsgo.StreamConfig) {
		c.RePublish = &natsgo.RePublish{Source: "$KV." + bus.InterestBucket + ".>", Destination: "notifications.dispatch.forged.>"}
	}}
	source := streamChange{"a Sources entry", func(c *natsgo.StreamConfig) {
		c.Sources = append(slices.Clone(c.Sources), &natsgo.StreamSource{Name: bus.Stream, FilterSubject: "notifications.dispatch.>"})
	}}
	conn, errs := grantedConnection(t, uri, listenerSeed)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	requireStreamChangesRefused(t, "the listener", js, admin, errs, stream, []streamChange{republish, source})
	t.Run("control: the operator's republish update", func(t *testing.T) {
		after := requireStreamChangeTaken(t, admin, stream, republish)
		require.NotNil(t, after.RePublish, "the operator's update was answered and %s carries no republish", stream)
	})
}
