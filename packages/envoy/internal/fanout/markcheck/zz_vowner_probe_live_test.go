//go:build natslive

package markcheck

import (
	"bytes"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestVownerProbeMarkStoreWrites drives a real fan-out on the rig through every mark kind of
// envoy_fanout and envoy_session_marks (TestMarksVStorageFanoutKeysHaveForms' sequence, then the
// hold's barrier, the role service's stand-in put and a tombstone's purge), reads every $KV.> write
// as it arrives in STORE, and logs, per kind and writer account, the largest arrived header block,
// the block the stream keeps once it strips Nats-Request-Info, and the stored block read back from
// the stream for each key that stands at the end.
func TestVownerProbeMarkStoreWrites(t *testing.T) {
	r := StartRig(t, RigOptions{})
	p := &writeProbe{kinds: map[string]*probeKindStat{}, last: map[string]probeWrite{}}
	sub, err := r.Ops.AccountConn(nativeaccounts.StoreAccount).Subscribe("$KV.>", p.take)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		t.Fatalf("pending limits: %v", err)
	}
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
	t.Logf("PROBE step: restore, repair window and marks-repair done")

	const tombstoned, answered, operated, undecodable = "ses_probe_tombstone", "ses_probe_answered", "ses_probe_op", "ses_probe_held"
	registered(t, r, tombstoned)
	markApplied(t, r, tombstoned, 1, 1)
	ownerEnd(t, r, tombstoned)

	registered(t, r, answered)
	markApplied(t, r, answered, 1, 1)
	ownerEnd(t, r, answered)
	awaitFanoutKey(t, r, native.AnsweredKeyPrefix+nativeaccounts.RigOwner+"."+answered)

	registered(t, r, operated)
	markApplied(t, r, operated, 1, 1)
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s: %v", operated, err)
	}
	awaitRecord(t, r, "the operator's end of "+operated, operated, endedBy(native.MarkEndCaseB, 2))
	awaitFanoutKey(t, r, native.AnsweredKeyPrefix+nativeaccounts.RigOwner+"."+operated+native.EndOperatorSuffix)

	registered(t, r, undecodable)
	markApplied(t, r, undecodable, 1, 1)
	marksStream := "KV_" + native.MarksBucket
	if _, err := r.Ops.JetStream(marksStream).Publish(ctx, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+undecodable, []byte(`{"v":1,"not":"a mark"}`)); err != nil {
		t.Fatalf("put an undecodable record of %s: %v", undecodable, err)
	}
	r.Mark(t, undecodable, 1, 2)
	awaitFanoutKey(t, r, native.MarkHeldKeyPrefix+undecodable)
	testwait.Until(t, "held."+undecodable+" in envoy_session_marks", func() (bool, bool) {
		msg, err := r.Ops.Leader(marksStream).LastBySubject(ctx, marksStream, "$KV."+native.MarksBucket+"."+native.HeldKeyPrefix+undecodable)
		return err == nil, err == nil && natsgo.Header(msg.Header).Get("KV-Operation") == ""
	})
	t.Logf("PROBE step: answered, .op answered, markheld and held done")

	if err := holdrecord.Barrier(ctx, r.Ops.JetStream(marksStream), native.MarksBucket, "probe-hold-0123456789abcdef"); err != nil {
		t.Fatalf("the hold's barrier: %v", err)
	}
	fanouttest.PutRolesFence(t, r.Ops, 64)

	testwait.Until(t, tombstoned+"'s record deleted at EndKeyKeep, its copy turned into a tombstone", func() (native.MarkCopy, bool) {
		value, ok := fanoutKey(t, r, native.MarkCopyKeyPrefix+tombstoned)
		if !ok {
			return native.MarkCopy{}, false
		}
		c, err := native.DecodeMarkCopy(value)
		_, standing := r.Record(t, tombstoned)
		return c, err == nil && c.Tombstone != nil && !standing
	})
	t.Logf("PROBE step: tombstone done")
	p.report(t, r, "phase 1")

	testwait.Until(t, tombstoned+"'s tombstone purged at its keep", func() (bool, bool) {
		_, ok := fanoutKey(t, r, native.MarkCopyKeyPrefix+tombstoned)
		return !ok, !ok
	})
	testwait.Pause(3 * time.Second)
	f.Stop(t)
	testwait.Pause(2 * time.Second)
	p.report(t, r, "phase 2, fan-out stopped")
}

