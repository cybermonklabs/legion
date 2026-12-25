//go:build natslive

package markcheck

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// marks-v-storage, the mark kinds of envoy_fanout: the shortest sequence that stores each mark kind
// of envoy_fanout, since each case runs alone. A restore of envoy_session_marks with its restore wake
// writes marks-identity, ends-identity, marks-reconciled, marks-repair.<partition> and
// marks-repair; it comes first, since at a restore wake the owner puts again each end it made, which
// would start an answered end key's keep again. A mark applied and answered writes markcopy.<sid> and
// wake-key, and its owner's end (a) ends it; fan-out deletes that record at the shortened EndKeyKeep,
// which leaves its tombstone in markcopy.<sid>. Then an end (a) answered writes
// answered.<owner>.<sid>, an operator's end writes answered.<owner>.<sid>.op, and a record made
// undecodable writes markheld.<sid>. Pass: with fan-out stopped, every key of envoy_fanout, listed
// through the paged listing, matches exactly one form of topology.FanoutPersistedKinds(), each mark
// key's row states the terms TestTheFanoutMarkRowsCountTheirTerms sums (R copies and T tombstones at
// V, markheld.<sid> at most R + T, answered.* at most 2 × EndKeysMaxCount), and each value fits its
// row's bound.
func TestMarksVStorageFanoutKeysHaveForms(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)

	restored := restoreMarks(t, r, f, fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket), fanouttest.RestoreMarksOptions{})
	awaitRestoreWake(t, r, nativeaccounts.RigOwner, restored)
	repairKey := native.MarksRepairKeyPrefix + listenerwire.PartitionToken(0)
	testwait.Until(t, repairKey+" to close the repair window of "+restored, func() (native.MarksRepairPartition, bool) {
		value, ok := fanoutKey(t, r, repairKey)
		if !ok {
			return native.MarksRepairPartition{}, false
		}
		v, err := native.DecodeMarksRepairPartition(value)
		return v, err == nil && v.MarksStreamID == restored && v.Untouched != nil
	})
	testwait.Until(t, native.MarksRepairKey+" to report the repair of "+restored, func() (native.MarksRepair, bool) {
		value, ok := fanoutKey(t, r, native.MarksRepairKey)
		if !ok {
			return native.MarksRepair{}, false
		}
		v, err := native.DecodeMarksRepair(value)
		return v, err == nil && v.MarksStreamID == restored
	})

	const tombstoned, answered, operated, undecodable = "ses_forms_tombstone", "ses_forms_answered", "ses_forms_op", "ses_forms_held"
	registered(t, r, tombstoned)
	markApplied(t, r, tombstoned, 1, 1)
	ownerEnd(t, r, tombstoned)
	testwait.Until(t, tombstoned+"'s record deleted at EndKeyKeep, its copy turned into a tombstone", func() (native.MarkCopy, bool) {
		value, ok := fanoutKey(t, r, native.MarkCopyKeyPrefix+tombstoned)
		if !ok {
			return native.MarkCopy{}, false
		}
		c, err := native.DecodeMarkCopy(value)
		_, standing := r.Record(t, tombstoned)
		return c, err == nil && c.Tombstone != nil && !standing
	})

	registered(t, r, answered)
	markApplied(t, r, answered, 1, 1)
	ownerEnd(t, r, answered)
	answeredKey := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + answered
	awaitFanoutKey(t, r, answeredKey)

	registered(t, r, operated)
	markApplied(t, r, operated, 1, 1)
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s: %v", operated, err)
	}
	awaitRecord(t, r, "the operator's end of "+operated, operated, endedBy(native.MarkEndCaseB, 2))
	operatedKey := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + operated + native.EndOperatorSuffix
	awaitFanoutKey(t, r, operatedKey)

	registered(t, r, undecodable)
	markApplied(t, r, undecodable, 1, 1)
	marks := "KV_" + native.MarksBucket
	if _, err := r.Ops.JetStream(marks).Publish(ctx, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+undecodable, []byte(`{"v":1,"not":"a mark"}`)); err != nil {
		t.Fatalf("put an undecodable record of %s: %v", undecodable, err)
	}
	r.Mark(t, undecodable, 1, 2)
	heldKey := native.MarkHeldKeyPrefix + undecodable
	awaitFanoutKey(t, r, heldKey)

	f.Stop(t)
	stream := "KV_" + native.FanoutBucket
	type listed struct {
		listing bus.SubjectListing
		err     error
	}
	listing := testwait.Until(t, "the paged listing of envoy_fanout with fan-out stopped", func() (listed, bool) {
		l, err := r.Ops.Leader(stream).ListSubjects(ctx, stream, "$KV."+native.FanoutBucket+".>")
		return listed{l, err}, err == nil
	}).listing
	kinds := topology.FanoutPersistedKinds()
	rows := map[string]topology.FanoutPersistedKind{}
	for subject := range listing.Subjects {
		key := strings.TrimPrefix(subject, "$KV."+native.FanoutBucket+".")
		var forms []string
		for _, kind := range kinds {
			if kind.Store == topology.FanoutStateBucket && formMatches(kind.Form, key) {
				forms = append(forms, kind.Form)
				rows[key] = kind
			}
		}
		if len(forms) != 1 {
			t.Errorf("envoy_fanout's key %s matches the forms %v of topology.FanoutPersistedKinds, want exactly one", key, forms)
			delete(rows, key)
		}
	}

	copyTerms := func(kind topology.FanoutPersistedKind) bool {
		return kind.Counts["copy"] == topology.FanoutPerMarkRecord && kind.Counts["tombstone"] == topology.FanoutPerMarkTombstone && kind.MaxBytes == native.MarkCopyMaxBytes
	}
	decodeCopy := func(tombstone bool) func([]byte) error {
		return func(value []byte) error {
			c, err := native.DecodeMarkCopy(value)
			switch {
			case err != nil:
				return err
			case tombstone && (c.Tombstone == nil || c.Tombstone.Case != native.MarkEndCaseA):
				return fmt.Errorf("the copy %+v holds no tombstone of an end (a)", c)
			case !tombstone && c.Record == nil:
				return fmt.Errorf("the copy %+v holds no record", c)
			}
			return nil
		}
	}
	counted := func(count topology.FanoutCount) func(topology.FanoutPersistedKind) bool {
		return func(kind topology.FanoutPersistedKind) bool { return kind.Count == count }
	}
	for _, want := range []struct {
		key   string
		terms func(topology.FanoutPersistedKind) bool
		value func([]byte) error
	}{
		{native.MarkCopyKeyPrefix + tombstoned, copyTerms, decodeCopy(true)},
		{native.MarkCopyKeyPrefix + answered, copyTerms, decodeCopy(false)},
		{native.MarkCopyKeyPrefix + operated, copyTerms, decodeCopy(false)},
		{native.MarkCopyKeyPrefix + undecodable, copyTerms, decodeCopy(false)},
		{heldKey, counted(topology.FanoutPerMarkHeld), decodes(native.DecodeMarkHeld)},
		{answeredKey, counted(topology.FanoutPerAnsweredEndKey), decodes(native.DecodeEndAnswered)},
		{operatedKey, counted(topology.FanoutPerAnsweredEndKey), decodes(native.DecodeEndAnswered)},
		{repairKey, counted(topology.FanoutPerPartition), decodes(native.DecodeMarksRepairPartition)},
		{native.MarksRepairKey, counted(topology.FanoutOne), decodes(native.DecodeMarksRepair)},
		{native.MarksIdentityKey, counted(topology.FanoutOne), decodes(native.DecodeIdentityRecord)},
		{native.EndsIdentityKey, counted(topology.FanoutOne), decodes(native.DecodeIdentityRecord)},
		{native.MarksReconciledKey, counted(topology.FanoutOne), decodes(native.DecodeMarksReconciled)},
		{native.WakeKeyKey, counted(topology.FanoutOne), decodes(native.DecodeWakeKeyValue)},
	} {
		if _, ok := listing.Subjects["$KV."+native.FanoutBucket+"."+want.key]; !ok {
			t.Errorf("the listing of envoy_fanout holds no %s, which the case stored", want.key)
			continue
		}
		row, ok := rows[want.key]
		if !ok {
			continue
		}
		if !want.terms(row) {
			t.Errorf("%s's row %s counts %q with the terms %v and the bound %d, not the terms its form's keys take", want.key, row.Form, row.Count, row.Counts, row.MaxBytes)
		}
		value, ok := fanoutKey(t, r, want.key)
		if !ok {
			t.Errorf("%s reads no value with fan-out stopped", want.key)
			continue
		}
		if err := want.value(value); err != nil {
			t.Errorf("%s holds %q: %v", want.key, value, err)
		}
		if len(value) > row.MaxBytes {
			t.Errorf("%s holds %d bytes, past its row's bound of %d", want.key, len(value), row.MaxBytes)
		}
	}
}

