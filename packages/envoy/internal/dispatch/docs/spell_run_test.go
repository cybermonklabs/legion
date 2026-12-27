package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const craftedDocument = "see [x](https://u.test \"a&#10;b\")\n\nFirst.\n"

var insertOneBlock = []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted."}}

var spellRunAuthor = model.Actor{Kind: "user", ID: "alice"}

func spellingEventCounts(t *testing.T, registry *metrics.Registry) map[string]int {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	counts := map[string]int{}
	for line := range strings.Lines(recorder.Body.String()) {
		rest, held := strings.CutPrefix(line, SpellingEventsMetric+`{event="`)
		if !held {
			continue
		}
		event, value, _ := strings.Cut(rest, `"} `)
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("read the series line %q: %v", line, err)
		}
		counts[event] = count
	}
	return counts
}

func editInTry(ctx context.Context, service *Service, artifactID string, ops []model.EditOp) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, ops, spellRunAuthor, nil); err != nil {
		return err
	}
	if _, err := service.SnapshotVersion(joined, artifactID, spellRunAuthor); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

func editRequest(t *testing.T, service *Service, artifactID string, ops []model.EditOp, beforeTry func(try int, run *spellRun)) (tries int) {
	t.Helper()
	ctx := context.Background()
	var tryErr error
	err := service.SpellingTries(ctx, func(ctx context.Context) {
		service.SpellEditBeforeLock(ctx, artifactID, ops, nil)
	}, func(ctx context.Context) {
		tries++
		if beforeTry != nil {
			beforeTry(tries, spellRunFrom(ctx))
		}
		tryErr = editInTry(ctx, service, artifactID, ops)
	})
	if err != nil || tryErr != nil {
		t.Fatalf("the edit request ended with %v, its last try with %v, want it stored", err, tryErr)
	}
	return tries
}

func appendParagraph(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		paragraph := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
		pmdoc.EnsureBlockIDs(paragraph)
		next := *tree
		next.Children = append(append([]*pmdoc.Node(nil), tree.Children...), paragraph)
		return &next
	}
}

// A request's context can outlive it: an idle pooled connection keeps its last pipeline's context
// until its next use. The run that context carries keeps none of the trees the request spelled, a
// later spelling through that context spells as one with no run does, holding no place after, and
// an owner lock taken on it records no hold on the ended run.
func TestAContextKeptPastItsRequestKeepsNoneOfItsSpellings(t *testing.T) {
	t.Parallel()
	service := &Service{places: newSpellPlaces(1, holdBound, time.Now)}
	parse := func() *pmdoc.Node {
		tree, err := pmdoc.Parse(craftedDocument)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		return tree
	}
	written := parse()
	var kept context.Context
	var writtenHandle, spelledHandle weak.Pointer[pmdoc.Node]
	var tryErr error
	err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		kept = ctx
		spelling, err := service.spellInRun(ctx, "document", pathReplace, pmdoc.Form{}, written)
		if errors.Is(err, errSpellBeforeLock) {
			return
		}
		tryErr = err
		writtenHandle, spelledHandle = weak.Make(written), weak.Make(spelling.Tree)
	})
	if err != nil || tryErr != nil {
		t.Fatalf("the request ended with %v, its last try with %v, want it spelled", err, tryErr)
	}
	written = nil
	runtime.GC()
	if writtenHandle.Value() != nil || spelledHandle.Value() != nil {
		t.Fatalf("a context kept past its request keeps the written tree (%t) or its spelling's tree (%t), want neither",
			writtenHandle.Value() != nil, spelledHandle.Value() != nil)
	}
	again := parse()
	want, err := pmdoc.Form{}.Spell(again)
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.spellInRun(kept, "document", pathReplace, pmdoc.Form{}, again)
	if err != nil || got.Markdown != want.Markdown {
		t.Fatalf("a spelling through the kept context answered %q, %v, want %q", got.Markdown, err, want.Markdown)
	}
	if held, _ := service.SpellPlacesHeldForTest(); held != 0 {
		t.Fatalf("a spelling through the kept context left %d places held, want none", held)
	}
	observer := kept.Value(spellRunKey{}).(store.OwnerLockObserver)
	observer.OwnerLockTaking()
	if holds := observer.OwnerLockSavepoint(); holds != 0 {
		t.Fatalf("an owner lock taken on the kept context left %d holds on its ended run, want none", holds)
	}
	run := kept.Value(spellRunKey{}).(*spellRun)
	run.mu.Lock()
	err = run.takePlace(kept)
	run.mu.Unlock()
	if held, _ := service.SpellPlacesHeldForTest(); !errors.Is(err, errSpellRunEnded) || held != 0 {
		t.Fatalf("a place taken on the ended run answered %v and left %d places held, want errSpellRunEnded and none", err, held)
	}
}

