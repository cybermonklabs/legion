package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport/testloopback"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readholdBucket is the bucket a relay test watches. Its arm files name it sessions, as the script
// names the listener's session bucket.
const readholdBucket = "readhold"

// readholdRig is a relay (serveReadhold) in the test's process, on a loopback port of its own, in
// front of the package's shared NATS server, and a bucket of the test's on that server.
type readholdRig struct {
	t       *testing.T
	control string
	logPath string
	// direct is a connection to the server itself; relayed is the server's URL through the relay.
	direct  *natsgo.Conn
	relayed string
	stream  string
	// values and revisions are what each key of the bucket was written with.
	values    map[string][]byte
	revisions map[string]uint64
	// read is the index of the first log line next has not returned or passed over.
	read int
}

// startReadhold writes keys keys of size bytes each into the test's bucket and serves a relay in
// front of the server, whose hold releases by itself after limit, until the test ends.
func startReadhold(t *testing.T, limit time.Duration, keys, size int) *readholdRig {
	t.Helper()
	uri := testnats.URL(t)
	server, err := url.Parse(uri)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q: %v", uri, err)
	}
	direct := testnats.Connect(t, uri)
	js, err := jetstream.New(direct, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: readholdBucket})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	rig := &readholdRig{
		t:         t,
		control:   t.TempDir(),
		logPath:   filepath.Join(t.TempDir(), "readhold.jsonl"),
		direct:    direct,
		stream:    "KV_" + readholdBucket,
		values:    map[string][]byte{},
		revisions: map[string]uint64{},
	}
	for i := range keys {
		key := fmt.Sprintf("k%03d", i)
		value := []byte(key + "=" + strings.Repeat("v", max(size-len(key)-1, 0)))
		revision, err := kv.Put(testnats.Context(t), key, value)
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		rig.values[key], rig.revisions[key] = value, revision
	}

	log, err := os.Create(rig.logPath)
	if err != nil {
		t.Fatalf("create the relay's log: %v", err)
	}
	t.Cleanup(func() { _ = log.Close() })
	listener, err := testloopback.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- serveReadhold(ctx, listener, readholdConfig{
			target:  server.Host,
			control: rig.control,
			log:     log,
			limit:   limit,
			streams: map[string]string{"sessions": rig.stream},
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the relay to return once cancelled", served); err != nil {
			t.Errorf("serveReadhold: %v", err)
		}
	})
	relayed := *server
	relayed.Host = listener.Addr().String()
	rig.relayed = relayed.String()
	return rig
}

// arm moves an arm file naming phase and bucket into the control directory, as the script does.
func (r *readholdRig) arm(phase, bucket string) {
	r.t.Helper()
	data, err := json.Marshal(map[string]string{"phase": phase, "bucket": bucket})
	if err != nil {
		r.t.Fatal(err)
	}
	next := filepath.Join(r.control, "arm.next")
	if err := os.WriteFile(next, data, 0o600); err != nil {
		r.t.Fatalf("write the arm file: %v", err)
	}
	if err := os.Rename(next, filepath.Join(r.control, "arm")); err != nil {
		r.t.Fatalf("move the arm file into place: %v", err)
	}
}

// release creates the release file, as the script does once a poll has observed the read.
func (r *readholdRig) release() {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.control, "release"), nil, 0o600); err != nil {
		r.t.Fatalf("create the release file: %v", err)
	}
}

// lines reads the relay's whole log, as the judge reads it (readHolds).
func (r *readholdRig) lines() []holdEntry {
	r.t.Helper()
	lines, err := readHolds(r.logPath, 0)
	if err != nil {
		r.t.Fatalf("read the relay's log: %v", err)
	}
	return lines
}

// next waits for the first log line after the last one next returned for which match holds, and
// returns it; the lines it passes over no later next reads.
func (r *readholdRig) next(what string, match func(holdEntry) bool) holdEntry {
	r.t.Helper()
	lines := testwait.Until(r.t, what, func() ([]holdEntry, bool) {
		lines := r.lines()
		return lines, slices.IndexFunc(lines[min(r.read, len(lines)):], match) >= 0
	})
	at := r.read + slices.IndexFunc(lines[r.read:], match)
	r.read = at + 1
	return lines[at]
}

// before counts the bucket's keys written before stream sequence seq.
func (r *readholdRig) before(seq uint64) int {
	count := 0
	for _, revision := range r.revisions {
		if revision < seq {
			count++
		}
	}
	return count
}