// pagedKeys is how many mark.<sid> keys the paged listing case stores: one more than the 100,000
// subjects nats-server answers in one STREAM.INFO page, so a listing takes two pages.
const pagedKeys = 100_001

// pagedBatch is how many puts the paged listing case keeps unacknowledged at once.
const pagedBatch = 1000

// marks-v-storage, the paged listing: store 100,001 mark.<sid> keys in envoy_session_marks and list
// them through bus.ListSubjects; again with a key created between the two pages, and again with a
// key deleted by STREAM.MSG.DELETE between them. A fourth listing has a key written after its last
// page's state was read, which only its closing read can show. Pass: the keys come back in two pages
// at one sequence pair, each write between two reads makes the listing list again, and every
// listing holds the stream's keys at its last sequence and message count.
func TestMarksVStoragePagedListing(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	ctx := testnats.Context(t)
	stream := "KV_" + native.MarksBucket
	subject := func(sid string) string { return "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid }
	value, err := native.EncodeMarkRecord(native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1,
		PublicationID: strings.Repeat("0f", 16), Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner,
		Source:   native.MarkPosition{StreamID: r.StreamIdentity(t, bus.Stream), Seq: 1},
		MarkedAt: time.Now().UTC(), Version: 1,
		Term: native.MarkTerm{Counter: 1, StreamID: r.StreamIdentity(t, "KV_"+native.FanoutBucket)},
	})
	if err != nil {
		t.Fatalf("encode the stored keys' record: %v", err)
	}
	js := r.Ops.JetStream(stream)
	put := func(subject string) error {
		_, err := js.Publish(ctx, subject, value)
		return err
	}
	want := map[string]uint64{}
	for first := 0; first < pagedKeys; first += pagedBatch {
		var acks []jetstream.PubAckFuture
		for i := first; i < min(first+pagedBatch, pagedKeys); i++ {
			s := subject(fmt.Sprintf("ses_paged_%06d", i))
			ack, err := js.PublishAsync(s, value)
			if err != nil {
				t.Fatalf("put %s: %v", s, err)
			}
			acks, want[s] = append(acks, ack), 1
		}
		for _, ack := range acks {
			select {
			case <-ack.Ok():
			case err := <-ack.Err():
				t.Fatalf("put %s: %v", ack.Msg().Subject, err)
			case <-ctx.Done():
				t.Fatalf("put %s: no acknowledgement before the test's deadline", ack.Msg().Subject)
			}
		}
	}

	proxy := testnats.StartProxy(t, r.Servers[0].URL())
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", r.Operator(stream).Options(t)...)
	if err != nil {
		t.Fatalf("connect through the proxy as %s's operator: %v", stream, err)
	}
	t.Cleanup(conn.Close)
	client := &bus.Client{Conn: conn}
	created, deleted, late := subject("ses_created_between_pages"), subject("ses_paged_000005"), subject("ses_written_after_the_last_page")
	stored, err := r.Ops.Leader(stream).LastBySubject(ctx, stream, deleted)
	if err != nil {
		t.Fatalf("read %s: %v", deleted, err)
	}
	for _, run := range []struct {
		name string
		// during acts on the stream as the first round's page passes the proxy, after the server read
		// it: its first page, or its last. change is what that act makes of the stream's keys.
		during func(last bool) error
		change func()
		// pages are the filtered pages of each round the listing opens, and closers its closing reads.
		pages   []int
		closers int
	}{
		{name: "the stored keys", pages: []int{2}, closers: 1},
		{
			name: "a key created between the pages, sorting into the first",
			during: func(last bool) error {
				if last {
					return nil
				}
				return put(created)
			},
			change: func() { want[created] = 1 },
			pages:  []int{2, 2}, closers: 1,
		},
		{
			name: "a key of the first page deleted by STREAM.MSG.DELETE between the pages",
			during: func(last bool) error {
				if last {
					return nil
				}
				s, err := js.Stream(ctx, stream)
				if err != nil {
					return err
				}
				return s.DeleteMsg(ctx, stored.Sequence)
			},
			change: func() { delete(want, deleted) },
			pages:  []int{2, 2}, closers: 1,
		},
		{
			name: "a key written after the last page's state was read",
			during: func(last bool) error {
				if !last {
					return nil
				}
				return put(late)
			},
			change: func() { want[late] = 1 },
			pages:  []int{2, 2}, closers: 2,
		},
	} {
		counter := &pageCounter{t: t, during: run.during}
		rewritten := proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", counter.rewrite)
		listing, err := client.ListSubjects(ctx, stream, subject(">"))
		rewritten.Release()
		if err != nil {
			t.Fatalf("%s: the listing failed: %v", run.name, err)
		}
		pages, closers := counter.counts()
		if !slices.Equal(pages, run.pages) || closers != run.closers {
			t.Errorf("%s: the listing read rounds of %v filtered pages and %d closing reads, want rounds of %v and %d", run.name, pages, closers, run.pages, run.closers)
		}
		if run.change != nil {
			run.change()
		}
		s, err := js.Stream(ctx, stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		info, err := s.Info(ctx)
		if err != nil {
			t.Fatalf("read %s's state: %v", stream, err)
		}
		var missing, extra []string
		for key := range want {
			if _, ok := listing.Subjects[key]; !ok {
				missing = append(missing, key)
			}
		}
		for key, count := range listing.Subjects {
			if want[key] != count {
				extra = append(extra, key+"="+strconv.FormatUint(count, 10))
			}
		}
		if len(missing) > 0 || len(extra) > 0 || listing.Messages != uint64(len(want)) || listing.LastSeq != info.State.LastSeq || info.State.Msgs != uint64(len(want)) {
			t.Errorf("%s: the listing of %d keys at last sequence %d with %d messages misses %d keys %v and holds %d others %v; the stream holds %d keys at last sequence %d with %d messages",
				run.name, len(listing.Subjects), listing.LastSeq, listing.Messages, len(missing), firstOf(missing), len(extra), firstOf(extra), len(want), info.State.LastSeq, info.State.Msgs)
		}
	}
}

// firstOf is the first few of keys, sorted, for a failure's line.
func firstOf(keys []string) []string {
	slices.Sort(keys)
	return keys[:min(len(keys), 5)]
}

// pageCounter counts the STREAM.INFO answers of one listing as the proxy passes them on unchanged:
// a filtered page at offset 0 opens a round, and an answer with no subject total is a closing read,
// which names no filter. during runs as each page of the first round passes, after the server read
// it and before the client does.
type pageCounter struct {
	t      *testing.T
	during func(last bool) error

	mu      sync.Mutex
	pages   []int
	closers int
}

func (c *pageCounter) rewrite(answer testnats.Answer) testnats.Answer {
	var info struct {
		Total  int `json:"total"`
		Offset int `json:"offset"`
		State  struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		c.t.Errorf("decode a STREAM.INFO answer: %v", err)
		return answer
	}
	c.mu.Lock()
	if info.Total == 0 {
		c.closers++
		c.mu.Unlock()
		return answer
	}
	if info.Offset == 0 {
		c.pages = append(c.pages, 0)
	}
	c.pages[len(c.pages)-1]++
	first := len(c.pages) == 1
	c.mu.Unlock()
	if first && c.during != nil {
		if err := c.during(info.Offset+len(info.State.Subjects) >= info.Total); err != nil {
			c.t.Errorf("act on the stream as the first round's page at offset %d passes: %v", info.Offset, err)
		}
	}
	return answer
}

func (c *pageCounter) counts() ([]int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pages), c.closers
}