// A spelling or a search that took its request's run from its context as the run ended, and
// reaches the run's lock only after the end, spells or searches as one with no run does: it holds
// a place only while it runs, and keeps nothing in the ended run.
func TestASpellingThatMeetsItsRunEndedKeepsNothingInIt(t *testing.T) {
	t.Parallel()
	service := &Service{places: newSpellPlaces(1, holdBound, time.Now)}
	tree, err := pmdoc.Parse(craftedDocument)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	var kept context.Context
	var run *spellRun
	if err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		kept, run = ctx, spellRunFrom(ctx)
	}); err != nil {
		t.Fatalf("the request ended with %v, want none", err)
	}
	if _, err := run.spell(kept, "document", pathReplace, pmdoc.Form{}, false, tree); err != nil {
		t.Fatalf("a spelling on the ended run answered %v, want the tree spelled", err)
	}
	if err := run.search(kept, func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		_, err := memo.Spell(form, tree)
		return err
	}); err != nil {
		t.Fatalf("a search on the ended run answered %v, want the tree spelled", err)
	}
	held, _ := service.SpellPlacesHeldForTest()
	run.mu.Lock()
	place, spelled, memo := run.place, len(run.spelled), run.memo.Spelled()
	run.mu.Unlock()
	if held != 0 || place != nil || spelled != 0 || memo != 0 {
		t.Fatalf("the ended run holds a place (%t), %d spellings and a memo of %d, with %d places held, want none", place != nil, spelled, memo, held)
	}
}

// A request whose tree changes under its lock three times, as a person typing in the room makes
// it, lets go and spells again twice before its lock, then spells once under the lock on its
// third try, and is stored, never refused: the series counts three retries and one spelling under
// the lock, whose line says how long it took.
func TestARequestWhoseTreeChangesThreeTimesSpellsOnceUnderItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, logs := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, craftedDocument, nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}

	tries := editRequest(t, service, artifactID, insertOneBlock, func(try int, _ *spellRun) {
		editAsPeer(t, service, artifactID, appendParagraph(fmt.Sprintf("Typed %d.", try)))
	})

	if tries != 3 {
		t.Fatalf("the request ran %d tries, want 3: two that let go and the third under its lock", tries)
	}
	counts := spellingEventCounts(t, registry)
	if counts[spellingEventRetry] != 3 || counts[spellingEventUnderLock] != 1 {
		t.Fatalf("the series counts %v, want 3 retries and 1 spelling under the lock", counts)
	}
	lines := linesHolding(logs.String(), underLockMessage)
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " duration_ms=") || !strings.Contains(lines, " path=edit") {
		t.Fatalf("the under-lock lines are %q, want one, naming the edit and its duration_ms", lines)
	}
	stored := latestVersionMarkdown(t, service, artifactID)
	if !strings.Contains(stored, "Inserted.") || !strings.Contains(stored, "Typed 3.") {
		t.Fatalf("the version stores %q, want the inserted block beside the room's last typing", stored)
	}
}

func stopThreeTimes(t *testing.T, run *spellRun) {
	t.Helper()
	run.mu.Lock()
	defer run.mu.Unlock()
	run.tries = maxSpellingTries
	if err := run.takePlace(context.WithValue(context.Background(), spellRunKey{}, run)); err != nil {
		t.Errorf("take the place that each stop of a run takes: %v", err)
	}
}

