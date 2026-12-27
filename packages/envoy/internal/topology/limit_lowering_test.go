package topology_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const limitedValueBytes = 16 << 10

func limitedValue(subject string) []byte {
	return bytes.Repeat([]byte(subject[len(subject)-1:]), limitedValueBytes)
}

type limitedStore struct {
	*hub
	name  string
	first uint64
	held  []string
}

func (s *limitedStore) write(t *testing.T, subject string) error {
	t.Helper()
	return testnats.AwaitWrite(t, "a write of "+subject, func(ctx context.Context) error {
		_, err := s.admin.Publish(subject, limitedValue(subject), nats.Context(ctx))
		return err
	})
}

func (s *limitedStore) takes(t *testing.T, subject string) {
	t.Helper()
	if err := s.write(t, subject); err != nil {
		t.Fatalf("write %s: %v, want it stored", subject, err)
	}
	s.held = append(s.held, subject)
}

func (s *limitedStore) refuses(t *testing.T, subject, reason string) {
	t.Helper()
	err := s.write(t, subject)
	var answer *nats.APIError
	if !errors.As(err, &answer) || answer.ErrorCode != 10077 || answer.Description != reason {
		t.Fatalf("write %s: %v, want nats-server's full-store refusal (10077, %s)", subject, err, reason)
	}
}

// A member shows a stream's new limits before its store enforces them (updateWithAdvisory in
// nats-server's stream.go), so a read after the update alone could precede a deletion.
func (s *limitedStore) limit(t *testing.T, change func(*nats.StreamConfig)) {
	t.Helper()
	s.updateStream(t, s.name, change)
	s.cluster.AwaitStreamApplied(t, server.DEFAULT_GLOBAL_ACCOUNT, s.name)
}

func (s *limitedStore) holdsAll(t *testing.T) {
	t.Helper()
	state, last := s.streamInfo(t, s.name).State, s.first+uint64(len(s.held))-1
	if state.FirstSeq != s.first || state.LastSeq != last || state.Msgs != uint64(len(s.held)) {
		t.Fatalf("stream %s holds %d messages from sequence %d to %d, want %d from %d to %d",
			s.name, state.Msgs, state.FirstSeq, state.LastSeq, len(s.held), s.first, last)
	}
	ctx := testwait.Context(t)
	for i, subject := range s.held {
		seq := s.first + uint64(i)
		msg, err := s.admin.GetMsg(s.name, seq, nats.Context(ctx))
		if err != nil {
			t.Fatalf("read sequence %d of stream %s: %v", seq, s.name, err)
		}
		if msg.Subject != subject || !bytes.Equal(msg.Data, limitedValue(subject)) {
			t.Fatalf("sequence %d of stream %s holds %d bytes on %s, want the value written on %s", seq, s.name, len(msg.Data), msg.Subject, subject)
		}
	}
}

func makeLimitedStream(t *testing.T, h *hub, name string, copies int) (stream, prefix string) {
	t.Helper()
	config := *plainRow(name, 0).Stream
	config.Replicas = copies
	h.cluster.CreateStream(t, config)
	prefix = "test." + name + "."
	h.cluster.AwaitStream(t, name, prefix+"settled")
	return name, prefix
}

func makeLimitedBucket(t *testing.T, h *hub, name string, copies int) (stream, prefix string) {
	t.Helper()
	conn := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(conn.Close)
	h.cluster.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: name, Storage: nats.FileStorage, Replicas: copies})
	return "KV_" + name, testnats.KVSubject(name, "")
}

// Lowering a limit under live writers is safe only while nats-server deletes to meet a limit under
// DiscardOld alone (enforceMsgLimit and enforceBytesLimit in its filestore.go). The DiscardOld
// rows show that the same lowering does delete there.
func TestLoweringALimitOfAStoreThatRefusesWhenFullDeletesNothing(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	const full, lowered = 6, 3
	for _, kind := range []struct {
		name string
		make func(t *testing.T, h *hub, name string, copies int) (stream, prefix string)
	}{
		{"stream", makeLimitedStream},
		{"bucket", makeLimitedBucket},
	} {
		for _, limit := range []struct {
			name, refusal string
			set           func(config *nats.StreamConfig, records, recordBytes int64)
		}{
			{"max_bytes", "maximum bytes exceeded", func(c *nats.StreamConfig, records, recordBytes int64) { c.MaxBytes = records * recordBytes }},
			{"max_msgs", "maximum messages exceeded", func(c *nats.StreamConfig, records, _ int64) { c.MaxMsgs = records }},
		} {
			for _, copies := range []int{1, 3} {
				for _, discard := range []nats.DiscardPolicy{nats.DiscardNew, nats.DiscardOld} {
					name := fmt.Sprintf("%s_%s_%d_%s", kind.name, limit.name, copies, discard)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						stream, prefix := kind.make(t, h, name, copies)
						subject := func(n int) string { return fmt.Sprintf("%s%d", prefix, n) }
						s := &limitedStore{hub: h, name: stream, first: 1}
						for n := range full {
							s.takes(t, subject(n))
						}
						h.cluster.AwaitStreamStored(t, server.DEFAULT_GLOBAL_ACCOUNT, stream, copies, full)
						made := h.streamInfo(t, stream)
						if made.Config.Discard != nats.DiscardNew {
							t.Fatalf("stream %s was made with %s, want %s", stream, made.Config.Discard, nats.DiscardNew)
						}
						recordBytes := int64(made.State.Bytes) / full
						limitTo := func(records int64) {
							t.Helper()
							s.limit(t, func(c *nats.StreamConfig) {
								c.Discard = discard
								limit.set(c, records, recordBytes)
							})
						}

						limitTo(full)
						if discard == nats.DiscardOld {
							limitTo(lowered)
							s.first, s.held = 1+full-lowered, s.held[full-lowered:]
							s.holdsAll(t)
							return
						}
						s.refuses(t, subject(full), limit.refusal)

						limitTo(lowered)
						for member := range copies {
							if copies > 1 {
								h.cluster.MoveAgreedStreamLeader(t, stream, member)
							}
							s.holdsAll(t)
							s.refuses(t, subject(full), limit.refusal)
						}

						// Over its limit, an unreplicated store still takes a value no larger than the
						// one it replaces where each subject keeps one (storeRawMsg in nats-server's
						// filestore.go). A replicated stream's leader refuses it before its store sees
						// it (checkMsgHeadersPreClusteredProposal in jetstream_batching.go).
						if kind.name == "bucket" && copies == 1 {
							s.takes(t, subject(0))
							s.first, s.held = s.first+1, s.held[1:]
						} else {
							s.refuses(t, subject(0), limit.refusal)
						}
						s.holdsAll(t)

						limitTo(full + 1)
						s.takes(t, subject(full))
						s.holdsAll(t)
					})
				}
			}
		}
	}
}
