package reuse

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

var laterCause = Cause{Run: "weekly-9", Commit: "c", Reason: "the test failed"}

func answersHeld() []Answer {
	return []Answer{{Absent: true}, {Hash: "h"}, {Hash: "x"}, {Hash: ""}, {Hash: "absent"}}
}

func listsOfReads() [][]Read {
	lists := [][]Read{nil}
	for _, first := range []Question{fileQ, envQ} {
		for _, one := range answersHeld() {
			lists = append(lists, []Read{{Question: first, Answer: one}})
			second := envQ
			if first == envQ {
				second = fileQ
			}
			for _, two := range answersHeld() {
				lists = append(lists, []Read{{Question: first, Answer: one}, {Question: second, Answer: two}})
			}
		}
	}
	return lists
}

func holdsIn(reads []Read, world AnswerMap) bool {
	return !slices.ContainsFunc(reads, func(read Read) bool {
		now, named := world[read.Question]
		if !named {
			now = Answer{Absent: true}
		}
		return now != read.Answer
	})
}

// TestInvalidateWithdrawsExactlyTheRecordsThatHold gives each store the records of every list of
// up to two reads, over two questions of one name and two kinds and five answers, all of one run
// and with each kind of result in turn, and invalidates at every pair of answers to the two. The
// records withdrawn and named must be those whose every read has the answer of now, the one that
// read nothing among them, once with every record in one unit and once with each record alone,
// and the decision that reads the store afterwards must reuse exactly where it did before and the
// record was left.
func TestInvalidateWithdrawsExactlyTheRecordsThatHold(t *testing.T) {
	t.Parallel()
	lists := listsOfReads()
	records := make([]Record, 0, len(lists))
	groups := [][]Record{nil}
	for i, reads := range lists {
		kind := []ResultKind{ResultPass, ResultFailure, ResultValue}[i%3]
		rec := NewRecord(testUnit(), Result{Kind: kind}, "one-run", "commit", "full-suite", reads, true)
		records = append(records, rec)
		groups = append(groups, []Record{rec})
	}
	if len(records) != 61 {
		t.Fatalf("there are %d lists of up to two reads, want 61", len(records))
	}
	groups[0] = records
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		for _, first := range answersHeld() {
			for _, second := range answersHeld() {
				world := AnswerMap{fileQ: first, envQ: second}
				for _, group := range groups {
					store := open()
					mustAdd(t, store, group...)
					want := []RecordID{}
					for _, rec := range group {
						if holdsIn(rec.Reads, world) {
							want = append(want, rec.ID)
						}
					}
					request := func() Request {
						req := baseRequest()
						req.Records, req.Invalid, req.Answers = mustRecords(t, store), mustInvalidations(t, store), world
						return req
					}
					if before := Decide(request()); before.Reuse != (len(want) > 0) {
						t.Fatalf("at %v the decision over %d records is reuse=%t for %q, want reuse=%t", world, len(group), before.Reuse, before.Reason, len(want) > 0)
					}
					marked, err := store.Invalidate(t.Context(), testUnit(), world, laterCause)
					if err != nil {
						t.Fatalf("Invalidate at %v: %v", world, err)
					}
					withdrawn := []RecordID{}
					for id := range mustInvalidations(t, store) {
						withdrawn = append(withdrawn, id)
					}
					for _, ids := range [][]RecordID{want, marked, withdrawn} {
						slices.Sort(ids)
					}
					if !slices.Equal(marked, want) || !slices.Equal(withdrawn, want) {
						t.Fatalf("at %v Invalidate over %d records, the first of which read %v, names %d and withdraws %d, want the %d that hold",
							world, len(group), group[0].Reads, len(marked), len(withdrawn), len(want))
					}
					if after := Decide(request()); after.Reuse {
						t.Fatalf("at %v a record is reused after the invalidation: %+v", world, after.Record)
					}
				}
			}
		}
	})
}

func eachStoreOver(t *testing.T, check func(t *testing.T, open func() Store)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		check(t, func() Store { return Memory() })
	})
	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		check(t, func() Store { return mustDir(t, t.TempDir()) })
	})
}

type fieldsSeen struct {
	all   []string
	shown map[string]bool
}

func fieldsToShow[T any]() *fieldsSeen {
	return &fieldsSeen{all: fields.Of(reflect.TypeFor[T](), nil), shown: map[string]bool{}}
}

func (f *fieldsSeen) changedAlone(at []string) (string, bool) {
	if len(at) != 1 {
		return "", false
	}
	return fields.Field(at[0]), true
}

func (f *fieldsSeen) check(t *testing.T, what string, never map[string]string) {
	t.Helper()
	for _, field := range f.all {
		if never[field] == "" && !f.shown[field] {
			t.Errorf("no two values that differ in %s alone show that a store %s", field, what)
		}
	}
	for field := range never {
		if !slices.Contains(f.all, field) || f.shown[field] {
			t.Errorf("%s is listed as a field that shows nothing here, and it does or is no field", field)
		}
	}
}