func TestAMoveThatSearchesUnderItsLockIsCountedAndLoggedOnce(t *testing.T) {
	t.Parallel()
	beside := parsed(t, "- one\n- two\n- three\n\nLast.\n")
	doc := &pmdoc.Node{Type: "doc", Children: slices.Concat([]*pmdoc.Node{pmdoctest.CraftedParagraph()}, beside.Children)}
	pmdoc.EnsureBlockIDs(doc)
	items := beside.Children[0].Children
	move := model.EditOp{Op: "move", Block: items[0].ID(), After: "block:" + items[2].ID()}
	for _, test := range []struct {
		name    string
		ops     []model.EditOp
		refused bool
	}{
		{name: "a move", ops: []model.EditOp{move}},
		{name: "a move before a refused operation", ops: []model.EditOp{move, {Op: "replace", Find: "no such words", With: "x"}}, refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			holdRoomsResident(t, service)
			seedRoom(t, service, artifactID, "Start.\n", doc)
			var tryErr error
			var took time.Duration
			err := service.SpellingTries(context.Background(), func(ctx context.Context) {
				service.SpellEditBeforeLock(ctx, artifactID, test.ops, &model.EditPrecondition{Document: "another document's token"})
				stopThreeTimes(t, spellRunFrom(ctx))
			}, func(ctx context.Context) {
				tryErr = editInTry(ctx, service, artifactID, test.ops)
				run := spellRunFrom(ctx)
				run.mu.Lock()
				defer run.mu.Unlock()
				if run.searched != nil {
					took = run.searched.took
				}
			})
			if err != nil || test.refused != (tryErr != nil) {
				t.Fatalf("the request ended with %v, its try with %v, want the try refused: %t", err, tryErr, test.refused)
			}
			if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 1 || counts[spellingEventUnderLock] != 1 {
				t.Errorf("the series counts %v, want one retry and one spelling under the lock", counts)
			}
			lines := linesHolding(logs.String(), underLockMessage)
			logged, err := strconv.Atoi(lossField(lines, "duration_ms"))
			if strings.Count(lines, "\n") != 1 || lossField(lines, "artifact") != artifactID || lossField(lines, "path") != "edit" || err != nil {
				t.Fatalf("the under-lock lines are %q, want one, naming the edit, its document and its duration_ms", lines)
			}
			if took == 0 || int64(logged) != took.Milliseconds() {
				t.Errorf("the line says %d ms and the try searched for %v under its lock, want the same time", logged, took)
			}
		})
	}
}

// An edit inserting one new block into a crafted document spells once, before its lock: the build
// under the lock mints the new block's id afresh, and the spelling made before the lock is carried
// to it (carriedSpelling), so no try lets go and none spells under the lock. It holds whether the
// document's room is resident in this process or only in another one, whose room the write's
// fork reads from the store once that process has flushed it.
//
//nolint:paralleltest // it records every spelling the package makes (documentSpellings).
func TestAnEditInsertingOneBlockSpellsOnceBeforeItsLock(t *testing.T) {
	check := func(t *testing.T, writer *Service, artifactID string) {
		t.Helper()
		registry := metrics.New()
		writer.RegisterSpellingEvents(registry)
		record := recordSpellings(t)
		tries := editRequest(t, writer, artifactID, insertOneBlock, nil)
		spelled := record.rendered()
		if tries != 1 || len(spelled) != 1 {
			t.Fatalf("the edit ran %d tries and %d spellings, want one of each:\n%s", tries, len(spelled), renderedList(spelled))
		}
		if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 || counts[spellingEventUnderLock] != 0 {
			t.Fatalf("the series counts %v, want no retry and no spelling under the lock", counts)
		}
		if stored := latestVersionMarkdown(t, writer, artifactID); !strings.Contains(stored, "Inserted.") {
			t.Fatalf("the version stores %q, want the inserted block", stored)
		}
	}
	t.Run("the room resident in this process", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		seedRoom(t, service, artifactID, craftedDocument, nil)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		check(t, service, artifactID)
	})
	t.Run("the room resident in another process", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# First")
		writer, _ := newTestServiceInstance(t, database)
		holder, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
		writer.settle, holder.settle = time.Hour, time.Hour
		seedServiceText(t, writer, artifactID, craftedDocument)
		settleCurrentGeneration(t, writer, artifactID)
		if err := writer.Evict(context.Background(), artifactID); err != nil {
			t.Fatalf("evict the writer's room: %v", err)
		}
		if err := holder.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the other process's room: %v", err)
		}
		if writer.srv.GetDoc(artifactID) != nil {
			t.Fatal("the writer holds a room of the document, want it in the other process alone")
		}
		check(t, writer, artifactID)
	})
}

