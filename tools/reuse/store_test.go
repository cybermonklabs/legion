package reuse

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testUnit() Unit {
	return Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestX"}}
}

var fileQ = Question{Kind: "file", Name: "data.json"}

func recordOf(run, hash string) Record {
	reads := []Read{{Question: fileQ, Answer: Answer{Hash: hash}}}
	return NewRecord(testUnit(), Result{Kind: ResultPass}, run, "commit-"+run, "full-suite", reads, true)
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) read() time.Time { return c.now }

func startClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
}

func eachStore(t *testing.T, check func(t *testing.T, store Store, clock *fakeClock)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) {
		clock := startClock()
		check(t, newMemory(clock.read), clock)
	})
	t.Run("directory", func(t *testing.T) {
		clock := startClock()
		check(t, dir{root: t.TempDir(), now: clock.read}, clock)
	})
}

func mustAdd(t *testing.T, store Store, records ...Record) {
	t.Helper()
	for _, rec := range records {
		if err := store.Add(t.Context(), rec); err != nil {
			t.Fatalf("Add of the record of %s: %v", rec.Run, err)
		}
	}
}

func mustRecords(t *testing.T, store Store) RecordSet {
	t.Helper()
	set, err := store.Records(t.Context(), testUnit())
	if err != nil {
		t.Fatalf("Records: %v", err)
	}
	return set
}

func mustInvalidations(t *testing.T, store Store) Invalidations {
	t.Helper()
	invalid, err := store.Invalidations(t.Context(), testUnit())
	if err != nil {
		t.Fatalf("Invalidations: %v", err)
	}
	return invalid
}

func runsOf(records []Record) []string {
	runs := make([]string, len(records))
	for i, rec := range records {
		runs[i] = rec.Run
	}
	return runs
}

func decideFrom(t *testing.T, store Store, hash string) Decision {
	t.Helper()
	return Decide(Request{
		Unit:      testUnit(),
		Records:   mustRecords(t, store),
		Answers:   AnswerMap{fileQ: {Hash: hash}},
		Trust:     TrustedWriters{"full-suite"},
		Invalid:   mustInvalidations(t, store),
		Freshness: Freshness{Newest: time.Now(), Complete: true, Now: time.Now()},
	})
}

func TestStoreKeepsTwoRecordsOfOneUnitWithDifferentAnswers(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		one, two := recordOf("run-1", "h1"), recordOf("run-2", "h2")
		mustAdd(t, store, one, two)
		for hash, want := range map[string]Record{"h1": one, "h2": two} {
			dec := decideFrom(t, store, hash)
			if !dec.Reuse || dec.Record.ID != want.ID {
				t.Fatalf("at answer %s the decision is reuse=%t for %q, want the record of %s", hash, dec.Reuse, dec.Reason, want.Run)
			}
		}
	})
}

func TestStoreListsRecordsNewestFirst(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, clock *fakeClock) {
		want := []string{}
		for i := range 6 {
			run := "run-" + strconv.Itoa(i)
			mustAdd(t, store, recordOf(run, "h"))
			want = append([]string{run}, want...)
			clock.now = clock.now.Add(time.Nanosecond)
		}
		if got := runsOf(mustRecords(t, store).Records()); !slices.Equal(got, want) {
			t.Fatalf("records are in the order %v, want %v", got, want)
		}
	})
}

func TestStoreOrdersRecordsOfOneInstantByIdentity(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		want := []RecordID{}
		for i := range 6 {
			rec := recordOf("run-"+strconv.Itoa(i), "h")
			mustAdd(t, store, rec)
			want = append(want, rec.ID)
		}
		slices.Sort(want)
		got := []RecordID{}
		for _, rec := range mustRecords(t, store).Records() {
			got = append(got, rec.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("records of one instant are in the order %v, want %v", got, want)
		}
	})
}

