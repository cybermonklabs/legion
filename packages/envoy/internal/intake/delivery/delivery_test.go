//go:build unix

package delivery_test

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// slackEvent is an event_callback whose event_id is Ev0PV52K21, Slack's own published body.
const slackEvent = `{"token":"z26uFbvR1xHJEdHE1OQiO6t8","team_id":"T061EG9RZ","api_app_id":"A0FFV41KK","event":{"type":"app_mention","user":"U061F7AUR","text":"<@U0LAN0Z89> is it everything a river should be?","ts":"1515449522.000016","channel":"C123ABC456","event_ts":"1515449522000016"},"type":"event_callback","event_id":"Ev0PV52K21","event_time":1515449522000016,"authed_users":["U0LAN0Z89"]}`

// hook is the hook label the rows' GitHub deliveries carry, an App's webhook's; repositoryHook
// and organizationHook are those of a repository's and an organization's hook, as the receiver
// labels a signed request from each: its bare X-GitHub-Hook-ID, whatever its target type.
var (
	hook             = delivery.HookLabel("500000001")
	repositoryHook   = delivery.HookLabel("600000001")
	organizationHook = delivery.HookLabel("700000001")
)

// rig is a NATS account of a test's own holding the stores of the declaration.
type rig struct {
	js     natsgo.JetStreamContext
	bodies natsgo.ObjectStore
}

// newRig makes the stores of the declaration on a NATS account of t's own.
func newRig(t *testing.T) rig {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	bodies, err := js.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	return rig{js: js, bodies: bodies}
}

// write stores d as one attempt of the receiver does, its body's object first where its body is
// one and then the delivery's message, which it answers.
func (r rig) write(t *testing.T, d delivery.Delivery) *natsgo.Msg {
	t.Helper()
	if d.Object != "" {
		_, err := r.bodies.PutBytes(d.Object, d.Body, natsgo.Context(testnats.Context(t)))
		require.NoError(t, err, "put the body's object")
	}
	msg, err := d.Message()
	require.NoError(t, err)
	_, err = r.js.PublishMsg(msg, natsgo.Context(testnats.Context(t)))
	require.NoError(t, err, "store the delivery")
	return msg
}

// whole is a delivery of body from senderID on route, with its hook and its event, as one attempt
// of the receiver makes it.
func whole(route delivery.Route, senderID, hook, event string, body []byte) delivery.Delivery {
	d := intaketest.Delivery(route, senderID, body)
	d.Hook, d.Event = hook, event
	if route == delivery.GitHub {
		d.TargetType = "integration"
		if hook == repositoryHook {
			d.TargetType = "repository"
		} else if hook == organizationHook {
			d.TargetType = "organization"
		}
	}
	return d
}

// requireSame requires that got is want, field by field: its received time the same moment, read
// in UTC.
func requireSame(t *testing.T, want, got delivery.Delivery) {
	t.Helper()
	require.True(t, want.Received.Equal(got.Received), "the received time %v read back as %v", want.Received, got.Received)
	require.Equal(t, time.UTC, got.Received.Location(), "the received time's zone")
	require.True(t, bytes.Equal(want.Body, got.Body), "the body of %d bytes read back as %d bytes", len(want.Body), len(got.Body))
	want.Received, want.Body = got.Received, nil
	got.Body = nil
	require.Equal(t, want, got)
}