// endsLimit is envoy_session_ends' test byte limit in the full ends case: room for a few end keys,
// which the case's filler keys take.
const endsLimit = 4096

// marks-v-storage, the full ends bucket: with envoy_session_ends at a test limit and filled with
// keys the end reader never reads, let the owner's stand-in put the end (a) of a standing mark, then
// free room. Pass: the full bucket refuses the end key and the mark stands; once room frees, the
// owner's stand-in puts the key again, the stream stores it and fan-out applies the end.
func TestMarksVStorageEndsFull(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{EndsMaxBytes: endsLimit})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	const sid = "ses_ends_full"
	registered(t, r, sid)
	markApplied(t, r, sid, 1, 1)

	ends := "KV_" + native.EndsBucket
	js := r.Ops.JetStream(ends)
	var fillers []uint64
	for i := 0; ; i++ {
		ack, err := js.Publish(ctx, "$KV."+native.EndsBucket+".fill."+strconv.Itoa(i), []byte(strings.Repeat("f", 100)))
		var apiErr *jetstream.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode == 10077 {
			break
		}
		if err != nil || i > 100 {
			t.Fatalf("fill %s to its byte limit: %v after %d keys", ends, err, i)
		}
		fillers = append(fillers, ack.Sequence)
	}
	type ended struct {
		put fanouttest.EndPut
		err error
	}
	done := make(chan ended, 1)
	go func() {
		put, err := r.Owner.End(ctx, sid, native.MarkEndCaseA, 1, 1)
		done <- ended{put, err}
	}()
	testwait.Until(t, "the full "+ends+" to refuse the owner's end key", func() (int, bool) {
		refused := r.Owner.EndsRefusedFull(sid)
		return refused, refused > 0
	})
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	endSubject := "$KV." + native.EndsBucket + "." + key
	if msg, err := r.Ops.Leader(ends).LastBySubject(ctx, ends, endSubject); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("the end key refused full reads %d, %v; want no message", msg.Sequence, err)
	}
	if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil {
		t.Fatalf("while its end key is refused full, %s's record reads %+v (found %t); want the mark standing", sid, rec, ok)
	}
	stream, err := js.Stream(ctx, ends)
	if err != nil {
		t.Fatalf("read %s: %v", ends, err)
	}
	for _, seq := range fillers[:3] {
		if err := stream.DeleteMsg(ctx, seq); err != nil {
			t.Fatalf("free room in %s: %v", ends, err)
		}
	}
	got := testwait.Receive(t, "the owner's end key put again once room freed", done)
	msg, err := r.Ops.Leader(ends).LastBySubject(ctx, ends, endSubject)
	if got.err != nil || err != nil || msg.Sequence != got.put.Seq || got.put.RefusedFull < 1 {
		t.Fatalf("the owner's end landed as %+v, %v, and its key reads at %d, %v; want it stored after a refusal of the full bucket", got.put, got.err, msg.Sequence, err)
	}
	awaitRecord(t, r, "fan-out to apply the end put again", sid, endedBy(native.MarkEndCaseA, 1))
}

