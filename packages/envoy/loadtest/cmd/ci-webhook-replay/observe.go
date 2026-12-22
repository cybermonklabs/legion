package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// notificationStream is the stream the listener stores each CI copy on.
const notificationStream = "ENVOY_NOTIFICATIONS"

// ciCopyFilter is every CI copy on GitHub's lane: notifications.github.<owner>.<repo>.ci.<event>.<token>.
const ciCopyFilter = "notifications.github.*.*.ci.>"

// copyLine is one line of observe's -out file: one CI copy the stream delivered to the observer's
// durable. Epoch is the stream's creation time in microseconds, as Dispatch's intake writes a
// row's stream_epoch, and Sequence its stream sequence. Invalid says why the copy is not the copy
// of one delivery: a subject of another shape, an envelope that does not decode, or one whose
// source, topic or dedupe key does not match its subject and delivery.
type copyLine struct {
	GUID      string    `json:"guid"`
	SHA256    string    `json:"sha256"`
	Kind      string    `json:"kind"`
	Subject   string    `json:"subject"`
	Epoch     int64     `json:"epoch"`
	Sequence  uint64    `json:"sequence"`
	Published time.Time `json:"published"`
	RunID     int64     `json:"run_id,omitempty"`
	Invalid   string    `json:"invalid,omitempty"`
}

// copyFromMessage reads the copy stored under subject with data as its envelope. The copy's GUID
// is its envelope's source_event_id, and its SHA256 the hash of its payload, the body as GitHub
// sent it; a check_run copy also gives its run's id.
func copyFromMessage(subject string, data []byte, seq uint64) copyLine {
	c := copyLine{Subject: subject, Sequence: seq}
	tokens := strings.Split(subject, ".")
	if len(tokens) != 7 || tokens[0] != "notifications" || tokens[1] != "github" || tokens[4] != "ci" {
		c.Invalid = "the subject is not notifications.github.<owner>.<repo>.ci.<event>.<token>"
		return c
	}
	c.Kind = tokens[5]
	var envelope struct {
		Source        string `json:"source"`
		SourceEventID string `json:"source_event_id"`
		DedupeKey     string `json:"dedupe_key"`
		Topic         string `json:"topic"`
		Payload       string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		c.Invalid = "the envelope does not decode: " + err.Error()
		return c
	}
	c.GUID = envelope.SourceEventID
	sum := sha256.Sum256([]byte(envelope.Payload))
	c.SHA256 = hex.EncodeToString(sum[:])
	switch {
	case envelope.Source != "github":
		c.Invalid = fmt.Sprintf("the envelope's source is %q, not github", envelope.Source)
	case envelope.Topic != subject:
		c.Invalid = fmt.Sprintf("the envelope's topic %q is not its subject", envelope.Topic)
	case c.GUID == "":
		c.Invalid = "the envelope names no source_event_id"
	case envelope.DedupeKey != contracts.GithubCICopyDedupeKey(c.GUID):
		c.Invalid = fmt.Sprintf("the envelope's dedupe key %q is not github-ci.<source_event_id>", envelope.DedupeKey)
	}
	if c.Kind == "check_run" {
		var body struct {
			CheckRun struct {
				ID int64 `json:"id"`
			} `json:"check_run"`
		}
		if json.Unmarshal([]byte(envelope.Payload), &body) == nil {
			c.RunID = body.CheckRun.ID
		}
	}
	return c
}

// observe counts the CI copies the listener stores, through a durable of its own:
//
//	ci-webhook-replay observe -nats <url> -out <copies.jsonl>
//
// Under interest retention a copy leaves ENVOY_NOTIFICATIONS once every durable over it has
// acknowledged it, so the stream itself cannot be read afterwards for what it stored. observe
// creates a pull durable over every CI copy (ciCopyFilter), from the stream's next message, prints
// "ready" once it exists, and writes one copyLine for each message delivered to it, synced to disk
// before the message is acknowledged. A message delivered again is written again under the same
// sequence, so verify counts a GUID's distinct sequences: two are a copy stored twice. At SIGTERM
// or SIGINT it reads on until the durable has nothing pending or unacknowledged, deletes the
// durable and exits.
func observe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("observe", flag.ContinueOnError)
	url := fs.String("nats", "", "a NATS server URL")
	out := fs.String("out", "", "the copies.jsonl to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *url == "" || *out == "" {
		return errors.New("observe needs -nats and -out")
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	nc, err := nats.Connect(*url)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(notificationStream)
	if err != nil {
		return err
	}
	epoch := info.Created.UnixMicro()
	name := "ci-observer-" + uuid.NewString()
	if _, err := js.AddConsumer(notificationStream, &nats.ConsumerConfig{
		Durable:       name,
		FilterSubject: ciCopyFilter,
		DeliverPolicy: nats.DeliverNewPolicy,
		AckPolicy:     nats.AckExplicitPolicy,
		AckWait:       2 * time.Minute,
		MaxDeliver:    -1,
		MaxAckPending: 10_000,
	}); err != nil {
		return err
	}
	defer func() { _ = js.DeleteConsumer(notificationStream, name) }()
	sub, err := js.PullSubscribe(ciCopyFilter, name, nats.Bind(notificationStream, name))
	if err != nil {
		return err
	}
	defer func() { _ = sub.Unsubscribe() }()
	fmt.Println("ready")
	enc := json.NewEncoder(f)
	for {
		if ctx.Err() != nil {
			consumer, err := js.ConsumerInfo(notificationStream, name)
			if err != nil {
				return err
			}
			if consumer.NumPending == 0 && consumer.NumAckPending == 0 {
				return f.Sync()
			}
		}
		msgs, err := sub.Fetch(256, nats.MaxWait(time.Second))
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			return err
		}
		for _, msg := range msgs {
			meta, err := msg.Metadata()
			if err != nil {
				return err
			}
			line := copyFromMessage(msg.Subject, msg.Data, meta.Sequence.Stream)
			line.Epoch, line.Published = epoch, meta.Timestamp.UTC()
			if err := enc.Encode(line); err != nil {
				return err
			}
		}
		if len(msgs) == 0 {
			continue
		}
		if err := f.Sync(); err != nil {
			return err
		}
		// An acknowledgement lost on its way is followed by the message's redelivery, which is
		// written again under its sequence, so none waits for its answer.
		for _, msg := range msgs {
			if err := msg.Ack(); err != nil {
				return err
			}
		}
	}
}