// An edit inserting a block after the 300-node paragraph, whose spelling stops at the work bound,
// is stored in one try, as the release before stores it: the judgement of the text the edit stores
// reads the stopped paragraph as its spelling stores it (boundedAsStored), so the block after it
// reads back as written and nothing is refused.
func TestAnInsertAfterAParagraphTheWorkBoundStopsIsStored(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CraftedDocument())

	if tries := editRequest(t, service, artifactID, insertOneBlock, nil); tries != 1 {
		t.Fatalf("the edit ran %d tries, want one", tries)
	}
	if counts := spellingEventCounts(t, registry); counts[spellingEventWorkBound] != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want one stop at the work bound, no retry and no spelling under the lock", counts)
	}
	back, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil {
		t.Fatalf("the version does not read: %v", err)
	}
	if last := back.Children[len(back.Children)-1]; last.Type != "paragraph" || pmdoc.TextContent(last) != "Inserted." {
		t.Fatalf("the version's last block reads %s %q, want the inserted paragraph", last.Type, pmdoc.TextContent(last))
	}
}

// A spelling kept as written (asWrittenSpelling) holds the tree given, beside the rendering its
// room spelled: a shape no markdown spells is lost with the decode cap, and a node the room took
// to its fallback with both the bound and the decode cap, on one loss, while a node the work bound
// stopped keeps that cause. The spelling it was kept from, which the run's memo shares, still
// names its own causes.
func TestASpellingKeptAsWrittenNamesTheDecodeCap(t *testing.T) {
	t.Parallel()
	keys := func(losses []pmdoc.Loss) []string {
		keys := make([]string, 0, len(losses))
		for _, loss := range losses {
			keys = append(keys, loss.Writer+"/"+loss.Shape+"/"+loss.Cause)
		}
		slices.Sort(keys)
		return keys
	}
	filler := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("filler ", 40)}}}
	for _, row := range []struct {
		name          string
		tree          *pmdoc.Node
		spelled, kept []string
	}{
		{
			"a shape no markdown spells, and a title the room takes to its fallback",
			&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{htmlNode("~~~")}}, filler, titledParagraph("a\n\nb")}},
			[]string{"html/not-one-construct/nearest-spelling", "title/line-break/bound"},
			[]string{"html/not-one-construct/decode-cap", "title/line-break/bound+decode-cap"},
		},
		{
			"an HTML value the room takes to its fallback",
			&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{filler, htmlAfterText()}},
			[]string{"html/removed/bound"},
			[]string{"html/removed/bound+decode-cap"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			faithful, err := pmdoc.Render(row.tree)
			if err != nil {
				t.Fatal(err)
			}
			form := pmdoc.Form{}.Within(len(faithful) - 1)
			spelling, err := form.Spell(row.tree)
			if err != nil {
				t.Fatal(err)
			}
			kept := asWrittenSpelling(form, row.tree, spelling)
			if kept.Tree != row.tree || kept.Markdown != spelling.Markdown || !kept.Fits {
				got, _ := kept.Tree.JSON()
				t.Fatalf("the spelling kept as written holds %s, %d bytes, fits %t, want the tree given beside the %d bytes spelled within the room", got, len(kept.Markdown), kept.Fits, len(spelling.Markdown))
			}
			if got := keys(kept.Losses); !slices.Equal(got, row.kept) {
				t.Fatalf("the spelling kept as written loses %q, want %q", got, row.kept)
			}
			if got := keys(spelling.Losses); !slices.Equal(got, row.spelled) {
				t.Fatalf("the spelling it was kept from loses %q, want %q, its own causes", got, row.spelled)
			}
		})
	}
	t.Run("a node the work bound stopped", func(t *testing.T) {
		t.Parallel()
		tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{titledParagraph("a\n\nb")}}
		stopped := pmdoc.DocumentSpelling{Losses: []pmdoc.Loss{{Writer: pmdoc.WriterTitle, Shape: "line-break", Cause: pmdoc.CauseWorkBound, Cut: true}}}
		if got := keys(asWrittenSpelling(pmdoc.Form{}, tree, stopped).Losses); !slices.Equal(got, []string{"title/line-break/work-bound"}) {
			t.Fatalf("the spelling kept as written loses %q, want the title with the work bound", got)
		}
	})
}