func TestStoreKeepsARecordAddedAgainInItsPlace(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, clock *fakeClock) {
		mustAdd(t, store, recordOf("run-1", "h"))
		clock.now = clock.now.Add(time.Second)
		mustAdd(t, store, recordOf("run-2", "h"))
		clock.now = clock.now.Add(time.Second)
		mustAdd(t, store, recordOf("run-1", "h"))
		if got, want := runsOf(mustRecords(t, store).Records()), []string{"run-2", "run-1"}; !slices.Equal(got, want) {
			t.Fatalf("after the older record was added again the order is %v, want %v", got, want)
		}
	})
}

func TestStoreAddRefusesAnInvalidRecord(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		forged := recordOf("run-1", "h1")
		forged.Run = "run-2"
		if err := store.Add(t.Context(), forged); err == nil {
			t.Fatal("Add of a record whose content is not that of its identity is nil")
		}
		if got := mustRecords(t, store); len(got.Records())+len(got.Unreadable()) != 0 {
			t.Fatalf("the refused record left %+v in the store", got)
		}
	})
}

func TestStoreHoldsTheRecordsOfWritersAtTheSameTime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	memory := Memory()
	for name, handles := range map[string][]Store{
		"memory":    {memory, memory},
		"directory": {Dir(root), Dir(root)},
	} {
		t.Run(name, func(t *testing.T) {
			const each = 16
			start := make(chan struct{})
			var wg sync.WaitGroup
			want := []string{}
			for h, store := range handles {
				for i := range each {
					run := "run-" + strconv.Itoa(h) + "-" + strconv.Itoa(i)
					want = append(want, run)
					wg.Go(func() {
						<-start
						if err := store.Add(t.Context(), recordOf(run, "h")); err != nil {
							t.Errorf("Add of %s: %v", run, err)
						}
					})
				}
			}
			close(start)
			wg.Wait()
			set := mustRecords(t, handles[0])
			got := runsOf(set.Records())
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) || len(set.Unreadable()) != 0 {
				t.Fatalf("two writers of %d records each left %d records and %d unreadable files", each, len(got), len(set.Unreadable()))
			}
		})
	}
}

func TestInvalidateWithdrawsTheNewestRecordAndLeavesOneThatDoesNotHold(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, clock *fakeClock) {
		older := recordOf("run-1", "h1")
		mustAdd(t, store, older)
		clock.now = clock.now.Add(time.Second)
		newer := recordOf("run-2", "h2")
		mustAdd(t, store, newer)
		cause := Cause{Run: "weekly-9", Commit: "deadbeef", Reason: "the test failed at the inputs of its stored pass"}
		marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h2"}}, cause)
		if err != nil {
			t.Fatalf("Invalidate: %v", err)
		}
		if !slices.Equal(marked, []RecordID{newer.ID}) {
			t.Fatalf("Invalidate marked %v, want only %v", marked, newer.ID)
		}
		if got, ok := mustInvalidations(t, store).Cause(newer.ID); !ok || got != cause {
			t.Fatalf("the cause is (%+v, %t), want %+v", got, ok, cause)
		}
		if dec := decideFrom(t, store, "h2"); dec.Reuse || dec.Reason != ReasonInvalidated {
			t.Fatalf("at the failing answers the decision is reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
		}
		if dec := decideFrom(t, store, "h1"); !dec.Reuse || dec.Record.ID != older.ID {
			t.Fatalf("at the other answers the decision is reuse=%t for %q, want the older record", dec.Reuse, dec.Reason)
		}
	})
}

func TestInvalidateWithdrawsEveryRecordThatHoldsForAStoreOpenedAfresh(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	one, two := recordOf("run-1", "h"), recordOf("run-2", "h")
	mustAdd(t, store, one, two)
	if dec := decideFrom(t, Dir(root), "h"); !dec.Reuse {
		t.Fatalf("before the invalidation the unit runs for %q", dec.Reason)
	}
	marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	want := []RecordID{one.ID, two.ID}
	slices.Sort(want)
	slices.Sort(marked)
	if !slices.Equal(marked, want) {
		t.Fatalf("Invalidate marked %v, want %v", marked, want)
	}
	dec := decideFrom(t, Dir(root), "h")
	if dec.Reuse || len(dec.Verdicts) != 2 {
		t.Fatalf("a store opened afresh gives reuse=%t with %d verdicts, want a run with 2", dec.Reuse, len(dec.Verdicts))
	}
	for _, verdict := range dec.Verdicts {
		if verdict.Reason != ReasonInvalidated {
			t.Fatalf("record %s is refused for %q, want %q", verdict.ID, verdict.Reason, ReasonInvalidated)
		}
	}
}

