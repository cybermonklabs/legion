//go:build natslive

package store_test

import (
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestEveryStoredFanoutMarkerHasAnEmptyBodyWithinItsCapacity(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	src := w.storedSource(t, w.source(t, 0))
	var storedMaxBytes func(int) (int, error)
	var counts map[string]topology.FanoutCount
	for _, kind := range topology.FanoutPersistedKinds() {
		if kind.Store == native.MailboxStream && kind.Form == native.SessionMailboxPrefix+"<sid>.<ctx>" {
			storedMaxBytes, counts = kind.StoredMaxBytes, kind.Counts
		}
	}
	if storedMaxBytes == nil {
		t.Fatal("the mailbox marker inventory has no complete stored-record bound")
	}
	if len(listenerwire.FanoutMarkerKinds) == 0 {
		t.Fatal("FanoutMarkerKinds names no marker kind")
	}
	for _, contextCap := range []int{1, 8, native.SessionContextsMaxIDs} {
		t.Run("cap="+strconv.Itoa(contextCap), func(t *testing.T) {
			cw, err := owner.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: contextCap})
			if err != nil {
				t.Fatalf("the marker writer at context cap %d: %v", contextCap, err)
			}
			bound, err := storedMaxBytes(contextCap)
			if err != nil || bound != 6843+65*contextCap {
				t.Fatalf("the marker inventory's bound at cap %d is %d, %v; want %d", contextCap, bound, err, 6843+65*contextCap)
			}
			seen := map[string]bool{}
			for i, kind := range listenerwire.FanoutMarkerKinds {
				if kind == native.MarkerTerm {
					continue
				}
				ctx := ctxN(contextCap*100 + i + 1)
				mailbox := mailboxOf(t, strings.Repeat("s", native.NativeSessionIDMaxBytes), ctx)
				marker := store.Marker{Kind: kind, Mailbox: mailbox}
				switch kind {
				case native.MarkerRegistration:
					marker.Registration = src.Position()
					marker.RegistrationOrigin, marker.RegistrationRevision = recordsOrigin, 1
				case native.MarkerRebuildComplete:
					marker.RecoveryID = "restore-marker-capacity"
				case native.GapKindContextUnknown:
					marker.GapContext, marker.GapLoss = ctx, strings.Repeat("d", 64)
				default:
					marker.Gap = src.Position()
				}
				before, err := w.ops.Leader(native.MailboxStream).StreamStatus(testnats.Context(t), native.MailboxStream, "")
				if err != nil {
					t.Fatalf("read mailbox bytes before the %s marker: %v", kind, err)
				}
				seq, err := cw.StoreMarker(testnats.Context(t), marker)
				if err != nil {
					t.Fatalf("store the %s marker at cap %d: %v", kind, contextCap, err)
				}
				messages := w.messagesOn(t, native.MailboxStream, mailbox)
				if len(messages) != 2 || messages[1].Sequence != seq {
					t.Fatalf("the %s marker's new mailbox holds %d messages, want its term marker and requested marker ending at %d", kind, len(messages), seq)
				}
				var stored uint64
				for j, msg := range messages {
					header := natsgo.Header(msg.Header)
					got := header.Get(native.HeaderMarker)
					if got == native.MarkerGap {
						got = header.Get(native.HeaderGapKind)
					}
					want := native.MarkerTerm
					if j == 1 {
						want = kind
					}
					if got != want {
						t.Errorf("the %s marker's mailbox message %d has kind %q, want %q", kind, j, got, want)
					}
					seen[got] = true
					if len(msg.Data) != 0 {
						t.Errorf("the stored %s marker at cap %d has %d body bytes, want none", got, contextCap, len(msg.Data))
					}
					// nats-server's file store keeps a message with a header as 22 + subject + 4 +
					// header + body + 8 bytes (fileStoreMsgSize).
					size := uint64(22 + len(msg.Subject) + 4 + headerBlockBytes(t, header) + len(msg.Data) + 8)
					if size > uint64(bound) {
						t.Errorf("the stored %s marker at cap %d takes %d complete stored bytes, past %d", got, contextCap, size, bound)
					}
					stored += size
				}
				after, err := w.ops.Leader(native.MailboxStream).StreamStatus(testnats.Context(t), native.MailboxStream, "")
				if err != nil {
					t.Fatalf("read mailbox bytes after the %s marker: %v", kind, err)
				}
				if after.Bytes < before.Bytes || after.Bytes-before.Bytes != stored {
					t.Errorf("storing the %s marker changed the stream from %d to %d bytes, want %d complete stored bytes for its term and requested markers", kind, before.Bytes, after.Bytes, stored)
				}
			}
			for _, kind := range listenerwire.FanoutMarkerKinds {
				if !seen[kind] {
					t.Errorf("no stored %s marker was measured at context cap %d", kind, contextCap)
				}
				if counts[kind] == "" {
					t.Errorf("the stored %s marker kind has no count term in the mailbox marker inventory", kind)
				}
			}
			mailbox := mailboxOf(t, sid(0), ctxN(contextCap*100+99))
			if _, err := cw.StoreMarker(testnats.Context(t), store.Marker{Kind: "not-a-marker", Mailbox: mailbox}); err == nil {
				t.Error("the writer accepted an unknown marker kind")
			}
			if messages := w.messagesOn(t, native.MailboxStream, mailbox); len(messages) != 0 {
				t.Errorf("the refused marker stored %d messages, want none", len(messages))
			}
		})
	}
}
