//go:build natslive

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The header lines of each record kind the capacity rows size, by name, in the order and with the
// names of rows_infra-8633.go on the INFRA-7052 storage side branch: the last value of one of an
// owner's state batches (fanoutStateBatch), a value the batch writes before its checkpoint
// (fanoutStateEntry), an owner key as the batch that creates it stores it (fanoutOwnerKeyBatch), a
// purge marker and a witnessed checkpoint, each beside the state batch's, a liveness write, a write
// conditional on its subject's last sequence and one under a fence (fanoutConditional), and a
// validation record.
func rowStateBatch() []string {
	return append(rowStateEntry(), "Nats-Batch-Commit")
}

func rowStateEntry() []string {
	return []string{
		"Nats-Batch-Id",
		"Nats-Batch-Sequence",
		"Nats-Expected-Stream",
		"Nats-Expected-Last-Subject-Sequence",
		"Nats-Expected-Last-Subject-Sequence-Subject",
	}
}

func rowOwnerKeyBatch() []string {
	return []string{
		"Nats-Batch-Id",
		"Nats-Batch-Sequence",
		"Nats-Expected-Stream",
		"Nats-Expected-Last-Subject-Sequence",
		"Nats-Batch-Commit",
	}
}

func rowPurge() []string {
	return append(rowStateBatch(), "KV-Operation", "Nats-Rollup", "Nats-TTL")
}

func rowPoint() []string {
	return append(rowStateBatch(), "Nats-TTL")
}

func rowWitnessed() []string {
	return append(rowStateBatch(), "Envoy-Checkpoint-Stored-Seq", "Envoy-Checkpoint-Stream-Id")
}

func rowLiveness() []string {
	return []string{"Nats-Expected-Last-Subject-Sequence"}
}

func rowConditional(fenced bool) []string {
	lines := []string{"Nats-Expected-Stream", "Nats-Expected-Last-Subject-Sequence"}
	if fenced {
		lines = append(lines, "Nats-Expected-Last-Subject-Sequence-Subject")
	}
	return lines
}

func rowValidation() []string {
	return append(rowConditional(false), "Envoy-Authority-Validation")
}

// rowLongest is the longest value the rows count for each header line whose value a write chooses
// at run time: a batch id (16 random bytes in hex), a batch's sequence (its 1,000 messages at most),
// and a sequence or a revision (a uint64 in decimal).
var rowLongest = map[string]int{
	"Nats-Batch-Id":                       32,
	"Nats-Batch-Sequence":                 4,
	"Nats-Expected-Last-Subject-Sequence": 20,
	"Envoy-Checkpoint-Stored-Seq":         20,
	"Envoy-Authority-Validation":          20,
	"Nats-TTL":                            7,
}

// rowKind is one record kind a row sizes: the header lines its row counts, and the value of each
// line the write's subject, stream or kind fixes.
type rowKind struct {
	lines []string
	known map[string]string
}

// headerLine is one line of a stored header block.
type headerLine struct{ name, value string }

// storedRecord is one record a write of kind stored, read whole at its stream's leader or as a
// consumer delivered it: its subject, its header block as the stream stores it and its data.
type storedRecord struct {
	kind, write     string
	stream, subject string
	seq             uint64
	header, data    []byte
}

// lines is r's header block as lines, in stored order, or nil for a record with no header.
func (r storedRecord) lines() ([]headerLine, error) {
	if len(r.header) == 0 {
		return nil, nil
	}
	block := string(r.header)
	body, ok := strings.CutPrefix(block, "NATS/1.0\r\n")
	if !ok || !strings.HasSuffix(body, "\r\n\r\n") {
		return nil, fmt.Errorf("the header block %q is no NATS header block", block)
	}
	var out []headerLine
	for _, line := range strings.Split(strings.TrimSuffix(body, "\r\n\r\n"), "\r\n") {
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			return nil, fmt.Errorf("the header line %q holds no name and value", line)
		}
		out = append(out, headerLine{name, value})
	}
	return out, nil
}

// headerBytes is the bytes of a header block of lines, as the rows' fanoutHeaderBytes counts them.
func headerBytes(lines []headerLine) int {
	if len(lines) == 0 {
		return 0
	}
	n := len("NATS/1.0\r\n") + len("\r\n")
	for _, l := range lines {
		n += len(l.name) + len(": ") + len(l.value) + len("\r\n")
	}
	return n
}