func TestInvalidateKeepsTheFirstCause(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		rec := recordOf("run-1", "h")
		mustAdd(t, store, rec)
		first := Cause{Run: "weekly-1", Commit: "c1", Reason: "the test failed"}
		for _, cause := range []Cause{first, {Run: "weekly-2", Commit: "c2", Reason: "the test failed again"}} {
			marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, cause)
			if err != nil || !slices.Equal(marked, []RecordID{rec.ID}) {
				t.Fatalf("Invalidate by %s = (%v, %v), want %v", cause.Run, marked, err, rec.ID)
			}
		}
		if got, _ := mustInvalidations(t, store).Cause(rec.ID); got != first {
			t.Fatalf("the cause is %+v, want the first one %+v", got, first)
		}
	})
}

func TestInvalidateNamesTheRecordsItCouldNotRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	writeRecordFile(t, root, "damaged.json", "{not json")
	marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if err == nil || !strings.Contains(err.Error(), "damaged.json") {
		t.Fatalf("Invalidate over a damaged record gives the error %v, want one that names damaged.json", err)
	}
	if !slices.Equal(marked, []RecordID{rec.ID}) || !mustInvalidations(t, store).Has(rec.ID) {
		t.Fatalf("Invalidate marked %v, want the readable record %v", marked, rec.ID)
	}
}

func TestADamagedInvalidationStillWithdrawsItsRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	if _, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"}); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	damaged := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), "weekly-9") {
			damaged++
			err = os.WriteFile(path, []byte("{"), 0o600)
		}
		return err
	})
	if err != nil || damaged != 1 {
		t.Fatalf("damaged %d invalidations, want 1: %v", damaged, err)
	}
	if dec := decideFrom(t, store, "h"); dec.Reuse || dec.Reason != ReasonInvalidated {
		t.Fatalf("with a damaged invalidation the decision is reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
	}
}

func writeRecordFile(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dirUnitPath(root, testUnit()), name), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestAFileTheDirectoryStoreCannotReadMakesTheUnitRun(t *testing.T) {
	t.Parallel()
	stored := func(rec Record) string {
		data, err := EncodeRecord(rec, startClock().now)
		if err != nil {
			t.Fatalf("EncodeRecord: %v", err)
		}
		return string(data)
	}
	next := recordOf("run-2", "h")
	otherUnit := NewRecord(Unit{Kind: UnitTest, Name: []string{"//pkg:other"}}, Result{Kind: ResultPass}, "run-3", "c", "full-suite", nil, true)
	for name, file := range map[string]struct{ name, content string }{
		"damaged":                  {string(next.ID) + ".json", stored(next)[:40]},
		"empty":                    {string(next.ID) + ".json", ""},
		"of an unknown version":    {string(next.ID) + ".json", strings.Replace(stored(next), `"version":1`, `"version":2`, 1)},
		"of another unit":          {string(otherUnit.ID) + ".json", stored(otherUnit)},
		"under another identity":   {strings.Repeat("0", 64) + ".json", stored(next)},
		"with a name of no record": {"record", stored(next)},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			store := Dir(root)
			mustAdd(t, store, recordOf("run-1", "h"))
			if dec := decideFrom(t, store, "h"); !dec.Reuse {
				t.Fatalf("before the file is there the unit runs for %q", dec.Reason)
			}
			writeRecordFile(t, root, file.name, file.content)
			unreadable := mustRecords(t, store).Unreadable()
			if len(unreadable) != 1 || filepath.Base(unreadable[0]) != file.name {
				t.Fatalf("Unreadable = %v, want only %s", unreadable, file.name)
			}
			if dec := decideFrom(t, store, "h"); dec.Reuse || dec.Reason != ReasonUnreadable {
				t.Fatalf("the decision is reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonUnreadable)
			}
		})
	}
}

