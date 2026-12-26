package reuse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	fileQ = Question{Kind: "file", Name: "data.json"}
	declQ = Question{Kind: "declaration", Name: "pkg.Other"}
)

func recordOf(run, hash string) Record { return recordReading(run, hash, fileQ) }

func recordReading(run, hash string, questions ...Question) Record {
	reads := make([]Read, 0, len(questions))
	for _, q := range questions {
		reads = append(reads, Read{Question: q, Answer: Answer{Hash: hash}})
	}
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
		check(t, dirStore(t, t.TempDir(), clock.read), clock)
	})
}

func mustDir(t *testing.T, root string) Store {
	t.Helper()
	store, err := Dir(root)
	if err != nil {
		t.Fatalf("Dir(%s): %v", root, err)
	}
	return store
}

func dirStore(t *testing.T, root string, now func() time.Time) dir {
	t.Helper()
	store, err := newDir(root, now)
	if err != nil {
		t.Fatalf("newDir(%s): %v", root, err)
	}
	return store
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
		"directory": {mustDir(t, root), mustDir(t, root)},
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
	store := mustDir(t, root)
	one, two := recordOf("run-1", "h"), recordOf("run-2", "h")
	mustAdd(t, store, one, two)
	if dec := decideFrom(t, mustDir(t, root), "h"); !dec.Reuse {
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
	dec := decideFrom(t, mustDir(t, root), "h")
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
	store := mustDir(t, root)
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

func TestInvalidateNamesTheRecordItCouldNotReadWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := mustDir(t, root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	writeRecordFile(t, root, "damaged.json", "{not json")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := &cancellingAnswers{answers: &movingAnswers{answers: AnswerMap{fileQ: {Hash: "h"}}}, stop: cancel}
	marked, err := store.Invalidate(ctx, testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Invalidate = (%v, %v), want a cancellation", marked, err)
	}
	if !strings.Contains(err.Error(), "damaged.json") {
		t.Fatalf("the cancelled invalidation gives the error %v, want one that also names damaged.json", err)
	}
}

func TestInvalidateWritesNoWithdrawalAfterTheCancellationItSawAsItWrote(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := mustDir(t, root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := startClock()
	writing := dirStore(t, root, func() time.Time {
		cancel()
		return clock.now
	})
	marked, err := writing.Invalidate(ctx, testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Invalidate = (%v, %v), want a cancellation", marked, err)
	}
	if len(marked) != 0 {
		t.Fatalf("Invalidate named %v after the cancellation it saw as it wrote, want none", marked)
	}
	if held := mustInvalidations(t, store); len(held) != 0 {
		t.Fatalf("it withdrew %d records after the cancellation it saw as it wrote, want none", len(held))
	}
	if dec := decideFrom(t, store, "h"); !dec.Reuse || dec.Record.ID != rec.ID {
		t.Fatalf("after the cancelled invalidation the record gives reuse=%t for %q, want it still reusable", dec.Reuse, dec.Reason)
	}
}

type checkingContext struct {
	context.Context
	atCheck func()
}

func (c *checkingContext) Err() error {
	err := c.Context.Err()
	if at := c.atCheck; at != nil {
		c.atCheck = nil
		at()
	}
	return err
}

func TestTheMemoryStoreWritesNoWithdrawalAfterACancellationItSawWhileItWaitedForTheStore(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checking := &checkingContext{Context: ctx}
	store := newMemory(time.Now)
	rec, late := recordOf("run-1", "h"), recordOf("run-2", "h")
	mustAdd(t, store, rec)
	locked, checked, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	added := make(chan error, 1)
	store.now = func() time.Time {
		close(locked)
		<-checked
		cancel()
		close(cancelled)
		return time.Now()
	}
	store.step = func(name string) {
		if name != stepWithdraw {
			return
		}
		go func() { added <- store.Add(t.Context(), late) }()
		<-locked
		checking.atCheck = func() {
			close(checked)
			<-cancelled
		}
	}
	marked, err := store.Invalidate(checking, testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if held := <-added; held != nil {
		t.Fatalf("the Add that held the store: %v", held)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Invalidate = (%v, %v), want a cancellation", marked, err)
	}
	if len(marked) != 0 {
		t.Fatalf("Invalidate named %v after the cancellation it saw while it waited for the store, want none", marked)
	}
	if held := mustInvalidations(t, store); len(held) != 0 {
		t.Fatalf("it withdrew %d records after the cancellation it saw while it waited for the store, want none", len(held))
	}
	if dec := decideFrom(t, store, "h"); !dec.Reuse {
		t.Fatalf("after the cancelled invalidation the record runs for %q, want it still reusable", dec.Reason)
	}
}

func TestADamagedInvalidationStillWithdrawsItsRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := mustDir(t, root)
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
			store := mustDir(t, root)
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
	store := mustDir(t, root)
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
	store := mustDir(t, root)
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

func TestAddKeepsTheMomentARecordFirstLandedWhereAnotherWriterLandedItFirst(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := startClock()
	store := dirStore(t, root, clock.read)
	first, second := recordOf("run-1", "h"), recordOf("run-2", "h")
	lagging := dirStore(t, root, func() time.Time {
		mustAdd(t, store, first)
		clock.now = clock.now.Add(time.Second)
		mustAdd(t, store, second)
		clock.now = clock.now.Add(time.Second)
		return clock.now
	})
	mustAdd(t, lagging, first)
	if got, want := runsOf(mustRecords(t, store).Records()), []string{second.Run, first.Run}; !slices.Equal(got, want) {
		t.Fatalf("after another writer landed the record while this Add read the clock, the order is %v, want %v", got, want)
	}
}

func TestInvalidateNamesNoRecordItCouldNotWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := mustDir(t, root)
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
	store := mustDir(t, root)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	if err := os.MkdirAll(filepath.Join(dirUnitPath(root, testUnit()), invalidDirName, string(rec.ID)+recordSuffix), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"}); err == nil {
		t.Fatal("Invalidate over a directory at the invalidation path returned no error")
	}
	if dec := decideFrom(t, mustDir(t, root), "h"); dec.Reuse {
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
	store := mustDir(t, root)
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
	mustAdd(t, mustDir(t, root), rec)
	first := Cause{Run: "weekly-1", Commit: "c1", Reason: "the test failed"}
	second := Cause{Run: "weekly-2", Commit: "c2", Reason: "the test failed again"}
	answers := AnswerMap{fileQ: {Hash: "h"}}
	clock := startClock()
	var once sync.Once
	var firstMarked []RecordID
	var firstErr error
	paused := dirStore(t, root, func() time.Time {
		once.Do(func() {
			firstMarked, firstErr = mustDir(t, root).Invalidate(context.Background(), testUnit(), answers, first)
		})
		return clock.now
	})
	marked, err := paused.Invalidate(t.Context(), testUnit(), answers, second)
	if firstErr != nil || !slices.Equal(firstMarked, []RecordID{rec.ID}) {
		t.Fatalf("the invalidation that published first marked (%v, %v), want %v", firstMarked, firstErr, rec.ID)
	}
	if err != nil || !slices.Equal(marked, []RecordID{rec.ID}) {
		t.Fatalf("the invalidation that found the cause published marked (%v, %v), want %v", marked, err, rec.ID)
	}
	if got, ok := mustInvalidations(t, mustDir(t, root)).Cause(rec.ID); !ok || got != first {
		t.Fatalf("the cause is (%+v, %t), want the one published first %+v", got, ok, first)
	}
	if dec := decideFrom(t, mustDir(t, root), "h"); dec.Reuse || dec.Reason != ReasonInvalidated {
		t.Fatalf("a store opened afresh gives reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
	}
}

// TestADirectoryStoreWithdrawsBesideItsRecordsWhenItsAnswersMoveTheWorkingDirectory holds a store
// on an absolute root to writing where its records are while its answers move the working
// directory under it. Dir reads no working directory at this head, so the test passes against the
// root resolution it replaced too; it guards against a path joined against the directory of the
// moment coming back.
func TestADirectoryStoreWithdrawsBesideItsRecordsWhenItsAnswersMoveTheWorkingDirectory(t *testing.T) {
	base, other := t.TempDir(), t.TempDir()
	t.Chdir(base)
	records := filepath.Join(base, "records")
	store := mustDir(t, records)
	rec := recordOf("run-1", "h")
	mustAdd(t, store, rec)
	var moved error
	answers := &answersThen{
		answers: AnswerMap{fileQ: {Hash: "h"}},
		then:    func() { moved = os.Chdir(other) },
	}
	marked, err := store.Invalidate(t.Context(), testUnit(), answers, Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"})
	if moved != nil {
		t.Fatalf("the answers could not move the working directory: %v", moved)
	}
	if back := os.Chdir(base); back != nil {
		t.Fatalf("Chdir back to the directory the store was made in: %v", back)
	}
	if err != nil || !slices.Equal(marked, []RecordID{rec.ID}) {
		t.Fatalf("Invalidate = (%v, %v), want %v", marked, err, rec.ID)
	}
	if dec := decideFrom(t, store, "h"); dec.Reuse || dec.Reason != ReasonInvalidated {
		t.Fatalf("after the invalidation the record gives reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonInvalidated)
	}
	if dec := decideFrom(t, mustDir(t, records), "h"); dec.Reuse {
		t.Fatalf("a store opened afresh reuses the record for %q, want it withdrawn", dec.Reason)
	}
	held := dirUnitPath(records, testUnit())
	if !published(filepath.Join(held, invalidDirName, string(rec.ID)+recordSuffix)) {
		t.Fatalf("the withdrawal of %s is not beside the record under %s", rec.ID, held)
	}
	if _, err := os.Stat(filepath.Join(other, "records")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the store wrote under the directory its answers moved to: Stat = %v", err)
	}
}

// TestDirRefusesARootThatNamesNoOneDirectory holds Dir to an absolute root with no ".." element.
// At a755aed1706 an invalidation through "<base>/child/../records", with child a link to another
// directory, and one through "records" with PWD naming the working directory through such a link,
// each returned no error, withdrew nothing, and left the record reusable.
func TestDirRefusesARootThatNamesNoOneDirectory(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for name, root := range map[string]string{
		"a relative root": "records",
		"a relative root under the one of the moment": "./records",
		"no root at all": "",
		"an absolute root through a parent element":      base + "/child/../records",
		"an absolute root that ends in a parent element": base + "/..",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, err := Dir(root)
			if err == nil {
				t.Fatalf("Dir(%q) takes the root and returns %v, want a refusal", root, store)
			}
			if store != nil {
				t.Errorf("Dir(%q) refuses the root %q and returns the store %v", root, root, store)
			}
			if !strings.Contains(err.Error(), root) {
				t.Errorf("Dir(%q) refuses it with %q, which does not name the root", root, err)
			}
		})
	}
}

// TestDirTakesAnAbsoluteRootWhateverElseItsNamesHold holds the refusal above to the two forms it
// is for, so a root whose names merely hold dots or a trailing separator is still a root a store
// keeps records under.
func TestDirTakesAnAbsoluteRootWhateverElseItsNamesHold(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for name, root := range map[string]string{
		"a name that begins with two dots": filepath.Join(base, "..records"),
		"a name of three dots":             filepath.Join(base, "..."),
		"a trailing separator":             base + "/records/",
		"a here element":                   base + "/./records",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, err := Dir(root)
			if err != nil {
				t.Fatalf("Dir(%q) = %v, want a store", root, err)
			}
			rec := recordOf("run-1", "h")
			mustAdd(t, store, rec)
			if got := runsOf(mustRecords(t, store).Records()); !slices.Equal(got, []string{rec.Run}) {
				t.Fatalf("the store on %q holds %v, want the record of %s", root, got, rec.Run)
			}
		})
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

const (
	scheduleStepBudget   = 400
	maxSchedulePositions = 64
	damagedRecordName    = "damaged.json"
	scheduleAnswerHash   = "h"
	scheduleOtherHash    = "x"
)

var stepBoundaries = []string{stepScan, stepListed, stepRead, stepAnswered, stepWithdraw, stepReturn}

var (
	firstScheduleCause  = Cause{Run: "weekly-1", Commit: "c1", Reason: "the test failed"}
	secondScheduleCause = Cause{Run: "weekly-2", Commit: "c2", Reason: "the test failed again"}
)

type stepper struct {
	armed    bool
	at       int
	every    bool
	boundary string
	trace    []string
	fired    int
	over     bool
	act      func(step int)
	onBudget func()
}

func (s *stepper) step(name string) {
	if !s.armed || s.over {
		return
	}
	at := len(s.trace)
	s.trace = append(s.trace, name)
	if len(s.trace) >= scheduleStepBudget {
		s.over = true
		s.onBudget()
		return
	}
	fires := at == s.at || (s.every && at > s.at && name == s.boundary)
	if !fires {
		return
	}
	s.boundary = name
	s.fired++
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.act(at)
	}()
	<-done
}

type scheduleFixture struct {
	store  Store
	damage func()
	landed func() []string
}

type scheduleStore struct {
	name       string
	unreadable bool
	open       func(t *testing.T, root string, step stepHook) scheduleFixture
}

var scheduleStores = []scheduleStore{
	{
		name: "memory",
		open: func(_ *testing.T, _ string, step stepHook) scheduleFixture {
			held := newMemory(startClock().read)
			held.step = step
			return scheduleFixture{store: held}
		},
	},
	{
		name:       "directory",
		unreadable: true,
		open: func(t *testing.T, root string, step stepHook) scheduleFixture {
			held := dirStore(t, root, startClock().read)
			held.step = step
			return scheduleFixture{
				store:  held,
				damage: func() { writeRecordFile(t, root, damagedRecordName, "{not json") },
				landed: func() []string { return filesOfTheUnit(t, root) },
			}
		},
	},
}

// recordShape is what a record read: each question, answered as the schedule's world answers it,
// except the one at the place moved, which it answers otherwise. A shape that moves no read holds,
// and one that reads nothing always does.
type recordShape struct {
	reads []Question
	moved int
}

func holding(reads ...Question) recordShape { return recordShape{reads: reads, moved: -1} }

func movedAtTheLast(reads ...Question) recordShape {
	return recordShape{reads: reads, moved: len(reads) - 1}
}

func (s recordShape) record(run string) Record {
	reads := make([]Read, 0, len(s.reads))
	for i, q := range s.reads {
		hash := scheduleAnswerHash
		if i == s.moved {
			hash = scheduleOtherHash
		}
		reads = append(reads, Read{Question: q, Answer: Answer{Hash: hash}})
	}
	return NewRecord(testUnit(), Result{Kind: ResultPass}, run, "commit-"+run, "full-suite", reads, true)
}

type scheduleWorld struct {
	name    string
	records []recordShape
	prior   bool
	damaged bool
}

var envQ = Question{Kind: "env", Name: fileQ.Name}

var scheduleWorlds = []scheduleWorld{
	{name: "one record that holds", records: []recordShape{holding(fileQ)}},
	{name: "two records that hold and one that does not", records: []recordShape{holding(fileQ), holding(fileQ), movedAtTheLast(fileQ)}},
	{name: "two records an earlier cause withdrew", records: []recordShape{holding(fileQ), holding(fileQ)}, prior: true},
	{name: "two records and a file the store cannot read", records: []recordShape{holding(fileQ), holding(fileQ)}, damaged: true},
	{name: "two records that hold, each reading two questions", records: []recordShape{holding(fileQ, declQ), holding(fileQ, declQ)}},
	{name: "one record that read nothing", records: []recordShape{holding()}},
	{name: "a record of each length, the longest of which does not hold at a question of the same name",
		records: []recordShape{holding(), holding(fileQ), movedAtTheLast(fileQ, envQ)}},
}

func (w scheduleWorld) questions() []Question {
	var all []Question
	for _, shape := range w.records {
		for _, q := range shape.reads {
			if !slices.Contains(all, q) {
				all = append(all, q)
			}
		}
	}
	return all
}

func (w scheduleWorld) late(moved bool) recordShape {
	switch reads := w.questions(); {
	case !moved:
		return holding(reads...)
	case len(reads) == 0:
		return movedAtTheLast(fileQ)
	default:
		return movedAtTheLast(reads...)
	}
}

func scheduleAnswers(world scheduleWorld) AnswerMap {
	answers := AnswerMap{}
	for _, q := range world.questions() {
		answers[q] = Answer{Hash: scheduleAnswerHash}
	}
	return answers
}

type scheduleVariant struct {
	name   string
	cancel bool
	atAsk  bool
	every  bool
	moved  bool
}

var scheduleVariants = []scheduleVariant{
	{name: "a record that holds arrives"},
	{name: "a record that does not hold arrives", moved: true},
	{name: "the context is cancelled and a record that holds arrives", cancel: true},
	{name: "a record that holds arrives at every later step of that boundary", every: true},
	{name: "the context is cancelled at the first question and a record that holds arrives", atAsk: true},
}

type scheduleResult struct {
	fired      int
	boundary   string
	trace      []string
	violations []string
}

func traceFacts(trace []string) (scans, lastPassAnswered, lastListed int) {
	lastListed = -1
	for at, name := range trace {
		switch name {
		case stepScan:
			scans++
			lastPassAnswered = 0
		case stepAnswered:
			lastPassAnswered++
		case stepListed:
			lastListed = at
		}
	}
	return scans, lastPassAnswered, lastListed
}

func heldRecord(set RecordSet, id RecordID) bool {
	return slices.ContainsFunc(set.Records(), func(held Record) bool { return held.ID == id })
}

func runSchedule(t *testing.T, kind scheduleStore, world scheduleWorld, variant scheduleVariant, at int, root string) scheduleResult {
	t.Helper()
	run := &stepper{at: at, every: variant.every}
	res := scheduleResult{}
	fail := func(form string, args ...any) {
		res.violations = append(res.violations, fmt.Sprintf("%s: %s, %s, blocked at step %d of %q: %s",
			kind.name, world.name, variant.name, at, run.boundary, fmt.Sprintf(form, args...)))
	}
	fix := kind.open(t, root, run.step)
	holds := map[RecordID]bool{}
	fixtureRecord := func(name string, shape recordShape) Record {
		rec := shape.record(name)
		holds[rec.ID] = shape.moved < 0
		return rec
	}
	existing := []Record{}
	for i, shape := range world.records {
		existing = append(existing, fixtureRecord("held-"+strconv.Itoa(i), shape))
	}
	mustAdd(t, fix.store, existing...)
	unreadable := 0
	if world.damaged {
		fix.damage()
		unreadable = 1
	}
	before := Invalidations{}
	if world.prior {
		if _, err := fix.store.Invalidate(t.Context(), testUnit(), scheduleAnswers(world), firstScheduleCause); err != nil {
			t.Fatalf("the earlier invalidation: %v", err)
		}
		before = mustInvalidations(t, fix.store)
	}
	writing := t.Context()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelled := -1
	atCancel := Invalidations{}
	added := []Record{}
	addedAt := []int{}
	stop := func(step int) bool {
		if cancelled >= 0 {
			return true
		}
		cancel()
		cancelled = step
		held, err := fix.store.Invalidations(writing, testUnit())
		if err != nil {
			fail("Invalidations at the cancellation: %v", err)
			return false
		}
		atCancel = held
		return true
	}
	run.onBudget = cancel
	run.act = func(step int) {
		if variant.cancel && !stop(step) {
			return
		}
		rec := fixtureRecord("late-"+strconv.Itoa(len(added)), world.late(variant.moved))
		if err := fix.store.Add(writing, rec); err != nil {
			fail("the record that arrives at that step: %v", err)
			return
		}
		added = append(added, rec)
		addedAt = append(addedAt, step)
	}
	answers := &movingAnswers{answers: scheduleAnswers(world)}
	var asking Answers = answers
	if variant.atAsk {
		asking = &cancellingAnswers{answers: answers, stop: func() { stop(max(len(run.trace)-1, 0)) }}
	}
	run.armed = true
	marked, err := fix.store.Invalidate(ctx, testUnit(), asking, secondScheduleCause)
	run.armed = false
	res.fired, res.boundary, res.trace = run.fired, run.boundary, run.trace
	placed := scheduled{records: slices.Clone(existing), holds: holds, files: unreadable, cancelAt: cancelled, atAsk: variant.atAsk}
	for range existing {
		placed.arrival = append(placed.arrival, -1)
	}
	placed.records = append(placed.records, added...)
	placed.arrival = append(placed.arrival, addedAt...)
	if want := placed.steps(); !run.over && !slices.Equal(run.trace, want) {
		fail("it stepped through\n%v, want\n%v", run.trace, want)
	}
	if run.fired == 0 {
		return res
	}
	inv := mustInvalidations(t, fix.store)
	set := mustRecords(t, fix.store)
	scans, lastPassAnswered, lastListed := traceFacts(run.trace)
	stopped := errors.Is(err, context.Canceled)
	finished := !run.over && !stopped
	if run.over {
		fail("it passed %d steps without returning, so a writer that keeps adding records holds it for ever", scheduleStepBudget)
	}
	if stopped && cancelled < 0 && !run.over {
		fail("it returned the error %v, and neither this schedule nor its step budget cancelled its context", err)
	}
	if variant.atAsk && !stopped {
		fail("its context was cancelled at the question of step %d, and it returned the error %v, want a cancellation", cancelled, err)
	}
	if scans > invalidationRescans+1 {
		fail("it scanned %d times, want at most %d", scans, invalidationRescans+1)
	}
	if finished && scans < invalidationRescans+1 && lastPassAnswered > 0 {
		fail("it returned after %d scans whose last read %d records it had not seen, want a scan for each one", scans, lastPassAnswered)
	}
	if finished {
		for _, rec := range existing {
			if !holds[rec.ID] {
				continue
			}
			if !inv.Has(rec.ID) {
				fail("the record of %s existed when it began and holds at the answers, and it did not withdraw it", rec.Run)
			}
			if !slices.Contains(marked, rec.ID) {
				fail("it did not name the record of %s, which existed when it began and holds at the answers", rec.Run)
			}
		}
		for i, rec := range added {
			if holds[rec.ID] && addedAt[i] < lastListed && !inv.Has(rec.ID) {
				fail("the record of %s arrived at step %d, before the listing of step %d read it, and it did not withdraw it", rec.Run, addedAt[i], lastListed)
			}
		}
	}
	if cancelled >= 0 {
		for id := range inv {
			if !atCancel.Has(id) {
				fail("it withdrew the record %s after its context was cancelled at step %d", id, cancelled)
			}
		}
		for step, name := range run.trace {
			if name == stepScan && step > cancelled {
				fail("it scanned at step %d, after its context was cancelled at step %d", step, cancelled)
			}
		}
		if !stopped && !withdrewEveryHolding(atCancel, existing, holds) {
			fail("it returned the error %v after a cancellation that left records it had not withdrawn", err)
		}
	}
	for id, cause := range inv {
		if !holds[id] {
			fail("it withdrew the record %s, which does not hold at the answers", id)
		}
		want := secondScheduleCause
		if first, held := before.Cause(id); held {
			want = first
		}
		if cause != want {
			fail("the cause of the record %s is %+v, want %+v", id, cause, want)
		}
		if !before.Has(id) && !slices.Contains(marked, id) {
			fail("it withdrew the record %s in this call and did not name it", id)
		}
	}
	for _, id := range marked {
		if !inv.Has(id) {
			fail("it named the record %s, which it did not withdraw", id)
		}
	}
	named := slices.Clone(marked)
	slices.Sort(named)
	if len(slices.Compact(named)) != len(marked) {
		fail("it named %v, which holds one record twice", marked)
	}
	if finished {
		switch {
		case unreadable > 0 && (err == nil || !strings.Contains(err.Error(), damagedRecordName)):
			fail("it returned the error %v while it could not read a record of the unit, want one naming %s", err, damagedRecordName)
		case unreadable == 0 && err != nil:
			fail("it returned the error %v, want none", err)
		}
	}
	if got := len(set.Unreadable()); got != unreadable {
		fail("the unit holds %d records the store cannot read, want %d", got, unreadable)
	}
	for _, rec := range slices.Concat(existing, added) {
		if !heldRecord(set, rec.ID) {
			fail("the store no longer holds the record of %s", rec.Run)
		}
	}
	for _, q := range world.questions() {
		if asked := answers.asked[q]; asked > 1 || (finished && asked != 1) {
			fail("it asked the question %+v of the records %d times, want once", q, asked)
		}
	}
	if fix.landed != nil {
		want := []string{}
		for _, rec := range slices.Concat(existing, added) {
			want = append(want, string(rec.ID)+".json")
		}
		for id := range inv {
			want = append(want, "invalid/"+string(id)+".json")
		}
		if world.damaged {
			want = append(want, damagedRecordName)
		}
		slices.Sort(want)
		if got := fix.landed(); !slices.Equal(got, want) {
			fail("the files under its root are %v, want %v, each beside the records of the unit", got, want)
		}
	}
	return res
}

type scheduled struct {
	records  []Record
	arrival  []int
	holds    map[RecordID]bool
	files    int
	cancelAt int
	atAsk    bool
}

// steps is the whole trace an invalidation must leave under one schedule, worked out from what the
// schedule placed and never from the trace: a scan and a listing for each pass, a read for each
// file listed, an answer for each record not seen before, and a withdrawal for each of those that
// holds, until a pass finds no new record, the passes are used up, or the context is cancelled.
func (s scheduled) steps() []string {
	trace := []string{}
	cancelled, asked := false, false
	emit := func(name string) {
		cancelled = cancelled || !s.atAsk && len(trace) == s.cancelAt
		trace = append(trace, name)
	}
	pass := func(seen map[RecordID]bool) (again bool) {
		emit(stepScan)
		listed := []Record{}
		for i, rec := range s.records {
			if s.arrival[i] < len(trace) {
				listed = append(listed, rec)
			}
		}
		slices.SortFunc(listed, func(a, b Record) int { return strings.Compare(string(a.ID), string(b.ID)) })
		emit(stepListed)
		for range len(listed) + s.files {
			emit(stepRead)
		}
		withdraw := 0
		for _, rec := range listed {
			if cancelled || seen[rec.ID] {
				continue
			}
			seen[rec.ID], again = true, true
			if s.atAsk && !asked && len(rec.Reads) > 0 {
				asked, cancelled = true, true
			}
			emit(stepAnswered)
			if s.holds[rec.ID] {
				withdraw++
			}
		}
		for range withdraw {
			if !cancelled {
				emit(stepWithdraw)
			}
		}
		return again && !cancelled
	}
	seen := map[RecordID]bool{}
	for passes := 0; passes <= invalidationRescans && pass(seen); passes++ {
	}
	emit(stepReturn)
	return trace
}

func filesOfTheUnit(t *testing.T, root string) []string {
	t.Helper()
	name := sha256.Sum256([]byte(`test|//pkg:target|pkg|TestX`))
	home := hex.EncodeToString(name[:])
	held := filepath.Join(root, home[:2], home)
	files := []string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		under, err := filepath.Rel(held, path)
		files = append(files, filepath.ToSlash(under))
		return err
	})
	if err != nil {
		t.Fatalf("the files under %s: %v", root, err)
	}
	slices.Sort(files)
	return files
}

type cancellingAnswers struct {
	answers *movingAnswers
	stop    func()
	done    bool
}

func (c *cancellingAnswers) Answer(q Question) Answer {
	if !c.done {
		c.done = true
		c.stop()
	}
	return c.answers.Answer(q)
}

func withdrewEveryHolding(held Invalidations, records []Record, holds map[RecordID]bool) bool {
	for _, rec := range records {
		if holds[rec.ID] && !held.Has(rec.ID) {
			return false
		}
	}
	return true
}

func TestInvalidateUnderEverySchedule(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	schedules := map[string]int{}
	blocked := map[string]map[string]bool{}
	seen := map[string]bool{}
	violations := []string{}
	total, damaged := 0, 0
	for _, kind := range scheduleStores {
		blocked[kind.name] = map[string]bool{}
		for _, world := range scheduleWorlds {
			if world.damaged && !kind.unreadable {
				continue
			}
			for _, variant := range scheduleVariants {
				if variant.atAsk && len(world.questions()) == 0 {
					continue
				}
				positions, ends := 0, 0
				var last []string
				for at := range maxSchedulePositions {
					total++
					root := filepath.Join(base, strconv.Itoa(total))
					res := runSchedule(t, kind, world, variant, at, root)
					if err := os.RemoveAll(root); err != nil {
						t.Fatalf("RemoveAll of the schedule's own directory: %v", err)
					}
					violations = append(violations, res.violations...)
					for _, name := range res.trace {
						seen[name] = true
					}
					if res.fired == 0 {
						ends = len(res.trace)
						break
					}
					if at > 0 && !slices.Equal(last[:at], res.trace[:at]) {
						violations = append(violations, fmt.Sprintf("%s: %s, %s: the steps before %d are %v, and the schedule before it saw %v",
							kind.name, world.name, variant.name, at, res.trace[:at], last[:at]))
					}
					last = res.trace
					positions++
					schedules[kind.name]++
					blocked[kind.name][res.boundary] = true
					if world.damaged {
						damaged++
					}
				}
				if positions == maxSchedulePositions {
					violations = append(violations, fmt.Sprintf("%s: %s, %s: the walk stopped at its cap of %d positions, so it enumerated no boundary past that",
						kind.name, world.name, variant.name, maxSchedulePositions))
				}
				if finished := positions < maxSchedulePositions; finished && positions != ends {
					violations = append(violations, fmt.Sprintf("%s: %s, %s: the walk blocked %d steps of an invalidation that takes %d",
						kind.name, world.name, variant.name, positions, ends))
				}
			}
		}
	}
	for _, kind := range scheduleStores {
		for _, name := range stepBoundaries {
			if !blocked[kind.name][name] {
				violations = append(violations, fmt.Sprintf("%s: no schedule blocked the invalidation at the %q boundary", kind.name, name))
			}
		}
	}
	for name := range seen {
		if !slices.Contains(stepBoundaries, name) {
			violations = append(violations, fmt.Sprintf("the stores step at the %q boundary, which the walk does not enumerate", name))
		}
	}
	if damaged == 0 {
		violations = append(violations, "no store ran the schedules of a world holding a file it cannot read")
	}
	t.Logf("memory: %d schedules, directory: %d schedules, %d violations", schedules["memory"], schedules["directory"], len(violations))
	for _, violation := range violations[:min(len(violations), 20)] {
		t.Error(violation)
	}
	if len(violations) > 20 {
		t.Errorf("and %d violations more", len(violations)-20)
	}
}