// The places never run more spellings at once than their capacity, however many writes take one,
// and every write that waits gets one. Each write holds its place until all eight have taken one or
// wait for one, so every write meets the places full.
func TestSpellPlacesRunNoMoreSpellingsThanTheirCapacity(t *testing.T) {
	t.Parallel()
	places := newSpellPlaces(2, time.Hour, time.Now)
	var running, most atomic.Int32
	held := make(chan struct{})
	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			place, err := places.take(context.Background(), false)
			if err != nil {
				t.Errorf("take a place: %v", err)
				return
			}
			now := running.Add(1)
			for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
			}
			<-held
			running.Add(-1)
			place.release()
		}()
	}
	testwait.Eventually(t, "each of the eight writes spelling or waiting for a place", func() bool {
		places.mu.Lock()
		waiting := len(places.writes)
		places.mu.Unlock()
		return int(running.Load())+waiting == 8
	})
	close(held)
	wait.Wait()
	if most.Load() > 2 {
		t.Fatalf("%d spellings ran at once, want at most the 2 places", most.Load())
	}
}

const (
	secondPlaceFault    = "a request that holds a spelling place began work that may need another"
	connectedPlaceFault = "work that may need a spelling place holds a database connection"
)

func TestTheCheckOfSpellPlacesNamesEachAskThatBreaksTheirRule(t *testing.T) {
	t.Parallel()
	request := func() context.Context { return poolguard.WithTransactionTracking(context.Background()) }
	same := func(ctx context.Context) context.Context { return ctx }
	joinedIn := func(ctx context.Context, ledger *Ledger) func(context.Context) context.Context {
		return func(context.Context) context.Context { return withLedger(ctx, ledger) }
	}
	job := func() context.Context { return withSpellRun(context.Background(), &spellRun{}) }
	for _, row := range []struct {
		name    string
		holds   context.Context
		release bool
		asks    func(context.Context) context.Context
		want    string
	}{
		{name: "work of the request that outlives its client", holds: request(), asks: context.WithoutCancel, want: secondPlaceFault},
		{name: "a job's spelling run on an untracked context", holds: job(), asks: same, want: secondPlaceFault},
		{name: "a job's transaction tracked on its own", holds: job(), asks: poolguard.WithTransactionTracking, want: secondPlaceFault},
		{name: "a request that gave its place back", holds: request(), release: true, asks: same},
		{name: "another request", holds: request(), asks: func(context.Context) context.Context { return request() }},
		{name: "a request with a connection of the pool", asks: func(context.Context) context.Context {
			ctx, _ := poolguard.HoldsConnection(context.Background())
			return ctx
		}, want: connectedPlaceFault},
		{name: "a job's joined transaction on an untracked context", asks: joinedIn(job(), &Ledger{tx: struct{ pgx.Tx }{}}), want: connectedPlaceFault},
		{name: "a job's joined transaction that ended", asks: joinedIn(job(), &Ledger{tx: struct{ pgx.Tx }{}, sealed: true})},
		{name: "a transaction a test joins with no run", asks: joinedIn(context.Background(), &Ledger{tx: struct{ pgx.Tx }{}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			places := newSpellPlaces(2, time.Hour, time.Now)
			places.check = newPlaceCheck()
			ctx := context.Background()
			if row.holds != nil {
				ctx = row.holds
				held, err := places.take(ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				if row.release {
					held.release()
				}
				defer held.release()
			}
			place, err := places.take(row.asks(ctx), true)
			if err != nil {
				t.Fatal(err)
			}
			place.release()
			faults := places.check.faults
			if row.want == "" && len(faults) != 0 {
				t.Fatalf("the check names %v, want nothing", faults)
			}
			if row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], row.want) || !strings.Contains(faults[0], "TestTheCheckOfSpellPlacesNamesEachAskThatBreaksTheirRule")) {
				t.Fatalf("the check names %v, want one %q with the stack that asked", faults, row.want)
			}
		})
	}
}