// marks-v-storage, the restore: take a backup of envoy_session_marks, envoy_session_ends and
// envoy_fanout while a session of an owner that is gone since holds a mark and a message waiting;
// after it, the rig's owner marks another session, and an operator ends the gone owner's mark by
// compare-and-set; then stop fan-out and restore the three stores with the streams from that backup.
// Pass: every owner's lane holds the restore wake; each marked session's contexts are kept past the
// absence bound; the mark whose operator end came after the backup stands, with the age of its
// unhandled copy, which envoy_marks_copy_unhandled_hour reads, past the alert's threshold, until the
// operator ends it again. Left out: the owner's rewrite of its marks at the restore wake (INFRA-9380),
// whose stand-in puts again only the ends it made, and each marked session's role claims after the
// restore (INFRA-8538 with INFRA-7055's mark change).
func TestMarksVStorageRestore(t *testing.T) {
	t.Parallel()
	const gone = "gone"
	r := StartRig(t, RigOptions{Owners: []string{gone}})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	s := r.Settings
	alert := unhandledHour(t, s)

	const waiting, later = "ses_restore_waiting", "ses_restore_later"
	waitingCtx := r.Heads.ContextOf(waiting, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, gone, 1))
	waitingCtx.Register()
	r.AwaitItems(t, "the registration", waitingCtx, native.MarkerRegistration)
	goneOwner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: gone})
	markAs(t, r, goneOwner, gone, waiting, 1, 1)
	mail, err := r.Senders.Daemon(ctx, waiting, []byte(`{"test":"waiting at the backup"}`))
	if err != nil {
		t.Fatalf("store %s's message: %v", waiting, err)
	}
	r.AwaitItems(t, "the message waiting at the backup", waitingCtx, native.MarkerRegistration, CopyOf(mail))
	goneOwner.Stop()
	testwait.Until(t, "partition 0's checkpoint to pass the waiting message", func() (uint64, bool) {
		got := r.Checkpoint(t, 0)
		return got, got >= mail
	})
	backup := map[string]fanouttest.BucketSnapshot{}
	for _, bucket := range []string{native.MarksBucket, native.EndsBucket, native.FanoutBucket} {
		backup[bucket] = fanouttest.SnapshotBucket(t, r.Ops, bucket)
	}

	laterCtx := registered(t, r, later)
	markApplied(t, r, later, 1, 1)
	operator := fanouttest.NewOperator(t, r.Rig, 0, r.Ops)
	if _, err := operator.End(ctx, gone, waiting, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s after the backup: %v", waiting, err)
	}
	awaitRecord(t, r, "the operator's end of "+waiting+" after the backup", waiting, endedBy(native.MarkEndCaseB, 2))
	f.Stop(t)

	fanouttest.RestoreMarks(t, r.Ops, backup[native.MarksBucket], fanouttest.RestoreMarksOptions{})
	for _, bucket := range []string{native.EndsBucket, native.FanoutBucket} {
		identity := id.New()
		fanouttest.RestoreBucket(t, r.Ops, bucket, backup[bucket], r.partitions, identity, "restore-"+bucket+"-"+identity)
	}
	restarted := time.Now()
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	restored := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	for _, owner := range []string{nativeaccounts.RigOwner, gone} {
		awaitRestoreWake(t, r, owner, restored)
	}

	var standing float64
	keptUntil := restarted.Add(s.AbsenceBound + s.HandBackReap)
	testwait.Until(t, "the restored stores to stand past the absence bound with "+waiting+"'s message unhandled", func() (string, bool) {
		if rec, ok := r.Record(t, waiting); !ok || rec.Ended != nil {
			t.Fatalf("after the restore %s's record reads %+v (found %t); want its mark standing, its operator end having come after the backup", waiting, rec, ok)
		}
		standing = f.Scrape(t)[service.CopyUnhandledAgeSeries]
		left := time.Until(keptUntil)
		return fmt.Sprintf("%s at %.1f s with %s left", service.CopyUnhandledAgeSeries, standing, left), left <= 0 && standing > alert
	})
	for sid, c := range map[string]*fanouttest.HeadContext{waiting: waitingCtx, later: laterCtx} {
		if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil {
			t.Errorf("after the restore %s's record reads %+v (found %t); want its mark standing", sid, rec, ok)
		}
		if value, kept := r.Kept(t, c); !kept {
			t.Errorf("after the restore %s's context %s, without presence past the absence bound, has the value %+v; want it kept registered", sid, c.Ctx, value)
		}
	}

	if _, err := operator.End(ctx, gone, waiting, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s put again after the restore: %v", waiting, err)
	}
	awaitRecord(t, r, "the operator's end of "+waiting+" put again after the restore", waiting, endedBy(native.MarkEndCaseB, 2))
	testwait.Until(t, service.CopyUnhandledAgeSeries+" to fall below the alert's threshold once "+waiting+" is ended", func() (float64, bool) {
		age := f.Scrape(t)[service.CopyUnhandledAgeSeries]
		return age, age <= alert
	})
}