// lastRevision is the stream sequence of the bucket's last write.
func (r *readholdRig) lastRevision() uint64 {
	var last uint64
	for _, revision := range r.revisions {
		last = max(last, revision)
	}
	return last
}

// watch starts a watch of the last value of each key of the bucket on conn, with opts, as the
// listener's bus starts one (bus.KeyValue.WatchKeys: nats.go's KV watch, on an ordered push
// consumer), stopped when the test ends.
func (r *readholdRig) watch(conn *natsgo.Conn, opts ...jetstream.WatchOpt) jetstream.KeyWatcher {
	r.t.Helper()
	js, err := jetstream.New(conn, testnats.RequestTimeout(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(r.t), readholdBucket)
	if err != nil {
		r.t.Fatalf("open the bucket: %v", err)
	}
	watcher, err := kv.WatchAll(testnats.Context(r.t), opts...)
	if err != nil {
		r.t.Fatalf("watch the bucket: %v", err)
	}
	r.t.Cleanup(func() { _ = watcher.Stop() })
	return watcher
}

// requireEachKeyOnce fails unless entries are every key of the bucket once, in increasing revision,
// each at the revision it was written at and, unless headersOnly, with its value: a headers-only
// watch delivers none.
func (r *readholdRig) requireEachKeyOnce(what string, entries []jetstream.KeyValueEntry, headersOnly bool) {
	r.t.Helper()
	seen := map[string]bool{}
	var last uint64
	for _, entry := range entries {
		key := entry.Key()
		value, known := r.values[key]
		switch {
		case !known || seen[key] || entry.Revision() != r.revisions[key]:
			r.t.Fatalf("%s delivered %s at revision %d, want each of the bucket's %d keys once, at its revision", what, key, entry.Revision(), len(r.values))
		case entry.Revision() <= last:
			r.t.Fatalf("%s delivered %s at revision %d after revision %d, want increasing revisions", what, key, entry.Revision(), last)
		case !headersOnly && !bytes.Equal(entry.Value(), value):
			r.t.Fatalf("%s delivered %s with %d bytes that are not its value", what, key, len(entry.Value()))
		}
		seen[key], last = true, entry.Revision()
	}
	if len(seen) != len(r.values) {
		r.t.Fatalf("%s delivered %d of the bucket's %d keys", what, len(seen), len(r.values))
	}
}

// requireAgainOrNothing fails if w holds anything but keys of the bucket with their values, or if
// it has closed, which nats.go does to a watch it cannot go on with, unless the test stopped it.
func (r *readholdRig) requireAgainOrNothing(what string, w jetstream.KeyWatcher, stopped bool) {
	r.t.Helper()
	for {
		select {
		case entry, open := <-w.Updates():
			switch {
			case !open && stopped:
				return
			case !open:
				r.t.Fatalf("%s closed, want it to go on", what)
			case entry == nil || !bytes.Equal(entry.Value(), r.values[entry.Key()]):
				r.t.Fatalf("%s delivered %v, want a key of the bucket with its value, or nothing", what, entry)
			}
		default:
			return
		}
	}
}

// readholdEntries reads n records of w, failing at its nil marker or its close.
func readholdEntries(t *testing.T, what string, w jetstream.KeyWatcher, n int) []jetstream.KeyValueEntry {
	t.Helper()
	entries := make([]jetstream.KeyValueEntry, 0, n)
	for len(entries) < n {
		entry := testwait.Receive(t, what, w.Updates())
		if entry == nil {
			t.Fatalf("%s: the nil marker or a close after %d records, want %d", what, len(entries), n)
		}
		entries = append(entries, entry)
	}
	return entries
}

// readholdRest reads the records of w up to its nil marker, the end of its initial values, failing
// at its close: a closed channel reads as nil too, so the nil read is the marker only where the
// channel is still open behind it.
func readholdRest(t *testing.T, what string, w jetstream.KeyWatcher) []jetstream.KeyValueEntry {
	t.Helper()
	var entries []jetstream.KeyValueEntry
	for {
		entry := testwait.Receive(t, what, w.Updates())
		if entry != nil {
			entries = append(entries, entry)
			continue
		}
		select {
		case entry, open := <-w.Updates():
			if !open {
				t.Fatalf("%s: the watch closed after %d records, want its nil marker", what, len(entries))
			}
			t.Fatalf("%s: %v after the nil marker, with nothing written since", what, entry)
		default:
		}
		return entries
	}
}

// isEvent matches the log lines of event.
func isEvent(event string) func(holdEntry) bool {
	return func(e holdEntry) bool { return e.Event == event }
}

// The relay holds the armed phase's watch from its record at half its first pending count: from
// that record on, no frame of the watch's subscription reaches the client until the release file
// comes, while a flush's PONG and a message of another subscription on the same connection still
// pass. After the release the held records reach the client in order, and the watch delivers every
// key once and its nil marker. The hold names the watch whose create the relay logged, and the
// consumer the stream's own list names for it.
func TestReadholdHoldsTheArmedWatchFromHalfItsPendingUntilReleased(t *testing.T) {
	rig := startReadhold(t, time.Hour, 200, 16)
	rig.arm("held", "sessions")
	if armed := rig.next("the armed line", isEvent(holdArmed)); armed.Phase != "held" || armed.Stream != rig.stream {
		t.Fatalf("armed line %+v, want phase held on %s", armed, rig.stream)
	}
	client := testnats.Connect(t, rig.relayed)
	watcher := rig.watch(client)
	create := rig.next("the watch's create line", isEvent(holdCreate))
	if create.Kind != createWatch || create.Again || create.Sid == "" || create.DeliverSubject == "" || create.Consumer == "" {
		t.Fatalf("create line %+v, want a watch's, with its subscription, deliver subject and consumer", create)
	}
	hold := rig.next("the hold line", isEvent(holdHold))
	if hold.Conn != create.Conn || hold.Sid != create.Sid || hold.Consumer != create.Consumer || hold.Pending*2 > hold.FirstPending {
		t.Fatalf("hold line %+v, want the watch of %+v held at a pending count at most half its first", hold, create)
	}
	consumers, err := bus.ListConsumers(testnats.Context(t), rig.direct, rig.stream)
	if err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	if len(consumers) != 1 || consumers[0].Name != hold.Consumer || consumers[0].Config.DeliverSubject != create.DeliverSubject {
		t.Fatalf("the stream's consumers %+v, want the held watch's %s alone, delivering on %s", consumers, hold.Consumer, create.DeliverSubject)
	}

	before := readholdEntries(t, "the watch's records before the held one", watcher, rig.before(hold.Seq))
	testwait.Quiet(t, "the watch's updates", watcher.Updates(), 300*time.Millisecond,
		"the relay holds them, and no later event shows a frame passed early")
	if err := client.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush through the relay during the hold: %v", err)
	}
	beside, err := client.SubscribeSync("readhold.beside")
	if err != nil {
		t.Fatalf("subscribe beside the watch: %v", err)
	}
	if err := client.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if err := rig.direct.Publish("readhold.beside", []byte("beside the hold")); err != nil {
		t.Fatalf("publish beside the watch: %v", err)
	}
	if _, err := beside.NextMsgWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("receive a message beside the watch during the hold: %v", err)
	}

	rig.release()
	if release := rig.next("the release line", isEvent(holdRelease)); release.Cause != releaseObserved || release.Frames < 1 {
		t.Fatalf("release line %+v, want cause %s with a frame or more held", release, releaseObserved)
	}
	after := readholdRest(t, "the watch's records after the release", watcher)
	for _, entry := range before {
		if entry.Revision() >= hold.Seq {
			t.Fatalf("the watch delivered revision %d before the release, at or past the held %d", entry.Revision(), hold.Seq)
		}
	}
	if len(after) == 0 || after[0].Revision() != hold.Seq {
		t.Fatalf("the watch's first record after the release is not the held one, at %d", hold.Seq)
	}
	rig.requireEachKeyOnce("the watch", append(before, after...), false)
}