// A stored delivery reads the same in the processor as the receiver wrote it (R3, R5 and R7 of the
// intake spec): each row stores a delivery as the receiver does, takes it through its route's
// durable as the processor does, and reads each of its fields back: its body inline at or below
// delivery.InlineLimit and an object of its attempt above it, and its sender's id whole in its
// content, whatever the id holds, and in no header, subject or object name.
func TestAStoredDeliveryReadsTheSameInTheProcessorAsTheReceiverWroteIt(t *testing.T) {
	t.Parallel()
	issueComment := intaketest.GitHubFixture(t, "issue-comment-created.json")
	zoned := whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0909", hook, "issue_comment", issueComment)
	zoned.Received = time.Now().In(time.FixedZone("UTC+1", 3600))
	for _, row := range []struct {
		name string
		d    delivery.Delivery
	}{
		{"a GitHub delivery of an App's webhook, its body inline", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0958", hook, "issue_comment", issueComment)},
		{"a GitHub delivery of a repository's hook", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0901", repositoryHook, "issue_comment", issueComment)},
		{"a GitHub delivery of an organization's hook", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0902", organizationHook, "issue_comment", issueComment)},
		{"a Slack event with no hook, its body inline", whole(delivery.Slack, "Ev0PV52K21", "", "app_mention", []byte(slackEvent))},
		{"a body at the inline limit, inline", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0903", hook, "push", bytes.Repeat([]byte("a"), delivery.InlineLimit))},
		{"a body a byte above the inline limit, an object of its attempt", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0904", hook, "push", bytes.Repeat([]byte("b"), delivery.InlineLimit+1))},
		{"a body of 2 MiB, an object of its attempt", whole(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0905", hook, "push", bytes.Repeat([]byte("c"), 2<<20))},
		{"a sender's id that ends in a space and holds a line break", whole(delivery.Slack, "Ev0PV52K21 \r\nEv0PV52K22 ", "", "app_mention", []byte(slackEvent))},
		{"a sender's id of 70 KiB", whole(delivery.Slack, strings.Repeat("Ev0PV52K21", 7<<10), "", "app_mention", []byte(slackEvent))},
		{"a sender's id that is not UTF-8", whole(delivery.GitHub, "\xff\xfe72d3162e-cc78-11e3-81ab-4c9367dc0908", hook, "issue_comment", issueComment)},
		{"a received time in another zone", zoned},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			written := r.write(t, row.d)
			identity := intaketest.Identity(t, row.d)
			require.Equal(t, delivery.Subject(identity, row.d.Attempt), written.Subject, "the delivery's subject")
			require.NotContains(t, written.Subject, row.d.SenderID, "the delivery's subject holds the sender's id")
			require.Equal(t, delivery.MessageID(identity), written.Header.Get(natsgo.MsgIdHdr), "the delivery's message id")
			require.Equal(t, row.d.TargetType, written.Header.Get("X-GitHub-Hook-Installation-Target-Type"))
			for name, values := range written.Header {
				for _, v := range values {
					require.NotContains(t, v, row.d.SenderID, "the delivery's header %s holds the sender's id", name)
				}
			}
			require.Contains(t, string(written.Data), row.d.SenderID, "the delivery's content does not hold the sender's id whole")
			if row.d.Object == "" {
				require.True(t, bytes.HasSuffix(written.Data, row.d.Body), "the delivery's content does not hold its body")
			} else {
				require.Less(t, len(written.Data), delivery.InlineLimit, "a large body was stored inline")
				require.NotContains(t, row.d.Object, row.d.SenderID, "the object's name holds the sender's id")
			}

			taken := intaketest.Take(t, r.js, row.d.Route, 1)[0]
			require.Equal(t, written.Subject, taken.Subject, "the subject the processor took")
			require.Equal(t, written.Header, taken.Header, "the headers the processor took")
			require.True(t, bytes.Equal(written.Data, taken.Data), "the content the processor took")
			got, err := delivery.Read(testnats.Context(t), taken, r.bodies)
			require.NoError(t, err)
			requireSame(t, row.d, got)
		})
	}
}

// A delivery that would not read back whole is refused (R3, R5 and R7 of the intake spec): the
// receiver's message refuses a delivery whose fields do not describe it, or that a header would
// change, and the processor's read refuses a message that is no delivery the receiver stored, or
// whose body is not the one its digest and size name.
func TestADeliveryThatWouldNotReadBackWholeIsRefused(t *testing.T) {
	t.Parallel()
	issueComment := intaketest.GitHubFixture(t, "issue-comment-created.json")
	const id = "72d3162e-cc78-11e3-81ab-4c9367dc0958"
	inline := func() delivery.Delivery { return whole(delivery.GitHub, id, hook, "issue_comment", issueComment) }
	large := func() delivery.Delivery {
		return whole(delivery.GitHub, id, hook, "push", bytes.Repeat([]byte("d"), delivery.InlineLimit+1))
	}

	t.Run("the receiver's message", func(t *testing.T) {
		t.Parallel()
		for _, made := range []func() delivery.Delivery{inline, large} {
			_, err := made().Message()
			require.NoError(t, err, "control: a whole delivery")
		}
		for _, row := range []struct {
			name   string
			of     func() delivery.Delivery
			change func(*delivery.Delivery)
		}{
			{"a route the receiver does not serve", inline, func(d *delivery.Delivery) { d.Route = "gitlab" }},
			{"no sender's id", inline, func(d *delivery.Delivery) { d.SenderID = "" }},
			{"no attempt id", inline, func(d *delivery.Delivery) { d.Attempt = "" }},
			{"an attempt id of two subject tokens", inline, func(d *delivery.Delivery) { d.Attempt = "first.second" }},
			{"an attempt id with a space", inline, func(d *delivery.Delivery) { d.Attempt = "first second" }},
			{"an attempt id that is a wildcard", inline, func(d *delivery.Delivery) { d.Attempt = ">" }},
			{"no received time", inline, func(d *delivery.Delivery) { d.Received = time.Time{} }},
			{"a digest that is no sha256", inline, func(d *delivery.Delivery) { d.Digest = "not-a-digest" }},
			{"a size that is not the body's", inline, func(d *delivery.Delivery) { d.Size++ }},
			{"a hook a header would trim", inline, func(d *delivery.Delivery) { d.Hook = hook + " " }},
			{"an event a header would change", inline, func(d *delivery.Delivery) { d.Event = "issue\ncomment" }},
			{"a hook above what a header block holds", inline, func(d *delivery.Delivery) { d.Hook = strings.Repeat("5", 64<<10) }},
			{"an inline body named as an object", inline, func(d *delivery.Delivery) {
				d.Object = delivery.ObjectName(intaketest.Identity(t, *d), d.Attempt)
			}},
			{"a large body with no object", large, func(d *delivery.Delivery) { d.Object = "" }},
			{"a large body named as another attempt's object", large, func(d *delivery.Delivery) {
				d.Object = delivery.ObjectName(intaketest.Identity(t, *d), "another-attempt")
			}},
		} {
			d := row.of()
			row.change(&d)
			_, err := d.Message()
			require.Error(t, err, row.name)
		}
	})

	t.Run("the processor's read of a message", func(t *testing.T) {
		t.Parallel()
		d := inline()
		for _, row := range []struct {
			name   string
			change func(*natsgo.Msg)
		}{
			{"a body its digest does not name", func(msg *natsgo.Msg) { msg.Data[len(msg.Data)-1] ^= 1 }},
			{"a body longer than its size", func(msg *natsgo.Msg) { msg.Data = append(msg.Data, ' ') }},
			{"a subject of another sender's token", func(msg *natsgo.Msg) {
				other := delivery.Delivery{Route: d.Route, SenderID: "another id", Digest: d.Digest}
				msg.Subject = delivery.Subject(intaketest.Identity(t, other), d.Attempt)
			}},
			{"a subject of another route", func(msg *natsgo.Msg) {
				other := delivery.Delivery{Route: delivery.Slack, SenderID: d.SenderID, Digest: d.Digest}
				msg.Subject = delivery.Subject(intaketest.Identity(t, other), d.Attempt)
			}},
			{"a subject outside the delivery subjects", func(msg *natsgo.Msg) {
				msg.Subject = "envoy.intake.other.github." + bus.SenderToken(id) + "." + d.Attempt
			}},
			{"content with no sender's id", func(msg *natsgo.Msg) { msg.Data = []byte("no sender's id") }},
			{"content whose sender's id runs past its end", func(msg *natsgo.Msg) { msg.Data = []byte("99:" + id) }},
			{"a message with no headers", func(msg *natsgo.Msg) { msg.Header = nil }},
		} {
			msg, err := d.Message()
			require.NoError(t, err)
			row.change(msg)
			_, err = delivery.Read(testnats.Context(t), msg, nil)
			require.ErrorIs(t, err, delivery.ErrUnreadable, row.name)
		}
	})

	t.Run("the processor's read of an object the body store does not hold", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		want := large()
		msg, err := want.Message()
		require.NoError(t, err)
		got, err := delivery.Read(testnats.Context(t), msg, r.bodies)
		require.ErrorIs(t, err, natsgo.ErrObjectNotFound)
		require.Nil(t, got.Body)
		require.Equal(t, want.Route, got.Route)
		require.Equal(t, want.SenderID, got.SenderID)
		require.Equal(t, want.Object, got.Object)
	})

	t.Run("the processor's read of an object whose body its digest does not name", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		d := large()
		_, err := r.bodies.PutBytes(d.Object, bytes.Repeat([]byte("e"), len(d.Body)), natsgo.Context(testnats.Context(t)))
		require.NoError(t, err)
		msg, err := d.Message()
		require.NoError(t, err)
		_, err = delivery.Read(testnats.Context(t), msg, r.bodies)
		require.ErrorIs(t, err, delivery.ErrUnreadable)
	})
}
