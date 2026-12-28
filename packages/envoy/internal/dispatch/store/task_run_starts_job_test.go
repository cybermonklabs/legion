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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			trace.watch(func(data pgx.TraceQueryStartData) {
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
func TestAVersionWhoseReadAloneOutlastsAPassStaysOwedAndTheOtherDocumentsAreFilled(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	slow := runStartsDoc(1)
	seedRunStartsHistory(t, db, slow, []runStartsVersion{runStartsTask("review"), {kind: runStartsNoTask}})
	others := repeatRunStarts(3, runStartsTask("review"))
	seedRunStartsHistory(t, db, runStartsDoc(2), others)
	seedRunStartsHistory(t, db, runStartsDoc(3), others)
	clock := newRunStartsClock(10*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == slow && position.number == 1 {
			return 40 * time.Second
		}
		return time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	for pass := 1; pass <= 5; pass++ {
		fill, _, _ := clock.pass(t, filler, traced, trace, nil)
		if fill.Ended {
			t.Fatalf("pass %d ended the fill with the slow version still owed: %+v", pass, fill)
		}
		if pass >= 3 && (fill.Batches != 0 || fill.Filled != 0) {
			t.Errorf("pass %d, which found only the slow document's versions owed, returned %+v, want no batch and nothing filled", pass, fill)
		}
	}
	requireRunStarts(t, db, runStartsDoc(2), others, nil, "after five short passes")
	requireRunStarts(t, db, runStartsDoc(3), others, nil, "after five short passes")
	if got := runStartsShown(runStartsOutcomes(t, db, slow)); !slices.Equal(got, []string{"none", "none"}) {
		t.Errorf("the slow document holds %v, want no value and no record for the version whose read outlasts a pass and for the later version with no plan task", got)
	}
	if !runStartsOwed(t, db) {
		t.Error("TaskRunStartsOwed reads false with the slow version holding no value")
	}
	warned := logs.Lines(runStartsSlowLine)
	if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, "artifact="+slow) ||
		!strings.Contains(warned, "version=1") || !strings.Contains(warned, "took=") {
		t.Errorf("warnings of the slow version = %q, want one WARN naming version 1 of %s and the time spent", warned, slow)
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
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")})
	filler := &store.TaskRunStartsFiller{}
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Filled != 0 {
		t.Fatalf("the first pass returned %+v, %v; want nothing filled and no end while version 2 waits for version 1's value", fill, err)
	}
	runStartsExec(t, db, `update artifact_version_forms set task_run_starts = '{"review": 1}' where version_id = $1`, runStartsVersionID(t, db, document, 1))
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the pass after another writer stored version 1's value returned %+v, %v; want version 2 filled and the end", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, `{"review":1}`}) {
		t.Errorf("values %v, want version 2 continuing from the value another writer stored for version 1", got)
	}
}

func TestALongRunOfVersionsThatWaitForAValueTakesFewSelectionsAndTheDocumentAfterItIsFilled(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	waiting, after := runStartsDoc(1), runStartsDoc(2)
	seedRunStartsHistory(t, db, waiting, append([]runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}}, repeatRunStarts(1025, runStartsTask("review"))...))
	filler := &store.TaskRunStartsFiller{}
	if fill, err := fillRunStarts(t, testwait.Context(t), filler, db); err != nil || fill.Ended || fill.Batches != 0 {
		t.Fatalf("the first pass returned %+v, %v; want the 1,025 versions after the newer-schema version read, nothing stored and no end", fill, err)
	}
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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestAFirstReadThatBeginsMoreThan5sIntoAPassAndOutlastsItPassesNoDocumentOver(t *testing.T) {
	for _, row := range []struct {
		name       string
		selection  time.Duration
		passedOver bool
	}{
		{"its read began 5 s into the pass", 5 * time.Second, true},
		{"its read began 10.25 s into the pass", 10250 * time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := store.OpenLatestMigratedTestStore(t)
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			document := runStartsDoc(1)
			seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review")})
			clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return 26 * time.Second })
			traced, trace := tracedRunStarts(t, db)
			filler := &store.TaskRunStartsFiller{}
			slow := true
			fill, _, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData) {
				if slow && runStartsSelection.sent(data) {
					slow = false
					clock.fake.Advance(row.selection - runStartsSelectionCost)
				}
			})
			if err == nil || fill.Filled != 0 {
				t.Fatalf("the first pass, whose 26 s read began %v into it, returned %+v, %v; want its deadline with nothing filled", row.selection, fill, err)
			}
			if warned := logs.Lines(runStartsSlowLine); (warned != "") != row.passedOver {
				t.Errorf("warnings of a read alone that outlasted the pass = %q, want one: %t", warned, row.passedOver)
			}
			fill, _, err = clock.pass(t, filler, traced, trace, nil)
			if filled := err == nil && fill.Filled == 1; filled == row.passedOver {
				t.Errorf("the next pass returned %+v, %v; want the 26 s version filled: %t", fill, err, !row.passedOver)
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that no slow read is logged.
func TestADeadlineAtAPassesFirstWriteCutsItsBatchAndPassesOverNoDocument(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, document)
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 for update of f`, document); err != nil {
		t.Fatalf("hold version 1's form row: %v", err)
	}
	clock := newRunStartsClock(10*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	type passed struct {
		fill store.TaskRunStartsFill
		err  error
	}
	writer, done := make(chan uint32, 1), make(chan passed, 1)
	go func() {
		fill, _, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData) {
			if runStartsValueWrite.sent(data) {
				select {
				case writer <- trace.lastBackend():
				default:
				}
			}
		})
		done <- passed{fill, err}
	}()
	pid := testwait.Receive(t, "the first pass's value write", writer)
	if _, early := storetest.WaitForQueuedBehind(t, locker, pid, done); early {
		t.Fatal("the first pass ended before its value write queued behind the held form row")
	}
	clock.fake.Advance(clock.bound)
	first := testwait.Receive(t, "the first pass to end at its deadline", done)
	if first.err == nil || first.fill != (store.TaskRunStartsFill{}) {
		t.Fatalf("the first pass, whose deadline came while its value write waited, returned %+v, %v; want its deadline with nothing counted", first.fill, first.err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if fill, _, err := clock.pass(t, filler, traced, trace, nil); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the pass after the form row was released returned %+v, %v; want the document filled and the end", fill, err)
	}
	requireRunStarts(t, db, document, history, nil, "after a deadline at the first write")
	if warned := logs.Lines(runStartsSlowLine); warned != "" {
		t.Errorf("a deadline at the write was logged as a slow read: %q", warned)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that no slow read is logged.
func TestAFirstBatchThatRunsAgainAfterAnotherWriterStoresItsVersionReadsOneVersionAlone(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	raced, first, second := runStartsDoc(1), runStartsDoc(2), runStartsDoc(3)
	for _, document := range []string{raced, first, second} {
		seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review")})
	}
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == raced {
			return time.Second
		}
		return 16 * time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	stored := false
	fill, _, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData) {
		if stored || !runStartsValueWrite.sent(data) || !slices.Contains(runStartsWritten(data), runStartsPosition{raced, 1}) {
			return
		}
		stored = true
		runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
			select id, '{"review": 7}' from artifact_versions where artifact_id = $1`, raced)
	})
	if !stored {
		t.Fatal("the first pass sent no value write for the first document")
	}
	if err == nil || fill != (store.TaskRunStartsFill{Batches: 1, Filled: 1}) {
		t.Fatalf("the first pass, whose first batch ran again after another writer stored its version, returned %+v, %v; want the next 16 s version read alone and filled, and its deadline in the read of the last", fill, err)
	}
	if warned := logs.Lines(runStartsSlowLine); warned != "" {
		t.Errorf("the first pass passed over a document whose version fits a pass: %q", warned)
	}
	if fill, _, err := clock.pass(t, filler, traced, trace, nil); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the next pass returned %+v, %v; want the last 16 s version filled and the end", fill, err)
	}
	for document, want := range map[string]string{raced: `{"review":7}`, first: `{"review":1}`, second: `{"review":1}`} {
		if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{want}) {
			t.Errorf("document %s holds %v, want %s", document, got, want)
		}
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestADeadlineWhileAPassesFirstReadComputesItsVersionPassesOverItsDocument(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	slow, other := runStartsDoc(1), runStartsDoc(2)
	seedRunStartsHistory(t, db, slow, []runStartsVersion{runStartsTask("review")})
	seedRunStartsHistory(t, db, other, []runStartsVersion{runStartsTask("review")})
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	read := false
	trace.watchEnds(func(data pgx.TraceQueryEndData) {
		if !read && data.CommandTag.String() == "RELEASE" {
			read = true
			clock.fake.Advance(clock.bound)
		}
	})
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	trace.watchEnds(nil)
	if got := runStartsTextReads(statements); err == nil || fill != (store.TaskRunStartsFill{}) || !slices.Equal(got, []runStartsPosition{{slow, 1}}) {
		t.Fatalf("the first pass, whose deadline came once the text of its first version was read, returned %+v, %v and read %v; want its deadline with nothing counted and only version 1 of %s read",
			fill, err, got, slow)
	}
	warned := logs.Lines(runStartsSlowLine)
	if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "artifact="+slow) || !strings.Contains(warned, "version=1") {
		t.Fatalf("warnings of a read alone that outlasted the pass = %q, want one naming version 1 of %s", warned, slow)
	}
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Filled != 1 || fill.Ended || !slices.Equal(got, []runStartsPosition{{other, 1}}) {
		t.Fatalf("the next pass returned %+v, %v and read %v; want the other document filled, the document passed over left unread, and no end", fill, err, got)
	}
}