func TestAddRepairsADamagedFileOfTheSameRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	writeRecordFile(t, root, string(rec.ID)+".json", "")
	mustAdd(t, store, rec)
	if dec := decideFrom(t, store, "h"); !dec.Reuse {
		t.Fatalf("after the record was added again the unit runs for %q", dec.Reason)
	}
}

func TestAStoreRefusesAnInvalidUnit(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		if _, err := store.Records(t.Context(), Unit{}); err == nil {
			t.Error("Records of a unit with no kind is nil")
		}
		if _, err := store.Invalidate(t.Context(), Unit{}, AnswerMap{}, Cause{}); err == nil {
			t.Error("Invalidate of a unit with no kind is nil")
		}
		if _, err := store.Invalidations(t.Context(), Unit{}); err == nil {
			t.Error("Invalidations of a unit with no kind is nil")
		}
	})
}

func TestAddRepairsAFileHoldingAnotherRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec, other := recordOf("run-1", "h"), recordOf("run-2", "h")
	mustAdd(t, store, other)
	held, err := EncodeRecord(other, startClock().now)
	if err != nil {
		t.Fatalf("EncodeRecord: %v", err)
	}
	writeRecordFile(t, root, string(rec.ID)+".json", string(held))
	mustAdd(t, store, rec)
	for _, got := range mustRecords(t, store).Records() {
		if got.ID == rec.ID {
			return
		}
	}
	t.Fatalf("Add over a file holding another record stored nothing; the unit holds %v", runsOf(mustRecords(t, store).Records()))
}

func TestInvalidateNamesNoRecordItCouldNotWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	blocked := filepath.Join(dirUnitPath(root, testUnit()), invalidDirName)
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if err == nil {
		t.Fatal("Invalidate over an unwritable list returned no error")
	}
	if len(marked) != 0 {
		t.Fatalf("Invalidate named %d records it could not write, want none", len(marked))
	}
}

func TestInvalidateDoesNotMistakeADirectoryForItsInvalidationFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	if err := os.MkdirAll(filepath.Join(dirUnitPath(root, testUnit()), invalidDirName, string(rec.ID)+recordSuffix), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"}); err == nil {
		t.Fatal("Invalidate over a directory at the invalidation path returned no error")
	}
	if dec := decideFrom(t, Dir(root), "h"); dec.Reuse {
		t.Fatalf("a store opened afresh reuses the record for %q, want it withdrawn", dec.Reason)
	}
}

func TestInvalidateReadsAnAbsentRecordedAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answers  Answers
		withdraw bool
	}{
		"still absent":      {AnswerMap{}, true},
		"no answers at all": {nil, true},
		"now has a value":   {AnswerMap{fileQ: {Hash: "h"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
				reads := []Read{{Question: fileQ, Answer: Answer{Absent: true}}}
				rec := NewRecord(testUnit(), Result{Kind: ResultPass}, "run-1", "commit-1", "full-suite", reads, true)
				mustAdd(t, store, rec)
				marked, err := store.Invalidate(t.Context(), testUnit(), tc.answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
				if err != nil {
					t.Fatalf("Invalidate: %v", err)
				}
				if got := slices.Contains(marked, rec.ID); got != tc.withdraw || mustInvalidations(t, store).Has(rec.ID) != tc.withdraw {
					t.Fatalf("Invalidate marked %v, want the record withdrawn=%t", marked, tc.withdraw)
				}
			})
		})
	}
}

type answersThen struct {
	answers Answers
	once    sync.Once
	then    func()
}

func (a *answersThen) Answer(q Question) Answer {
	a.once.Do(a.then)
	return a.answers.Answer(q)
}

