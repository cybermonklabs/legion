//go:build natslive

package store_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A registered context's stored state names its registration marker: the id native.FanoutMarkerID
// derives from the state's cut_stream_id and cut, its registration_origin and registration_revision,
// the mailbox and the identity of ENVOY_NOTIFICATIONS is the Nats-Msg-Id of the marker the
// registration stored in its mailbox, so a rebuild can store that marker again from the state
// alone. Partition 1's routed owner decides the registration and commits; the context's key holds
// all three fields, and the id they derive is the stored marker's.
func TestARegisteredContextsStoredStateNamesItsRegistrationMarker(t *testing.T) {
	w := startWorld(t)
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config { return cfg })
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit partition 1: %v", err)
	}
	key := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
	data, _, ok := w.stateAt(t, key)
	if !ok {
		t.Fatalf("partition 1 holds no state of %s", key)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](data)
	if err != nil {
		t.Fatalf("decode %s: %v", key, err)
	}
	if value.Cut == nil || value.CutStreamID == "" || value.RegistrationOrigin == "" || value.RegistrationRevision == nil {
		t.Fatalf("the registered context's state holds the cut %v, cut_stream_id %q, registration_origin %q and registration_revision %v; want all four", value.Cut, value.CutStreamID, value.RegistrationOrigin, value.RegistrationRevision)
	}
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	want, err := native.FanoutMarkerID(native.FanoutMarker{
		Kind: native.MarkerRegistration, MailboxSubject: mailbox,
		SourceStreamID: value.CutStreamID, SourceSeq: *value.Cut,
		RegistrationOrigin: value.RegistrationOrigin, RegistrationRevision: *value.RegistrationRevision,
		NotificationsStreamID: w.streamID(t, bus.Stream), FencePartition: 1,
	})
	if err != nil {
		t.Fatalf("the marker id of the state's fields: %v", err)
	}
	var stored []string
	for _, msg := range w.mailboxItems(t, mailbox) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) != native.MarkerRegistration {
			continue
		}
		id, _, _ := strings.Cut(strings.TrimPrefix(header.Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix), ":")
		stored = append(stored, id)
	}
	if len(stored) != 1 || stored[0] != want {
		t.Fatalf("the mailbox holds the registration markers %q, want the one the state names, %s", stored, want)
	}
}
