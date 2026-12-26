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

const notificationStream = "ENVOY_NOTIFICATIONS"

const ciCopyFilter = "notifications.github.*.*.ci.>"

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
		for _, msg := range msgs {
			if err := msg.Ack(); err != nil {
				return err
			}
		}
	}
}