// marks-v-storage, the repair: after a later backup of envoy_session_marks, let fan-out apply a new
// mark, an end (c) and an operator's end (b) by compare-and-set, each of the latter two to a mark the
// backup holds; then repair envoy_session_marks alone from that backup, with the other stores
// current. Pass: each standing mark stands as its owner last wrote it, and each ended mark reads
// ended, at its own case and N, or absent.
func TestMarksVStorageRepair(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	const standing, retired, operated, added = "ses_repair_standing", "ses_repair_c", "ses_repair_op", "ses_repair_new"
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{standing, retired, operated, added} {
		contexts[sid] = registered(t, r, sid)
	}
	for _, sid := range []string{standing, retired, operated} {
		markApplied(t, r, sid, 1, 1)
	}
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)

	markApplied(t, r, added, 1, 1)
	contexts[retired].Retire()
	awaitRecord(t, r, "the end (c) of "+retired, retired, endedBy(native.MarkEndCaseC, 1))
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s: %v", operated, err)
	}
	awaitRecord(t, r, "the operator's end of "+operated, operated, endedBy(native.MarkEndCaseB, 2))
	written := map[string]native.MarkRecord{}
	for _, sid := range []string{standing, added} {
		rec, ok := r.Record(t, sid)
		if !ok || rec.Ended != nil {
			t.Fatalf("before the repair %s's record reads %+v (found %t), want its mark standing", sid, rec, ok)
		}
		written[sid] = rec
	}

	restoreMarks(t, r, f, backup, fanouttest.RestoreMarksOptions{MarksAlone: true})
	for sid, before := range written {
		rec, ok := r.Record(t, sid)
		if !ok || rec.Ended != nil || rec.Owner != before.Owner || rec.Actor != before.Actor || rec.BindingGeneration != before.BindingGeneration ||
			rec.N != before.N || rec.PublicationID != before.PublicationID || rec.Source != before.Source || rec.Host != before.Host || rec.Title != before.Title {
			t.Errorf("after the repair %s's record reads %+v (found %t); want it standing as its owner last wrote it: %+v", sid, rec, ok, before)
		}
	}
	for sid, want := range map[string]native.MarkEndReport{retired: {Case: native.MarkEndCaseC, N: 1}, operated: {Case: native.MarkEndCaseB, N: 2}} {
		if rec, ok := r.Record(t, sid); ok && (rec.Ended == nil || rec.Ended.Case != want.Case || rec.Ended.N != want.N) {
			t.Errorf("after the repair %s's record reads %+v; want it ended (%s) at N %d, or absent", sid, rec, want.Case, want.N)
		}
	}
}