func TestInvalidateWithdrawsARecordAddedWhileItRuns(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		first, late := recordOf("run-1", "h"), recordOf("run-2", "h")
		mustAdd(t, store, first)
		answers := &answersThen{
			answers: AnswerMap{fileQ: {Hash: "h"}},
			then:    func() { mustAdd(t, store, late) },
		}
		marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
		if err != nil {
			t.Fatalf("Invalidate: %v", err)
		}
		if !slices.Contains(marked, first.ID) || !slices.Contains(marked, late.ID) {
			t.Fatalf("Invalidate marked %v, want both %v and the record added while it ran %v", marked, first.ID, late.ID)
		}
		if dec := decideFrom(t, store, "h"); dec.Reuse {
			t.Fatalf("after the invalidation the unit reuses a record for %q, want every holding record withdrawn", dec.Reason)
		}
	})
}

func TestInvalidateAnswersThroughTheSameStore(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		rec := recordOf("run-1", "h")
		mustAdd(t, store, rec)
		answers := &answersThen{
			answers: AnswerMap{fileQ: {Hash: "h"}},
			then:    func() { mustRecords(t, store) },
		}
		done := make(chan []RecordID, 1)
		go func() {
			marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
			if err != nil {
				t.Errorf("Invalidate: %v", err)
			}
			done <- marked
		}()
		select {
		case marked := <-done:
			if !slices.Contains(marked, rec.ID) {
				t.Fatalf("Invalidate marked %v, want %v", marked, rec.ID)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Invalidate did not return while its answers read the same store")
		}
	})
}

func TestAStoreKeepsItsOwnCopyOfARecord(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		rec := recordOf("run-1", "h")
		mustAdd(t, store, rec)
		rec.Reads[0].Answer = Answer{Hash: "moved"}
		if dec := decideFrom(t, store, "moved"); dec.Reuse {
			t.Fatalf("a read changed after Add reused the stored pass for the new answer, reason %q", dec.Reason)
		}
		if dec := decideFrom(t, store, "h"); !dec.Reuse {
			t.Fatalf("the stored pass runs for %q after its caller changed its own slice", dec.Reason)
		}
		held := mustRecords(t, store).Records()
		held[0].Reads[0].Answer = Answer{Hash: "moved-again"}
		if dec := decideFrom(t, store, "moved-again"); dec.Reuse {
			t.Fatalf("a read changed through the records a lookup returned reused the stored pass, reason %q", dec.Reason)
		}
		if dec := decideFrom(t, store, "h"); !dec.Reuse || dec.Record.ID != rec.ID {
			t.Fatalf("after a caller edited the records a lookup returned, the stored pass gives reuse=%t for %q, want it still reused", dec.Reuse, dec.Reason)
		}
	})
}

func TestAStoreRefusesAUnitNameItCannotStoreUnchanged(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		raw := Unit{Kind: UnitTest, Name: []string{"\xff"}}
		replacement := Unit{Kind: UnitTest, Name: []string{"\ufffd"}}
		if raw.String() == replacement.String() {
			t.Fatalf("both unit names render as %q", raw.String())
		}
		reads := []Read{{Question: fileQ, Answer: Answer{Hash: "h"}}}
		rec := NewRecord(raw, Result{Kind: ResultPass}, "run-1", "commit-1", "full-suite", reads, true)
		if err := store.Add(t.Context(), rec); err == nil {
			t.Fatalf("Add of a record of the unit named %q is nil", raw.Name[0])
		}
		if _, err := store.Records(t.Context(), raw); err == nil {
			t.Fatalf("Records of the unit named %q is nil", raw.Name[0])
		}
		set, err := store.Records(t.Context(), replacement)
		if err != nil {
			t.Fatalf("Records of the other unit: %v", err)
		}
		if len(set.Records()) != 0 || len(set.Unreadable()) != 0 {
			t.Fatalf("a lookup of %q found %d records and %d unreadable files", replacement.Name[0], len(set.Records()), len(set.Unreadable()))
		}
	})
}

