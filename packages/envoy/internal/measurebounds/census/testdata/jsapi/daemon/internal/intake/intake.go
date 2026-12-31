// Package intake holds one case of each line the census's -jsapi mode prints, and the calls it
// leaves out.
package intake

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func Run(reader leaderReader) {
	_ = claimFromLeader(context.Background(), reader, "key")
}

type Durable struct {
	js   nats.JetStreamContext
	name string
}

// Info is a site that writes its line: its request is in a function literal, which belongs to
// Info.
func (d *Durable) Info() error {
	read := func() error {
		_, err := d.js.ConsumerInfo("STREAM", d.name)
		return err
	}
	err := read()
	eventline.APIError("Durable.Info", "CONSUMER.INFO", err)
	return err
}

// streamExists is a site that writes no line.
func streamExists(ctx context.Context, js jetstream.JetStream) error {
	_, err := js.Stream(ctx, "STREAM")
	return err
}

// bindDurable is a site that writes its line: Subscribe returns the answer of its consumer read.
func bindDurable(js nats.JetStreamContext) error {
	_, err := js.Subscribe("subject", func(*nats.Msg) {})
	eventline.APIError("bindDurable", "CONSUMER.INFO", err)
	return err
}

// Requester sends one request and answers its reply, as consumernames' Requester does.
type Requester interface {
	Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}

type connRequester struct {
	conn *nats.Conn
}

func (r connRequester) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return r.conn.RequestMsgWithContext(ctx, msg)
}

// lastMessage is a raw request through the module's own interface, a site since its subject
// starts with $JS.API.; it writes the code it decoded.
func lastMessage(ctx context.Context, request Requester, stream string) error {
	reply, err := request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET." + stream})
	if err != nil {
		return err
	}
	eventline.APIErrorCode("lastMessage", "STREAM.MSG.GET", len(reply.Data))
	return nil
}

// putRecord sends the same interface's request to a bucket's subject, a publish: no site.
func putRecord(ctx context.Context, request Requester, bucket, key string) error {
	_, err := request.Request(ctx, &nats.Msg{Subject: "$KV." + bucket + "." + key})
	return err
}

func apiSubject(kind, stream string) string {
	subject := "$JS.API." + kind
	return subject + "." + stream
}

// purge is a raw request of nats.go's Conn on a subject a function of the module builds: a site.
func purge(ctx context.Context, conn *nats.Conn, stream string) error {
	subject := apiSubject("STREAM.PURGE", stream)
	_, err := conn.RequestWithContext(ctx, subject, nil)
	eventline.APIError("purge", "STREAM.PURGE", err)
	return err
}

// publishAndPull calls a publish and a pull, which are no site.
func publishAndPull(js nats.JetStreamContext, consumer jetstream.Consumer) error {
	if _, err := js.Publish("subject", nil); err != nil {
		return err
	}
	_, err := consumer.Fetch(1)
	return err
}

// leaderReader reads a key from its stream's leader, as internal/store's leaderReader does: an
// interface of the module whose one implementation, kv.Bucket's, holds a site of its own.
type leaderReader interface {
	GetFromLeader(ctx context.Context, key string) error
}

// claimFromLeader is no site: the request its reader sends writes its line in kv.Bucket.
func claimFromLeader(ctx context.Context, reader leaderReader, key string) error {
	read := reader.GetFromLeader
	return read(ctx, key)
}

// lookupLine writes a line in a function with no site.
func lookupLine(err error) {
	eventline.APIError("lookupLine", "STREAM.INFO", err)
}

// namedByItsCaller writes a line whose caller is no constant.
func namedByItsCaller(caller string, err error) {
	eventline.APIError(caller, "STREAM.INFO", err)
}

// stopWatch stops a key-value watch, which deletes the consumer nats.go made for it: a site,
// though the Unsubscribe it reaches the delete through is left out, and it writes its line.
func stopWatch(w nats.KeyWatcher) error {
	err := w.Stop()
	eventline.APIError("stopWatch", "CONSUMER.DELETE", err)
	return err
}

