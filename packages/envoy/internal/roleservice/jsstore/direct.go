package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/rolelease"
)

const pageKeys = 1023

type directPage struct {
	entries map[string]rolelease.Entry
	upTo    uint64
	last    uint64
}

func (b *Bucket) direct(ctx context.Context, keys []string) (directPage, error) {
	subjects := make([]string, 0, len(keys))
	for _, key := range keys {
		subjects = append(subjects, b.subject(key))
	}
	body, err := json.Marshal(struct {
		Multi []string `json:"multi_last"`
	}{subjects})
	if err != nil {
		return directPage{}, err
	}
	for {
		page, err := b.directTry(ctx, keys, body)
		if !errors.Is(err, errSilent) {
			return page, err
		}
	}
}

func (b *Bucket) directTry(ctx context.Context, keys []string, body []byte) (directPage, error) {
	conn := b.connection.conn
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return directPage{}, err
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := b.connection.send(ctx, &nats.Msg{Subject: "$JS.API.DIRECT.GET." + b.stream, Reply: inbox, Data: body}); err != nil {
		return directPage{}, err
	}
	page := directPage{entries: make(map[string]rolelease.Entry, len(keys))}
	for {
		msg, err := b.connection.next(ctx, replies)
		if err != nil {
			return directPage{}, err
		}
		status := msg.Header.Get("Status")
		if status == "204" && msg.Header.Get("Description") == "EOB" {
			return b.endOfBatch(msg, page)
		}
		if status != "" {
			if status == "404" {
				return directPage{}, fmt.Errorf("%w: the direct get found no matching key", rolelease.ErrNotFound)
			}
			if status == "503" {
				return directPage{}, nats.ErrNoResponders
			}
			return directPage{}, fmt.Errorf("jsstore: direct get answered %s %s", status, msg.Header.Get("Description"))
		}
		entry, err := b.entry(msg, keys, page.last)
		if err != nil {
			return directPage{}, err
		}
		page.last = entry.Revision
		page.entries[entry.Key] = entry
	}
}

func (b *Bucket) endOfBatch(msg *nats.Msg, page directPage) (directPage, error) {
	pending, err := uintHeader(msg, "Nats-Num-Pending")
	if err != nil {
		return directPage{}, err
	}
	if pending != 0 {
		return directPage{}, fmt.Errorf("jsstore: direct page left %d messages pending", pending)
	}
	last, err := uintHeader(msg, "Nats-Last-Sequence")
	if err != nil {
		return directPage{}, err
	}
	if last != page.last {
		return directPage{}, fmt.Errorf("jsstore: direct page chain ended at %d, not %d", last, page.last)
	}
	upTo, err := uintHeader(msg, "Nats-UpTo-Sequence")
	if err != nil {
		return directPage{}, err
	}
	if upTo < page.last {
		return directPage{}, fmt.Errorf("jsstore: direct page upTo %d is below sequence %d", upTo, page.last)
	}
	page.upTo = upTo
	for key, entry := range page.entries {
		entry.UpTo = upTo
		page.entries[key] = entry
	}
	return page, nil
}

func (b *Bucket) entry(msg *nats.Msg, keys []string, previous uint64) (rolelease.Entry, error) {
	if got := msg.Header.Get("Nats-Stream"); got != b.stream {
		return rolelease.Entry{}, fmt.Errorf("jsstore: direct answer names stream %q, not %q", got, b.stream)
	}
	subject := msg.Header.Get("Nats-Subject")
	key, ok := strings.CutPrefix(subject, b.prefix)
	if !ok || !slices.Contains(keys, key) {
		return rolelease.Entry{}, fmt.Errorf("jsstore: direct answer names unrequested subject %q", subject)
	}
	revision, err := uintHeader(msg, "Nats-Sequence")
	if err != nil {
		return rolelease.Entry{}, err
	}
	if revision <= previous {
		return rolelease.Entry{}, fmt.Errorf("jsstore: direct answer %d is not after %d", revision, previous)
	}
	if _, err := uintHeader(msg, "Nats-Num-Pending"); err != nil {
		return rolelease.Entry{}, err
	}
	if chain := msg.Header.Get("Nats-Last-Sequence"); chain != strconv.FormatUint(previous, 10) {
		return rolelease.Entry{}, fmt.Errorf("jsstore: direct answer %d broke chain %q (want %d)", revision, chain, previous)
	}
	deleted, err := markerOf(msg.Header.Get("KV-Operation"))
	if err != nil {
		return rolelease.Entry{}, err
	}
	return rolelease.Entry{Key: key, Value: slices.Clone(msg.Data), Revision: revision, Deleted: deleted}, nil
}

func markerOf(operation string) (bool, error) {
	switch operation {
	case "":
		return false, nil
	case "DEL", "PURGE":
		return true, nil
	}
	return false, fmt.Errorf("jsstore: %q is no key-value operation", operation)
}

func (b *Bucket) listedEntry(ctx context.Context, key string, fence uint64) (rolelease.Entry, bool, error) {
	if b.directGets {
		for range 3 {
			page, err := b.direct(ctx, stampKeys([]string{key}))
			switch {
			case err != nil && !errors.Is(err, rolelease.ErrNotFound):
				return rolelease.Entry{}, false, err
			case err == nil && page.upTo < fence:
				continue
			case err == nil:
				if entry, held := page.entries[key]; held {
					return entry, true, nil
				}
			}
			read, _, err := b.connection.readSubject(ctx, b.stream, b.subject(key), fence)
			if err != nil {
				return rolelease.Entry{}, false, err
			}
			if !read.Listed {
				return rolelease.Entry{}, false, nil
			}
		}
		return rolelease.Entry{}, false, fmt.Errorf("jsstore: listed key %s was neither read nor confirmed absent at or above %d", key, fence)
	}
	read, last, err := b.connection.readSubject(ctx, b.stream, b.subject(key), fence)
	if err != nil {
		return rolelease.Entry{}, false, err
	}
	if !read.Listed {
		return rolelease.Entry{}, false, nil
	}
	if read.Marker {
		return rolelease.Entry{Key: key, Revision: read.Seq, Deleted: true, UpTo: last}, true, nil
	}
	msg, err := b.connection.get(ctx, b.stream, getRequest{Sequence: read.Seq})
	if err != nil {
		return rolelease.Entry{}, false, err
	}
	entry, err := b.entryOfMessage(key, msg, last)
	return entry, err == nil, err
}