func TestWorkThatMayNeedASpellPlaceIsCheckedWhereItsDocumentNeedsNone(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	seedRoom(t, service, artifactID, "Plain.\n", nil)
	plain := parsed(t, "Plain.\n")
	for name, work := range map[string]func(ctx context.Context) error{
		"a document's text":           func(ctx context.Context) error { _, err := service.Text(ctx, artifactID); return err },
		"a document's stored text":    func(ctx context.Context) error { _, _, err := service.TextWithToken(ctx, artifactID); return err },
		"a document's asked text":     func(ctx context.Context) error { return service.heldAskedRead(ctx, artifactID, false).err },
		"a read's rendering":          func(ctx context.Context) error { _, err := service.readMarkdown(ctx, artifactID, plain); return err },
		"a write's rendering":         func(ctx context.Context) error { _, err := service.searchesOf(ctx).renderTree(plain); return err },
		"a write's tries":             func(ctx context.Context) error { return service.SpellingTries(ctx, nil, func(context.Context) {}) },
		"a read of a joined document": func(ctx context.Context) error { return readJoinedWithNoRun(ctx, service, artifactID) },
		"a write's spelling": func(ctx context.Context) error {
			_, err := service.spellInRun(ctx, artifactID, pathEdit, pmdoc.Form{}, plain)
			return err
		},
		"a settlement": func(ctx context.Context) error {
			state := service.room(artifactID)
			state.mu.Lock()
			generation := state.roomGeneration
			state.mu.Unlock()
			return service.settleRoomWithin(ctx, artifactID, generation, true).err
		},
	} {
		service.places = newSpellPlaces(1, time.Hour, time.Now)
		service.places.check = newPlaceCheck()
		ctx := poolguard.WithTransactionTracking(context.Background())
		held, err := service.places.take(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		err = work(ctx)
		held.release()
		if faults := service.places.check.faults; err != nil || !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, secondPlaceFault) }) {
			t.Errorf("%s in a request that holds the only place: error %v, and the check names %v, want the second place it may need", name, err, faults)
		}
	}
}

func readJoinedWithNoRun(ctx context.Context, service *Service, artifactID string) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	_, err = service.Text(joined, artifactID)
	return err
}