func TestAStoreRefusesEveryStringItCannotStoreUnchanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Record){
		"a question kind": func(r *Record) { r.Reads[0].Question.Kind = "fi\xffle" },
		"a question name": func(r *Record) { r.Reads[0].Question.Name = "da\xffta" },
		"an answer hash":  func(r *Record) { r.Reads[0].Answer.Hash = "h\xff" },
		"a result hash":   func(r *Record) { r.Result.Hash = "p\xff" },
		"the run":         func(r *Record) { r.Run = "run\xff" },
		"the commit":      func(r *Record) { r.Commit = "c\xff" },
		"the writer":      func(r *Record) { r.Writer = "w\xff" },
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
				good := recordOf("run-1", "h")
				mustAdd(t, store, good)
				args := recordOf("run-2", "h")
				change(&args)
				bad := NewRecord(args.Unit, args.Result, args.Run, args.Commit, args.Writer, args.Reads, args.Complete)
				if err := store.Add(t.Context(), bad); err == nil {
					t.Fatalf("Add of a record whose %s holds an invalid byte is nil", name)
				}
				if dec := decideFrom(t, store, "h"); !dec.Reuse || dec.Record.ID != good.ID {
					t.Fatalf("after the refused record, the good one gives reuse=%t for %q, want it reused", dec.Reuse, dec.Reason)
				}
			})
		})
	}
}

func TestADirectoryWhereARecordBelongsMakesTheUnitRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	good := recordOf("run-1", "h")
	mustAdd(t, store, good)
	if dec := decideFrom(t, store, "h"); !dec.Reuse {
		t.Fatalf("before the directory is there the unit runs for %q", dec.Reason)
	}
	other := recordOf("run-2", "h")
	if err := os.MkdirAll(filepath.Join(dirUnitPath(root, testUnit()), string(other.ID)+recordSuffix), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	set := mustRecords(t, store)
	if len(set.Unreadable()) != 1 {
		t.Fatalf("a directory where a record belongs gave %d unreadable entries, want 1", len(set.Unreadable()))
	}
	if dec := decideFrom(t, store, "h"); dec.Reuse || dec.Reason != ReasonUnreadable {
		t.Fatalf("with a directory where a record belongs the decision is reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonUnreadable)
	}
}

type addingAnswers struct {
	cancel context.CancelFunc
	calls  atomic.Int64
}

func (a *addingAnswers) Answer(q Question) Answer {
	a.calls.Add(1)
	if a.cancel != nil {
		a.cancel()
	}
	return AnswerMap{fileQ: {Hash: "h"}}.Answer(q)
}

func TestInvalidateStopsWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		rec := recordOf("run-1", "h")
		mustAdd(t, store, rec, recordOf("run-2", "h"))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		answers := &addingAnswers{cancel: cancel}
		marked, err := store.Invalidate(ctx, testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Invalidate under a cancelled context gave the error %v, want %v", err, context.Canceled)
		}
		if len(marked) != 0 {
			t.Fatalf("Invalidate named %d records after its context was cancelled, want none", len(marked))
		}
		if held := mustInvalidations(t, store); len(held) != 0 {
			t.Fatalf("Invalidate withdrew %d records after its context was cancelled, want none", len(held))
		}
		if calls := answers.calls.Load(); calls > 1 {
			t.Fatalf("Invalidate asked %d times after its context was cancelled on the first, want no more", calls)
		}
	})
}

type addingOnEachQuestion struct {
	t     *testing.T
	store Store
	limit int64
	asked atomic.Int64
}

func (a *addingOnEachQuestion) Answer(Question) Answer {
	n := a.asked.Add(1)
	if a.limit == 0 || n <= a.limit {
		run := "run-added-" + strconv.FormatInt(n, 10)
		if err := a.store.Add(context.Background(), recordReading(int(n), run)); err != nil {
			a.t.Errorf("Add of %s while the invalidation ran: %v", run, err)
		}
	}
	return Answer{Hash: "h"}
}

func recordReading(question int, run string) Record {
	asked := Question{Kind: "file", Name: "data-" + strconv.Itoa(question) + ".json"}
	reads := []Read{{Question: asked, Answer: Answer{Hash: "h"}}}
	return NewRecord(testUnit(), Result{Kind: ResultPass}, run, "commit-"+run, "full-suite", reads, true)
}

