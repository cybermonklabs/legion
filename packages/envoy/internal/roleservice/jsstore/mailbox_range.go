package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// MailboxRange contains the matching retained copies from the opening FirstSequence through
// ThroughSequence, certified against the leader's complete retained and deleted sequence state.
// An empty Copies slice proves no matching retained copy only within that fixed interval.
// This is storage evidence, not permission to import, advance or delete a copy.
type MailboxRange struct {
	StreamID        string
	Created         time.Time
	FirstSequence   uint64
	ThroughSequence uint64
	Copies          []rolelease.MailboxCopy
}

type mailboxRangePage struct {
	streamPage
	State struct {
		FirstSeq   *uint64   `json:"first_seq"`
		LastSeq    *uint64   `json:"last_seq"`
		Messages   *uint64   `json:"messages"`
		NumDeleted int       `json:"num_deleted"`
		Deleted    []uint64  `json:"deleted"`
		Lost       *struct{} `json:"lost"`
	} `json:"state"`
}

type mailboxRangeEvidence struct {
	MailboxRange
	lastSequence uint64
	deleted      []uint64
}

// Range reads every retained sequence through the supplied fixed upper bound on the captured
// connection. Filters use bus filter syntax and match stored subjects; no filters selects all.
// Unrelated appends and deleted sequences above the bound do not require a quiet stream.
// Only complete leader deletion evidence permits skipping a sequence. Any error returns zero
// evidence without retrying, including an unavailable retained body or a changed fixed interval.
func (m *Mailbox) Range(ctx context.Context, through uint64, filters ...string) (MailboxRange, error) {
	if through > native.JSONSequenceMax {
		return MailboxRange{}, fmt.Errorf("jsstore: mailbox range boundary %d exceeds the JSON sequence bound", through)
	}
	patterns := make([][]string, len(filters))
	for i, filter := range filters {
		if err := bus.CheckFilterSubject(filter); err != nil {
			return MailboxRange{}, err
		}
		patterns[i] = strings.Split(filter, ".")
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return MailboxRange{}, err
	}
	defer done()
	before, err := m.rangeEvidence(ctx, through)
	if err != nil {
		return MailboxRange{}, err
	}
	var copies []rolelease.MailboxCopy
	deleted := 0
	for sequence := before.FirstSequence; sequence != 0 && sequence <= through; sequence++ {
		if deleted < len(before.deleted) && before.deleted[deleted] == sequence {
			deleted++
			continue
		}
		msg, err := m.connection.get(ctx, m.stream, getRequest{Sequence: sequence})
		if errors.Is(err, rolelease.ErrNotFound) {
			return MailboxRange{}, fmt.Errorf("jsstore: retained mailbox sequence %d is unavailable: %v", sequence, err)
		}
		if err != nil {
			return MailboxRange{}, fmt.Errorf("jsstore: read retained mailbox sequence %d: %w", sequence, err)
		}
		if msg.Sequence != sequence {
			return MailboxRange{}, fmt.Errorf("jsstore: mailbox range requested sequence %d but leader answered %d", sequence, msg.Sequence)
		}
		if err := literal(msg.Subject); err != nil {
			return MailboxRange{}, err
		}
		copy, err := m.copyOf(msg)
		if err != nil {
			return MailboxRange{}, err
		}
		matches := len(patterns) == 0
		if !matches {
			tokens := strings.Split(msg.Subject, ".")
			matches = slices.ContainsFunc(patterns, func(pattern []string) bool {
				return bus.TokensContain(pattern, tokens)
			})
		}
		if matches {
			copies = append(copies, copy)
		}
	}
	closing, err := m.rangeEvidence(ctx, through)
	if err != nil {
		return MailboxRange{}, err
	}
	if err := m.connection.attempt.Err(); err != nil {
		return MailboxRange{}, err
	}
	if err := ctx.Err(); err != nil {
		return MailboxRange{}, err
	}
	openingFirst, closingFirst := before.FirstSequence, closing.FirstSequence
	if openingFirst == 0 {
		openingFirst = through + 1
	}
	if closingFirst == 0 {
		closingFirst = through + 1
	}
	if closing.StreamID != before.StreamID || !closing.Created.Equal(before.Created) ||
		closing.lastSequence < before.lastSequence || min(openingFirst, through+1) != min(closingFirst, through+1) ||
		!slices.Equal(before.deleted, closing.deleted) {
		return MailboxRange{}, fmt.Errorf("jsstore: mailbox range history or retained sequences changed through %d", through)
	}
	before.Copies = copies
	return before.MailboxRange, nil
}

func (m *Mailbox) rangeEvidence(ctx context.Context, through uint64) (mailboxRangeEvidence, error) {
	page, err := m.connection.detailedInfo(ctx, m.stream)
	if err != nil {
		return mailboxRangeEvidence{}, err
	}
	id := page.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" || id != m.streamID || page.Created.IsZero() || page.Offset != 0 || page.Total != 0 || page.Limit != 0 ||
		page.State.FirstSeq == nil || page.State.LastSeq == nil || page.State.Messages == nil || page.State.Lost != nil {
		return mailboxRangeEvidence{}, fmt.Errorf("jsstore: incomplete mailbox range identity, creation or sequence evidence for %s", m.stream)
	}
	first, last, messages := *page.State.FirstSeq, *page.State.LastSeq, *page.State.Messages
	if last < through || last > native.JSONSequenceMax || first > last+1 || page.State.NumDeleted < 0 ||
		page.State.NumDeleted != len(page.State.Deleted) {
		return mailboxRangeEvidence{}, fmt.Errorf("jsstore: inconsistent mailbox range bounds or deleted count for %s", m.stream)
	}
	if messages == 0 {
		if (first != last+1 && (first != 0 || last != 0)) || len(page.State.Deleted) != 0 {
			return mailboxRangeEvidence{}, fmt.Errorf("jsstore: inconsistent empty mailbox range evidence for %s", m.stream)
		}
	} else {
		if first == 0 || first > last || messages > last-first+1 || uint64(len(page.State.Deleted)) != last-first+1-messages {
			return mailboxRangeEvidence{}, fmt.Errorf("jsstore: incomplete retained and deleted mailbox sequence evidence for %s", m.stream)
		}
		slices.Sort(page.State.Deleted)
		var previous uint64
		for _, sequence := range page.State.Deleted {
			if sequence <= first || sequence > last || sequence == previous {
				return mailboxRangeEvidence{}, fmt.Errorf("jsstore: invalid deleted mailbox sequence %d for %s", sequence, m.stream)
			}
			previous = sequence
		}
	}
	end, found := slices.BinarySearch(page.State.Deleted, through)
	if found {
		end++
	}
	return mailboxRangeEvidence{
		MailboxRange: MailboxRange{StreamID: id, Created: page.Created, FirstSequence: first, ThroughSequence: through},
		lastSequence: last, deleted: page.State.Deleted[:end],
	}, nil
}

func (c *connection) detailedInfo(ctx context.Context, stream string) (mailboxRangePage, error) {
	msg, err := c.request(ctx, &nats.Msg{
		Subject: "$JS.API.STREAM.INFO." + stream, Data: []byte(`{"deleted_details":true}`),
	})
	if err != nil {
		return mailboxRangePage{}, err
	}
	var page mailboxRangePage
	if err := json.Unmarshal(msg.Data, &page); err != nil {
		return mailboxRangePage{}, fmt.Errorf("jsstore: decode stream %s detailed info: %w", stream, err)
	}
	if err := c.checkInfo(stream, page.streamPage); err != nil {
		return mailboxRangePage{}, err
	}
	return page, nil
}
