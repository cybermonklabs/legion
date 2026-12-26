//go:build natslive

package scan

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnEndedUnreadHoldPurgesNoRegistrationWriterOrRebuildDebt(t *testing.T) {
	seq := uint64(7)
	for _, row := range []struct {
		name   string
		value  listenerwire.FanoutContextState
		purged bool
	}{
		{name: "only the unread hold", purged: true},
		{name: "registration origin", value: listenerwire.FanoutContextState{RegistrationOrigin: "origin"}},
		{name: "registration revision", value: listenerwire.FanoutContextState{RegistrationRevision: &seq}},
		{name: "rebuild stream", value: listenerwire.FanoutContextState{RebuildEndStreamID: "notifications"}},
		{name: "rebuild boundary", value: listenerwire.FanoutContextState{RebuildEndSeq: &seq}},
		{name: "rebuild recovery ids", value: listenerwire.FanoutContextState{RebuildEndRecoveryIDs: []string{"mailboxes", "notifications"}}},
		{name: "writer source", value: listenerwire.FanoutContextState{WriterStreamID: "notifications"}},
		{name: "writer start", value: listenerwire.FanoutContextState{WriterStartSeq: &seq}},
		{name: "writer mailbox", value: listenerwire.FanoutContextState{WriterMailboxStreamID: "mailboxes"}},
		{name: "writer first", value: listenerwire.FanoutContextState{WriterFirstSeq: &seq}},
		{name: "writer last", value: listenerwire.FanoutContextState{WriterLastSeq: &seq}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := protocol.ContextKey{Session: "ses_debt", Context: "context"}
			row.value.HoldStreamID, row.value.HoldSeq = "notifications", &seq
			p := &Partition{
				partition: 1,
				saved:     saved{contexts: map[protocol.ContextKey]listenerwire.FanoutContextState{key: row.value}},
				holds:     map[string]*sessionHold{key.Session: {values: map[string]listenerwire.FanoutContextState{key.Context: {}}}},
			}
			changed, next, err := p.changes(protocol.State{}, seq)
			if err != nil {
				t.Fatal(err)
			}
			value, changedKey := changed[store.ContextPrefix(1)+key.Session+"."+key.Context]
			_, retained := next.contexts[key]
			if purged := changedKey && value == nil; purged != row.purged || retained == row.purged {
				t.Fatalf("purged %t, retained %t; want purged %t and retained %t", purged, retained, row.purged, !row.purged)
			}
		})
	}
}
