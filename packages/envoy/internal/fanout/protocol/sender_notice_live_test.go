//go:build natslive

package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func senderNoticeBody(t *testing.T, sender string) []byte {
	t.Helper()
	letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: "INFRA/reviewer", Key: "notice-key",
		Copy: contracts.Envelope{
			EventID: "source-event", Source: "agent", SourceSession: sender, PayloadSummary: "a role message",
		},
		KeptAt: at(1), DroppedAt: at(2), Drop: rolenotice.Drop{Reason: rolenotice.Expired},
	}, "role-expired:source-event:notice")
	body, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("encode the sender notice: %v", err)
	}
	return body
}

func TestSenderNoticesUseTheSharedDecoderAtCurrentAndHistoricalPositions(t *testing.T) {
	for _, sender := range []string{"ses_sender", strings.Repeat("s", native.NativeSessionIDMaxBytes)} {
		name := "short sender"
		if len(sender) == native.NativeSessionIDMaxBytes {
			name = "longest sender"
		}
		t.Run(name, func(t *testing.T) {
			body := senderNoticeBody(t, "ses_other")
			bound := rolenotice.MaxBody(sender)
			if len(body) > bound {
				t.Fatalf("the fixture has %d bytes before padding, past the decoder's bound %d", len(body), bound)
			}
			atBound := append(slices.Clone(body), bytes.Repeat([]byte(" "), bound-len(body))...)
			unsupported := bytes.Replace(body, []byte(`"source":"envoy"`), []byte(`"source":"unsupported"`), 1)
			if _, err := rolenotice.DecodeSenderNotice(contracts.KeptSessionSubjectPrefix+"INFRA."+sender, atBound); err != nil {
				t.Fatalf("the exact-bound fixture is not accepted by the shared decoder: %v", err)
			}
			rows := []struct {
				name    string
				body    []byte
				refused bool
			}{
				{name: "valid envelope", body: body},
				{name: "exactly the decoder bound", body: atBound},
				{name: "malformed JSON", body: []byte(`{"event_id":`), refused: true},
				{name: "one byte past the decoder bound", body: append(slices.Clone(atBound), ' '), refused: true},
				{name: "unsupported envelope source", body: unsupported, refused: true},
				{name: "incomplete envelope", body: []byte(`{"event_id":"incomplete"}`), refused: true},
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					p := onePartition(t, protocol.Config{})
					first := newContext(t, sender, ctxID(1), scope("INFRA"))
					second := newContext(t, sender, ctxID(2), scope("LEGION"))
					step(t, p, first.register(1))
					step(t, p, second.register(2))
					step(t, p, registration(t, 3, "ses_other", ctxID(3), scope("INFRA"), ">"))
					src := protocol.Source{
						StreamID: streamA, Seq: 10, StoredAt: at(10),
						Subject: contracts.KeptSessionSubjectPrefix + "INFRA." + sender,
						Header:  map[string][]string{native.HeaderOriginSubject: {contracts.AgentSubject("INFRA", "ses_other")}},
						Data:    row.body,
					}
					check := func(t *testing.T, result protocol.Result) {
						t.Helper()
						if result.Class != protocol.ClassSenderNotice || result.Pending != nil {
							t.Fatalf("the notice has class %s and pending %+v, want a decided sender notice", result.Class, result.Pending)
						}
						if row.refused {
							if !errors.Is(result.Unreadable, rolenotice.ErrMalformed) || len(result.Writes) != 0 || len(result.ContextLost) != 0 {
								t.Fatalf("a refused notice owes %+v with unreadable %v and lost contexts %v, want no writes and the shared refusal", result.Writes, result.Unreadable, result.ContextLost)
							}
							return
						}
						if result.Unreadable != nil {
							t.Fatalf("a valid notice was refused: %v", result.Unreadable)
						}
						if got := copiedTo(result.Writes, nil); !slices.Equal(got, []string{sender + "/" + ctxID(1), sender + "/" + ctxID(2)}) {
							t.Fatalf("the notice is copied to %q, want only both contexts of its subject's sender", got)
						}
						for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
							if !w.Settling || w.OriginProject != "INFRA" {
								t.Errorf("the notice's copy is settling %t with project %q, want settling with INFRA", w.Settling, w.OriginProject)
							}
						}
					}
					t.Run("current", func(t *testing.T) { check(t, step(t, p, src)) })
					if got := p.State().Applied; got != src.Position() {
						t.Fatalf("the decided source leaves the partition at %+v, want %+v", got, src.Position())
					}
					following := src
					following.Seq, following.Data = 11, body
					if result := step(t, p, following); result.Unreadable != nil || len(writesOf(result.Writes, protocol.WriteCopy)) != 2 {
						t.Fatalf("a valid notice after the decided source owes %+v, want both sender copies", result)
					}
					later := []protocol.Source{first.retire(20), second.retire(21)}
					for _, rec := range later {
						step(t, p, rec)
					}
					t.Run("historical", func(t *testing.T) {
						before := p.State().Applied
						result, err := p.DecideAt(src, later)
						if err != nil {
							t.Fatalf("decide the historical notice: %v", err)
						}
						check(t, result)
						if got := p.State().Applied; got != before {
							t.Fatalf("the historical decision moved the partition to %+v, want %+v", got, before)
						}
					})
				})
			}
		})
	}
}
