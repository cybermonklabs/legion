//go:build natslive

package scan_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// steppedIn activates partition of the world and starts none of its steps, on a connection of its
// own through a proxy, which it answers.
func (w *zeroWorld) steppedIn(t *testing.T, partition uint32, cfg scan.Config) (*scan.Partition, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), partition)
	if err != nil {
		t.Fatalf("activate partition %d as %s: %v", partition, cfg.Holder, err)
	}
	t.Cleanup(p.Close)
	return p, proxy
}

// requireEndsRow checks that p reads its state as row of the copy rules' table "What each state
// allows an end" and acts on it as that row says: a retire of the unmarked session sid is done
// unless the row lets no end apply, and the partition's ends are held exactly there. sid's answer is
// one of an unmarked session, so in row 1 it is done with no end.
func requireEndsRow(t *testing.T, p *scan.Partition, sid string, row int) {
	t.Helper()
	ctx := testnats.Context(t)
	if got := p.EndsRow(ctx); got != row {
		t.Fatalf("the state is row %d of the table, want row %d", got, row)
	}
	held := row == 2 || row == 5
	settled := func() bool {
		p.DrainMarks(ctx)
		return p.HoldsEnds() == held
	}
	testwait.Until(t, "the partition's ends to be held as the row says", func() (bool, bool) { return p.HoldsEnds(), settled() })
	retire := func() bool {
		done, err := p.RetireEnd(ctx, sid)
		if err != nil {
			t.Fatalf("retire of %s: %v", sid, err)
		}
		p.DrainMarks(ctx)
		return done
	}
	if !held {
		testwait.Until(t, "retire of an unmarked session to answer done", func() (bool, bool) { done := retire(); return done, done })
		return
	}
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if retire() {
			t.Fatalf("retire of %s answered done in row %d, want not done", sid, row)
		}
	}
}

