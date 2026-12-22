package envoyload

import (
	"bytes"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// At a step's end the driver reads fan-out's stores and the load's receipt and presence writes
// whole, and ENVOY_NOTIFICATIONS through fan-out's own subjects alone, and counts each stored
// message by its kind of the closed list, inside the full-store phase or outside it: a copy, a
// burst copy, a late copy, each marker, fence and record kind, the nonce key and its purge
// marker, the load's receipt and presence, and fan-out's readiness report. A message on a subject
// the read covers that no form takes is of no kind, counted and named. Each store read whole holds
// its kinds' and its messages of no kind's bytes, as its STREAM.INFO gives them, and the load's
// source on ENVOY_NOTIFICATIONS is read by no consumer. Every consumer the read made is gone when
// it ends, and the read is a phase's stored_kinds as the schema takes it.
func TestEachNativeStepCountsTheStoredKindsOfFanoutsStoresAndTheLoadsWrites(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true,
		JetStream: true, JetStreamMaxStore: 1 << 30, JetStreamMaxMemory: 64 << 20, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("the server did not start")
	}
	conn := testnats.Connect(t, srv.ClientURL())
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	limits := NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 64 << 20, Control: 16 << 20}
	liveness := topology.FanoutLivenessFixedSettings().Config()
	// No key leaves the bucket by its age while the test reads it.
	liveness.MaxAge = 0
	for _, config := range []nats.StreamConfig{
		*topology.MailboxFixedSettings().Stream, topology.FanoutStateFixedSettings().Config(), liveness,
		topology.SessionPositionsFixedSettings().Config(), topology.PresenceFixedSettings().Config(),
		*nativeControlStore(limits, "control").Stream, nativeNotificationsConfig(limits, "notifications"),
	} {
		config.Replicas = 1
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("create %s: %v", config.Name, err)
		}
	}
	publish := func(subject string, header map[string]string, body string) {
		t.Helper()
		msg := nats.NewMsg(subject)
		for key, value := range header {
			msg.Header.Set(key, value)
		}
		msg.Data = []byte(body)
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	const contextID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const mailbox = native.SessionMailboxPrefix + "ses_kinds." + contextID
	position, err := native.NativePositionKeySubject("ses_kinds", contextID)
	if err != nil {
		t.Fatal(err)
	}
	validation := map[string]string{listenerwire.CatchupAuthorityValidationHeader: "1"}
	publish(mailbox, map[string]string{native.HeaderSourceSeq: "5"}, "")
	publish(mailbox, map[string]string{native.HeaderSourceSeq: "6"}, "")
	publish(mailbox, map[string]string{native.HeaderMarker: native.MarkerTerm}, "")
	publish(native.MailboxFencePrefix+"0", nil, "fence")
	publish("$KV."+topology.FanoutStateBucket+".owner.0", nil, "owner")
	publish("$KV."+topology.FanoutStateBucket+".owner.1", nil, "owner"+"xxxxx"+"xxxxx"+"xxxxx"+"xxxxx"+"xxxxx")
	publish("$KV."+topology.FanoutStateBucket+".checkpoint.0", nil, "checkpoint")
	publish("$KV."+topology.FanoutStateBucket+".nonce.0.abc", nil, "nonce")
	publish("$KV."+topology.FanoutStateBucket+".nonce.0.def", map[string]string{kvOperationHeader: "PURGE"}, "")
	publish("$KV."+topology.FanoutLivenessBucket+".0", nil, "renewal")
	publish("$KV."+topology.FanoutLivenessBucket+".router", map[string]string{kvOperationHeader: "DEL"}, "")
	publish(position, nil, "position")
	publish("$KV."+native.PresenceBucket+".ses_kinds._", nil, "presence")
	publish(topology.ControlFanoutPrefix+"pass", nil, "pass")
	publish(topology.ControlFanoutPrefix+"pass", validation, "")
	publish(topology.ControlFanoutPrefix+"fence.0", nil, "fence")
	publish(native.CopyFencePrefix+"0", nil, "fence")
	publish(native.AuthorityRecordPrefix+"load.gh", nil, "record")
	publish(native.AuthorityPassSubject, nil, "pass")
	publish(native.AuthorityPassSubject, validation, "")
	publish(native.AuthorityIndexSubject, nil, "index")
	publish(native.RetirePrefix+"0", nil, "retire")
	publish("notifications.team.load.source", nil, "the load's source")
	testwait.Pause(20 * time.Millisecond)
	from := time.Now().UTC()
	testwait.Pause(20 * time.Millisecond)
	publish(mailbox, map[string]string{native.HeaderSourceSeq: "900"}, "")
	publish(mailbox, map[string]string{native.HeaderSourceSeq: "901"}, "")
	publish(mailbox, map[string]string{native.HeaderMarker: native.MarkerGap, native.HeaderGapKind: native.GapKindRetention}, "")
	publish("$KV."+topology.FanoutStateBucket+".readiness", nil, "ready")
	publish(native.SessionMailboxPrefix+"ses_kinds", nil, "no form")
	publish("$KV."+topology.FanoutStateBucket+".stray", nil, "no form")
	publish(native.CopyFencePrefix+"stray", nil, "no form")

	read, _ := readStoredKinds(ctx, func(string) *nats.Conn { return conn }, &from, map[uint64]bool{900: true}, nil)
	type want struct{ inside, outside uint64 }
	for _, row := range []struct {
		store, form, kind string
		want
	}{
		{native.MailboxStream, native.SessionMailboxPrefix + "<sid>.<ctx>", kindCopy, want{0, 2}},
		{native.MailboxStream, native.SessionMailboxPrefix + "<sid>.<ctx>", kindBurstCopy, want{1, 0}},
		{native.MailboxStream, native.SessionMailboxPrefix + "<sid>.<ctx>", kindLateCopy, want{1, 0}},
		{native.MailboxStream, native.SessionMailboxPrefix + "<sid>.<ctx>", native.MarkerTerm, want{0, 1}},
		{native.MailboxStream, native.SessionMailboxPrefix + "<sid>.<ctx>", native.GapKindRetention, want{1, 0}},
		{native.MailboxStream, native.MailboxFencePrefix + "<partition>", "", want{0, 1}},
		{"KV_" + topology.FanoutStateBucket, "owner.<partition>", "", want{0, 2}},
		{"KV_" + topology.FanoutStateBucket, "checkpoint.<partition>", "", want{0, 1}},
		{"KV_" + topology.FanoutStateBucket, "nonce.<partition>.<copy id>", kindNonceKey, want{0, 1}},
		{"KV_" + topology.FanoutStateBucket, "nonce.<partition>.<copy id>", kindPurgeMarker, want{0, 1}},
		{"KV_" + topology.FanoutStateBucket, "readiness", kindReadiness, want{1, 0}},
		{"KV_" + topology.FanoutLivenessBucket, "<partition>", "", want{0, 1}},
		{"KV_" + topology.FanoutLivenessBucket, "router", "", want{0, 1}},
		{"KV_" + native.PositionsBucket, "n.<pkey>", kindReceipt, want{0, 1}},
		{"KV_" + native.PresenceBucket, "<sid>.<instance>", kindPresence, want{0, 1}},
		{topology.ControlStream, topology.ControlFanoutPrefix + "pass", kindPassCopy, want{0, 1}},
		{topology.ControlStream, topology.ControlFanoutPrefix + "pass", kindValidation, want{0, 1}},
		{topology.ControlStream, topology.ControlFanoutPrefix + "fence.0", "", want{0, 1}},
		{bus.Stream, native.CopyFencePrefix + "<partition>", "", want{0, 1}},
		{bus.Stream, native.AuthorityRecordPrefix + "<owner>.<repo>", kindRecord, want{0, 1}},
		{bus.Stream, native.AuthorityPassSubject, kindRecord, want{0, 1}},
		{bus.Stream, native.AuthorityPassSubject, kindValidation, want{0, 1}},
		{bus.Stream, native.AuthorityIndexSubject, "", want{0, 1}},
		{bus.Stream, native.RetirePrefix + "<partition>", "", want{0, 1}},
	} {
		i := slices.IndexFunc(read.Kinds, func(k StoredKind) bool { return k.Store == row.store && k.Form == row.form && k.Kind == row.kind })
		if i < 0 {
			t.Errorf("the read names no kind %s %s %q", row.store, row.form, row.kind)
			continue
		}
		if k := read.Kinds[i]; k.Inside.Count != row.inside || k.Outside.Count != row.outside || (row.inside > 0) != (k.Inside.Bytes > 0) {
			t.Errorf("%s %s %q: %+v, want %d inside and %d outside", row.store, row.form, row.kind, k.StoredSplit, row.inside, row.outside)
		}
	}
	// Each tally keeps its largest complete stored record: a kind of one message is its bytes, and
	// the two owner keys, of one subject length and no headers, differ by their bodies alone.
	for _, k := range read.Kinds {
		for _, tally := range []KindTally{k.Inside, k.Outside} {
			if (tally.Count == 0) != (tally.Largest == 0) || tally.Largest > tally.Bytes || tally.Count == 1 && tally.Largest != tally.Bytes {
				t.Errorf("%s %s %q: the tally %+v keeps no largest record of its messages", k.Store, k.Form, k.Kind, tally)
			}
		}
		if k.Form == "owner.<partition>" && k.Outside.Largest-(k.Outside.Bytes-k.Outside.Largest) != 25 {
			t.Errorf("the owner keys' tally %+v keeps a largest record that is not the longer key's", k.Outside)
		}
	}
	stores := map[string]StoredKindStore{}
	for _, s := range read.Stores {
		stores[s.Stream] = s
		if s.Error != nil {
			t.Errorf("the read of %s failed: %s", s.Stream, *s.Error)
		}
	}
	if len(read.Stores) != len(storedKindStores) {
		t.Errorf("the read covers %d stores, want %d: %s", len(read.Stores), len(storedKindStores), workloadRaw(read.Stores))
	}
	for stream, subjects := range map[string][]string{
		native.MailboxStream:               {native.SessionMailboxPrefix + "ses_kinds"},
		"KV_" + topology.FanoutStateBucket: {"$KV." + topology.FanoutStateBucket + ".stray"},
		bus.Stream:                         {native.CopyFencePrefix + "stray"},
	} {
		if s := stores[stream]; s.NoKind.Inside.Count != 1 || s.NoKind.Outside.Count != 0 || !slices.Equal(s.NoKindSubjects, subjects) {
			t.Errorf("%s's messages of no kind are %+v on %v, want one inside on %v", stream, s.NoKind, s.NoKindSubjects, subjects)
		}
	}
	// Each store read whole holds as many bytes as its kinds and its messages of no kind count.
	for _, s := range read.Stores {
		var summed uint64
		for _, k := range read.Kinds {
			if k.Store == s.Stream {
				summed += k.Inside.Bytes + k.Outside.Bytes
			}
		}
		summed += s.NoKind.Inside.Bytes + s.NoKind.Outside.Bytes
		info, err := js.StreamInfo(s.Stream)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case s.Filter == nil && (summed != info.State.Bytes || s.Read != info.State.Msgs || s.LastSeq != info.State.LastSeq):
			t.Errorf("%s: the read found %d messages to %d in %d bytes, want STREAM.INFO's %d to %d in %d", s.Stream, s.Read, s.LastSeq, summed, info.State.Msgs, info.State.LastSeq, info.State.Bytes)
		case s.Filter != nil && (s.Read != info.State.Msgs-1 || summed >= info.State.Bytes):
			t.Errorf("%s: the filtered read %v found %d of %d messages in %d of %d bytes, want each but the load's source", s.Stream, s.Filter, s.Read, info.State.Msgs, summed, info.State.Bytes)
		}
		for name := range js.ConsumerNames(s.Stream) {
			t.Errorf("%s keeps the read's consumer %s", s.Stream, name)
		}
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(read)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/stored_kinds").Validate(doc); err != nil {
		t.Errorf("the read %s violates the schema's stored_kinds: %v", workloadRaw(read), err)
	}
	if read.FullStoreFrom == nil || !read.FullStoreFrom.Equal(from) {
		t.Errorf("the read's full-store phase begins at %v, want %s", read.FullStoreFrom, from)
	}
}