// A hold that no release file ends releases by itself at the relay's limit and says so, cause limit
// and held for the limit or longer; the watch then delivers every key and its nil marker.
func TestReadholdReleasesAtItsLimit(t *testing.T) {
	const limit = 200 * time.Millisecond
	rig := startReadhold(t, limit, 200, 16)
	rig.arm("limited", "sessions")
	rig.next("the armed line", isEvent(holdArmed))
	watcher := rig.watch(testnats.Connect(t, rig.relayed))
	rig.next("the hold line", isEvent(holdHold))
	release := rig.next("the release line", isEvent(holdRelease))
	if held := time.Duration(release.Held); release.Cause != releaseLimit || held < limit || held >= time.Second {
		t.Fatalf("release line %+v, want cause %s after a hold of %s or longer and under a second", release, releaseLimit, limit)
	}
	rig.requireEachKeyOnce("the watch", readholdRest(t, "the watch's records", watcher), false)
}

// A watch whose records outgrow its consumer's flow-control window has the server send a
// flow-control request inside the hold and stall on it until the client answers: the relay holds
// that request with the records, and once released the client answers it and the watch delivers
// every key, in increasing revision, and its nil marker.
//
// nats-server opens a push consumer's window at 2 MiB, doubles it at each answer, asks for one when
// half the window is unanswered and stops delivering once all of it is (v2.15.4 server/consumer.go,
// setMaxPendingBytes, needFlowControl and processFlowControl). With records of about 20 KB the
// client answers the first request, near the 51st record, before the hold; the second goes out
// near the 153rd and the server stops near the 255th. 270 keys put the hold's first record, the
// 136th, before that request and the stop before the last record, so the relay holds fewer frames
// than the records from the held one on, which shows the server stalled.
func TestReadholdHoldsAWatchStalledOnItsFlowControl(t *testing.T) {
	rig := startReadhold(t, time.Hour, 270, 20<<10)
	rig.arm("stalled", "sessions")
	rig.next("the armed line", isEvent(holdArmed))
	watcher := rig.watch(testnats.Connect(t, rig.relayed))
	hold := rig.next("the hold line", isEvent(holdHold))
	before := readholdEntries(t, "the watch's records before the held one", watcher, rig.before(hold.Seq))
	testwait.Quiet(t, "the watch's updates", watcher.Updates(), 300*time.Millisecond,
		"the relay holds them, and no later event shows a frame passed early")
	rig.release()
	release := rig.next("the release line", isEvent(holdRelease))
	if release.Cause != releaseObserved {
		t.Fatalf("release line %+v, want cause %s", release, releaseObserved)
	}
	if remaining := len(rig.values) - len(before); release.Frames >= remaining {
		t.Fatalf("the relay held %d frames, no fewer than the %d records from the held one on, so the server sent every record and never stalled on its flow control", release.Frames, remaining)
	}
	after := readholdRest(t, "the watch's records after the release", watcher)
	rig.requireEachKeyOnce("the watch", append(before, after...), false)
}

