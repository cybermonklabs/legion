//go:build natslive

package store_test

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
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

// A registered context's value without cut_stream_id, registration_origin and registration_revision,
// as an owner wrote it before these fields, resumes as written: the owner that takes the partition
// over reads it at its activation (scan's readState, through store.HeadRecords.Resume) with no
// error, the three fields empty, every other field as written, and the scope and topics read again
// from the bucket as the deciding owner held them. Partition 1's routed owner A decides a
// registration and commits; owner B's state batch stores the committed value again without the
// three fields, as a state batch stores any context's value (store.Owner.Advance); owner C then takes
// the partition over.
func TestARegisteredContextsValueWithoutItsMarkerFieldsResumesAsWritten(t *testing.T) {
	w := startWorld(t)
	o := confirmingOwnerIn(t, w)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit partition 1: %v", err)
	}
	decided, ok := o.state()
	if !ok {
		t.Fatal("A holds no state of the registered context")
	}
	key := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
	data, _, ok := w.stateAt(t, key)
	if !ok {
		t.Fatalf("partition 1 holds no state of %s", key)
	}
	written, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](data)
	if err != nil {
		t.Fatalf("decode %s: %v", key, err)
	}
	if written.CutStreamID == "" {
		t.Fatalf("A's value of the registered context names no registration marker: %s", data)
	}
	planted := written
	planted.CutStreamID, planted.RegistrationOrigin, planted.RegistrationRevision = "", "", nil
	encoded, err := listenerwire.EncodeFanout(planted)
	if err != nil {
		t.Fatalf("encode the value without the marker's fields: %v", err)
	}
	o.owner.Close()

	b, _, _ := w.acquire(t, 1, config(1, holderB))
	checkpoint, ok := w.checkpoint(t, 1)
	if !ok {
		t.Fatal("partition 1 holds no checkpoint")
	}
	if err := b.Advance(ctx, checkpoint, map[string][]byte{key: encoded}); err != nil {
		t.Fatalf("B's progress with the value without the marker's fields: %v", err)
	}
	if err := b.Checkpoint(ctx); err != nil {
		t.Fatalf("B's state batch: %v", err)
	}
	if stored, _, _ := w.stateAt(t, key); !bytes.Equal(stored, encoded) {
		t.Fatalf("B's state batch stored %s = %s, want %s", key, stored, encoded)
	}

	conn, proxy := w.rig.ConnectFanout(t, 2)
	c, err := scan.ActivateRouted(ctx, conn, routedConfig(holderC, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("C's takeover of partition 1, which resumes the value without the marker's fields: %v", err)
	}
	t.Cleanup(c.Close)
	state := c.State()
	st, ok := state.Contexts[protocol.ContextKey{Session: o.c.SID, Context: o.c.Ctx}]
	if !ok {
		t.Fatalf("C resumed no state of %s", key)
	}
	if st.CutStreamID != "" || st.RegistrationOrigin != "" || st.RegistrationRevision != 0 {
		t.Fatalf("C resumed the marker's fields %q, %q and %d from a value without them, want none", st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision)
	}
	if resumed, _ := store.ContextStateValue(st, state.Presence[o.c.SID]); !reflect.DeepEqual(resumed, planted) {
		t.Fatalf("C resumed the context as the value %+v, want the planted %+v", resumed, planted)
	}
	if !reflect.DeepEqual(st.Scope, decided.Scope) || !slices.Equal(st.Topics, decided.Topics) {
		t.Fatalf("C resumed the scope %+v and topics %q, want A's %+v and %q", st.Scope, st.Topics, decided.Scope, decided.Topics)
	}
}