// writeProbe gathers every write that arrives on STORE's $KV.> by its mark kind.
type writeProbe struct {
	mu    sync.Mutex
	kinds map[string]*probeKindStat
	last  map[string]probeWrite
}

// probeWrite is one arrived write: its header block as it arrived, and as the stream keeps it with
// Nats-Request-Info stripped.
type probeWrite struct {
	arrived, arrivedLines int
	stored, storedLines   int
	names                 []string
	account               string
}

type probeKindStat struct {
	writes                       int
	arrived, arrivedLines        int
	arrivedSubject, requestInfo  string
	stored, storedLines          int
	storedSubject                string
	names                        map[string]bool
	measured, measuredLines      int
	measuredSubject, measuredRaw string
	checks                       []string
}

func (p *writeProbe) take(msg *natsgo.Msg) {
	tokens := strings.SplitN(msg.Subject, ".", 3)
	if len(tokens) < 3 {
		return
	}
	bucket, key := tokens[1], tokens[2]
	w := probeWrite{arrived: msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data), account: "no import"}
	info := msg.Header.Get("Nats-Request-Info")
	if info != "" {
		w.account = info
		if i := strings.Index(info, `","`); strings.HasPrefix(info, `{"acc":"`) && i > 0 {
			w.account = info[len(`{"acc":"`):i]
		}
	}
	for name, values := range msg.Header {
		w.arrivedLines += len(values)
		if name != "Nats-Request-Info" {
			w.names = append(w.names, name)
		}
	}
	slices.Sort(w.names)
	w.stored, w.storedLines = w.arrived, w.arrivedLines
	if info != "" {
		w.stored -= len("Nats-Request-Info: ") + len(info) + len("\r\n")
		w.storedLines--
		if w.storedLines == 0 {
			w.stored = 0
		}
	}
	kind := probeKind(bucket, key, msg.Header, msg.Data) + " by " + w.account
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.kinds[kind]
	if s == nil {
		s = &probeKindStat{names: map[string]bool{}}
		p.kinds[kind] = s
	}
	s.writes++
	if w.arrived > s.arrived {
		s.arrived, s.arrivedLines, s.arrivedSubject, s.requestInfo = w.arrived, w.arrivedLines, msg.Subject, info
	}
	if w.stored > s.stored {
		s.stored, s.storedLines, s.storedSubject = w.stored, w.storedLines, msg.Subject
	}
	for _, name := range w.names {
		s.names[name] = true
	}
	p.last[msg.Subject] = w
}