// The relay binds the phase's first watch of the last value of each key, never a headers-only scan
// of the bucket that comes before it, as the interest marker collector's scan can: the scan's create
// is logged as headers_only, the hold names the watch, and the scan delivers every key and its nil
// marker while the watch is held.
func TestReadholdBindsOnlyTheReadsOwnWatch(t *testing.T) {
	rig := startReadhold(t, time.Hour, 200, 16)
	rig.arm("bound", "sessions")
	rig.next("the armed line", isEvent(holdArmed))
	client := testnats.Connect(t, rig.relayed)
	scan := rig.watch(client, jetstream.MetaOnly())
	if create := rig.next("the scan's create line", isEvent(holdCreate)); create.Kind != createHeadersOnly {
		t.Fatalf("the scan's create line %+v, want kind %s", create, createHeadersOnly)
	}
	watcher := rig.watch(client)
	create := rig.next("the watch's create line", isEvent(holdCreate))
	if create.Kind != createWatch {
		t.Fatalf("the watch's create line %+v, want kind %s", create, createWatch)
	}
	if hold := rig.next("the hold line", isEvent(holdHold)); hold.Conn != create.Conn || hold.Sid != create.Sid {
		t.Fatalf("hold line %+v, want the watch of %+v held", hold, create)
	}
	rig.requireEachKeyOnce("the scan", readholdRest(t, "the scan's records", scan), true)
	if slices.ContainsFunc(rig.lines(), isEvent(holdRelease)) {
		t.Fatal("the hold was released before the scan had delivered every key")
	}
	rig.release()
	rig.next("the release line", isEvent(holdRelease))
	rig.requireEachKeyOnce("the watch", readholdRest(t, "the watch's records", watcher), false)
}

