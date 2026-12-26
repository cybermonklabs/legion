package reuse

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