// report reads back the stored header block of every key that stands in the two mark stores and
// envoy_session_ends, then logs each kind.
func (p *writeProbe) report(t *testing.T, r *Rig, phase string) {
	t.Helper()
	ctx := testnats.Context(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, bucket := range []string{native.FanoutBucket, native.MarksBucket, native.EndsBucket} {
		stream := "KV_" + bucket
		listing, err := r.Ops.Leader(stream).ListSubjects(ctx, stream, "$KV."+bucket+".>")
		if err != nil {
			t.Logf("PROBE %s: list %s: %v", phase, stream, err)
			continue
		}
		subjects := make([]string, 0, len(listing.Subjects))
		for subject := range listing.Subjects {
			subjects = append(subjects, subject)
		}
		slices.Sort(subjects)
		for _, subject := range subjects {
			msg, err := r.Ops.Leader(stream).LastBySubject(ctx, stream, subject)
			if err != nil {
				t.Logf("PROBE %s: read %s: %v", phase, subject, err)
				continue
			}
			raw, err := r.Ops.Leader(stream).StoredHeaderBlock(ctx, stream, msg.Sequence)
			if err != nil {
				t.Logf("PROBE %s: stored header block of %s at %d: %v", phase, subject, msg.Sequence, err)
				continue
			}
			lines := 0
			if len(raw) > 0 {
				lines = bytes.Count(raw, []byte("\r\n")) - 2
			}
			last, seen := p.last[subject]
			kind := probeKind(bucket, strings.TrimPrefix(subject, "$KV."+bucket+"."), natsgo.Header(msg.Header), msg.Data) + " by " + last.account
			if !seen {
				kind = probeKind(bucket, strings.TrimPrefix(subject, "$KV."+bucket+"."), natsgo.Header(msg.Header), msg.Data) + " by an unseen writer"
			}
			s := p.kinds[kind]
			if s == nil {
				s = &probeKindStat{names: map[string]bool{}}
				p.kinds[kind] = s
			}
			if len(raw) >= s.measured {
				s.measured, s.measuredLines, s.measuredSubject, s.measuredRaw = len(raw), lines, subject, string(raw)
			}
			check := "matches"
			if !seen || last.stored != len(raw) || last.storedLines != lines {
				check = "DIFFERS"
			}
			s.checks = append(s.checks, check)
			if check != "matches" {
				t.Logf("PROBE %s: %s at %d stores a %d B block of %d lines %q; its last arrived write, less Nats-Request-Info, was %d B of %d lines (seen %t)", phase, subject, msg.Sequence, len(raw), lines, raw, last.stored, last.storedLines, seen)
			}
		}
	}
	kinds := make([]string, 0, len(p.kinds))
	for kind := range p.kinds {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		s := p.kinds[kind]
		names := make([]string, 0, len(s.names))
		for name := range s.names {
			names = append(names, name)
		}
		slices.Sort(names)
		matched := 0
		for _, c := range s.checks {
			if c == "matches" {
				matched++
			}
		}
		t.Logf("PROBE %s KIND %s | writes %d | arrived max %d B, %d lines, on %s, Nats-Request-Info %s | stored (arrived less Nats-Request-Info) max %d B, %d lines, on %s | names %v | stored read back %d B, %d lines, on %s: %q | standing keys whose stored block matches the last arrival less Nats-Request-Info: %d of %d",
			phase, kind, s.writes, s.arrived, s.arrivedLines, s.arrivedSubject, s.requestInfo, s.stored, s.storedLines, s.storedSubject, names, s.measured, s.measuredLines, s.measuredSubject, s.measuredRaw, matched, len(s.checks))
	}
}

// probeKind names the mark kind of a write of key to bucket: its key form, a markcopy.<sid> holding
// a tombstone told from a copy, and a delete or purge marker named as one.
func probeKind(bucket, key string, header natsgo.Header, data []byte) string {
	kind := bucket + " " + probeForm(bucket, key, data)
	if op := header.Get("KV-Operation"); op != "" {
		kind += " " + strings.ToLower(op) + " marker"
	}
	return kind
}

func probeForm(bucket, key string, data []byte) string {
	switch bucket {
	case native.FanoutBucket:
		switch {
		case strings.HasPrefix(key, native.MarkCopyKeyPrefix):
			if c, err := native.DecodeMarkCopy(data); err == nil && c.Tombstone != nil {
				return "markcopy.<sid> (tombstone)"
			}
			return "markcopy.<sid>"
		case strings.HasPrefix(key, native.MarkHeldKeyPrefix):
			return "markheld.<sid>"
		case strings.HasPrefix(key, native.AnsweredKeyPrefix) && strings.HasSuffix(key, native.EndOperatorSuffix):
			return "answered.<owner>.<sid>.op"
		case strings.HasPrefix(key, native.AnsweredKeyPrefix):
			return "answered.<owner>.<sid>"
		case strings.HasPrefix(key, native.MarksRepairKeyPrefix):
			return "marks-repair.<partition>"
		}
	case native.MarksBucket:
		switch {
		case strings.HasPrefix(key, native.MarkRecordKeyPrefix):
			return "mark.<sid>"
		case strings.HasPrefix(key, native.HeldKeyPrefix):
			return "held.<sid>"
		case strings.HasPrefix(key, "hold.barrier."):
			return "hold.barrier.<hold id>"
		}
	case native.EndsBucket:
		switch {
		case strings.HasPrefix(key, native.EndKeyPrefix) && strings.HasSuffix(key, native.EndOperatorSuffix):
			return "end.<owner>.<sid>.op"
		case strings.HasPrefix(key, native.EndKeyPrefix):
			return "end.<owner>.<sid>"
		case strings.HasPrefix(key, "hold.barrier."):
			return "hold.barrier.<hold id>"
		}
	}
	if i := strings.IndexByte(key, '.'); i >= 0 {
		return key[:i] + ".*"
	}
	return key
}
