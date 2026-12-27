package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/rolelease"
)

// Drain reads a role's CONTROL head and direct child operation keys in one multi_last snapshot
// without retrying or rewriting wire evidence. Any incomplete, errored or canceled exchange leaves
// End nil so rolelease.DecideDrain refuses completion.
func (b *Bucket) Drain(ctx context.Context, generation uint64, role string) (rolelease.DrainAnswer, error) {
	if b.bucket != rolelease.LeaseBucket {
		return rolelease.DrainAnswer{}, errors.New("jsstore: CONTROL drain requires the lease bucket")
	}
	headKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return rolelease.DrainAnswer{}, err
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.DrainAnswer{}, err
	}
	defer done()
	body, err := json.Marshal(struct {
		Multi []string `json:"multi_last"`
	}{[]string{b.subject(headKey), b.subject(headKey + ".*")}})
	if err != nil {
		return rolelease.DrainAnswer{}, err
	}
	conn := b.connection.conn
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return rolelease.DrainAnswer{}, err
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := b.connection.send(ctx, &nats.Msg{Subject: "$JS.API.DIRECT.GET." + b.stream, Reply: inbox, Data: body}); err != nil {
		return rolelease.DrainAnswer{}, err
	}
	var messages []rolelease.DrainMessage
	for {
		msg, err := replies.NextMsgWithContext(ctx)
		if err != nil {
			return rolelease.DrainAnswer{}, err
		}
		status := msg.Header.Get("Status")
		if status == "204" && msg.Header.Get("Description") == "EOB" {
			pending, err := uintHeader(msg, "Nats-Num-Pending")
			if err != nil {
				return rolelease.DrainAnswer{}, err
			}
			last, err := uintHeader(msg, "Nats-Last-Sequence")
			if err != nil {
				return rolelease.DrainAnswer{}, err
			}
			if err := b.connection.active(ctx); err != nil {
				return rolelease.DrainAnswer{}, err
			}
			return rolelease.DrainAnswer{Messages: messages, End: &rolelease.DrainEnd{Pending: pending, Last: last}}, nil
		}
		if status != "" {
			if status == "503" {
				return rolelease.DrainAnswer{}, nats.ErrNoResponders
			}
			return rolelease.DrainAnswer{}, fmt.Errorf("jsstore: direct drain answered %s %s", status, msg.Header.Get("Description"))
		}
		item, err := b.drainMessage(msg, headKey)
		if err != nil {
			return rolelease.DrainAnswer{}, err
		}
		messages = append(messages, item)
	}
}

func (b *Bucket) drainMessage(msg *nats.Msg, headKey string) (rolelease.DrainMessage, error) {
	if got := msg.Header.Get("Nats-Stream"); got != b.stream {
		return rolelease.DrainMessage{}, fmt.Errorf("jsstore: direct drain answer names stream %q, not %q", got, b.stream)
	}
	subject := msg.Header.Get("Nats-Subject")
	key, ok := strings.CutPrefix(subject, b.prefix)
	if !ok || !matchesControlDrainKey(key, headKey) {
		return rolelease.DrainMessage{}, fmt.Errorf("jsstore: direct drain answer names unrequested subject %q", subject)
	}
	revision, err := uintHeader(msg, "Nats-Sequence")
	if err != nil {
		return rolelease.DrainMessage{}, err
	}
	if revision == 0 {
		return rolelease.DrainMessage{}, errors.New("jsstore: direct drain answer names sequence zero")
	}
	previous, err := uintHeader(msg, "Nats-Last-Sequence")
	if err != nil {
		return rolelease.DrainMessage{}, err
	}
	deleted, err := markerOf(msg.Header.Get("KV-Operation"))
	if err != nil {
		return rolelease.DrainMessage{}, err
	}
	return rolelease.DrainMessage{
		Entry:    rolelease.Entry{Key: key, Value: slices.Clone(msg.Data), Revision: revision, Deleted: deleted},
		Previous: previous,
	}, nil
}

func matchesControlDrainKey(key, headKey string) bool {
	if key == headKey {
		return true
	}
	rest, ok := strings.CutPrefix(key, headKey+".")
	return ok && rest != "" && !strings.Contains(rest, ".")
}
