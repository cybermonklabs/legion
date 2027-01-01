//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestNoNumberGapKeepsTheQualifyingCopyFloor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		copyLog    string
		copyChange uint64
		wantCopies uint64
	}{
		{"same-stay-log", "log", 1, 2},
		{"earlier-stay", "log", 0, 3},
		{"other-log", "old-log", 1, 3},
		{"no-copy", "", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			contextID := strings.Repeat("a", 64)
			var plant sync.Once
			transport := intercepted{JetStream: js}
			transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				plant.Do(func() {
					old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
					defer closeWriter(t, old)
					if tc.copyLog != "" {
						c, m := copyFor("session", contextID, 100)
						c.Change, m.LogID = tc.copyChange, tc.copyLog
						if got := send(t, old, c, m); got.Answer.Outcome != Stored {
							t.Errorf("former owner's copy: %+v", got)
							return
						}
					}
					c, m := copyFor("session", contextID, 100)
					c.Kind, c.MessageID = native.SessionLiveGap, strings.Repeat("b", 64)
					var err error
					c.Body, err = (native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, Since: 1}).Encode()
					if err != nil {
						t.Error(err)
						return
					}
					if got := send(t, old, c, m); got.Answer.Outcome != Stored {
						t.Errorf("former owner's no-number gap: %+v", got)
					}
				})
				return js.PublishMsg(ctx, msg, opts...)
			}
			w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
			defer closeWriter(t, w)
			c, m := copyFor("session", contextID, 40)
			got := send(t, w, c, m)
			info, err := reads.StreamInfo("ENVOY_MAILBOXES")
			if err != nil {
				t.Fatal(err)
			}
			want := Stored
			if tc.name == "same-stay-log" {
				want = HeldBack
			}
			if got.Answer.Outcome != want || info.State.Msgs != tc.wantCopies {
				t.Fatalf("no-number gap lost or invented a copy floor: result=%+v messages=%d want=%d", got, info.State.Msgs, tc.wantCopies)
			}
			if want == HeldBack && (got.Answer.Seq != 1 || got.Header.LogSeq != 100 || got.Header.Kind == native.SessionLiveGap) {
				t.Fatalf("fallback did not name the earlier qualifying copy: %+v", got)
			}
		})
	}
}

func TestFloorGivesNoNumberWhereTheChainBreaks(t *testing.T) {
	const own, other = native.SessionMailboxPrefix + "session.context", native.SessionMailboxPrefix + "other.context"
	entry := func(subject string, seq, before, logSeq uint64, kind string) *nats.RawStreamMsg {
		lines, err := native.CopyHeader{MailboxID: "mailbox", MailboxBefore: before, LogID: "log", LogSeq: logSeq, ListSeq: 1, MessageID: strings.Repeat("b", 64), Kind: kind, LogTime: 1, Change: 1}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return &nats.RawStreamMsg{Subject: subject, Sequence: seq, Header: nats.Header(lines), Time: time.Unix(1, 0)}
	}
	word, message := native.SessionMailCopyKindProjectRemoved, native.SessionMailCopyKindMessage
	unreadable := entry(own, 5, 0, 20, message)
	unreadable.Header = nats.Header{}
	refused := errors.New("refused")
	for _, tc := range []struct {
		name    string
		before  uint64
		below   *nats.RawStreamMsg
		err     error
		want    uint64
		refused bool
	}{
		{"an earlier message", 5, entry(own, 5, 0, 20, message), nil, 20, false},
		{"nothing", 5, nil, nats.ErrMsgNotFound, 10, false},
		{"an entry that the server does not give", 5, nil, refused, 0, true},
		{"an entry that cannot be read", 5, unreadable, nil, 0, true},
		{"an entry of another session", 5, entry(other, 5, 0, 20, message), nil, 0, true},
		{"the entry itself", 9, nil, nats.ErrMsgNotFound, 0, true},
	} {
		floor, gaps, err := Floor(entry(own, 9, tc.before, 10, word), func(uint64) (*nats.RawStreamMsg, error) { return tc.below, tc.err })
		if (err != nil) != tc.refused || tc.err == refused && !errors.Is(err, refused) || len(gaps) != 0 {
			t.Errorf("below the newest entry stands %s: %v with %d gaps, want an error %t", tc.name, err, len(gaps), tc.refused)
			continue
		}
		if !tc.refused && (floor == nil || floor.Header.LogSeq != tc.want) {
			t.Errorf("below the newest entry stands %s: the number of %+v, want %d", tc.name, floor, tc.want)
		}
	}
}
