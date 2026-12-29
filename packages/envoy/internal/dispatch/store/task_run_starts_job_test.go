package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheTaskRunStartsFillStoresWhatASaveStoresOverGeneratedHistories(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 8; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(seed, 7368))
			histories := map[string][]runStartsVersion{
				runStartsDoc(1): {
					{kind: runStartsUnparsed}, runStartsTask("review"),
					{kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review"),
					{kind: runStartsUnparsed}, {kind: runStartsNoTask},
				},
				runStartsDoc(2): {runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review"), runStartsTask("review")},
			}
			for document, documents := 3, 6+random.IntN(4); document < documents; document++ {
				histories[runStartsDoc(document)] = generateRunStartsHistory(random)
			}
			grown := runStartsDoc(90)
			histories[grown] = []runStartsVersion{
				{kind: runStartsCorrupt, tasks: []string{"review"}}, {kind: runStartsNoTask},
				runStartsTask("review").holding(`{"review": 3}`), runStartsTask("review"),
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				history := histories[artifactID]
				if artifactID == grown {
					history = history[:2]
				}
				seedRunStartsHistory(t, db, artifactID, history)
			}
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
				if runStartsValueWrite.sent(data) {
					cancel()
				}
			})
			_, err := fillRunStarts(t, ctx, filler, traced)
			trace.watch(nil)
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("seed %d: the first pass, cut at its first value write, returned %v, want the cancel", seed, err)
			}
			for number := 3; number <= 4; number++ {
				addRunStartsVersion(t, db, grown, number, histories[grown][number-1])
				storeRunStartsForm(t, db, grown, number, histories[grown][number-1])
			}
			for pass := 1; ; pass++ {
				if pass > 20 {
					t.Fatalf("seed %d: the fill neither ended nor stalled after %d passes", seed, pass-1)
				}
				fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
				if err != nil {
					t.Fatalf("seed %d: pass %d: %v", seed, pass, err)
				}
				if fill.Ended || fill.Batches == 0 {
					break
				}
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				about := fmt.Sprintf("seed %d", seed)
				if artifactID == grown {
					about += ": a document with no plan task when the fill first read it, given a version with a plan task and its value and one with the same task and no value before the fill stored its values"
				}
				requireRunStarts(t, db, artifactID, histories[artifactID], nil, about)
			}
		})
	}
}

func TestAVersionAfterANewerSchemaVersionWithNoValueStaysOwedAndAPassThatStoresNothingIsNoProgress(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	behind := []runStartsVersion{runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")}
	other := repeatRunStarts(2, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(1), behind)
	seedRunStartsHistory(t, db, runStartsDoc(2), other)
	filler := &store.TaskRunStartsFiller{}
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Filled != 3 || fill.Batches == 0 {
		t.Fatalf("the first pass returned %+v, %v; want three versions filled and no end", fill, err)
	}
	requireRunStarts(t, db, runStartsDoc(1), behind, nil, "after the first pass")
	requireRunStarts(t, db, runStartsDoc(2), other, nil, "after the first pass: the pass's key moved on past the version it could not compute")
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false with version 3, after a newer-schema version with no value, holding no value")
	}
	fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
	if err != nil || fill.Ended || fill.Batches != 0 || fill.Filled != 0 || fill.Unreadable != 0 {
		t.Fatalf("the next pass returned %+v, %v; want no batch counted, nothing stored or recorded, and no end", fill, err)
	}
}

func TestATaskRunStartsPassStoresEveryOwedVersionItsTimeCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		seed     uint64
		versions int
		lowest   time.Duration
		spread   time.Duration
	}{
		{"reads of 3 s to 7.9 s, one version each", 11, 12, 3 * time.Second, 4900 * time.Millisecond},
		{"reads of 3 s to 7.9 s, another draw", 12, 12, 3 * time.Second, 4900 * time.Millisecond},
		{"reads of 10 ms to 300 ms, growing to 16 versions", 13, 30, 10 * time.Millisecond, 290 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(row.seed, 7368))
			costs := map[runStartsPosition]time.Duration{}
			var order []runStartsPosition
			for document := 1; document <= 2; document++ {
				seedRunStartsHistory(t, db, runStartsDoc(document), repeatRunStarts(row.versions, runStartsTask("review")))
				for number := 1; number <= row.versions; number++ {
					position := runStartsPosition{runStartsDoc(document), number}
					costs[position] = row.lowest + time.Duration(random.Int64N(int64(row.spread)))
					order = append(order, position)
				}
			}
			traced, trace := tracedRunStarts(t, db)
			clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration { return costs[position] })
			filler := &store.TaskRunStartsFiller{}
			for pass := 1; ; pass++ {
				if pass > 20 {
					t.Fatalf("seed %d: the fill had not ended after %d passes", row.seed, pass-1)
				}
				held := runStartsHeld(t, db)
				var covered []runStartsPosition
				var elapsed time.Duration
				for _, position := range order {
					if held[position] {
						continue
					}
					if elapsed += runStartsSelectionCost + costs[position]; elapsed >= clock.bound {
						break
					}
					covered = append(covered, position)
				}
				fill, statements, _ := clock.pass(t, filler, traced, trace, nil)
				after := runStartsHeld(t, db)
				for _, position := range covered {
					if !after[position] {
						t.Fatalf("seed %d: pass %d left version %d of %s owed, though its read ends within the pass after %v; costs %v",
							row.seed, pass, position.number, position.artifactID, covered, costs)
					}
				}
				if len(after) == len(held) && len(held) < len(order) {
					t.Fatalf("seed %d: pass %d stored nothing while versions were owed", row.seed, pass)
				}
				for _, limit := range runStartsSelections(statements) {
					if limit > 16 {
						t.Errorf("seed %d: pass %d selected %d versions for one read, want at most 16", row.seed, pass, limit)
					}
				}
				if pass == 1 && row.lowest < time.Second {
					if limits := runStartsSelections(statements); len(limits) < 5 || !slices.Equal(limits[:5], []int{1, 2, 4, 8, 16}) {
						t.Errorf("seed %d: the first pass's reads selected %v versions, want 1, 2, 4, 8 and 16 first", row.seed, limits)
					}
				}
				if fill.Ended {
					break
				}
			}
			for document := 1; document <= 2; document++ {
				requireRunStarts(t, db, runStartsDoc(document), repeatRunStarts(row.versions, runStartsTask("review")), nil, fmt.Sprintf("seed %d", row.seed))
			}
		})
	}
}