func storedRecordOf() Record {
	return NewRecord(testUnit(), Result{Kind: ResultPass, Hash: "p"}, "run", "commit", "full-suite", []Read{
		{Question: fileQ, Answer: Answer{Hash: "h"}}, {Question: envQ, Answer: Answer{Absent: true}},
	}, true)
}

// TestAStoreKeepsEveryFieldOfARecord changes each field of a record alone, by its type, and holds
// each store to handing back the changed record whole beside the one it was made from, where both
// are of one unit, and to withdrawing each of the two that holds. A field a record gains that its
// identity does not cover, or its stored form leaves out, fails here by name.
func TestAStoreKeepsEveryFieldOfARecord(t *testing.T) {
	t.Parallel()
	base, values := storedRecordOf(), fields.Values{}
	values.Collect(base)
	values.Add(".Unit.Kind", reflect.ValueOf(UnitModuleBuild))
	values.Add(".Result.Kind", reflect.ValueOf(ResultValue))
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		seen := fieldsToShow[Record]()
		for _, changed := range fields.Edits(base, values) {
			field, alone := seen.changedAlone(fields.Between(base, changed, 2))
			changed.ID = changed.identity()
			if !alone || field == ".ID" || changed.Valid() != nil {
				continue
			}
			store := open()
			mustAdd(t, store, base, changed)
			for _, want := range []Record{base, changed} {
				set, err := store.Records(t.Context(), want.Unit)
				if err != nil {
					t.Fatalf("Records: %v", err)
				}
				held := slices.ContainsFunc(set.Records(), func(rec Record) bool { return len(fields.Between(rec, want, 1)) == 0 })
				if !held {
					t.Fatalf("two records that differ in %s alone are stored, and the store hands back %s, without %s",
						field, fields.Text(set.Records()), fields.Text(want))
				}
			}
			for _, unit := range []Unit{base.Unit, changed.Unit} {
				world, want := AnswerMap{fileQ: {Hash: "h"}}, []RecordID{}
				for _, rec := range []Record{base, changed} {
					if unit.String() == rec.Unit.String() && holdsIn(rec.Reads, world) {
						want = append(want, rec.ID)
					}
				}
				marked, err := store.Invalidate(t.Context(), unit, world, laterCause)
				if err != nil {
					t.Fatalf("Invalidate: %v", err)
				}
				slices.Sort(want)
				slices.Sort(marked)
				if !slices.Equal(marked, want) {
					t.Fatalf("of two records that differ in %s alone Invalidate withdraws %v, want each that holds, %v", field, marked, want)
				}
			}
			seen.shown[field] = true
		}
		seen.check(t, "keeps it", map[string]string{".ID": "a record's identity is worked out from the rest of it"})
	})
}

// TestAStoreKeepsEveryFieldOfACause changes each field of a cause alone, by its type, and holds
// each store to handing back the cause it was given.
func TestAStoreKeepsEveryFieldOfACause(t *testing.T) {
	t.Parallel()
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		seen := fieldsToShow[Cause]()
		for _, changed := range fields.Edits(laterCause, nil) {
			field, alone := seen.changedAlone(fields.Between(laterCause, changed, 2))
			if !alone || changed.Valid() != nil {
				continue
			}
			store, rec := open(), recordOf("run", "h")
			mustAdd(t, store, rec)
			if _, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "h"}}, changed); err != nil {
				t.Fatalf("Invalidate: %v", err)
			}
			if held, _ := mustInvalidations(t, store).Cause(rec.ID); len(fields.Between(held, changed, 1)) != 0 {
				t.Fatalf("a cause that differs in %s comes back as %s, want %s", field, fields.Text(held), fields.Text(changed))
			}
			seen.shown[field] = true
		}
		seen.check(t, "keeps it", nil)
	})
}