// Every row of the copy rules' table "What each state allows an end", read by a partition other
// than partition 0, whose tasks would change the state under the test: the row, what retire reports
// and whether the wait of an end is a hold.
func TestWhatEachStateAllowsAnEnd(t *testing.T) {
	t.Parallel()
	const other = "ses_other_0"
	record := func(t *testing.T, w *zeroWorld) {
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+other, recordValue(t, other, 1))
	}
	wake := func(t *testing.T, w *zeroWorld) { w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false)) }
	all := func(plants ...func(*testing.T, *zeroWorld)) func(*testing.T, *zeroWorld) {
		return func(t *testing.T, w *zeroWorld) {
			for _, plant := range plants {
				plant(t, w)
			}
		}
	}
	for _, row := range []struct {
		name  string
		world zeroOptions
		plant func(*testing.T, *zeroWorld)
		want  int
	}{
		{"wake-key and every store read, whatever the marks-on read answers", zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusForbidden}, nil, 1},

		{"envoy_fanout's ends-identity missing", zeroOptions{marks: true, wake: true, ends: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) { w.deleteKey(t, native.FanoutBucket, native.EndsIdentityKey) }, 2},
		{"envoy_session_marks' ends-identity does not decode", zeroOptions{marks: true, wake: true, ends: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) {
				w.put(t, native.MarksBucket, native.EndsIdentityKey, []byte("no identity"))
			}, 2},
		{"envoy_session_marks' ends-identity names another identity", zeroOptions{marks: true, wake: true, ends: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) {
				w.put(t, native.MarksBucket, native.EndsIdentityKey, w.identityValue(t, "an-earlier-envoy-session-ends"))
			}, 2},
		{"the end durable missing", zeroOptions{marks: true, wake: true, ends: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) { w.deleteEndDurable(t, 1) }, 2},
		{"both mark buckets missing", zeroOptions{wake: true, object: http.StatusOK}, nil, 2},

		{"the object absent", zeroOptions{marks: true, object: http.StatusNotFound}, nil, 3},
		{"the object absent before either mark bucket exists", zeroOptions{object: http.StatusNotFound}, nil, 3},
		{"the object absent, a record beside a missing envoy_session_ends: the branch before the buckets", zeroOptions{marks: true, object: http.StatusNotFound},
			all(record, func(t *testing.T, w *zeroWorld) { deleteStream(t, w, "KV_"+native.EndsBucket) }), 3},
		{"none, a planted wake-key and copy", zeroOptions{marks: true, object: marksobjectNone},
			all(wake, func(t *testing.T, w *zeroWorld) {
				w.plantFanout(t, native.MarkCopyKeyPrefix+other, copyValue(t, other, 1))
			}), 3},
		{"none, a planted wake-key with no mark bucket and no marks-identity", zeroOptions{object: marksobjectNone}, wake, 3},
		{"none, a planted record that does not decode", zeroOptions{marks: true, object: marksobjectNone},
			func(t *testing.T, w *zeroWorld) {
				w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+other, []byte("no record"))
			}, 3},

		{"the object present before the first turn-on", zeroOptions{marks: true, object: http.StatusOK}, nil, 4},

		{"the marks-on read fails", zeroOptions{marks: true, object: http.StatusForbidden}, nil, 5},
		{"a wake-key that does not decode, the object present", zeroOptions{marks: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) { w.plantFanout(t, native.WakeKeyKey, []byte("no wake-key")) }, 5},
		{"a stale none beside a record and a wake-key", zeroOptions{marks: true, object: marksobjectNone}, all(record, wake), 5},
		{"a stale none beside a record with no wake-key", zeroOptions{marks: true, object: marksobjectNone}, record, 5},
		{"a stale none, envoy_session_marks lost after it stood", zeroOptions{object: marksobjectNone},
			all(wake, func(t *testing.T, w *zeroWorld) {
				w.plantFanout(t, native.MarksIdentityKey, w.identityValue(t, "the-lost-envoy-session-marks"))
			}), 5},
		{"envoy_session_marks missing while the object reads present", zeroOptions{object: http.StatusOK}, nil, 5},
		{"a record while the object reads present and wake-key is lost", zeroOptions{marks: true, object: http.StatusOK}, record, 5},
		{"a copy while the object reads present and wake-key is lost", zeroOptions{marks: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) {
				w.plantFanout(t, native.MarkCopyKeyPrefix+other, copyValue(t, other, 1))
			}, 5},
		{"a held key while the object reads present and wake-key is lost", zeroOptions{marks: true, object: http.StatusOK},
			func(t *testing.T, w *zeroWorld) {
				held, err := native.EncodeHeld(native.Held{})
				if err != nil {
					t.Fatalf("encode held: %v", err)
				}
				w.put(t, native.MarksBucket, native.HeldKeyPrefix+other, held)
			}, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.world.partitions = 2
			w := startZeroWorld(t, row.world)
			if row.plant != nil {
				row.plant(t, w)
			}
			p, _ := w.steppedIn(t, 1, w.marksConfig("replica-1", w.marks(t, false)))
			requireEndsRow(t, p, w.sessionIn(t, "ses_unmarked", 1), row.want)
			if n := w.object.reads.Load(); row.want == 1 && n != 0 {
				t.Errorf("the partition read the marks-on object %d times while wake-key reads, want none", n)
			}
		})
	}
}

// With the marks-on object absent and no wake-key listed, a read of envoy_session_marks that does
// not answer holds nothing until a listing of mark.* has answered since the activation, as on a stack
// whose grants do not carry the mark rows yet: retire is done, the lag counts nothing and partition 0
// shuts no gate. After one has answered, the same failure holds the partitions' gate, named by the
// planted_key series, until a listing answers again.
func TestAnUnansweredRecordListingHoldsOnlyAfterOneAnswered(t *testing.T) {
	t.Parallel()
	const statusOfMarks = "$JS.API.STREAM.INFO.KV_" + native.MarksBucket
	t.Run("what the partition allows an end", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, object: http.StatusNotFound})
		sid := w.sessionIn(t, "ses_unmarked", 1)
		conn, proxy := w.rig.ConnectFanout(t, 0)
		refused := proxy.RefuseRequests(statusOfMarks, "")
		p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.marksConfig("replica-1", w.marks(t, false))), 1)
		if err != nil {
			t.Fatalf("activate partition 1: %v", err)
		}
		t.Cleanup(p.Close)
		requireEndsRow(t, p, sid, 3)
		refused.Release()
		requireEndsRow(t, p, sid, 3)
		proxy.RefuseRequests(statusOfMarks, "")
		requireEndsRow(t, p, sid, 5)
	})
	t.Run("the gate partition 0 shuts", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		var refused *testnats.ReplacedAnswers
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, func(p *testnats.Proxy) { refused = p.RefuseRequests(statusOfMarks, "") })
		requireNever(t, 3*time.Second, "marks-reconciled written before a listing of mark.* answered", func() (string, bool) {
			_, ok := w.reconciled(t)
			return "it stands", ok
		})
		awaitPlanted(t, r.Partition, "no planted_key hold before a listing answered")
		refused.Release()
		w.requireNeverOnSettle(t, 0)
		again := r.proxy.RefuseRequests(statusOfMarks, "")
		testwait.Until(t, "marks-reconciled to name no marks identity once a later listing does not answer", func() (native.MarksReconciled, bool) {
			m, _ := w.reconciled(t)
			return m, m.MarksStreamID == ""
		})
		awaitPlanted(t, r.Partition, "planted_key naming the records it could not list", "mark-records")
		again.Release()
		w.requireNeverOnSettle(t, 0)
		awaitPlanted(t, r.Partition, "planted_key cleared once the listing answered")
	})
}