func TestATaskRunStartsPassWhoseSecondReadOutlastsItStillStoresItsFirst(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	history := repeatRunStarts(6, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(1), history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number%2 == 1 {
			return 10 * time.Second
		}
		return 21 * time.Second
	})
	requireEveryPassMoves(t, db, clock, &store.TaskRunStartsFiller{}, 8)
	requireRunStarts(t, db, runStartsDoc(1), history, nil, "after the 10 s and 21 s reads")
}

func TestATaskRunStartsPassThatRunsOutOfTimeInABatchRollsItBackAndTheProcessStoresItLater(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := repeatRunStarts(8, runStartsTask("review"))
	seedRunStartsHistory(t, db, document, history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number <= 4 {
			return 100 * time.Millisecond
		}
		return 20 * time.Second
	})
	filler := &store.TaskRunStartsFiller{}
	traced, trace := tracedRunStarts(t, db)
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if read := runStartsTextReads(statements); !slices.Contains(read, runStartsPosition{document, 3}) {
		t.Fatalf("the first pass read %v, want versions 2 and 3 read in a batch after version 1's", read)
	}
	if err == nil || fill != (store.TaskRunStartsFill{Batches: 1, Filled: 1}) {
		t.Errorf("the first pass returned %+v, %v; want its deadline with version 1's batch alone counted", fill, err)
	}
	after := runStartsShown(runStartsOutcomes(t, db, document))
	if want := append([]string{`{"review":1}`}, slices.Repeat([]string{"none"}, 7)...); !slices.Equal(after, want) {
		t.Errorf("after the first pass the document holds %v, want %v: the batch its deadline cut stored nothing", after, want)
	}
	requireEveryPassMoves(t, db, clock, filler, 12)
	requireRunStarts(t, db, document, history, nil, "after the passes")
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestAVersionWhoseReadOrCommitOutlastsAPassStaysOwedAndTheOtherVersionsAreFilled(t *testing.T) {
	for _, row := range []struct {
		name   string
		bound  time.Duration
		read   time.Duration
		commit bool
	}{
		{"a 40 s read in passes of 10 s", 10 * time.Second, 40 * time.Second, false},
		{"a 31 s read in passes of 30 s", 30 * time.Second, 31 * time.Second, false},
		{"a 1 s read whose batch's commit outlasts a pass of 30 s", 30 * time.Second, time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := store.OpenLatestMigratedTestStore(t)
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			waiting, document := runStartsDoc(1), runStartsDoc(2)
			newer := runStartsVersion{kind: runStartsNewer, tasks: []string{"review"}}
			waits := []runStartsVersion{newer, runStartsTask("review")}
			history := []runStartsVersion{newer, runStartsTask("review"), {kind: runStartsBinary}, runStartsTask("review"), {kind: runStartsNoTask}}
			slow := runStartsPosition{document, 4}
			seedRunStartsHistory(t, db, waiting, waits)
			seedRunStartsHistory(t, db, document, history)
			others := repeatRunStarts(3, runStartsTask("review"))
			seedRunStartsHistory(t, db, runStartsDoc(3), others)
			seedRunStartsHistory(t, db, runStartsDoc(4), others)
			clock := newRunStartsClock(row.bound, func(position runStartsPosition) time.Duration {
				if position == slow {
					return row.read
				}
				return time.Second
			})
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			pass := func() (store.TaskRunStartsFill, []pgx.TraceQueryStartData, error) {
				deadline := clock.fake.Now().Add(clock.bound)
				readSlow := false
				return clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
					switch {
					case !row.commit:
					case runStartsTextRead.sent(data):
						readSlow = slices.Contains(runStartsPositions(data), slow)
					case readSlow && data.SQL == "commit":
						readSlow = false
						clock.fake.Advance(deadline.Sub(clock.fake.Now()))
					}
				})
			}
			const passes = 3
			why := fmt.Sprintf("pass 1's first read is of version 2 of %s, so the read of the slow version %d, after the reads of that version and of version 2 of %s, is not the pass's first read, and the deadline that ends its batch passes nothing over; pass 2 starts just before the slow version, reads it first and passes it over; pass 3 skips it and fills the other documents",
				waiting, slow.number, document)
			t.Logf("the fill reaches its outcome within %d passes: %s", passes, why)
			for number := 1; number <= passes; number++ {
				if fill, _, _ := pass(); fill.Ended {
					t.Fatalf("pass %d ended the fill with the slow version still owed: %+v", number, fill)
				}
			}
			warned := logs.Lines(runStartsSlowLine)
			if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, "artifact="+document) ||
				!strings.Contains(warned, fmt.Sprintf("version=%d", slow.number)) || !strings.Contains(warned, "took=") {
				t.Fatalf("after %d passes the warnings of the slow version are %q, want one WARN naming version %d of %s and the time spent: %s",
					passes, warned, slow.number, document, why)
			}
			requireRunStarts(t, db, runStartsDoc(3), others, nil, fmt.Sprintf("after %d passes", passes))
			requireRunStarts(t, db, runStartsDoc(4), others, nil, fmt.Sprintf("after %d passes", passes))
			for artifactID, want := range map[string][]string{waiting: slices.Repeat([]string{"none"}, 2), document: slices.Repeat([]string{"none"}, 5)} {
				if got := runStartsShown(runStartsOutcomes(t, db, artifactID)); !slices.Equal(got, want) {
					t.Errorf("after %d passes document %s holds %v, want %v: a version that waits for a value nobody stored, the slow version and the versions after it stay owed",
						passes, artifactID, got, want)
				}
			}
			fill, statements, err := pass()
			if got := runStartsTextReads(statements); err != nil || fill != (store.TaskRunStartsFill{}) || len(got) != 0 || !runStartsOwed(t, db) {
				t.Fatalf("the pass after the %d named passes returned %+v, %v and read %v, with TaskRunStartsOwed %t; want nothing stored and no text read, so that the job waits, and owed",
					passes, fill, err, got, runStartsOwed(t, db))
			}
			storeRunStartsValue(t, db, waiting, 1, `{"review": 1}`)
			storeRunStartsValue(t, db, document, 1, `{"review": 1}`)
			fill, statements, err = pass()
			if got := runStartsTextReads(statements); err != nil || fill.Ended || fill.Filled != 2 || !slices.Equal(got, []runStartsPosition{{waiting, 2}, {document, 2}}) {
				t.Fatalf("the pass after another writer stored the values that version 2 of %s and version 2 of %s wait for returned %+v, %v and read %v; want both filled, the slow version left unread, and no end",
					waiting, document, fill, err, got)
			}
			storeRunStartsValue(t, db, document, slow.number, `{"review": 1}`)
			fill, statements, err = pass()
			if got := runStartsTextReads(statements); err != nil || !fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{document, 5}}) {
				t.Fatalf("the pass after another writer stored the slow version's value returned %+v, %v and read %v; want version 5 of %s filled and the end", fill, err, got, document)
			}
			requireRunStarts(t, db, waiting, waits, map[int]string{1: `{"review": 1}`}, "after another writer stored the value its version 2 waits for")
			requireRunStarts(t, db, document, history, map[int]string{1: `{"review": 1}`, slow.number: `{"review": 1}`},
				"after another writer stored the slow version's value and the value its version 2 waits for")
		})
	}
}