func TestAValueAnotherWriterStoresBeforeTheFillCommitsStaysAndTheVersionAfterItContinuesFromIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		history  []runStartsVersion
		recorded bool
		valued   int
		want     []string
		filled   int64
	}{
		{"a version of the batch, after a value an earlier build stored",
			[]runStartsVersion{runStartsTask("review"), runStartsTask("review").holding(`{"review": 9}`), runStartsTask("review"), runStartsTask("review")}, false, 3,
			[]string{`{"review":1}`, `{"review":9}`, `{"review":7}`, `{"review":7}`}, 2},
		{"a version the batch reads as unreadable",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review")}, false, 2,
			[]string{`{"review":1}`, `{"review":7}`, `{"review":7}`}, 2},
		{"a version an earlier pass recorded unreadable",
			[]runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), {kind: runStartsUnparsed}, runStartsTask("review")}, true, 2,
			[]string{`{"review":1}`, `{"review":7}`, `{"review":7}`}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			seedRunStartsHistory(t, db, document, row.history)
			if row.recorded {
				recordRunStartsUnreadable(t, db, document, 2)
			}
			traced, trace := tracedRunStarts(t, db)
			stored := false
			trace.watch(func(data pgx.TraceQueryStartData) {
				if stored || !runStartsValueWrite.sent(data) || !slices.Contains(runStartsWritten(data), runStartsPosition{document, 3}) {
					return
				}
				stored = true
				runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
					select id, '{"review": 7}' from artifact_versions where artifact_id = $1 and number = $2`, document, row.valued)
			})
			fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
			trace.watch(nil)
			if !stored {
				t.Fatal("the fill sent no value write for version 3")
			}
			if err != nil || !fill.Ended || fill.Filled != row.filled || fill.Unreadable != 0 {
				t.Fatalf("the fill returned %+v, %v; want its end with %d versions filled and none recorded", fill, err, row.filled)
			}
			got := runStartsOutcomes(t, db, document)
			for i, want := range row.want {
				if got[i].starts == nil || !maps.Equal(got[i].starts, decodeRunStarts(want)) {
					t.Errorf("version %d holds %v, want %s: another writer's 7 and an earlier build's value stay, and the version after the 7 continues from it (all: %v)",
						i+1, got[i].starts, want, got)
				}
			}
		})
	}
}

const runStartsOlderReleaseFillWrite = `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts from unnest($1::uuid[], $2::jsonb[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`

func TestTheFillAndTheReleaseFillOfTheBuildBeforeItThatWriteOneDocumentBothCommit(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")})
	ids := []string{runStartsVersionID(t, db, document, 1), runStartsVersionID(t, db, document, 2)}
	ctx := testwait.Context(t)
	older, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Release()
	olderPID := older.Conn().PgConn().PID()
	traced, trace := tracedRunStarts(t, db)
	olderDone := make(chan error, 1)
	wrote, raced := false, false
	trace.watch(func(data pgx.TraceQueryStartData) {
		if !wrote {
			wrote = runStartsValueWrite.sent(data) && slices.Contains(runStartsWritten(data), runStartsPosition{document, 2})
			return
		}
		if raced {
			return
		}
		raced = true
		fillPID := trace.lastBackend()
		go func() {
			olderDone <- pgx.BeginFunc(ctx, older, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, runStartsOlderReleaseFillWrite, ids, [][]byte{[]byte(`{}`), []byte(`{"review": 2}`)})
				return err
			})
		}()
		if err, early := storetest.WaitForQueuedBehindBackend(t, db, fillPID, olderPID, olderDone); early {
			t.Errorf("the older build's release fill ended (%v) before it queued behind the fill's batch", err)
			olderDone <- err
		}
	})
	fill, err := fillRunStarts(t, ctx, &store.TaskRunStartsFiller{}, traced)
	trace.watch(nil)
	if !raced {
		t.Fatal("the fill sent no statement after its value write for version 2")
	}
	if err := testwait.Receive(t, "the older build's release fill to end", olderDone); err != nil {
		t.Errorf("the older build's release fill, which writes versions 1 and 2 in that order, failed: %v", err)
	}
	if err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want its end with version 1 recorded and version 2 filled", fill, err)
	}
	values := runStartsRead[string](t, db, `select string_agg(coalesce(f.task_run_starts::text, 'none'), ' ' order by v.number)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, document)
	if want := `{} {"review": 2}`; values != want {
		t.Errorf("versions 1 and 2 hold %s, want %s", values, want)
	}
}

func TestARepairOfAnUnreadableVersionThatCommitsDuringABatchRunsTheBatchAgain(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := repeatRunStarts(2, runStartsTask("review"))
	seedRunStartsHistory(t, db, document, []runStartsVersion{{kind: runStartsUnparsed}, history[1]})
	recordRunStartsUnreadable(t, db, document, 1)
	runStartsExec(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, document, history[0].text())
	traced, trace := tracedRunStarts(t, db)
	repaired := false
	trace.watch(func(data pgx.TraceQueryStartData) {
		if repaired || !runStartsTextRead.sent(data) {
			return
		}
		repaired = true
		ctx := testwait.Context(t)
		err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from task_run_starts_fill_unreadable where artifact_id = $1 and number = 1`, document); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update artifact_version_forms f set task_run_starts = null from artifact_versions v
				where v.id = f.version_id and v.artifact_id = $1 and v.number > 1`, document)
			return err
		})
		if err != nil {
			t.Errorf("repair version 1 as the guide says: %v", err)
		}
	})
	fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
	trace.watch(nil)
	if !repaired {
		t.Fatal("the fill read no text")
	}
	if err != nil || !fill.Ended || fill.Filled != 2 || fill.Unreadable != 0 {
		t.Fatalf("the fill returned %+v, %v; want its end with both versions filled and none recorded", fill, err)
	}
	requireRunStarts(t, db, document, history, nil, "a repair of version 1 that committed between the batch's selection and its write")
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
		{"a text the build cannot get",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsCorrupt, tasks: []string{"review"}}, runStartsTask("review")}, nil, "XX001"},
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
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended {
				t.Fatalf("the fill returned %+v, %v; want its end with the unreadable versions recorded and not counted", fill, err)
			}
			requireRunStarts(t, db, document, row.history, nil, row.name)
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
			if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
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
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 0 {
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
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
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
	trace.watch(func(data pgx.TraceQueryStartData) {
		if wrote || !runStartsValueWrite.sent(data) || !slices.Contains(runStartsWritten(data), runStartsPosition{second, 3}) {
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
				mark := trace.watch(func(data pgx.TraceQueryStartData) {
					if shape.sent(data) {
						if seen++; seen == at {
							if shape == runStartsValueWrite {
								cut = runStartsWritten(data)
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
					runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
						select id, $3::jsonb from artifact_versions where artifact_id = $1 and number = $2
						on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, position.artifactID, position.number, value)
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
	trace.watch(func(data pgx.TraceQueryStartData) {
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
	if err != nil || !fill.Ended || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want its end with one unreadable version recorded", fill, err)
	}
	reported := logs.Lines(runStartsRecordedLine)
	if strings.Count(reported, "\n") != 1 || !strings.Contains(reported, "artifact="+broken) || !strings.Contains(reported, "version=2") {
		t.Fatalf("reports of the unreadable version = %q, want one naming version 2 of %s", reported, broken)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, taskless)); !slices.Equal(got, []string{"{}", "{}"}) {
		t.Errorf("the history with no plan_task text, one that does not parse among it, holds %v, want an empty value for each version", got)
	}
	if runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads true with only the recorded unreadable version lacking its value")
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
	runStartsExec(t, db, `insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}' from artifact_versions where artifact_id = $1 and number = 1`, document)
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