// nats.go makes an ordered consumer again when it reads a gap: it moves the subscription to a new
// sid and inbox, an UNSUB of the old sid and a SUB of the new, and creates a consumer by start
// sequence there, from the stream sequence after the last record it took. The relay marks that create
// again for the bound watch, its start sequence one past the last record of the watch the relay
// passed, the released ones among them. It marks no other: not the same reset of a second watch on
// the same connection, nor the create of a third watch after a stop of the bound one, whose UNSUB
// is followed by its consumer delete and not by a SUB.
func TestReadholdMarksTheWatchMadeAgain(t *testing.T) {
	rig := startReadhold(t, time.Hour, 200, 16)
	rig.arm("again", "sessions")
	rig.next("the armed line", isEvent(holdArmed))
	client := testnats.Connect(t, rig.relayed)
	bound := rig.watch(client)
	boundCreate := rig.next("the bound watch's create line", isEvent(holdCreate))
	rig.next("the hold line", isEvent(holdHold))
	second := rig.watch(client)
	secondCreate := rig.next("the second watch's create line", isEvent(holdCreate))
	if boundCreate.Kind != createWatch || secondCreate.Kind != createWatch || boundCreate.Again || secondCreate.Again {
		t.Fatalf("create lines %+v and %+v, want two watches, neither made again", boundCreate, secondCreate)
	}
	rig.release()
	rig.next("the release line", isEvent(holdRelease))
	rig.requireEachKeyOnce("the bound watch", readholdRest(t, "the bound watch's records", bound), false)
	rig.requireEachKeyOnce("the second watch", readholdRest(t, "the second watch's records", second), false)

	consumers, err := bus.ListConsumers(testnats.Context(t), rig.direct, rig.stream)
	if err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	named := map[string]string{}
	for _, consumer := range consumers {
		named[consumer.Config.DeliverSubject] = consumer.Name
	}
	boundName, secondName := named[boundCreate.DeliverSubject], named[secondCreate.DeliverSubject]
	if boundName == "" || secondName == "" {
		t.Fatalf("the stream's consumers by deliver subject %v, want one on %s and one on %s", named, boundCreate.DeliverSubject, secondCreate.DeliverSubject)
	}

	testnats.OrderedConsumerGap(t, rig.direct, rig.stream, boundName).Send(t, client)
	again := rig.next("the create of the bound watch's consumer made again", isEvent(holdCreate))
	if again.Kind != createByStartSequence || !again.Again || again.Conn != boundCreate.Conn || again.LastPassed != rig.lastRevision() || again.OptStartSeq != again.LastPassed+1 {
		t.Fatalf("create line %+v, want the bound watch made again by start sequence, one past the last record passed, %d", again, rig.lastRevision())
	}
	testnats.OrderedConsumerGap(t, rig.direct, rig.stream, secondName).Send(t, client)
	if made := rig.next("the create of the second watch's consumer made again", isEvent(holdCreate)); made.Kind != createByStartSequence || made.Again {
		t.Fatalf("create line %+v, want the second watch made again by start sequence and not marked again", made)
	}

	if err := bound.Stop(); err != nil {
		t.Fatalf("stop the bound watch: %v", err)
	}
	if err := client.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the stop: %v", err)
	}
	third := rig.watch(client)
	if create := rig.next("the third watch's create line", isEvent(holdCreate)); create.Kind != createWatch || create.Again {
		t.Fatalf("create line %+v, want a watch not marked again", create)
	}
	rig.requireEachKeyOnce("the third watch", readholdRest(t, "the third watch's records", third), false)
	rig.requireAgainOrNothing("the bound watch", bound, true)
	rig.requireAgainOrNothing("the second watch", second, false)
}

// An arm file that names a bucket the relay does not know arms nothing: the relay takes the file
// away and logs no line, so the script's wait for the armed line fails, and a watch of the bucket
// delivers every key with nothing held or logged.
func TestReadholdRefusesABucketItDoesNotKnow(t *testing.T) {
	rig := startReadhold(t, time.Hour, 200, 16)
	rig.arm("unknown", "other")
	testwait.Until(t, "the relay to take the refused arm file away", func() (error, bool) {
		_, err := os.Stat(filepath.Join(rig.control, "arm"))
		return err, errors.Is(err, fs.ErrNotExist)
	})
	if lines := rig.lines(); len(lines) != 0 {
		t.Fatalf("the relay logged %+v for an arm file naming bucket other, want nothing", lines)
	}
	watcher := rig.watch(testnats.Connect(t, rig.relayed))
	rig.requireEachKeyOnce("the watch", readholdRest(t, "the watch's records", watcher), false)
	if lines := rig.lines(); len(lines) != 0 {
		t.Fatalf("the relay logged %+v with no phase armed, want nothing", lines)
	}
}