func TestAVersionThatWaitsForTheValueBeforeItTakesNoLaterPassesFirstRead(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	waiting, behind := runStartsDoc(1), runStartsDoc(2)
	seedRunStartsHistory(t, db, waiting, []runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")})
	seedRunStartsHistory(t, db, behind, []runStartsVersion{runStartsTask("review")})
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == waiting {
			return 10 * time.Second
		}
		return 21 * time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	fill, statements, _ := clock.pass(t, filler, traced, trace, nil)
	if read, want := runStartsTextReads(statements), []runStartsPosition{{waiting, 2}, {behind, 1}}; fill.Filled != 0 || !slices.Equal(read, want) {
		t.Fatalf("the first pass returned %+v and read %v; want nothing filled and %v read: the waiting version first, then the 21 s read past the pass's end", fill, read, want)
	}
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if read, want := runStartsTextReads(statements), []runStartsPosition{{behind, 1}}; err != nil || fill.Filled != 1 || fill.Ended || !slices.Equal(read, want) {
		t.Fatalf("the second pass returned %+v, %v and read %v; want %v read first and filled, the version that still waits left unread, and no end", fill, err, read, want)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, behind)); !slices.Equal(got, []string{`{"review":1}`}) {
		t.Errorf("the document behind the waiting version holds %v, want its value", got)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, waiting)); !slices.Equal(got, []string{"none", "none"}) {
		t.Errorf("the document whose version 2 waits for version 1's value holds %v, want no value and no record", got)
	}
}