// registered is session sid's context 1, naming the rig's owner at binding 1, registered.
func registered(t *testing.T, r *Rig, sid string) *fanouttest.HeadContext {
	t.Helper()
	c := r.Context(sid, 1, 1)
	c.Register()
	r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	return c
}

// markApplied publishes the rig owner's mark of sid at n of binding (Rig.Mark) and waits for its
// answer, which must be applied.
func markApplied(t *testing.T, r *Rig, sid string, binding, n uint64) {
	t.Helper()
	id, p := r.Mark(t, sid, binding, n)
	answer := testwait.Until(t, "fan-out's answer to the mark of "+sid+" at "+strconv.FormatUint(p, 10), func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
	if answer.Applied == nil {
		t.Fatalf("the mark of %s at N %d is answered %+v, want applied", sid, n, answer.MarkAnswer)
	}
}

// markAs publishes owner's mark of sid at n of binding on owner's mark subject from o, owner's
// stand-in, under a fresh publication id, its one header, as Rig.Mark does for the rig's owner, and
// waits for its answer on owner's lane, which must be applied. It publishes once: the stand-in's
// Suspend asks again after each applied answer that names a copy unhandled, and fan-out's answer to
// a context holding only its registration marker names it so until that marker ages out.
func markAs(t *testing.T, r *Rig, o *fanouttest.Owner, owner, sid string, binding, n uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	id := hex.EncodeToString(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: owner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode %s's mark of %s at N %d: %v", owner, sid, n, err)
	}
	subject, err := native.MarkSubject(owner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s's %s: %v", owner, sid, err)
	}
	js, err := jetstream.New(o.Conn())
	if err != nil {
		t.Fatalf("open %s's JetStream: %v", owner, err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil || ack.Stream != bus.Stream || ack.Duplicate {
		t.Fatalf("store %s's mark of %s at N %d: %+v, %v", owner, sid, n, ack, err)
	}
	answer := testwait.Until(t, "fan-out's answer to "+owner+"'s mark of "+sid+" at "+strconv.FormatUint(ack.Sequence, 10), func() (LaneAnswer, bool) {
		for _, a := range r.AnswersOf(t, owner, sid) {
			if a.Echo.PublicationID == id {
				return a, true
			}
		}
		return LaneAnswer{}, false
	})
	if answer.Applied == nil {
		t.Fatalf("%s's mark of %s at N %d is answered %+v, want applied", owner, sid, n, answer.MarkAnswer)
	}
}

// ownerEnd has the rig's owner end sid's mark at N 1 of binding 1 with an end (a), and waits until
// fan-out applies it.
func ownerEnd(t *testing.T, r *Rig, sid string) {
	t.Helper()
	if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s: %v", sid, err)
	}
	awaitRecord(t, r, "the owner's end of "+sid, sid, endedBy(native.MarkEndCaseA, 1))
}

// awaitRecord waits until sid's record, or its absence, holds.
func awaitRecord(t *testing.T, r *Rig, what, sid string, holds func(native.MarkRecord, bool) bool) {
	t.Helper()
	testwait.Until(t, what, func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, holds(rec, ok)
	})
}

// endedBy holds for a record ended by endCase at n.
func endedBy(endCase string, n uint64) func(native.MarkRecord, bool) bool {
	return func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.Ended != nil && rec.Ended.Case == endCase && rec.Ended.N == n
	}
}