// stopKeyWatch stops a watch of the jetstream package: a site too, which writes no line.
func stopKeyWatch(w jetstream.KeyWatcher) error {
	return w.Stop()
}

// streamThenConsumer holds two sites and writes one line, after the second: a line follows only
// the second site's call, so the first writes none of its own.
func streamThenConsumer(js nats.JetStreamContext) error {
	if _, err := js.StreamInfo("STREAM"); err != nil {
		return err
	}
	_, err := js.ConsumerInfo("STREAM", "durable")
	eventline.APIError("streamThenConsumer", "CONSUMER.INFO", err)
	return err
}

// streamOrConsumer holds a site in each branch of an if and writes one line after the if: the
// line follows whichever of the two runs, so it is the line of both.
func streamOrConsumer(js nats.JetStreamContext, stream bool) error {
	var err error
	if stream {
		_, err = js.StreamInfo("STREAM")
	} else {
		_, err = js.ConsumerInfo("STREAM", "durable")
	}
	eventline.APIError("streamOrConsumer", "STREAM.INFO", err)
	return err
}

// stopInItsLine stops a watch in its line's call, which writes the line after the stop.
func stopInItsLine(w nats.KeyWatcher) {
	eventline.APIError("stopInItsLine", "CONSUMER.DELETE", w.Stop())
}

// createOrUpdate creates the durable in one branch of an if and updates it in the other, and writes
// a line only in the update's branch: a line follows no site of another branch, so the create
// writes none.
func createOrUpdate(js nats.JetStreamContext, found bool) error {
	config := &nats.ConsumerConfig{Durable: "durable"}
	var err error
	if !found {
		_, err = js.AddConsumer("STREAM", config)
	} else {
		_, err = js.UpdateConsumer("STREAM", config)
		eventline.APIError("createOrUpdate", "CONSUMER.CREATE", err)
	}
	return err
}

// streamsAndConsumers holds two sites in each branch of an if and writes two lines after the if:
// each line follows one site of whichever branch runs, so the four sites write their lines.
func streamsAndConsumers(js nats.JetStreamContext, stream bool) {
	var streamErr, consumerErr error
	if stream {
		_, streamErr = js.StreamInfo("STREAM")
		_, consumerErr = js.ConsumerInfo("STREAM", "durable")
	} else {
		_, streamErr = js.StreamInfo("OTHER")
		_, consumerErr = js.ConsumerInfo("OTHER", "durable")
	}
	eventline.APIError("streamsAndConsumers", "STREAM.INFO", streamErr)
	eventline.APIError("streamsAndConsumers", "CONSUMER.INFO", consumerErr)
}

// streamOrReturn holds a site in each branch of an if and writes one line after the if, but the
// first branch returns its answer before the line: the line follows only the second branch's
// site, so the first writes none.
func streamOrReturn(js nats.JetStreamContext, stream bool) error {
	var err error
	if stream {
		_, err = js.StreamInfo("STREAM")
		return err
	} else {
		_, err = js.ConsumerInfo("STREAM", "durable")
	}
	eventline.APIError("streamOrReturn", "CONSUMER.INFO", err)
	return err
}

// streamOrBreak holds a site in each branch of an if, the first's in a case of a switch, and
// writes one line after the if, but the first branch returns its answer after the switch, which
// another case breaks out of: the break leaves only the switch, so the line follows only the
// second branch's site, and the first writes none.
func streamOrBreak(js nats.JetStreamContext, stream bool, name string) error {
	var err error
	if stream {
		switch name {
		case "STREAM":
			_, err = js.StreamInfo("STREAM")
		default:
			break
		}
		return err
	} else {
		_, err = js.ConsumerInfo("STREAM", "durable")
	}
	eventline.APIError("streamOrBreak", "CONSUMER.INFO", err)
	return err
}

// contextStreams is a forwarder, as the bus's contextRequests is: its StreamInfo is a site the
// exceptions name, which hands the answer back unread to its caller, a site of nats.go's
// interface that writes the line.
type contextStreams struct {
	nats.JetStreamContext
}

func (r contextStreams) StreamInfo(stream string) (*nats.StreamInfo, error) {
	return r.JetStreamContext.StreamInfo(stream)
}
