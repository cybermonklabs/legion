//go:build natslive

package copywrite

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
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