// fanoutKey is key's value in envoy_fanout, read at its leader; false for none, and for a key whose
// last message is a delete or a purge.
func fanoutKey(t *testing.T, r *Rig, key string) ([]byte, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s in envoy_fanout at its leader: %v", key, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return nil, false
	}
	return msg.Data, true
}

// awaitFanoutKey waits until key holds a value in envoy_fanout.
func awaitFanoutKey(t *testing.T, r *Rig, key string) {
	t.Helper()
	testwait.Until(t, key+" to hold a value in envoy_fanout", func() (string, bool) {
		value, ok := fanoutKey(t, r, key)
		return string(value), ok
	})
}

// restoreMarks restores envoy_session_marks from snap under the writer hold over f's proxy, lifts
// the hold once the restore has put reconcile-gen, waits until f's reconcile under the new identity
// has written marks-reconciled and opened every partition's gate (AwaitMarksOn), and answers the new
// identity.
func restoreMarks(t *testing.T, r *Rig, f *Fanout, snap fanouttest.BucketSnapshot, opts fanouttest.RestoreMarksOptions) string {
	t.Helper()
	opts.Proxies = []*testnats.Proxy{f.Proxy}
	fanouttest.RestoreMarks(t, r.Ops, snap, opts).Lift()
	r.AwaitMarksOn(t, f)
	return r.StreamIdentity(t, "KV_"+native.MarksBucket)
}