// While the marks-on object reads absent, a mark.* record that its leader lists and cannot read may be
// a standing mark: no end applies, retire is not done, the wait counts as lag, and partition 0 holds
// the partitions' gate with the planted_key series naming the record.
func TestAListedRecordThatCannotBeReadHoldsTheGate(t *testing.T) {
	t.Parallel()
	const other = "ses_other_0"
	unreadable := func(t *testing.T, p *testnats.Proxy) {
		p.NoMessageAnswers(t, fanouttest.MessageGet("KV_"+native.MarksBucket), native.MarkRecordKeyPrefix+other, testnats.UntilReleased)
	}
	t.Run("what the partition allows an end", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, object: marksobjectNone})
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+other, recordValue(t, other, 1))
		p, proxy := w.steppedIn(t, 1, w.marksConfig("replica-1", w.marks(t, false)))
		unreadable(t, proxy)
		requireEndsRow(t, p, w.sessionIn(t, "ses_unmarked", 1), 5)
	})
	t.Run("the gate partition 0 shuts", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+other, recordValue(t, other, 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, func(p *testnats.Proxy) { unreadable(t, p) })
		awaitPlanted(t, r.Partition, "planted_key naming the record its leader cannot read", native.MarkRecordKeyPrefix+other)
		requireNever(t, 3*time.Second, "marks-reconciled naming the marks identity beside a record that cannot be read", func() (string, bool) {
			m, _ := w.reconciled(t)
			return m.MarksStreamID, m.MarksStreamID != ""
		})
	})
}

// requestCounts counts subjects by their first five tokens, which name the request and its stream.
func requestCounts(subjects []string) map[string]int {
	counts := map[string]int{}
	for _, s := range subjects {
		parts := strings.Split(s, ".")
		counts[strings.Join(parts[:min(len(parts), 5)], ".")]++
	}
	return counts
}

// An idle partition reads the state of its ends once a minute where no mark can stand, as before a
// stack's first turn-on, and once each five seconds where an end applies. Each reading reads wake-key
// once, and nothing else of an idle partition does, so ten minutes of its clock show at most ten reads
// in row 3 and 120 in row 1, fewer where the test moves the clock on while a reading runs.
func TestAnIdlePartitionReadsTheStateOfItsEndsRarely(t *testing.T) {
	t.Parallel()
	const span = 10 * time.Minute
	for _, row := range []struct {
		name             string
		world            zeroOptions
		row, least, most int
	}{
		{"row 3, the marks-on object absent", zeroOptions{partitions: 2, marks: true, object: http.StatusNotFound}, 3, 6, 10},
		{"row 1, wake-key and every store read", zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK}, 1, 60, 120},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startZeroWorld(t, row.world)
			w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
			if row.row == 3 {
				w.requireNeverOnSettle(t, 0)
			}
			fake := clocktest.New(time.Now())
			cfg := w.marksConfig("replica-1", w.marks(t, true))
			cfg.Clock = fake
			r := w.start(t, 1, cfg, 1, nil)
			testwait.Until(t, "the partition's first reading of its state", func() (int, bool) {
				got := r.LastEndsRow()
				return got, got == row.row
			})
			for range 30 {
				fake.Advance(time.Second)
				time.Sleep(20 * time.Millisecond)
			}
			reads := r.proxy.RecordAnswers("$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket, native.WakeKeyKey)
			r.proxy.TakeSubjects(t)
			for moved := time.Duration(0); moved < span; moved += time.Second {
				fake.Advance(time.Second)
				time.Sleep(20 * time.Millisecond)
			}
			sent := r.proxy.TakeSubjects(t)
			got := len(reads.Answers())
			t.Logf("in %s of its clock the idle partition read wake-key %d times and sent %d requests and publishes: %v", span, got, len(sent), requestCounts(sent))
			if got < row.least || got > row.most {
				t.Errorf("in %s of its clock the idle partition read the state of its ends %d times, want %d to %d", span, got, row.least, row.most)
			}
		})
	}
}