func TestAVersionThatWaitsForTheValueBeforeItIsFilledByTheNextPassOnceThatValueIsStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waiting int
		valued  int
		value   string
	}{
		{"the version after it, once version 1 holds a value", 1, 1, `{"review": 1}`},
		{"a run of seven, once another writer gives the first of them a value", 7, 2, `{"review": 2}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			history := append([]runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}}, repeatRunStarts(row.waiting, runStartsTask("review"))...)
			seedRunStartsHistory(t, db, document, history)
			filler := &store.TaskRunStartsFiller{}
			if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Filled != 0 {
				t.Fatalf("the first pass returned %+v, %v; want nothing filled and no end while versions 2 to %d wait for version 1's value", fill, err, len(history))
			}
			storeRunStartsValue(t, db, document, row.valued, row.value)
			want := int64(len(history) - row.valued)
			if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || !fill.Ended || fill.Filled != want {
				t.Fatalf("the pass after another writer stored version %d's value returned %+v, %v; want the %d versions after it filled in that one pass, and the end",
					row.valued, fill, err, want)
			}
			requireRunStarts(t, db, document, history, map[int]string{row.valued: row.value}, "each later version continuing from the value another writer stored")
		})
	}
}

func TestALongRunOfVersionsThatWaitForAValueTakesFewSelectionsAndTheDocumentAfterItIsFilled(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	waiting, after := runStartsDoc(1), runStartsDoc(2)
	filler := seedRunStartsWaitingRun(t, db, waiting)
	seedRunStartsHistory(t, db, after, []runStartsVersion{runStartsTask("review")})
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return 21 * time.Second })
	traced, trace := tracedRunStarts(t, db)
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	first := slices.IndexFunc(statements, runStartsTextRead.sent)
	if first < 0 {
		first = len(statements)
	}
	selections := runStartsSelections(statements[:first])
	if want := []int{1, 2, 3, 5, 9, 17, 33, 65, 128, 128, 128, 128, 128, 128, 128}; !slices.Equal(selections, want) {
		t.Errorf("the second pass sent %d selections, %v on the clock, before its first read, the first of %v versions; want %v",
			len(selections), time.Duration(len(selections))*runStartsSelectionCost, selections[:min(len(selections), 20)], want)
	}
	if read := runStartsTextReads(statements); err != nil || fill.Filled != 1 || fill.Ended || !slices.Equal(read, []runStartsPosition{{after, 1}}) {
		t.Fatalf("the second pass returned %+v, %v and read %v; want the 21 s version after the run read alone and filled, and no end", fill, err, read)
	}
	requireRunStarts(t, db, after, []runStartsVersion{runStartsTask("review")}, nil, "the document after a run of 1,025 versions that wait for a value")
}

func TestARunOfVersionsThatWaitForAValueWhoseWalkTakesMuchOfAPassOrMoreLetsTheDocumentsAfterItFill(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		selection time.Duration
		reads     []time.Duration
		passes    int
	}{
		{"its 15 selections take 6 s, and a 25 s read follows it", 400 * time.Millisecond, []time.Duration{25 * time.Second, time.Second}, 3},
		{"its 15 selections take 45 s", 3 * time.Second, []time.Duration{time.Second, time.Second}, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			filler := seedRunStartsWaitingRun(t, db, runStartsDoc(1))
			costs := map[string]time.Duration{}
			for i, read := range row.reads {
				document := runStartsDoc(2 + i)
				seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review")})
				costs[document] = read
			}
			clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration { return costs[position.artifactID] })
			clock.selection = row.selection
			traced, trace := tracedRunStarts(t, db)
			var filled []int64
			for range row.passes {
				fill, _, _ := clock.pass(t, filler, traced, trace, nil)
				filled = append(filled, fill.Filled)
			}
			for _, document := range slices.Sorted(maps.Keys(costs)) {
				requireRunStarts(t, db, document, []runStartsVersion{runStartsTask("review")}, nil,
					fmt.Sprintf("after %d passes of 30 s whose selections take %v each, which filled %v versions", row.passes, row.selection, filled))
			}
		})
	}
}

func TestAPassStartsWhereTheLastRanOutOfTimeAndGoesRoundToAVersionWrittenBehindItBeforeItsEnd(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	behind, cut := runStartsDoc(2), runStartsDoc(5)
	seedRunStartsHistory(t, db, behind, []runStartsVersion{runStartsTask("review")})
	seedRunStartsHistory(t, db, cut, []runStartsVersion{runStartsTask("review")})
	read := 40 * time.Second
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == cut {
			return read
		}
		return time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if got, want := runStartsTextReads(statements), []runStartsPosition{{behind, 1}, {cut, 1}}; err == nil || fill.Filled != 1 || !slices.Equal(got, want) {
		t.Fatalf("the first pass returned %+v, %v and read %v; want %v read, the first filled, and its deadline in the 40 s read", fill, err, got, want)
	}
	addRunStartsVersion(t, db, behind, 2, runStartsTask("review"))
	read = 10 * time.Second
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if got, want := runStartsTextReads(statements), []runStartsPosition{{cut, 1}, {behind, 2}}; err != nil || !fill.Ended || fill.Filled != 2 || !slices.Equal(got, want) {
		t.Fatalf("the next pass returned %+v, %v and read %v; want %v read in that order, the version the last pass ran out of time in and then the version written behind it, both filled, and the end",
			fill, err, got, want)
	}
	requireRunStarts(t, db, behind, repeatRunStarts(2, runStartsTask("review")), nil, "a version written behind where the pass started")
	requireRunStarts(t, db, cut, []runStartsVersion{runStartsTask("review")}, nil, "the version the last pass ran out of time in")
}

func TestTheRoundAfterTheWrapReadsAnOwedVersionAtTheKeyThePassStartedFrom(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Filled != 0 || fill.Ended || !slices.Equal(got, []runStartsPosition{{document, 2}}) {
		t.Fatalf("the first pass returned %+v, %v and read %v; want version 2 read and left waiting for version 1's value, and no end", fill, err, got)
	}
	selections := 0
	fill, _, err = clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
		if runStartsSelection.sent(data) {
			if selections++; selections == 2 {
				clock.fake.Advance(clock.bound)
			}
		}
	})
	if err == nil || fill != (store.TaskRunStartsFill{}) || selections != 2 {
		t.Fatalf("the second pass, whose deadline came in its selection after the waiting version 2, returned %+v, %v after %d selections; want its deadline in the second with nothing counted",
			fill, err, selections)
	}
	storeRunStartsValue(t, db, document, 1, `{"review": 1}`)
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if first := slices.IndexFunc(statements, runStartsSelection.sent); first < 0 || runStartsSelectedAfter(statements[first]) != (runStartsPosition{document, 2}) {
		t.Fatal("the third pass did not start its selections after version 2, the key at which the last pass ran out of time")
	}
	if got := runStartsTextReads(statements); err != nil || !fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{document, 2}}) {
		t.Fatalf("the third pass, which starts after version 2, returned %+v, %v and read %v; want version 2 read once the pass goes round, filled, and the end", fill, err, got)
	}
	requireRunStarts(t, db, document, history, map[int]string{1: `{"review": 1}`}, "the version at the key the pass started from")
}

func TestACancelInAPassesFirstReadLeavesNoResumeKeyAndPassesNoVersionOver(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := repeatRunStarts(2, runStartsTask("review"))
	seedRunStartsHistory(t, db, document, history)
	read := 40 * time.Second
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number == 1 {
			return time.Second
		}
		return read
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	if fill, _, err := clock.pass(t, filler, traced, trace, nil); err == nil || fill != (store.TaskRunStartsFill{Batches: 1, Filled: 1}) {
		t.Fatalf("the first pass returned %+v, %v; want version 1 filled and its deadline in the 40 s read of version 2", fill, err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	mark := trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
		if runStartsTextRead.sent(data) {
			cancel()
		}
	})
	fill, err := fillRunStarts(t, ctx, filler, traced)
	trace.watch(nil)
	statements := trace.since(mark)
	if first := slices.IndexFunc(statements, runStartsSelection.sent); first < 0 || runStartsSelectedAfter(statements[first]) != (runStartsPosition{document, 1}) {
		t.Fatal("the second pass did not start its selections just before version 2, where the first pass ran out of time")
	}
	if got := runStartsTextReads(statements); !errors.Is(err, context.Canceled) || fill != (store.TaskRunStartsFill{}) || !slices.Equal(got, []runStartsPosition{{document, 2}}) {
		t.Fatalf("the second pass, cancelled in its first read, of version 2 alone, returned %+v, %v and read %v; want the cancel with nothing counted", fill, err, got)
	}
	read = time.Second
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if first := slices.IndexFunc(statements, runStartsSelection.sent); first < 0 || runStartsSelectedAfter(statements[first]) != (runStartsPosition{runStartsDoc(0), 0}) {
		t.Fatal("the pass after the cancel did not start its selections at the first document")
	}
	if got := runStartsTextReads(statements); err != nil || !fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{document, 2}}) {
		t.Fatalf("the pass after the cancel returned %+v, %v and read %v; want version 2 read and filled, and the end", fill, err, got)
	}
	requireRunStarts(t, db, document, history, nil, "after a cancel in a pass's first read")
}

func TestEachPassReadsOneVersionFirstAndGrowsItsReadsFromThereWhateverTheLastPassReached(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := repeatRunStarts(100, runStartsTask("review"))
	seedRunStartsHistory(t, db, document, history)
	slow := false
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration {
		if slow {
			slow = false
			return 3 * time.Second
		}
		return 10 * time.Millisecond
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	for _, about := range []string{"the first pass", "the second pass"} {
		_, statements, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
			if runStartsSelection.sent(data) && runStartsLimit(data) == 16 {
				clock.fake.Advance(clock.bound)
			}
		})
		if limits := runStartsSelections(statements); err == nil || !slices.Equal(limits, []int{1, 2, 4, 8, 16}) {
			t.Fatalf("%s, cut once it selected 16 versions, returned %v and selected %v versions; want its deadline after reads of 1, 2, 4, 8 and 16", about, err, limits)
		}
	}
	slow = true
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if limits := runStartsSelections(statements); err != nil || !fill.Ended || len(limits) < 4 || !slices.Equal(limits[:4], []int{1, 1, 1, 1}) {
		t.Fatalf("the third pass, whose first read took 3 s, returned %+v, %v and selected %v versions; want its end with reads of 1, 1, 1 and 1 first", fill, err, limits)
	}
	requireRunStarts(t, db, document, history, nil, "after the three passes")
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestAPassWhoseDeadlineEndsTheRunOfItsFirstReadBeforeItCommitsPassesThatVersionOverUnlessTheReadFoundItWaiting(t *testing.T) {
	for _, row := range []struct {
		name       string
		history    []runStartsVersion
		read       time.Duration
		selection  time.Duration
		commit     bool
		passedOver bool
	}{
		{"a read that does not fit the pass with its selection", []runStartsVersion{runStartsTask("review")}, 26 * time.Second, 5 * time.Second, false, true},
		{"a read that fits, with the deadline after it and before its batch's commit is sent",
			[]runStartsVersion{runStartsTask("review")}, time.Second, runStartsSelectionCost, true, true},
		{"a read that finds its version waiting, with the deadline after it and before its batch's commit is sent",
			[]runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")}, time.Second, runStartsSelectionCost, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := store.OpenLatestMigratedTestStore(t)
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			document, other := runStartsDoc(1), runStartsDoc(2)
			seedRunStartsHistory(t, db, document, row.history)
			seedRunStartsHistory(t, db, other, []runStartsVersion{runStartsTask("review")})
			read := runStartsPosition{document, len(row.history)}
			clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
				if position == read {
					return row.read
				}
				return time.Second
			})
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			deadline := clock.fake.Now().Add(clock.bound)
			selected, committed := false, false
			fill, statements, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
				switch {
				case !selected && runStartsSelection.sent(data):
					selected = true
					clock.fake.Advance(row.selection - runStartsSelectionCost)
				case row.commit && !committed && data.SQL == "commit":
					committed = true
					clock.fake.Advance(deadline.Sub(clock.fake.Now()))
				}
			})
			if got := runStartsTextReads(statements); err == nil || fill != (store.TaskRunStartsFill{}) || !slices.Equal(got, []runStartsPosition{read}) {
				t.Fatalf("the first pass, which started at the first document, returned %+v, %v and read %v; want its deadline with nothing counted after its first read, of version %d alone",
					fill, err, got, read.number)
			}
			warned := logs.Lines(runStartsSlowLine)
			if row.passedOver != (warned != "") || row.passedOver && (strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "level=WARN") ||
				!strings.Contains(warned, "artifact="+document) || !strings.Contains(warned, fmt.Sprintf("version=%d", read.number))) {
				t.Fatalf("warnings of a version passed over = %q, want one WARN naming version %d of %s: %t", warned, read.number, document, row.passedOver)
			}
			fill, statements, err = clock.pass(t, filler, traced, trace, nil)
			if got := runStartsTextReads(statements); err != nil || fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{other, 1}}) {
				t.Fatalf("the next pass returned %+v, %v and read %v; want no text of version %d read, the other document filled and no end", fill, err, got, read.number)
			}
			if row.passedOver {
				if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{"none"}) || !runStartsOwed(t, db) {
					t.Errorf("the document passed over holds %v, with TaskRunStartsOwed %t; want no value and no record for it, and owed", got, runStartsOwed(t, db))
				}
				return
			}
			storeRunStartsValue(t, db, document, 1, `{"review": 1}`)
			fill, statements, err = clock.pass(t, filler, traced, trace, nil)
			if got := runStartsTextReads(statements); err != nil || !fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{read}) {
				t.Fatalf("the pass after another writer stored version 1's value returned %+v, %v and read %v; want version 2 read and filled, and the end", fill, err, got)
			}
			requireRunStarts(t, db, document, row.history, map[int]string{1: `{"review": 1}`}, "the version a first read found waiting, once the value it waits for is stored")
		})
	}
}

func TestAVersionAReadFindsWaitingIsRememberedThoughTheComputeOfThatReadThenFails(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	first, waiting, valued := runStartsDoc(1), runStartsDoc(2), runStartsDoc(3)
	seedRunStartsHistory(t, db, first, []runStartsVersion{runStartsTask("review")})
	seedRunStartsHistory(t, db, waiting, []runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")})
	seedRunStartsHistory(t, db, valued, []runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), runStartsTask("review")})
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	deadline := clock.fake.Now().Add(clock.bound)
	previousReads := 0
	fill, statements, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
		if strings.Contains(data.SQL, "select f.task_run_starts, v.markdown is not null") {
			if previousReads++; previousReads == 2 {
				clock.fake.Advance(deadline.Sub(clock.fake.Now()))
			}
		}
	})
	want := []runStartsPosition{{first, 1}, {waiting, 2}, {valued, 2}}
	if got := runStartsTextReads(statements); err == nil || fill != (store.TaskRunStartsFill{Batches: 1, Filled: 1}) || !slices.Equal(got, want) {
		t.Fatalf("the first pass returned %+v, %v and read %v; want version 1 of %s filled, then %v read in one read and its deadline in the compute of version 2 of %s",
			fill, err, got, first, want[1:], valued)
	}
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{valued, 2}}) {
		t.Fatalf("the next pass returned %+v, %v and read %v; want version 2 of %s alone read and filled, since the last pass's read found version 2 of %s waiting, and no end",
			fill, err, got, valued, waiting)
	}
}

func TestAnUnreadableVersionWithNoValueIsRecordedAndTheNextVersionStartsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		history  []runStartsVersion
		recorded []int
		classes  string
	}{
		{"a plan_task text that does not parse, the next version in its batch",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review"), {kind: runStartsUnparsed}, {kind: runStartsNoTask}}, nil,
			"outside Proof schema,outside Proof schema"},
		{"a plan_task text that does not parse, read in an earlier batch than the next version",
			[]runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")}, nil, "outside Proof schema"},
		{"a text the build cannot get, then a plan_task text that does not parse",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review")},
			nil, "XX001,outside Proof schema"},
		{"a text that does not parse and holds no plan_task, then a plan version",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsWithoutMarker}, runStartsTask("review")}, nil, "outside Proof schema"},
		{"recorded by an earlier pass",
			[]runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), {kind: runStartsUnparsed}, runStartsTask("review")}, []int{2}, "unreadable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			seedRunStartsHistory(t, db, document, row.history)
			for _, number := range row.recorded {
				recordRunStartsUnreadable(t, db, document, number)
			}
			forms := runStartsFormsWithoutValue(t, db, document)
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended {
				t.Fatalf("the fill returned %+v, %v; want its end with the unreadable versions recorded and not counted", fill, err)
			}
			requireRunStarts(t, db, document, row.history, nil, row.name)
			if after := runStartsFormsWithoutValue(t, db, document); after != forms {
				t.Errorf("the form rows that hold no value are %q, want %q, as before the fill: the fill keeps each such row with its text form and drops each row it held for a version that had none", after, forms)
			}
			classes := runStartsRead[string](t, db, `select string_agg(error, ',' order by number) from task_run_starts_fill_unreadable where artifact_id = $1`, document)
			if classes != row.classes {
				t.Errorf("the unreadable versions' records hold the classes %q, want %q", classes, row.classes)
			}
			if runStartsOwed(t, db) {
				t.Error("TaskRunStartsOwed reads true with only recorded unreadable versions holding no value")
			}
		})
	}
}

func TestAnOwedVersionAfterAnUnreadableVersionThatHoldsAValueContinuesFromThatValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unreadable runStartsVersion
		recorded   bool
	}{
		{"a text the build cannot get", runStartsVersion{kind: runStartsCorrupt, tasks: []string{"review"}, stored: `{"review": 7}`}, false},
		{"a plan_task text that does not parse", runStartsVersion{kind: runStartsUnparsed, stored: `{"review": 7}`}, false},
		{"a plan_task text that does not parse, recorded before its value was stored", runStartsVersion{kind: runStartsUnparsed, stored: `{"review": 7}`}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			history := []runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), row.unreadable, runStartsTask("review")}
			seedRunStartsHistory(t, db, document, history)
			if row.recorded {
				recordRunStartsUnreadable(t, db, document, 2)
			}
			if fill, err := fillRunStartsInOnePass(t, &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
				t.Fatalf("the fill returned %+v, %v; want its end with version 3 filled", fill, err)
			}
			if got := runStartsOutcomes(t, db, document)[2].String(); got != `{"review":7}` {
				t.Errorf("version 3 holds %s, want {\"review\":7}: it continues from the value version 2 holds, though version 2's text does not read", got)
			}
		})
	}
}

func TestAnEmptyVersionStoresAnEmptyValueAndTheNextVersionStartsAgain(t *testing.T) {
	t.Parallel()
	for _, history := range [][]runStartsVersion{
		{{kind: runStartsEmpty}, runStartsTask("review")},
		{runStartsTask("review"), {kind: runStartsEmpty}, runStartsTask("review")},
	} {
		t.Run(fmt.Sprint(history), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			seedRunStartsHistory(t, db, runStartsDoc(1), history)
			if !runStartsOwed(t, db) {
				t.Fatal("TaskRunStartsOwed reads false with an empty version holding no value")
			}
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != int64(len(history)) {
				t.Fatalf("the fill returned %+v, %v; want its end with every version filled", fill, err)
			}
			requireRunStarts(t, db, runStartsDoc(1), history, nil, "an empty version")
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's process-wide schema manifest (pmdoc.UseManifestForTest) to act as a build that reads a newer schema.
func TestAVersionInANewerSchemaIsLeftUncountedAndABuildThatReadsItFillsIt(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}}
	seedRunStartsHistory(t, db, document, history)
	if fill, err := fillRunStartsInOnePass(t, &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 0 {
		t.Fatalf("the fill returned %+v, %v; want its end with version 1 filled and nothing recorded", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, "none"}) {
		t.Fatalf("values %v, want version 1's and none for the newer-schema version 2, which is not recorded", got)
	}
	newer, err := pmdoc.ManifestAsOfForTest(pmdoc.SchemaVersion() + 1)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(newer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false in a build that reads version 2's schema")
	}
	if fill, err := fillRunStartsInOnePass(t, &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the fill of a build that reads the newer schema returned %+v, %v; want its end with version 2 filled", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, `{"review":1}`}) {
		t.Errorf("values %v, want version 2 filled from version 1 by the build that reads its schema", got)
	}
}

func TestTheTaskRunStartsEndReadSaysOwedForVersionsWrittenBehindThePassAndAfterTheEnd(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	ctx := testwait.Context(t)
	first, second := runStartsDoc(1), runStartsDoc(2)
	task := runStartsTask("review").text()
	seedRunStartsHistory(t, db, first, repeatRunStarts(2, runStartsTask("review")))
	seedRunStartsHistory(t, db, second, repeatRunStarts(3, runStartsTask("review")))
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	var saved map[string]int
	wrote := false
	trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
		if wrote || !runStartsValueWriteOf(data, runStartsPosition{second, 3}) {
			return
		}
		wrote = true
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if saved, err = versions.TaskRunStartsForWrite(ctx, tx, second, 4, task, nil); err != nil {
			t.Error(err)
			return
		}
		statement, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Args: []any{second, 4},
			Markdown: task, SchemaVersion: pmdoc.SchemaVersion(), TaskRunStarts: saved,
		})
		if err == nil {
			_, err = tx.Exec(ctx, statement, args...)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, first, task)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Errorf("save version 4 of the second document and write version 3 of the first: %v", err)
		}
	})
	fill, err := fillRunStarts(t, ctx, filler, traced)
	trace.watch(nil)
	if err != nil || fill.Ended || !wrote {
		t.Fatalf("the pass with versions written behind it returned %+v, %v (written %t); want no end", fill, err, wrote)
	}
	if saved != nil {
		t.Errorf("the save of version 4, before the fill committed version 3, stored %v, want none", saved)
	}
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with version 3 of the first document and version 4 of the second holding no value")
	}

	mark := trace.watch(nil)
	if fill, err := fillRunStarts(t, ctx, filler, traced); err != nil || !fill.Ended || fill.Filled != 2 {
		t.Fatalf("the next pass returned %+v, %v; want its end with the two versions filled", fill, err)
	}
	if got, want := runStartsTextReads(trace.since(mark)), []runStartsPosition{{first, 3}, {second, 4}}; !slices.Equal(got, want) {
		t.Errorf("the next pass read the text of %v, want only %v", got, want)
	}
	requireRunStarts(t, db, first, repeatRunStarts(3, runStartsTask("review")), nil, "a version written behind the pass")
	requireRunStarts(t, db, second, repeatRunStarts(4, runStartsTask("review")), nil, "a version saved between the fill's read and its commit")

	runStartsExec(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 5, $2)`, second, task)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with a version written after the end holding no value")
	}
	mark = trace.watch(nil)
	if fill, err := fillRunStarts(t, ctx, filler, traced); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the pass after the end returned %+v, %v; want its end with the new version filled", fill, err)
	}
	if got, want := runStartsTextReads(trace.since(mark)), []runStartsPosition{{second, 5}}; !slices.Equal(got, want) {
		t.Errorf("the pass after the end read the text of %v, want only %v", got, want)
	}
	if runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads true once the version written after the end holds its value")
	}
}