// lateHold is a relay holding one read, under a limit, since began, with its release file in place,
// and the log its release line goes to.
func lateHold(t *testing.T, limit time.Duration, began time.Time) (*readholdRelay, *heldRead, *bytes.Buffer) {
	t.Helper()
	control := t.TempDir()
	if err := os.WriteFile(filepath.Join(control, "release"), nil, 0o600); err != nil {
		t.Fatalf("create the release file: %v", err)
	}
	log := &bytes.Buffer{}
	relay := &readholdRelay{cfg: readholdConfig{control: control, log: log, limit: limit}}
	phase := &holdPhase{name: "late", stream: "KV_late", conn: 1, sid: "7"}
	held := &heldRead{phase: phase, link: &holdLink{number: 1, toClient: bufio.NewWriter(io.Discard)}, sid: "7", began: began}
	relay.hold = held
	return relay, held, log
}

// wantLimited fails t unless log holds one release line with cause limit and a hold of limit or
// longer.
func wantLimited(t *testing.T, log *bytes.Buffer, limit time.Duration) {
	t.Helper()
	var release holdEntry
	if err := json.Unmarshal(log.Bytes(), &release); err != nil {
		t.Fatalf("read the relay's release line %q: %v", log.String(), err)
	}
	if release.Event != holdRelease || release.Cause != releaseLimit || time.Duration(release.Held) < limit {
		t.Fatalf("release line %+v, want cause %s after a hold of %s or longer", release, releaseLimit, limit)
	}
}

// A release, with its release file there, of a hold that has run past its limit is logged as
// reaching it, cause limit: the judge makes only a limit release INVALID, so an observed release
// with a hold past the limit would pass a phase that a pause of the machine decided.
func TestReadholdReleasesAHoldPastItsLimitAsLimited(t *testing.T) {
	const limit = 200 * time.Millisecond
	relay, held, log := lateHold(t, limit, time.Now().Add(-2*limit))
	relay.release(held, releaseObserved)
	wantLimited(t, log, limit)
}

// A release that begins before the limit and gets the client connection only after it, as a
// release does behind a frame being written, is logged as reaching the limit: the release's time
// is the time it holds the connection, not the time it was called.
func TestReadholdTimesAReleaseOnceItHoldsTheConnection(t *testing.T) {
	const limit, short = 2 * time.Second, time.Second
	relay, held, log := lateHold(t, limit, time.Now())
	held.link.mu.Lock()
	called, released := make(chan struct{}), make(chan struct{})
	began := time.Now().Add(short - limit)
	held.began = began
	go func() {
		defer close(released)
		close(called)
		relay.release(held, releaseObserved)
	}()
	<-called
	if time.Since(began) >= limit {
		held.link.mu.Unlock()
		t.Fatal("the release was called after the hold's limit, so this run cannot tell when it took its time")
	}
	testwait.Eventually(t, "the hold to pass its limit while the release waits for the connection", func() bool {
		return time.Since(began) >= limit
	})
	held.link.mu.Unlock()
	testwait.Receive(t, "the release to return", released)
	wantLimited(t, log, limit)
}

// releaseOrderWriter is a client connection that, at its first write, reads whether the relay has
// logged the release and removed the release file by then.
type releaseOrderWriter struct {
	log     *bytes.Buffer
	release string
	writes  int
	logged  bool
	removed bool
}

func (w *releaseOrderWriter) Write(p []byte) (int, error) {
	if w.writes++; w.writes == 1 {
		var entry holdEntry
		w.logged = json.Unmarshal(w.log.Bytes(), &entry) == nil && entry.Event == holdRelease
		_, err := os.Stat(w.release)
		w.removed = errors.Is(err, fs.ErrNotExist)
	}
	return len(p), nil
}