// The first mark after a stack's turn-on ends the partition's reading that no mark can stand, which
// would stand for up to a minute more: the mark step's read finds wake-key, the ends step reads the
// state again at once, and an end right after the mark is answered.
func TestTheFirstMarkEndsAReadingThatNoMarkCanStand(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, ends: true, reconciled: true, object: http.StatusOK})
	sid := w.sessionIn(t, "ses_first_mark", 1)
	w.owned(t, sid, ctxN(1), 1)
	r := w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 1, nil)
	testwait.Until(t, "the partition's reading of a stack before its first turn-on", func() (int, bool) {
		got := r.LastEndsRow()
		return got, got == 4
	})
	w.wake = w.plantWakeKey(t)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the first mark is answered %+v, want applied", answer)
	}
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	if answer := w.awaitEndAnswerWithin(t, sid, ownerEndKey(t, sid), 20*time.Second); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the end right after the first mark is answered %+v, want ended (a) at N 1", answer)
	}
}

// Every read of the partition that finds wake-key ends the reading that no mark can stand, one that
// only keys an answer too: a refused mark of an owner that the setting does not list applies nothing,
// but shows that a mark can stand now.
func TestAReadThatOnlyKeysAnAnswerEndsAReadingThatNoMarkCanStand(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, ends: true, reconciled: true, object: http.StatusOK})
	sid := w.sessionIn(t, "ses_undeclared", 1)
	w.owned(t, sid, ctxN(1), 1)
	cfg := w.marks(t, true)
	cfg.OwnerLanes = []string{"another-owner"}
	r := w.start(t, 1, w.marksConfig("replica-1", cfg), 1, nil)
	testwait.Until(t, "the partition's reading of a stack before its first turn-on", func() (int, bool) {
		got := r.LastEndsRow()
		return got, got == 4
	})
	w.wake = w.plantWakeKey(t)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
		t.Fatalf("the undeclared owner's mark is answered %+v, want refused: off", answer)
	}
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool { return r.LastEndsRow() == 1 }) {
		t.Errorf("20s after the answer keyed by wake-key the partition's reading is row %d, want row 1", r.LastEndsRow())
	}
}

// overtakenObject is the marks-on object whose next read first runs before.
type overtakenObject struct {
	scan.MarksObject
	before func()
}

func (o *overtakenObject) Read(ctx context.Context) (marksobject.State, error) {
	if run := o.before; run != nil {
		o.before = nil
		run()
	}
	return o.MarksObject.Read(ctx)
}

// A reading that no mark can stand, begun before wake-key was created, is not kept where another read
// of the partition found wake-key before it ended: kept, it would hold for a minute that no mark can
// stand while one may.
func TestAReadingThatAFoundWakeKeyOvertookIsNotKept(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, ends: true, reconciled: true, object: http.StatusOK})
	cfg := w.marks(t, true)
	object := &overtakenObject{MarksObject: cfg.MarksOnObject}
	cfg.MarksOnObject = object
	p, _ := w.steppedIn(t, 1, w.marksConfig("replica-1", cfg))
	ctx := testnats.Context(t)
	if got := p.EndsRow(ctx); got != 4 {
		t.Fatalf("before the turn-on the state is row %d of the table, want row 4", got)
	}
	object.before = func() {
		w.plantWakeKey(t)
		if err := p.ReadWakeKey(ctx); err != nil {
			t.Fatalf("read wake-key: %v", err)
		}
	}
	if got, kept := p.EndsRow(ctx), p.LastEndsRow(); got != 0 || kept != 0 {
		t.Errorf("a reading that a found wake-key overtook answers row %d and is kept as row %d, want neither", got, kept)
	}
	if got := p.EndsRow(ctx); got != 1 {
		t.Errorf("the next reading is row %d, want row 1", got)
	}
}