func TestATaskRunStartsFillCancelledInABatchKeepsEveryCommittedValueAndReadsOnlyOwedText(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			random := rand.New(rand.NewPCG(seed, 14769))
			histories := map[string][]runStartsVersion{
				runStartsDoc(1): repeatRunStarts(40, runStartsTask("review")),
				runStartsDoc(2): repeatRunStarts(6, runStartsTask("review").holding(`{"review": 1}`)),
				runStartsDoc(3): generateRunStartsHistory(random),
				runStartsDoc(4): repeatRunStarts(30, runStartsTask("review", "merge")),
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				seedRunStartsHistory(t, db, artifactID, histories[artifactID])
			}
			written := map[string]map[int]string{}
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			for run := 1; ; run++ {
				if run > 40 {
					t.Fatalf("seed %d: the fill had not ended after %d runs", seed, run-1)
				}
				before, owed := runStartsSnapshot(t, db), runStartsFirstOwed(t, db)
				shape, at := runStartsValueWrite, 2
				if run > 1 {
					shapes := []runStartsStatement{runStartsTextRead, runStartsValueWrite, runStartsSelection}
					shape, at = shapes[random.IntN(len(shapes))], 1+random.IntN(4)
				}
				ctx, cancel := context.WithCancel(testwait.Context(t))
				var cut []runStartsPosition
				seen := 0
				mark := trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
					if shape.sent(data) {
						if seen++; seen == at {
							if shape == runStartsValueWrite {
								cut = runStartsPositions(data)
							}
							cancel()
						}
					}
				})
				_, err := fillRunStarts(t, ctx, filler, traced)
				trace.watch(nil)
				cancel()
				after := runStartsSnapshot(t, db)
				for position, value := range before {
					if got := after[position]; got != value {
						t.Errorf("seed %d: run %d changed version %d of %s from %s to %s", seed, run, position.number, position.artifactID, value, got)
					}
				}
				for _, position := range runStartsTextReads(trace.since(mark)) {
					if first, owes := owed[position.artifactID]; !owes || position.number < first {
						t.Errorf("seed %d: run %d read the text of version %d of %s, whose first owed version was %d (owes: %t)",
							seed, run, position.number, position.artifactID, first, owes)
					}
				}
				if err == nil {
					break
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d: run %d: %v", seed, run, err)
				}
				if len(cut) != 0 {
					position := cut[0]
					value := fmt.Sprintf(`{"review": %d}`, 900+run)
					storeRunStartsValue(t, db, position.artifactID, position.number, value)
					if written[position.artifactID] == nil {
						written[position.artifactID] = map[int]string{}
					}
					written[position.artifactID][position.number] = value
				}
			}
			for _, artifactID := range slices.Sorted(maps.Keys(histories)) {
				requireRunStarts(t, db, artifactID, histories[artifactID], written[artifactID], fmt.Sprintf("seed %d", seed))
			}
		})
	}
}