// The release line is in the log, and the release file gone, before the first held frame reaches
// the client: that frame lets the listener's read go on to complete, after which the script judges
// the relay's log and arms the next phase without waiting for the goroutine that released. The
// frame is longer than the relay's write buffer, so its write reaches the client at once rather than
// at the flush.
func TestReadholdLogsTheReleaseBeforeItPassesTheHeldFrames(t *testing.T) {
	relay, held, log := lateHold(t, time.Hour, time.Now())
	client := &releaseOrderWriter{log: log, release: filepath.Join(relay.cfg.control, "release")}
	const buffer = 1 << 16
	held.link.toClient = bufio.NewWriterSize(client, buffer)
	value := strings.Repeat("v", buffer)
	held.frames = [][]byte{fmt.Appendf(nil, "MSG $KV.late.k1 7 %d\r\n%s\r\n", len(value), value)}
	relay.release(held, releaseObserved)
	switch {
	case client.writes == 0:
		t.Fatal("the release wrote no held frame to the client")
	case !client.logged || !client.removed:
		t.Fatalf("at the first held frame the release line was logged %v and the release file removed %v, want both", client.logged, client.removed)
	}
}

// Only a record of the bound watch's own subscription begins the hold: a record of another
// subscription on the same connection, past half its own first pending count, passes. And once
// nats.go has made the bound watch's consumer again, no record begins a hold in that phase.
func TestReadholdBeginsAHoldOnlyOnTheBoundWatchBeforeItIsMadeAgain(t *testing.T) {
	record := func(sid string, seq, pending uint64) ([]string, []byte) {
		reply := fmt.Sprintf("$JS.ACK.KV_bound.c%s.1.%d.%d.1797000000000000000.%d", sid, seq, seq, pending)
		frame := fmt.Appendf(nil, "MSG $KV.bound.k%d %s %s 2\r\nv1\r\n", seq, sid, reply)
		return []string{"MSG", fmt.Sprintf("$KV.bound.k%d", seq), sid, reply, "2"}, frame
	}
	relayWith := func(phase *holdPhase) (*readholdRelay, *holdLink) {
		var log bytes.Buffer
		relay := &readholdRelay{cfg: readholdConfig{log: &log, limit: time.Hour}, phase: phase}
		return relay, &holdLink{number: 1, toClient: bufio.NewWriter(io.Discard)}
	}

	relay, link := relayWith(&holdPhase{name: "bound", stream: "KV_bound", conn: 1, sid: "7", remade: map[string]bool{}})
	fields, frame := record("7", 1, 10)
	if held, began := relay.holds(link, fields, frame); held || began != nil {
		t.Fatalf("the bound watch's first record, 10 pending: held %v, began %v, want it passed", held, began)
	}
	fields, frame = record("9", 6, 4)
	if held, began := relay.holds(link, fields, frame); held || began != nil {
		t.Fatalf("another subscription's record, 4 pending: held %v, began %v, want it passed", held, began)
	}
	fields, frame = record("7", 6, 5)
	if held, began := relay.holds(link, fields, frame); !held || began == nil {
		t.Fatalf("the bound watch's record at half its first pending count: held %v, began %v, want the hold begun", held, began)
	}

	relay, link = relayWith(&holdPhase{name: "remade", stream: "KV_bound", conn: 1, sid: "8", remade: map[string]bool{"_INBOX.again": true}})
	for _, at := range []struct{ seq, pending uint64 }{{1, 10}, {6, 4}} {
		fields, frame = record("8", at.seq, at.pending)
		if held, began := relay.holds(link, fields, frame); held || began != nil {
			t.Fatalf("a record of the watch made again, %d pending: held %v, began %v, want it passed", at.pending, held, began)
		}
	}
}

// A release file left from before is gone once the relay is armed, so it cannot end the new
// phase's hold as soon as that hold begins.
func TestReadholdArmingRemovesAReleaseFileLeftFromBefore(t *testing.T) {
	rig := startReadhold(t, time.Hour, 1, 16)
	rig.release()
	rig.arm("next", "sessions")
	rig.next("the armed line", isEvent(holdArmed))
	if _, err := os.Stat(filepath.Join(rig.control, "release")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the release file left from before, after the armed line: %v, want it gone", err)
	}
}

