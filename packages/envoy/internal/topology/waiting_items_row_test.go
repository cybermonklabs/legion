package topology_test

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const waitingStream = "KV_envoy_waiting_items"

func waitingSubject(key string) string { return "$KV.envoy_waiting_items." + key }

func storedText(t *testing.T, h *hub, key string) (string, uint64) {
	t.Helper()
	held, err := h.admin.GetLastMsg(waitingStream, waitingSubject(key))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return "", 0
	}
	if err != nil {
		t.Fatalf("read the item %s: %v", key, err)
	}
	return string(held.Data), held.Sequence
}

// Applied alone on an empty three-member hub, the row makes a store that takes each item once and gives none up but by
// the delete of that one item. A client opens it as a bucket. The byte limit stands at a few items for the test.
func TestTheWaitingItemsRowKeepsEachItemOnceUntilItsDelete(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, waitingStream)
	row.Stream.MaxBytes = 1024
	h := startHub(t)
	if changes := h.applied(t, []topology.Store{row}); !slices.Equal(changes, []reconcile.Change{{Stream: waitingStream}}) {
		t.Fatalf("the apply returned %v, want the store made alone", changes)
	}
	kv, err := h.admin.KeyValue("envoy_waiting_items")
	if err != nil {
		t.Fatalf("open the applied stream as the bucket envoy_waiting_items: %v", err)
	}

	const writers = 8
	stored := make(chan uint64, writers)
	var racing sync.WaitGroup
	for range writers {
		racing.Go(func() {
			if ack, err := h.admin.Publish(waitingSubject("one"), []byte("first")); err == nil {
				stored <- ack.Sequence
			}
		})
	}
	racing.Wait()
	close(stored)
	var sequences []uint64
	for sequence := range stored {
		sequences = append(sequences, sequence)
	}
	if len(sequences) != 1 {
		t.Fatalf("%d plain publishes of one item at a time were stored at %v, want one", writers, sequences)
	}

	if _, err := kv.Create("one", []byte("second")); !errors.Is(err, nats.ErrKeyExists) {
		t.Fatalf("a second create of the item returned %v, want %v", err, nats.ErrKeyExists)
	}
	for what, message := range map[string]*nats.Msg{
		"a plain publish":                 {Subject: waitingSubject("one"), Data: []byte("second")},
		"a roll-up of the item's subject": {Subject: waitingSubject("one"), Data: []byte("second"), Header: nats.Header{nats.MsgRollup: {nats.MsgRollupSubject}}},
		"a roll-up of the whole store":    {Subject: waitingSubject("two"), Data: []byte("second"), Header: nats.Header{nats.MsgRollup: {nats.MsgRollupAll}}},
	} {
		if ack, err := h.admin.PublishMsg(message); err == nil {
			t.Fatalf("%s was stored at %d over an item that waits", what, ack.Sequence)
		}
	}
	if err := h.admin.PurgeStream(waitingStream, &nats.StreamPurgeRequest{Subject: waitingSubject("one")}); err == nil {
		t.Fatal("a purge of the item's subject was taken")
	}
	if text, sequence := storedText(t, h, "one"); text != "first" || sequence != sequences[0] {
		t.Fatalf("the item reads %q at %d, want %q at %d", text, sequence, "first", sequences[0])
	}

	filled := 0
	for ; ; filled++ {
		_, err := kv.Create("fill"+string(rune('a'+filled)), make([]byte, 200))
		if err == nil {
			continue
		}
		var refused *nats.APIError
		if !errors.As(err, &refused) || refused.Description != "maximum bytes exceeded" {
			t.Fatalf("the store refused item %d with %v, want %q", filled+1, err, "maximum bytes exceeded")
		}
		break
	}
	if filled == 0 {
		t.Fatal("the store took no second item, so its limit was not reached by filling it")
	}
	if text, _ := storedText(t, h, "one"); text != "first" {
		t.Fatalf("the full store holds %q as its oldest item, want %q", text, "first")
	}

	info, err := h.admin.StreamInfo(waitingStream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		t.Fatalf("list the store: %v", err)
	}
	if got := len(info.State.Subjects); got != filled+1 || info.State.Subjects[waitingSubject("one")] != 1 {
		t.Fatalf("the list holds %v, want %d items and %s among them", info.State.Subjects, filled+1, waitingSubject("one"))
	}

	for _, key := range []string{"one", "filla"} {
		_, sequence := storedText(t, h, key)
		if err := h.admin.DeleteMsg(waitingStream, sequence); err != nil {
			t.Fatalf("delete the item %s: %v", key, err)
		}
		if text, sequence := storedText(t, h, key); sequence != 0 {
			t.Fatalf("the deleted item %s still reads %q at %d", key, text, sequence)
		}
	}
	if _, err := kv.Create("one", []byte("again")); err != nil {
		t.Fatalf("store the item again once it is gone: %v", err)
	}
}

// The control asks the private-projects store the same, whose stream answers a direct get.
func TestTheWaitingItemsStreamAnswersNoDirectGet(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	for _, row := range []struct {
		stream, subject string
		answers         bool
	}{
		{waitingStream, waitingSubject("one"), false},
		{"KV_envoy_private_projects", "$KV.envoy_private_projects.k1", true},
	} {
		h.applied(t, []topology.Store{rowNamed(t, row.stream)})
		if _, err := h.admin.Publish(row.subject, []byte("text")); err != nil {
			t.Fatalf("store %s: %v", row.subject, err)
		}
		_, err := h.api.RequestWithContext(testwait.Context(t), "$JS.API.DIRECT.GET."+row.stream+"."+row.subject, nil)
		if answered := !errors.Is(err, nats.ErrNoResponders); answered != row.answers || row.answers && err != nil {
			t.Fatalf("a direct get of %s returned %v, want an answer: %t", row.subject, err, row.answers)
		}
	}
}