// TestAStoreTellsUnitsThatDifferInOneFieldApart changes each field of a unit alone, by its type,
// and holds each store to keeping the records and the invalidations of the two apart.
func TestAStoreTellsUnitsThatDifferInOneFieldApart(t *testing.T) {
	t.Parallel()
	base, values := testUnit(), fields.Values{}
	values.Collect(base)
	values.Add(".Kind", reflect.ValueOf(UnitModuleBuild))
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		seen := fieldsToShow[Unit]()
		for _, other := range fields.Edits(base, values) {
			field, alone := seen.changedAlone(fields.Between(base, other, 2))
			if !alone || other.Valid() != nil {
				continue
			}
			store, rec, world := open(), recordOf("run", "h"), AnswerMap{fileQ: {Hash: "h"}}
			mustAdd(t, store, rec)
			set, err := store.Records(t.Context(), other)
			if err != nil || len(set.Records())+len(set.Unreadable()) != 0 {
				t.Fatalf("a unit that differs in %s alone is given %s and %v", field, fields.Text(set), err)
			}
			if marked, err := store.Invalidate(t.Context(), other, world, laterCause); err != nil || len(marked) != 0 {
				t.Fatalf("an invalidation of a unit that differs in %s alone names %v and gives %v", field, marked, err)
			}
			if _, err := store.Invalidate(t.Context(), base, world, laterCause); err != nil {
				t.Fatalf("Invalidate: %v", err)
			}
			if held, err := store.Invalidations(t.Context(), other); err != nil || len(held) != 0 {
				t.Fatalf("a unit that differs in %s alone is given the invalidations %v and %v", field, held, err)
			}
			seen.shown[field] = true
		}
		seen.check(t, "tells the two units apart", nil)
	})
}

// TestInvalidateReadsEveryFieldOfARead changes each field of a read alone, by its type, in what
// the world answers, and holds each store to leaving the record that made the read, while the
// record beside it that read the changed one is withdrawn.
func TestInvalidateReadsEveryFieldOfARead(t *testing.T) {
	t.Parallel()
	base, values := Read{Question: fileQ, Answer: Answer{Hash: "h"}}, fields.Values{}
	values.Add(".Question.Kind", reflect.ValueOf(envQ.Kind))
	recordReads := func(run string, read Read) Record {
		return NewRecord(testUnit(), Result{Kind: ResultPass}, run, "commit", "full-suite", []Read{read}, true)
	}
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		seen := fieldsToShow[Read]()
		changes := append(fields.Edits(base, values), Read{Question: fileQ, Answer: Answer{Absent: true}})
		for _, now := range changes {
			at := fields.Between(base, now, 3)
			field, alone := seen.changedAlone(at)
			if becameAbsent := slices.Equal(at, []string{".Answer.Absent", ".Answer.Hash"}); becameAbsent {
				field, alone = ".Answer.Absent", true
			}
			stale, current := recordReads("run-1", base), recordReads("run-2", now)
			if !alone || current.Valid() != nil {
				continue
			}
			store := open()
			mustAdd(t, store, stale, current)
			marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{now.Question: now.Answer}, laterCause)
			if err != nil {
				t.Fatalf("Invalidate: %v", err)
			}
			if held := mustInvalidations(t, store); !slices.Equal(marked, []RecordID{current.ID}) || held.Has(stale.ID) || !held.Has(current.ID) {
				t.Fatalf("where the world moved in %s alone, Invalidate names %v and withdraws %v, want only the record that read the world of now, %s",
					field, marked, held, current.ID)
			}
			seen.shown[field] = true
		}
		seen.check(t, "reads it", nil)
	})
}

// TestAStoreTakesNoNameForAnotherThatRunsTogetherWithIt gives each store two units, and two
// questions, whose names are one text once a separator is written between their parts, for no
// separator and for each ASCII character that is no letter and no digit, and holds it to keeping
// the records of the two units apart and to asking each of the two questions.
func TestAStoreTakesNoNameForAnotherThatRunsTogetherWithIt(t *testing.T) {
	t.Parallel()
	separators := []string{""}
	for c := range byte(128) {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", rune(c)) {
			separators = append(separators, string(rune(c)))
		}
	}
	if len(separators) != 67 {
		t.Fatalf("there are %d separators, want 67", len(separators))
	}
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		for _, s := range separators {
			store := open()
			for i, name := range [][]string{{"u", "a", "b"}, {"u", "a" + s + "b"}, {"u" + s + "a", "b"}, {"u" + s + "a" + s + "b"}} {
				unit, run := Unit{Kind: UnitTest, Name: name}, fmt.Sprintf("run-%d", i)
				mustAdd(t, store, NewRecord(unit, Result{Kind: ResultPass}, run, "commit", "full-suite", nil, true))
				set, err := store.Records(t.Context(), unit)
				if err != nil || !slices.Equal(runsOf(set.Records()), []string{run}) || len(set.Unreadable()) != 0 {
					t.Fatalf("with the separator %q the unit %q is given %v and %v, want its own record alone", s, name, runsOf(set.Records()), err)
				}
			}
			one, two := Question{Kind: "k" + s + "m", Name: "n"}, Question{Kind: "k", Name: "m" + s + "n"}
			rec := recordReading("run", "h", one, two)
			mustAdd(t, store, rec)
			for _, world := range []AnswerMap{{one: {Hash: "h"}, two: {Hash: "x"}}, {one: {Hash: "x"}, two: {Hash: "h"}}} {
				if marked, err := store.Invalidate(t.Context(), testUnit(), world, laterCause); err != nil || len(marked) != 0 {
					t.Fatalf("with the separator %q Invalidate names %v and gives %v, where one answer the record read has moved", s, marked, err)
				}
			}
			if marked, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{one: {Hash: "h"}, two: {Hash: "h"}}, laterCause); err != nil || !slices.Equal(marked, []RecordID{rec.ID}) {
				t.Fatalf("with the separator %q Invalidate names %v and gives %v, where the record holds", s, marked, err)
			}
		}
	})
}