func TestInvalidateKeepsAnUnreadableRecordWhenTheRescanRunsOut(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := Dir(root)
	mustAdd(t, store, recordReading(0, "run-0"))
	writeRecordFile(t, root, "damaged.json", "{not json")
	answers := &addingOnEachQuestion{t: t, store: store, limit: invalidationRescans + 2}
	marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if err == nil || !strings.Contains(err.Error(), "damaged.json") {
		t.Fatalf("Invalidate gave the error %v after a record arrived between each of its scans, want one naming damaged.json", err)
	}
	if len(marked) != invalidationRescans+1 {
		t.Fatalf("Invalidate marked %d records over %d questions, want one for each of its %d scans", len(marked), answers.asked.Load(), invalidationRescans+1)
	}
}

func TestInvalidateStopsAtItsRescanBoundWhileRecordsKeepArriving(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		mustAdd(t, store, recordReading(0, "run-0"))
		answers := &addingOnEachQuestion{t: t, store: store}
		done := make(chan []RecordID, 1)
		go func() {
			marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
			if err != nil {
				t.Errorf("Invalidate: %v", err)
			}
			done <- marked
		}()
		select {
		case marked := <-done:
			if len(marked) != invalidationRescans+1 {
				t.Fatalf("Invalidate marked %d records while one arrived between every scan, want one for each of its %d scans", len(marked), invalidationRescans+1)
			}
			held := mustInvalidations(t, store)
			if len(held) != len(marked) {
				t.Fatalf("Invalidate withdrew %d records and named %d", len(held), len(marked))
			}
			for _, id := range marked {
				if !held.Has(id) {
					t.Fatalf("Invalidate named %v, which it did not withdraw", id)
				}
			}
			set := mustRecords(t, store)
			if len(set.Records()) != len(marked)+1 {
				t.Fatalf("the store holds %d records, want the %d withdrawn and the one that arrived during the last scan", len(set.Records()), len(marked))
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("Invalidate did not return while a record arrived between every scan; it had asked %d questions", answers.asked.Load())
		}
	})
}

type unitEditingAnswers struct {
	answers AnswerMap
	name    []string
}

func (u *unitEditingAnswers) Answer(q Question) Answer {
	u.name[len(u.name)-1] = "TestOther"
	return u.answers.Answer(q)
}

func TestInvalidateKeepsTheUnitItWasGiven(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		rec := recordOf("run-1", "h")
		mustAdd(t, store, rec)
		unit := Unit{Kind: testUnit().Kind, Name: slices.Clone(testUnit().Name)}
		answers := &unitEditingAnswers{answers: AnswerMap{fileQ: {Hash: "h"}}, name: unit.Name}
		marked, err := store.Invalidate(t.Context(), unit, answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
		if err != nil {
			t.Fatalf("Invalidate: %v", err)
		}
		if !slices.Contains(marked, rec.ID) {
			t.Fatalf("Invalidate marked %v, want %v", marked, rec.ID)
		}
		if dec := decideFrom(t, store, "h"); dec.Reuse {
			t.Fatalf("after an invalidation whose answers edited the unit name, the record is reused for %q", dec.Reason)
		}
	})
}

func TestInvalidateReadsOneStateOfTheWorldPerOperation(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
		first, second := recordOf("run-1", "h"), recordOf("run-2", "h")
		mustAdd(t, store, first, second)
		answers := &movingAnswers{answers: AnswerMap{fileQ: {Hash: "h"}}}
		marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
		if err != nil {
			t.Fatalf("Invalidate: %v", err)
		}
		want := []RecordID{first.ID, second.ID}
		slices.Sort(want)
		slices.Sort(marked)
		if !slices.Equal(marked, want) {
			t.Fatalf("with an answer set that moves after each read, Invalidate marked %v, want both records %v", marked, want)
		}
		if asked := answers.asked[fileQ]; asked != 1 {
			t.Fatalf("the invalidation asked the question of both records %d times, want once", asked)
		}
		held := mustInvalidations(t, store)
		if !held.Has(first.ID) || !held.Has(second.ID) {
			t.Fatalf("the store withdrew %d records, want both", len(held))
		}
		if dec := decideFrom(t, store, "h"); dec.Reuse || dec.Reason != ReasonInvalidated {
			t.Fatalf("after the invalidation the decision is reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
		}
	})
}

