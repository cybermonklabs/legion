//go:build natslive

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type cachedMailboxRecords map[string]listenerwire.RecoveryChain

func (r cachedMailboxRecords) Read(_ context.Context, stream string) (listenerwire.RecoveryChain, error) {
	return r[stream], nil
}

func TestAMailboxIdentityReadingWithNoLeaderStoresNothing(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	records := cachedMailboxRecords{}
	for _, stream := range []string{bus.Stream, native.MailboxStream, stateStream} {
		chain, err := store.StreamRecords(&bus.Client{Conn: js.Conn()}).Read(testnats.Context(t), stream)
		if err != nil {
			t.Fatal(err)
		}
		records[stream] = chain
	}
	subject := "$JS.API.STREAM.INFO." + native.MailboxStream
	recorded := proxy.RecordAnswers(subject, "{}")
	if _, err := js.Conn().RequestWithContext(testnats.Context(t), subject, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(recorded.Answers()[0].Data, &info); err != nil {
		t.Fatal(err)
	}
	cluster := info["cluster"].(map[string]any)
	delete(cluster, "leader")
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	leaderless := proxy.StaleAnswers(subject, "{}", 1, testnats.Answer{Data: data})
	if _, err := a.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: contextCap, Records: records}); !errors.Is(err, store.ErrNoMailboxIdentity) {
		t.Fatalf("the writer whose mailbox identity answer names no leader: %v, want ErrNoMailboxIdentity", err)
	}
	fanouttest.RequireReplaced(t, "the mailbox identity reading with no leader", leaderless)
	if got := w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid(0), ctxN(1))); len(got) != 0 {
		t.Fatalf("the undecided identity wrote %d mailbox messages, want none", len(got))
	}
}