type callingAnswers struct {
	world AnswerMap
	call  int
	calls int
	edit  func()
}

func (c *callingAnswers) Answer(q Question) Answer {
	answer := c.world.Answer(q)
	c.calls++
	if c.calls == c.call {
		c.edit()
	}
	return answer
}

type callingContext struct {
	context.Context
	call  int
	calls int
	edit  func()
}

func (c *callingContext) Err() error {
	c.calls++
	if c.calls == c.call {
		c.edit()
	}
	return c.Context.Err()
}

type invalidationInputs struct {
	Unit   Unit
	Added  []Record
	Listed RecordSet
	Before Invalidations
}

// TestNoCallbackOfAnInvalidationMovesWhatItReads crosses each call an invalidation makes into its
// caller, the question it asks and the state of the context it reads, at every call it makes, with
// each value the caller still holds: the unit it gave, the records it added, the records a lookup
// returned and the invalidations a lookup returned. Everything behind that value is changed from
// inside the call, and the invalidation must withdraw what it withdraws undisturbed.
func TestNoCallbackOfAnInvalidationMovesWhatItReads(t *testing.T) {
	t.Parallel()
	inputs := reflect.TypeFor[invalidationInputs]()
	callbacks := map[string]func(call int, edit func()) (context.Context, Answers, func() int){
		"the answers": func(call int, edit func()) (context.Context, Answers, func() int) {
			asked := &callingAnswers{world: AnswerMap{fileQ: {Hash: "h"}, envQ: {Hash: "h"}}, call: call, edit: edit}
			return context.Background(), asked, func() int { return asked.calls }
		},
		"the context": func(call int, edit func()) (context.Context, Answers, func() int) {
			read := &callingContext{Context: context.Background(), call: call, edit: edit}
			return read, AnswerMap{fileQ: {Hash: "h"}, envQ: {Hash: "h"}}, func() int { return read.calls }
		},
	}
	eachStoreOver(t, func(t *testing.T, open func() Store) {
		for name, callback := range callbacks {
			crossed := 0
			for i := range inputs.NumField() {
				for call := 1; ; call++ {
					store := open()
					held := invalidationInputs{Unit: testUnit(), Added: []Record{
						recordReading("run-1", "h", fileQ, envQ), recordReading("run-2", "x", fileQ), recordReading("run-3", "h"), recordReading("run-4", "h", envQ),
					}}
					var want []string
					for _, rec := range held.Added {
						if rec.Run != "run-2" {
							want = append(want, string(rec.ID))
						}
					}
					mustAdd(t, store, held.Added...)
					if _, err := store.Invalidate(t.Context(), testUnit(), AnswerMap{fileQ: {Hash: "none"}, envQ: {Hash: "none"}}, firstScheduleCause); err != nil {
						t.Fatalf("Invalidate: %v", err)
					}
					held.Listed, held.Before = mustRecords(t, store), mustInvalidations(t, store)
					changed := 0
					ctx, answers, calls := callback(call, func() {
						changed = changeBehind(reflect.ValueOf(&held).Elem().Field(i), inputs.Field(i).Name).changed
					})
					marked, err := store.Invalidate(ctx, held.Unit, answers, laterCause)
					if err != nil {
						t.Fatalf("Invalidate: %v", err)
					}
					if calls() < call {
						break
					}
					if changed == 0 {
						t.Fatalf("call %d of %s changed nothing behind %s", call, name, inputs.Field(i).Name)
					}
					crossed++
					var got []string
					for id := range mustInvalidations(t, store) {
						got = append(got, string(id))
					}
					named := make([]string, len(marked))
					for i, id := range marked {
						named[i] = string(id)
					}
					if len(named) == len(want)-1 {
						named = append(named, "the record an earlier invalidation withdrew")
					}
					slices.Sort(got)
					slices.Sort(want)
					if !slices.Equal(got, want) || len(named) != len(want) {
						t.Fatalf("with %s changed at call %d of %s, the store withdraws %s and names %d, want %s",
							inputs.Field(i).Name, call, name, strings.Join(got, " "), len(marked), strings.Join(want, " "))
					}
				}
			}
			if crossed < 2*inputs.NumField() {
				t.Errorf("%s was crossed with the caller's values at %d calls, want each value at more than one call", name, crossed)
			}
		}
	})
}
