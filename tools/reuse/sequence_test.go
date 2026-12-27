package reuse

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

type storeModel struct {
	added   map[RecordID]int
	invalid Invalidations
	damaged map[RecordID]bool
	now     int
}

func (m *storeModel) held() []RecordID {
	ids := []RecordID{}
	for id := range m.added {
		if !m.damaged[id] {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b RecordID) int { return m.added[b] - m.added[a] })
	return ids
}

type storeStep struct {
	name string
	do   func(t *testing.T, m *storeModel, store Store)
}

func storeSteps(root string) []storeStep {
	one, other, none := recordOf("one-run", "h"), recordOf("one-run", "x"), recordReading("one-run", "h")
	records := []Record{one, other, none}
	var steps []storeStep
	for i, rec := range records {
		steps = append(steps, storeStep{fmt.Sprintf("add record %d", i), func(t *testing.T, m *storeModel, store Store) {
			mustAdd(t, store, rec)
			if _, held := m.added[rec.ID]; !held || m.damaged[rec.ID] {
				m.added[rec.ID] = m.now
			}
			delete(m.damaged, rec.ID)
		}})
	}
	for _, at := range []struct {
		hash  string
		cause Cause
	}{{"h", firstScheduleCause}, {"x", secondScheduleCause}, {"x", Cause{}}} {
		steps = append(steps, storeStep{fmt.Sprintf("invalidate at %s under %+v", at.hash, at.cause), func(t *testing.T, m *storeModel, store Store) {
			world, want := AnswerMap{fileQ: {Hash: at.hash}}, []RecordID{}
			for _, rec := range records {
				if !slices.Contains(m.held(), rec.ID) || !holdsIn(rec.Reads, world) {
					continue
				}
				want = append(want, rec.ID)
				if !m.invalid.Has(rec.ID) {
					m.invalid[rec.ID] = at.cause
				}
			}
			marked, err := store.Invalidate(t.Context(), testUnit(), world, at.cause)
			slices.Sort(marked)
			slices.Sort(want)
			if !slices.Equal(marked, want) || (err != nil) != (len(m.damaged) > 0) {
				t.Fatalf("Invalidate at %s names %v and gives %v, want %v with %d records damaged", at.hash, marked, err, want, len(m.damaged))
			}
		}})
	}
	if root != "" {
		steps = append(steps, storeStep{"damage record 0", func(t *testing.T, m *storeModel, _ Store) {
			if _, held := m.added[one.ID]; held {
				writeRecordFile(t, root, string(one.ID)+recordSuffix, "{")
				m.damaged[one.ID] = true
			}
		}})
	}
	return steps
}

// TestAStoreAnswersAsItsModelAfterEverySequence takes each store through every sequence of up to
// four steps over three records of one run and one unit: each record added, an invalidation at
// each of two worlds under causes of their own, one of them empty, and, for the directory store,
// the file of a record damaged. After each sequence the records in their order, how many it cannot
// read, the cause of each withdrawal and what a decision then does must be those of a model that
// holds a moment for each record and a cause for each withdrawal, and nothing else.
func TestAStoreAnswersAsItsModelAfterEverySequence(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"memory", "directory"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			base, ran := t.TempDir(), 0
			var after func(sequence []int)
			after = func(sequence []int) {
				clock, root := startClock(), ""
				var store Store = newMemory(clock.read)
				if kind == "directory" {
					root = filepath.Join(base, strconv.Itoa(ran))
					store = dirStore(t, root, clock.read)
				}
				ran++
				steps, names := storeSteps(root), []string{}
				m := &storeModel{added: map[RecordID]int{}, invalid: Invalidations{}, damaged: map[RecordID]bool{}}
				for _, at := range sequence {
					m.now++
					clock.now = clock.now.Add(time.Nanosecond)
					names = append(names, steps[at].name)
					steps[at].do(t, m, store)
				}
				set, invalid := mustRecords(t, store), mustInvalidations(t, store)
				ids, usable := []RecordID{}, false
				for _, rec := range set.Records() {
					ids = append(ids, rec.ID)
					usable = usable || holdsIn(rec.Reads, AnswerMap{fileQ: {Hash: "h"}}) && !m.invalid.Has(rec.ID)
				}
				if !slices.Equal(ids, m.held()) || len(set.Unreadable()) != len(m.damaged) || !maps.Equal(invalid, m.invalid) {
					t.Fatalf("after %q the store holds %v, cannot read %d and has withdrawn %v, want %v, %d and %v",
						names, ids, len(set.Unreadable()), invalid, m.held(), len(m.damaged), m.invalid)
				}
				if dec := decideFrom(t, store, "h"); dec.Reuse != (usable && len(m.damaged) == 0) {
					t.Fatalf("after %q the decision is reuse=%t for %q", names, dec.Reuse, dec.Reason)
				}
				if len(sequence) == 4 {
					return
				}
				for at := range steps {
					after(append(slices.Clone(sequence), at))
				}
			}
			after(nil)
			t.Logf("%d sequences", ran)
		})
	}
}