// A request that tries twice more than it needs leaves what one that spelled once leaves: its
// version, its authors, the room's history, the document's pending authors, the events it
// appended and the document's anchors. The tries it abandons roll back whole.
func TestARequestRetriedTwiceLeavesWhatOneTryLeaves(t *testing.T) {
	t.Parallel()
	const commentID, markID = "00000000-0000-4000-8000-000000000002", "retried-mark"
	type left struct {
		markdown string
		number   int
		authors  []model.Actor
		updates  int
		owed     int
		events   []appendedEvent
		anchors  []string
	}
	run := func(t *testing.T, retried bool) left {
		t.Helper()
		ctx := context.Background()
		service, artifactID, _ := roundTripService(t)
		seedRoom(t, service, artifactID, craftedDocument, nil)
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: spellRunAuthor}, "First", nil); err != nil {
			t.Fatalf("mark the comment's quote: %v", err)
		}
		insertAnchorRow(t, service, artifactID, "comment", commentID, markID, "Firs")
		var before int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&before); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		lastEvent := latestEventID(t, service.store)
		tries := editRequest(t, service, artifactID, insertOneBlock, func(try int, run *spellRun) {
			if retried && try <= 2 {
				run.mu.Lock()
				run.spelled = nil
				run.mu.Unlock()
			}
		})
		if want := map[bool]int{false: 1, true: 3}[retried]; tries != want {
			t.Fatalf("the request ran %d tries, want %d", tries, want)
		}
		var got left
		got.markdown = latestVersionMarkdown(t, service, artifactID)
		got.number = latestVersionNumber(t, service, artifactID)
		got.authors = latestVersionAuthors(t, service, artifactID)
		var after int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&after); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		got.updates = after - before
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_pending_authors where artifact_id = $1`, artifactID).Scan(&got.owed); err != nil {
			t.Fatalf("count the document's pending authors: %v", err)
		}
		got.events = eventsAfter(t, service.store, lastEvent)
		got.anchors = documentAnchors(t, service, artifactID)
		return got
	}
	once, retried := run(t, false), run(t, true)
	var differ []string
	for name, same := range map[string]bool{
		"version":         once.markdown == retried.markdown && once.number == retried.number,
		"authors":         fmt.Sprint(once.authors) == fmt.Sprint(retried.authors),
		"history":         once.updates == retried.updates,
		"pending authors": once.owed == retried.owed,
		"events":          fmt.Sprint(once.events) == fmt.Sprint(retried.events),
		"anchors":         fmt.Sprint(once.anchors) == fmt.Sprint(retried.anchors),
	} {
		if !same {
			differ = append(differ, name)
		}
	}
	if len(differ) > 0 {
		slices.Sort(differ)
		t.Fatalf("a request retried twice left other %s than one try: it left %+v, want what one try left, %+v", strings.Join(differ, ", "), retried, once)
	}
	if len(once.events) == 0 || !strings.Contains(fmt.Sprint(once.anchors), `"quote": "First"`) {
		t.Fatalf("one try appended the events %+v and left the anchors %v, want its write to refresh the comment's anchor to its quote and append that refresh's event", once.events, once.anchors)
	}
}

func documentAnchors(t *testing.T, service *Service, artifactID string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select 'ask ' || id::text || ' ' || (anchor - 'artifact_id')::text from asks where anchor->>'artifact_id' = $1
		union all
		select 'comment ' || id::text || ' ' || (anchor - 'artifact_id')::text from comments where anchor->>'artifact_id' = $1
		order by 1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's anchors: %v", err)
	}
	anchors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document's anchors: %v", err)
	}
	return anchors
}

func markdownOf(stored Stored, err error) (string, error) {
	return stored.Markdown, err
}

func uploadRequest(t *testing.T, service *Service, artifactID, markdown string) string {
	t.Helper()
	answer, err := uploadAnswer(t, service, artifactID, markdown)
	if err != nil {
		t.Fatalf("the upload request's last try ended with %v, want it stored", err)
	}
	return answer
}

func uploadAnswer(t *testing.T, service *Service, artifactID, markdown string) (string, error) {
	t.Helper()
	var answer string
	var tryErr error
	err := service.SpellingTries(context.Background(), func(ctx context.Context) {
		service.SpellUploadBeforeLock(ctx, artifactID, markdown, false)
	}, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if answer, err = markdownOf(service.ReplaceText(joined, artifactID, markdown, spellRunAuthor, nil)); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	})
	if err != nil {
		t.Fatalf("the upload request ended with %v, want its tries run", err)
	}
	return answer, tryErr
}

func withoutBlockIDs(tree *pmdoc.Node) *pmdoc.Node {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" {
			node.SetID("")
		}
		return true
	})
	return tree
}