// A hold still under way when the next phase arms, as one of a watch that nats.go moved off the
// held subscription can be, ends before the armed line, with its own phase's release line, cause
// armed, and its frames passed on: left under way it would keep the new phase from holding, and its
// waiting release would take the new phase's release file as its own. Its waiting release then does
// nothing, and leaves the new phase's file where it is.
func TestReadholdArmingEndsAHoldStillUnderWay(t *testing.T) {
	relay, held, log := lateHold(t, time.Hour, time.Now())
	relay.phase, relay.cfg.streams = held.phase, map[string]string{"sessions": "KV_next"}
	var client bytes.Buffer
	held.link.toClient = bufio.NewWriter(&client)
	held.frames = [][]byte{[]byte("MSG $KV.late.k1 7 2\r\nv1\r\n")}
	if err := os.Remove(filepath.Join(relay.cfg.control, "release")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relay.cfg.control, "arm"), []byte(`{"phase":"next","bucket":"sessions"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	relay.arm()
	lines := func() []holdEntry {
		t.Helper()
		var entries []holdEntry
		for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			var entry holdEntry
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("read the relay's log line %q: %v", line, err)
			}
			entries = append(entries, entry)
		}
		return entries
	}
	if got := lines(); len(got) != 2 || got[0].Event != holdRelease || got[0].Phase != "late" || got[0].Cause != releaseArmed || got[1].Event != holdArmed || got[1].Phase != "next" {
		t.Fatalf("the relay's log after arming %+v, want the late phase's release with cause %s, then the next phase's armed line", got, releaseArmed)
	}
	if relay.hold != nil || client.String() != string(held.frames[0]) {
		t.Fatalf("after arming the relay holds %v and passed %q, want no hold and the held frame passed", relay.hold, client.String())
	}

	release := filepath.Join(relay.cfg.control, "release")
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	relay.awaitRelease(testnats.Context(t), held)
	if got := lines(); len(got) != 2 {
		t.Fatalf("the relay's log after the ended hold's waiting release %+v, want no line added", got)
	}
	if _, err := os.Stat(release); err != nil {
		t.Fatalf("the next phase's release file after the ended hold's waiting release: %v, want it there", err)
	}
}

// readHolds reads the relay's log as the judge does while the relay may still be writing it: a
// last line with no newline yet is not read, and a line whose fields do not fit its event is
// refused, so the judge never decides on an entry it misread.
func TestReadholdLogSkipsAnUnendedLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "readhold.jsonl")
	armed := `{"time":100,"event":"armed","phase":"identical","stream":"KV_sessions"}`
	hold := `{"time":200,"event":"hold","phase":"identical","stream":"KV_sessions","conn":1,"sid":"7","consumer":"c1","seq":53000,"pending":52000,"first_pending":105999}`
	release := `{"time":300,"event":"release","phase":"identical","stream":"KV_sessions","cause":"observed","frames":12,"held":100}`
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(armed + "\n" + hold + "\n" + release[:len(release)/2])
	entries, err := readHolds(path, 0)
	if err != nil {
		t.Fatalf("readHolds with an unended last line: %v", err)
	}
	if len(entries) != 2 || entries[0].Event != holdArmed || entries[1].Event != holdHold || entries[1].Sid != "7" || entries[1].Pending != 52000 {
		t.Fatalf("readHolds with an unended last line = %+v, want the armed and hold lines alone", entries)
	}

	write(armed + "\n" + hold + "\n" + release + "\n")
	entries, err = readHolds(path, int64(len(armed)+1))
	if err != nil {
		t.Fatalf("readHolds from the second line: %v", err)
	}
	if len(entries) != 2 || entries[0].Event != holdHold || entries[1].Cause != releaseObserved || entries[1].Held != 100 {
		t.Fatalf("readHolds from the second line = %+v, want the hold and release lines", entries)
	}

	for _, bad := range []string{
		`{"time":300,"event":"release","phase":"identical","stream":"KV_sessions","cause":"later","frames":1,"held":1}`,
		`{"time":200,"event":"hold","phase":"identical","stream":"KV_sessions","conn":1,"seq":53000,"pending":1,"first_pending":2}`,
		`{"time":200,"event":"hold","phase":"identical","stream":"KV_sessions","conn":1,"sid":"7","seq":53000,"cause":"observed"}`,
		`{"time":150,"event":"create","phase":"identical","stream":"KV_sessions","kind":"pull","conn":1}`,
		`{"time":100,"event":"armed","phase":"","stream":"KV_sessions"}`,
		`{"time":100,"event":"disarmed","phase":"identical","stream":"KV_sessions"}`,
		`{"time":100,"event":"armed","phase":"identical","stream":"KV_sessions","color":"red"}`,
	} {
		write(armed + "\n" + bad + "\n")
		if entries, err := readHolds(path, 0); err == nil {
			t.Errorf("readHolds took %s as %+v, want it refused", bad, entries)
		} else if !strings.Contains(err.Error(), path) {
			t.Errorf("readHolds refused %s with %v, which names no file", bad, err)
		}
	}
}