func TestAOneVersionReadRecordsTheErrorOfItsFirstReconstruction(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{{kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.number == 1 {
			return 20 * time.Second
		}
		return time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	fill, _, err := clock.pass(t, &store.TaskRunStartsFiller{}, traced, trace, nil)
	if err != nil || !fill.Ended || fill.Unreadable != 1 || fill.Filled != 1 {
		t.Fatalf("a 30 s pass whose first version takes 20 s to reconstruct returned %+v, %v; want its end with version 1 recorded and version 2 filled", fill, err)
	}
	requireRunStarts(t, db, document, history, nil, "after one pass")
}

func TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, repeatRunStarts(40, runStartsTask("review")))
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, document)
	traced, trace := tracedRunStarts(t, db)
	reached, release := make(chan struct{}), make(chan struct{})
	reads := 0
	trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
		if runStartsTextRead.sent(data) {
			if reads++; reads == 3 {
				close(reached)
				<-release
			}
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
		done <- err
	}()
	testwait.Receive(t, "the second batch's second read", reached)
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, lockErr := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 and v.number = 2 for update of f nowait`, document)
	_ = locker.Rollback(ctx)
	close(release)
	if err := testwait.Receive(t, "the fill to end", done); err != nil {
		t.Fatal(err)
	}
	if lockErr != nil {
		t.Errorf("the batch held version 2's form row, read in its first page, while it read its second: %v", lockErr)
	}
	requireRunStarts(t, db, document, repeatRunStarts(40, runStartsTask("review")), nil, "a run across the batch's pages")
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the report of the unreadable version.
func TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	broken, taskless := runStartsDoc(2), runStartsDoc(3)
	seedRunStartsHistory(t, db, runStartsDoc(1), repeatRunStarts(3, runStartsTask("review")))
	seedRunStartsHistory(t, db, broken, []runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review")})
	seedRunStartsHistory(t, db, taskless, []runStartsVersion{{kind: runStartsWithoutMarker}, {kind: runStartsNoTask}})
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	filler := &store.TaskRunStartsFiller{}
	fill, err := fillRunStarts(t, testwait.Context(t), filler, db)
	if err != nil || !fill.Ended || fill.Unreadable != 2 {
		t.Fatalf("the fill returned %+v, %v; want its end with two unreadable versions recorded", fill, err)
	}
	reported := logs.Lines(runStartsRecordedLine)
	if strings.Count(reported, "\n") != 2 || !strings.Contains(reported, "artifact="+broken+" version=2") || !strings.Contains(reported, "artifact="+taskless+" version=1") {
		t.Fatalf("reports of the unreadable versions = %q, want one naming version 2 of %s and one naming version 1 of %s", reported, broken, taskless)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, taskless)); !slices.Equal(got, []string{"unreadable", "{}"}) {
		t.Errorf("the history with no plan_task text, its first version one that does not parse, holds %v, want that version unreadable and an empty value for the next", got)
	}
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only the recorded unreadable versions lacking their values")
	}

	traced, trace := tracedRunStarts(t, db)
	fill, err = fillRunStarts(t, testwait.Context(t), filler, traced)
	if err != nil || !fill.Ended || fill.Batches != 0 {
		t.Fatalf("a later start returned %+v, %v; want its end with no batch", fill, err)
	}
	if read := runStartsTextReads(trace.since(0)); len(read) != 0 {
		t.Errorf("a later start read the text of %v", read)
	}
	if again := logs.Lines(runStartsRecordedLine); again != reported {
		t.Errorf("a later start reported the unreadable version again: %q", again)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the unreadable version's report.
func TestAnUnreadableVersionsRecordAndReportHoldNoDocumentText(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	const marker = "MARKER-4417"
	seedRunStartsHistory(t, db, runStartsDoc(1), []runStartsVersion{runStartsTask("review")})
	addRunStartsVersion(t, db, runStartsDoc(1), 2, runStartsVersion{kind: runStartsNoTask})
	runStartsExec(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`,
		runStartsDoc(1), ":::plan_task{#review steps=\"tester\" merges=\""+marker+"\"}\nReview the change.\n:::\n")
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want one unreadable version", fill, err)
	}
	stored := runStartsRead[string](t, db, `select error from task_run_starts_fill_unreadable`)
	if strings.Contains(stored, marker) || strings.Contains(logs.String(), marker) {
		t.Errorf("the unreadable version's record %q or the log carries its text:\n%s", stored, logs.String())
	}
}

func TestTaskRunStartsOwedCountsAVersionWithATextThisBuildReadsAndNoValue(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, {kind: runStartsBinary}, {kind: runStartsNewer, tasks: []string{"review"}}})
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false over versions that hold no value")
	}
	storeRunStartsValue(t, db, document, 1, `{}`)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false with an unreadable version not yet recorded")
	}
	recordRunStartsUnreadable(t, db, document, 2)
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only a recorded unreadable version, a version with no text and a newer-schema version holding no value")
	}
	addRunStartsVersion(t, db, document, 5, runStartsVersion{kind: runStartsEmpty})
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false for an empty version with no value")
	}
}