func TestInvalidateRefusesACauseItCannotStoreUnchanged(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]Cause{
		"the run":    {Run: "weekly\xff", Commit: "c", Reason: "the test failed"},
		"the commit": {Run: "weekly-9", Commit: "c\xff", Reason: "the test failed"},
		"the reason": {Run: "weekly-9", Commit: "c", Reason: "the test failed\xff"},
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, store Store, _ *fakeClock) {
				rec := recordOf("run-1", "h")
				mustAdd(t, store, rec)
				marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, cause)
				if err == nil {
					t.Fatalf("Invalidate under a cause whose %s holds an invalid byte is nil", name)
				}
				if len(marked) != 0 {
					t.Fatalf("Invalidate named %d records under the cause it refused, want none", len(marked))
				}
				if held := mustInvalidations(t, store); len(held) != 0 {
					t.Fatalf("Invalidate withdrew %d records under the cause it refused, want none", len(held))
				}
				if dec := decideFrom(t, store, "h"); !dec.Reuse || dec.Record.ID != rec.ID {
					t.Fatalf("after the refused cause the record gives reuse=%t for %q, want it still reused", dec.Reuse, dec.Reason)
				}
			})
		})
	}
}

func TestInvalidateKeepsTheCausePublishedFirstOfTwoRunningAtOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec := recordOf("run-1", "h")
	mustAdd(t, Dir(root), rec)
	first := Cause{Run: "weekly-1", Commit: "c1", Reason: "the test failed"}
	second := Cause{Run: "weekly-2", Commit: "c2", Reason: "the test failed again"}
	answers := AnswerMap{fileQ: {Hash: "h"}}
	clock := startClock()
	var once sync.Once
	var firstMarked []RecordID
	var firstErr error
	paused := dir{root: root, now: func() time.Time {
		once.Do(func() {
			firstMarked, firstErr = Dir(root).Invalidate(context.Background(), testUnit(), answers, first)
		})
		return clock.now
	}}
	marked, err := paused.Invalidate(t.Context(), testUnit(), answers, second)
	if firstErr != nil || !slices.Equal(firstMarked, []RecordID{rec.ID}) {
		t.Fatalf("the invalidation that published first marked (%v, %v), want %v", firstMarked, firstErr, rec.ID)
	}
	if err != nil || !slices.Equal(marked, []RecordID{rec.ID}) {
		t.Fatalf("the invalidation that found the cause published marked (%v, %v), want %v", marked, err, rec.ID)
	}
	if got, ok := mustInvalidations(t, Dir(root)).Cause(rec.ID); !ok || got != first {
		t.Fatalf("the cause is (%+v, %t), want the one published first %+v", got, ok, first)
	}
	if dec := decideFrom(t, Dir(root), "h"); dec.Reuse || dec.Reason != ReasonInvalidated {
		t.Fatalf("a store opened afresh gives reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
	}
}

func TestRecordSetOfKeepsItsOwnCopyOfTheRecordsItWasGiven(t *testing.T) {
	t.Parallel()
	rec := recordOf("run-1", "h")
	records := []Record{rec}
	set := RecordSetOf(records...)
	records[0].Run = "run-2"
	records[0].Reads[0].Answer = Answer{Hash: "moved"}
	held := set.Records()
	if held[0].Run != "run-1" || held[0].Valid() != nil {
		t.Fatalf("after its caller edited the records it was given, the set holds the record of %s, valid=%v", held[0].Run, held[0].Valid())
	}
	dec := Decide(Request{
		Unit:      testUnit(),
		Records:   set,
		Answers:   AnswerMap{fileQ: {Hash: "h"}},
		Trust:     TrustedWriters{"full-suite"},
		Invalid:   NoInvalidations(),
		Freshness: Freshness{Newest: time.Now(), Complete: true, Now: time.Now()},
	})
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != rec.ID {
		t.Fatalf("the set's record gives reuse=%t for %q, want it reused", dec.Reuse, dec.Reason)
	}
}