// rawRecord is the record request names in stream, read whole at the stream's leader through
// STREAM.MSG.GET: by sequence, {"seq": n}, or the last of a subject, {"last_by_subj": s}.
func (w *world) rawRecord(t *testing.T, kind, write, stream string, request map[string]any) storedRecord {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := w.ops.Conn(stream).RequestWithContext(testnats.Context(t), "$JS.API.STREAM.MSG.GET."+stream, body)
	if err != nil {
		t.Fatalf("read the %s (%s) in %s whole: %v", kind, write, stream, err)
	}
	var answer struct {
		Message *struct {
			Subject string `json:"subject"`
			Seq     uint64 `json:"seq"`
			Header  []byte `json:"hdrs"`
			Data    []byte `json:"data"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil || answer.Message == nil {
		t.Fatalf("read the %s (%s) in %s whole: %s, %v", kind, write, stream, reply.Data, err)
	}
	m := answer.Message
	return storedRecord{kind: kind, write: write, stream: stream, subject: m.Subject, seq: m.Seq, header: m.Header, data: m.Data}
}

// deliveries is an ordered consumer of subject in stream that delivers each message stored there
// after it starts. A record whose Nats-TTL removes it within a second reaches the consumer as the
// stream stores it, where a read of the stream after the write can find it gone.
func (w *world) deliveries(t *testing.T, stream, subject string) *natsgo.Subscription {
	t.Helper()
	js, err := w.ops.Conn(stream).JetStream()
	if err != nil {
		t.Fatalf("open %s's JetStream context: %v", stream, err)
	}
	sub, err := js.SubscribeSync(subject, natsgo.OrderedConsumer(), natsgo.BindStream(stream), natsgo.DeliverNew())
	if err != nil {
		t.Fatalf("subscribe an ordered consumer of %s to %s: %v", stream, subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// delivered is the next record sub delivers, as kind's write stored it in stream. A delivery holds
// the stored header block as nats.go parsed it, so the block is rebuilt from its lines, and the
// block's length on the wire, the delivery's size less its subject, reply and data, must equal the
// rebuilt block's: a line the parse dropped or changed would differ.
func delivered(t *testing.T, sub *natsgo.Subscription, kind, write, stream string) storedRecord {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("receive the %s (%s) from %s: %v", kind, write, stream, err)
	}
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatalf("read the %s (%s)'s delivery metadata: %v", kind, write, err)
	}
	var header []byte
	if len(msg.Header) > 0 {
		block := "NATS/1.0\r\n"
		for _, name := range slices.Sorted(maps.Keys(msg.Header)) {
			for _, value := range msg.Header[name] {
				block += name + ": " + value + "\r\n"
			}
		}
		header = []byte(block + "\r\n")
	}
	if wire := msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data); wire != len(header) {
		t.Fatalf("the %s (%s) arrived with a header block of %d bytes, and its lines rebuild one of %d", kind, write, wire, len(header))
	}
	return storedRecord{kind: kind, write: write, stream: stream, subject: msg.Subject, seq: meta.Sequence.Stream, header: header, data: msg.Data}
}

// headerFaults names each way records' header blocks differ from the lines kinds' rows count: a
// stored line its row does not count, a value other than the one its write fixes or longer than its
// row's longest, a block holding more than its lines, and a kind whose row counts a line that no
// write of it stored, read as its largest record; and a kind of which no record was read.
func headerFaults(kinds map[string]rowKind, records []storedRecord) []string {
	var faults []string
	exact := map[string]bool{}
	read := map[string]bool{}
	for _, r := range records {
		kind, ok := kinds[r.kind]
		if !ok {
			faults = append(faults, fmt.Sprintf("%s (%s): no row counts this kind", r.kind, r.write))
			continue
		}
		read[r.kind] = true
		lines, err := r.lines()
		if err != nil {
			faults = append(faults, fmt.Sprintf("%s (%s): %v", r.kind, r.write, err))
			continue
		}
		var names []string
		for _, l := range lines {
			names = append(names, l.name)
			switch want, fixed := kind.known[l.name]; {
			case !slices.Contains(kind.lines, l.name):
				faults = append(faults, fmt.Sprintf("%s (%s): stores %s: %s, a line its row does not count", r.kind, r.write, l.name, l.value))
			case fixed && l.value != want:
				faults = append(faults, fmt.Sprintf("%s (%s): stores %s: %s, want %s", r.kind, r.write, l.name, l.value, want))
			case !fixed && len(l.value) > rowLongest[l.name]:
				faults = append(faults, fmt.Sprintf("%s (%s): stores %s: %s, longer than its row's %d bytes", r.kind, r.write, l.name, l.value, rowLongest[l.name]))
			}
		}
		if headerBytes(lines) != len(r.header) {
			faults = append(faults, fmt.Sprintf("%s (%s): a header block of %d bytes holds lines of %d", r.kind, r.write, len(r.header), headerBytes(lines)))
		}
		if len(names) == len(kind.lines) && !slices.ContainsFunc(kind.lines, func(n string) bool { return !slices.Contains(names, n) }) {
			exact[r.kind] = true
		}
	}
	for _, name := range sortedKeys(kinds) {
		switch {
		case !read[name]:
			faults = append(faults, fmt.Sprintf("%s: no record of it was read", name))
		case !exact[name]:
			faults = append(faults, fmt.Sprintf("%s: no write of it stores every line its row counts, %v", name, kinds[name].lines))
		}
	}
	return faults
}

func sortedKeys(kinds map[string]rowKind) []string {
	names := make([]string, 0, len(kinds))
	for name := range kinds {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// rowsAtTheSameValues is the bytes the rows count for r: its subject and data as stored, and its
// row's header lines at r's values, the value its write fixes, or its row's longest for a line r
// does not hold.
func rowsAtTheSameValues(kind rowKind, r storedRecord) int {
	lines, _ := r.lines()
	stored := map[string]string{}
	for _, l := range lines {
		stored[l.name] = l.value
	}
	var row []headerLine
	for _, name := range kind.lines {
		value, ok := stored[name]
		if !ok {
			value, ok = kind.known[name]
		}
		if !ok {
			value = strings.Repeat("9", rowLongest[name])
		}
		row = append(row, headerLine{name, value})
	}
	return topology.StoredRecordBytes(len(r.subject), headerBytes(row), len(r.data))
}

// Each record kind the capacity rows size, written through its write path on the rig, stores a
// header block of the lines its row counts: every stored line is one its row counts, at the value
// its write fixes or no longer than the row's longest, the block holds those lines and nothing
// more, and one write of each kind stores every line its row counts, so the row is that write's.
// The writes: partition 0's owner key and checkpoint as the owner key's creation stores them, its
// three fences' installs, its owner key's activation, a recovery point in a committed state batch
// and one stored alone at a checkpoint tick a minute later, a renewal of its liveness key, a copy's
// nonce key and the purge marker its settling checkpoint stores, a context state and an authority
// state in a state batch, as the scanning arm writes them, a witnessed checkpoint, one authority pass (its
// copy and validation record in ENVOY_CONTROL, its pass record, a key's authority record, the index
// and their validation records in ENVOY_NOTIFICATIONS), a retirement request, and the router slot's
// owner key, checkpoint, liveness key, copy fence and a context view. Each record is read whole at
// its stream's leader, but the purge marker, which its one-second Nats-TTL can remove before such a
// read, reaches an ordered consumer started before its write. The test prints each record's stored
// bytes beside the rows' count at the same values.
func TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts(t *testing.T) {
	w := startWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	ownerSubject := stateSubject(store.OwnerKey(p))
	routerSubject := stateSubject(store.OwnerKey(listenerwire.RouterSlot))
	notifications, control, mailboxes := bus.Stream, topology.ControlStream, native.MailboxStream
	batch := func(owner string) map[string]string {
		return map[string]string{"Nats-Expected-Stream": stateStream, "Nats-Expected-Last-Subject-Sequence-Subject": owner, "Nats-Batch-Commit": "1"}
	}
	entry := func(owner string) map[string]string {
		return map[string]string{"Nats-Expected-Stream": stateStream, "Nats-Expected-Last-Subject-Sequence-Subject": owner}
	}
	ownerKey := map[string]string{"Nats-Expected-Stream": stateStream, "Nats-Batch-Commit": "1"}
	purge := batch(ownerSubject)
	purge["KV-Operation"], purge["Nats-Rollup"], purge["Nats-TTL"] = "PURGE", "sub", "1s"
	witnessed := func(owner string) map[string]string {
		known := batch(owner)
		known["Envoy-Checkpoint-Stream-Id"] = w.streamID(t, stateStream)
		return known
	}
	conditional := func(stream, fence string) map[string]string {
		known := map[string]string{"Nats-Expected-Stream": stream}
		if fence != "" {
			known["Nats-Expected-Last-Subject-Sequence-Subject"] = fence
		}
		return known
	}
	kinds := map[string]rowKind{
		"envoy_fanout owner key":                 {rowOwnerKeyBatch(), ownerKey},
		"envoy_fanout checkpoint":                {rowWitnessed(), witnessed(ownerSubject)},
		"envoy_fanout authority state":           {rowStateEntry(), entry(ownerSubject)},
		"envoy_fanout context state":             {rowStateEntry(), entry(ownerSubject)},
		"envoy_fanout nonce key":                 {rowStateBatch(), batch(ownerSubject)},
		"envoy_fanout recovery point":            {rowPoint(), batch(ownerSubject)},
		"envoy_fanout purge marker":              {rowPurge(), purge},
		"envoy_fanout router owner key":          {rowOwnerKeyBatch(), ownerKey},
		"envoy_fanout router checkpoint":         {rowWitnessed(), witnessed(routerSubject)},
		"envoy_fanout router context view":       {rowStateEntry(), entry(routerSubject)},
		"envoy_fanout_liveness key":              {rowLiveness(), nil},
		"envoy_fanout_liveness router key":       {rowLiveness(), nil},
		"ENVOY_CONTROL control fence":            {rowConditional(false), conditional(control, "")},
		"ENVOY_CONTROL pass copy":                {rowConditional(true), conditional(control, store.ControlFenceSubject)},
		"ENVOY_CONTROL validation record":        {rowValidation(), conditional(control, "")},
		"ENVOY_NOTIFICATIONS copy fence":         {rowConditional(false), conditional(notifications, "")},
		"ENVOY_NOTIFICATIONS router copy fence":  {rowConditional(false), conditional(notifications, "")},
		"ENVOY_NOTIFICATIONS pass record":        {rowConditional(true), conditional(notifications, native.CopyFenceSubject(p))},
		"ENVOY_NOTIFICATIONS authority record":   {rowConditional(true), conditional(notifications, native.CopyFenceSubject(p))},
		"ENVOY_NOTIFICATIONS authority index":    {rowConditional(true), conditional(notifications, native.CopyFenceSubject(p))},
		"ENVOY_NOTIFICATIONS validation record":  {rowValidation(), conditional(notifications, "")},
		"ENVOY_NOTIFICATIONS retirement request": {rowConditional(true), conditional(notifications, native.CopyFenceSubject(p))},
		"ENVOY_MAILBOXES mailbox fence":          {rowConditional(false), conditional(mailboxes, "")},
	}
	var records []storedRecord
	last := func(kind, write, stream, subject string) {
		records = append(records, w.rawRecord(t, kind, write, stream, map[string]any{"last_by_subj": subject}))
	}
	at := func(kind, write, stream string, seq uint64) {
		records = append(records, w.rawRecord(t, kind, write, stream, map[string]any{"seq": seq}))
	}

	cfg := config(p, holderA)
	cfg.LivenessEvery = testLivenessEvery
	tick := &headerClock{}
	cfg.Clock = tick
	c, _, _ := w.contender(t, 0, cfg)
	takeKey(t, c)
	last("envoy_fanout owner key", "the state batch that creates it", stateStream, ownerSubject)
	last("envoy_fanout checkpoint", "the state batch that creates the owner key", stateStream, stateSubject(listenerwire.CheckpointKey(p)))
	installBoth(t, c)
	last("ENVOY_NOTIFICATIONS copy fence", "install", notifications, native.CopyFenceSubject(p))
	last("ENVOY_MAILBOXES mailbox fence", "install", mailboxes, native.MailboxFenceSubject(p))
	last("ENVOY_CONTROL control fence", "install", control, store.ControlFenceSubject)
	owner, err := c.Activate(ctx)
	if err != nil {
		t.Fatalf("activate partition %d: %v", p, err)
	}
	last("envoy_fanout owner key", "activation", stateStream, ownerSubject)

	cw := writerOf(t, owner, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, owner, cw, src.Seq-1)
	last("envoy_fanout checkpoint", "a committed state batch", stateStream, stateSubject(listenerwire.CheckpointKey(p)))
	points := w.pointSubjects(t, p)
	if len(points) != 1 {
		t.Fatalf("the owner's first committed state batch stored the recovery points %q, want one", points)
	}
	last("envoy_fanout recovery point", "a committed state batch", stateStream, points[0])
	tick.offset.Add(int64(time.Minute))
	if err := owner.Checkpoint(ctx); err != nil {
		t.Fatalf("the checkpoint tick of the owner with nothing pending: %v", err)
	}
	ticked := slices.DeleteFunc(w.pointSubjects(t, p), func(s string) bool { return s == points[0] })
	if len(ticked) != 1 {
		t.Fatalf("the owner's tick a minute later stored the recovery points %q beside %s, want one", ticked, points[0])
	}
	last("envoy_fanout recovery point", "the checkpoint tick with nothing pending", stateStream, ticked[0])
	write := copyTo(src, sid(p), ctxN(1))
	copyID := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject), write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
	storeOne(t, cw, write, src)
	nonce := stateSubject(store.NonceKey(p, copyID))
	last("envoy_fanout nonce key", "the re-store's nonce", stateStream, nonce)
	markers := w.deliveries(t, stateStream, nonce)
	w.advanceTo(t, owner, cw, src.Seq)
	records = append(records, delivered(t, markers, "envoy_fanout purge marker", "the settling checkpoint's batch", stateStream))

	authority := "authority." + strconv.Itoa(p) + ".P01"
	authorityValue, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: "P01", Keys: []string{"acme.pub"}})
	if err != nil {
		t.Fatalf("encode an authority state: %v", err)
	}
	state := map[string][]byte{contextKey(t, p): stateValue(t, src.Seq), authority: authorityValue}
	if err := owner.Advance(ctx, w.checkpointAt(t, owner, cw, w.source(t, p)), state); err != nil {
		t.Fatalf("advance with a context state and an authority state: %v", err)
	}
	if err := owner.Checkpoint(ctx); err != nil {
		t.Fatalf("commit the context state and the authority state: %v", err)
	}
	last("envoy_fanout context state", "a committed state batch", stateStream, stateSubject(contextKey(t, p)))
	last("envoy_fanout authority state", "a committed state batch, as the scanning arm writes it", stateStream, stateSubject(authority))
	if _, _, err := owner.WitnessCheckpoint(ctx); err != nil {
		t.Fatalf("witness the checkpoint: %v", err)
	}
	last("envoy_fanout checkpoint", "the witnessed write", stateStream, stateSubject(listenerwire.CheckpointKey(p)))

	before := w.lastSeq(t)
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01"))
	for _, msg := range w.messagesOn(t, control, store.ControlPassSubject) {
		kind := "ENVOY_CONTROL pass copy"
		if _, ok := msg.Header["Envoy-Authority-Validation"]; ok {
			kind = "ENVOY_CONTROL validation record"
		}
		at(kind, "the first pass", control, msg.Sequence)
	}
	for _, rec := range w.authorityRecords(t, before) {
		kind := "ENVOY_NOTIFICATIONS authority record"
		switch {
		case rec.validation:
			kind = "ENVOY_NOTIFICATIONS validation record"
		case rec.index != nil:
			kind = "ENVOY_NOTIFICATIONS authority index"
		case rec.pass != nil:
			kind = "ENVOY_NOTIFICATIONS pass record"
		}
		at(kind, "the first pass on "+rec.msg.Subject, notifications, rec.msg.Sequence)
	}
	retirement, err := owner.RequestRetirement(ctx, sid(p), ctxN(1), 7)
	if err != nil {
		t.Fatalf("a retirement request: %v", err)
	}
	at("ENVOY_NOTIFICATIONS retirement request", "the owner's request", notifications, retirement)

	running, stop := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- owner.Run(running) }()
	w.awaitLiveness(t, p, w.awaitLiveness(t, p, 0))
	last("envoy_fanout_liveness key", "a renewal", livenessStream, livenessSubject(p))
	stop()
	if err := testwait.Receive(t, "the owner's Run to end", ran); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("the owner's Run: %v", err)
	}

	routerCfg := config(listenerwire.RouterSlot, holderC)
	routerCfg.LivenessEvery = testLivenessEvery
	rc, _, _ := w.contender(t, 2, routerCfg)
	takeKey(t, rc)
	last("envoy_fanout router owner key", "the state batch that creates it", stateStream, routerSubject)
	last("envoy_fanout router checkpoint", "the state batch that creates the owner key", stateStream, stateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot)))
	if err := rc.InstallCopyFence(ctx); err != nil {
		t.Fatalf("install the router's copy fence: %v", err)
	}
	last("ENVOY_NOTIFICATIONS router copy fence", "install", notifications, native.CopyFencePrefix+"router")
	router, err := rc.Activate(ctx)
	if err != nil {
		t.Fatalf("activate the router slot: %v", err)
	}
	last("envoy_fanout router owner key", "activation", stateStream, routerSubject)
	view := store.RoutingPrefix + sid(p) + "." + ctxN(2)
	if err := router.Advance(ctx, w.checkpointAt(t, router, nil, w.source(t, p)), map[string][]byte{view: stateValue(t, src.Seq)}); err != nil {
		t.Fatalf("the router's advance with a context view: %v", err)
	}
	if err := router.Checkpoint(ctx); err != nil {
		t.Fatalf("commit the router's context view: %v", err)
	}
	last("envoy_fanout router context view", "a committed state batch", stateStream, stateSubject(view))
	if _, _, err := router.WitnessCheckpoint(ctx); err != nil {
		t.Fatalf("witness the router's checkpoint: %v", err)
	}
	last("envoy_fanout router checkpoint", "the witnessed write", stateStream, stateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot)))
	routerRunning, stopRouter := context.WithCancel(ctx)
	routerRan := make(chan error, 1)
	go func() { routerRan <- router.Run(routerRunning) }()
	w.awaitRouterLiveness(t)
	last("envoy_fanout_liveness router key", "a renewal", livenessStream, livenessSubject(listenerwire.RouterSlot))
	stopRouter()
	if err := testwait.Receive(t, "the router's Run to end", routerRan); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("the router's Run: %v", err)
	}

	t.Log("| kind | write | header lines stored | header bytes stored | record bytes stored | record bytes the row counts at the same values |")
	t.Log("| --- | --- | --- | --- | --- | --- |")
	for _, r := range records {
		lines, _ := r.lines()
		var names []string
		for _, l := range lines {
			names = append(names, l.name)
		}
		t.Logf("| %s | %s | %s | %d | %d | %d |", r.kind, r.write, strings.Join(names, ", "), len(r.header), topology.StoredRecordBytes(len(r.subject), len(r.header), len(r.data)), rowsAtTheSameValues(kinds[r.kind], r))
	}
	if faults := headerFaults(kinds, records); len(faults) > 0 {
		t.Errorf("stored header blocks differ from the lines their rows count:\n%s", strings.Join(faults, "\n"))
	}
}

type headerClock struct {
	offset atomic.Int64
}

func (c *headerClock) Now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *headerClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (c *headerClock) NewTimer(d time.Duration) clock.Timer {
	return headerTimer{Timer: clock.Real().NewTimer(d), clock: c}
}

func (c *headerClock) NewTimerAt(at time.Time) clock.Timer {
	return c.NewTimer(at.Sub(c.Now()))
}

func (c *headerClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return headerTimer{Timer: clock.Real().AfterFunc(d, f), clock: c}
}

func (c *headerClock) Sleep(ctx context.Context, d time.Duration) error {
	return clock.Real().Sleep(ctx, d)
}

func (c *headerClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func (c *headerClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, cause)
}

func (c *headerClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, at.Sub(c.Now()))
}

func (c *headerClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, at.Sub(c.Now()), cause)
}

type headerTimer struct {
	clock.Timer
	clock *headerClock
}

func (t headerTimer) ResetAt(at time.Time) bool { return t.Timer.Reset(at.Sub(t.clock.Now())) }

// testLivenessEvery is the owners' liveness renewal interval in this test, short so a renewal comes
// within its run.
const testLivenessEvery = 200 * time.Millisecond

// livenessStream is envoy_fanout_liveness's stream.
const livenessStream = "KV_" + topology.FanoutLivenessBucket

// livenessSubject is partition's liveness key's subject in envoy_fanout_liveness.
func livenessSubject(partition uint32) string {
	return "$KV." + topology.FanoutLivenessBucket + "." + store.LivenessKey(partition)
}

// awaitRouterLiveness waits until the router slot's liveness key holds a value, read at its
// stream's leader, and returns its revision.
func (w *world) awaitRouterLiveness(t *testing.T) uint64 {
	t.Helper()
	subject := livenessSubject(listenerwire.RouterSlot)
	return testwait.Until(t, "the router's liveness key", func() (uint64, bool) {
		msg, err := w.ops.Leader(livenessStream).LastBySubject(testnats.Context(t), livenessStream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the router's liveness key at the leader: %v", err)
		}
		return msg.Sequence, len(msg.Data) > 0
	})
}