// awaitRestoreWake waits until owner's lane holds the restore wake naming marks as
// envoy_session_marks' identity.
func awaitRestoreWake(t *testing.T, r *Rig, owner, marks string) {
	t.Helper()
	testwait.Until(t, owner+"'s lane to hold the restore wake naming envoy_session_marks' identity "+marks, func() ([]native.MarksRestored, bool) {
		var wakes []native.MarksRestored
		for _, m := range r.Lane(t, owner) {
			if w := m.MarksRestored; w != nil {
				wakes = append(wakes, *w)
				if w.Bucket == native.MarksBucket && w.StreamID == marks {
					return wakes, true
				}
			}
		}
		return wakes, false
	})
}

// decodes is the check that a value decodes by decode.
func decodes[T any](decode func([]byte) (T, error)) func([]byte) error {
	return func(value []byte) error {
		_, err := decode(value)
		return err
	}
}

// formMatches reports whether key is of form, a key form of topology.FanoutPersistedKinds, token by
// token: <partition> a partition's number, any other bracketed token one non-empty token, and every
// other token itself. topology's own matcher is its tests' alone.
func formMatches(form, key string) bool {
	want, got := strings.Split(form, "."), strings.Split(key, ".")
	if len(want) != len(got) {
		return false
	}
	for i, token := range want {
		switch {
		case token == "<partition>":
			if _, err := strconv.ParseUint(got[i], 10, 32); err != nil {
				return false
			}
		case strings.HasPrefix(token, "<") && strings.HasSuffix(token, ">"):
			if got[i] == "" {
				return false
			}
		case token != got[i]:
			return false
		}
	}
	return true
}
