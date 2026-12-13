package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func versionTextsOf(artifactID, markdown string) []ledgerVersionText {
	return []ledgerVersionText{{artifactID: artifactID, markdown: markdown}}
}

// tableVersionTree is the latest-mode tree text_trees holds of markdown, read from the table alone,
// so asking puts nothing in the process's display cache.
func tableVersionTree(t *testing.T, database *store.Store, markdown string) (json.RawMessage, bool) {
	t.Helper()
	key := texttrees.Key{Sum: pmdoc.TextSum(markdown), Mode: pmdoc.DisplayLatest}
	rows, err := texttrees.New(database.Pool).ReadKeys(context.Background(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read text_trees: %v", err)
	}
	tree, held := rows[key]
	return tree, held
}

// TestAFullVersionTreeStoreHoldsTheCommitAndDropsNoTree: a queue full on either bound holds the
// next commit until a worker's store ends, then takes it, and every tree is stored in order. A
// batch past the byte bound still goes in when the queue holds nothing, so it never waits forever.
func TestAFullVersionTreeStoreHoldsTheCommitAndDropsNoTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		maxEntries, maxBytes int
		texts                [3]string
	}{
		{"entry bound", 2, 1000, [3]string{"first", "second", "third"}},
		{"byte bound", 10, 10, [3]string{"123456", "1234", "123"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, logger := testLogger(slog.LevelWarn)
			began := make(chan struct{}, 1)
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			var mu sync.Mutex
			var stored []string
			queue := newVersionTreeStore(func(_ context.Context, texts []string) error {
				select {
				case began <- struct{}{}:
				default:
				}
				<-release
				mu.Lock()
				stored = append(stored, texts...)
				mu.Unlock()
				return nil
			}, func() *slog.Logger { return logger }, 1, row.maxEntries, row.maxBytes)
			defer func() {
				releaseOnce()
				queue.drain(context.Background())
			}()

			queue.store(context.Background(), versionTextsOf("d1", row.texts[0]))
			testwait.Receive(t, "the worker to begin the first store", began)
			queue.store(context.Background(), versionTextsOf("d2", row.texts[1]))
			taken := make(chan struct{})
			go func() {
				queue.store(context.Background(), versionTextsOf("d3", row.texts[2]))
				close(taken)
			}()
			testwait.Eventually(t, "the third commit to wait for room", func() bool { return queue.waiters() == 1 })
			select {
			case <-taken:
				t.Fatal("the third commit returned while the queue was full")
			default:
			}

			releaseOnce()
			testwait.Receive(t, "the third commit to be taken once a store ended", taken)
			if err := queue.waitIdle(context.Background()); err != nil {
				t.Fatalf("wait for the workers: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := row.texts[:]; !slices.Equal(stored, want) {
				t.Errorf("stored %q, want %q", stored, want)
			}
		})
	}

	t.Run("a batch past the byte bound on an empty queue", func(t *testing.T) {
		t.Parallel()
		_, logger := testLogger(slog.LevelWarn)
		var stored []string
		queue := newVersionTreeStore(func(_ context.Context, texts []string) error {
			stored = append(stored, texts...)
			return nil
		}, func() *slog.Logger { return logger }, 1, 2, 5)
		queue.store(context.Background(), versionTextsOf("big", "more than five bytes"))
		queue.drain(context.Background())
		if !slices.Equal(stored, []string{"more than five bytes"}) {
			t.Errorf("stored %q, want the batch past the bound", stored)
		}
	})
}

// TestShutdownStoresEveryHeldVersionTreeBeforeItReturns: a version tree a worker still holds when
// Shutdown begins is in text_trees once Shutdown returns, and Shutdown does not return before.
func TestShutdownStoresEveryHeldVersionTreeBeforeItReturns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Shutdown")
	service := New(testServiceDeps(database))
	service.SetFormGate(formKept)
	hold := service.HoldVersionTreesForTest()
	var shut chan error
	shutDone := false
	testcleanup.Add(t, func() {
		hold.Release()
		switch {
		case shutDone:
		case shut != nil:
			<-shut
		default:
			if err := service.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		}
	})
	seedServiceText(t, service, artifactID, "# Shutdown\n")

	precondition := liveDocumentToken(t, service, artifactID)
	var written WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, "# Shutdown drain\n\nEvery **held** tree lands before Shutdown returns.\n",
			model.Actor{Kind: "user", ID: "alice"}, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("upload the document: %v", err)
	}
	if own := testwait.Receive(t, "the version tree's store to reach the hold", hold.Reached); own {
		t.Fatal("the upload stored its version tree on its own goroutine, not the store's worker")
	}

	shut = make(chan error, 1)
	go func() { shut <- service.Shutdown(context.Background()) }()
	testwait.Receive(t, "Shutdown to wait for the held worker", hold.Awaited)
	select {
	case err := <-shut:
		shutDone = true
		t.Fatalf("Shutdown returned (%v) while a version tree's store was held", err)
	default:
	}
	if _, held := tableVersionTree(t, database, written.Markdown); held {
		t.Fatal("text_trees held the tree while its store was held")
	}

	hold.Release()
	err := testwait.Receive(t, "Shutdown to return", shut)
	shutDone = true
	if err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, held := tableVersionTree(t, database, written.Markdown); !held {
		t.Fatal("text_trees holds no tree of the version once Shutdown has returned")
	}
}

// TestAnUploadAnswersBeforeItsVersionTreeIsStoredAndTheTreeIsTheFallbackReading: an upload answers
// while every version tree store is held, the table then holds no tree of what it stored, and the
// tree the worker stores once released is the reading a reader without a row makes
// (pmdoc.DisplayJSON). The control is the same upload on a drained store, which stores on the
// committing goroutine and so reaches the hold before the upload can answer.
func TestAnUploadAnswersBeforeItsVersionTreeIsStoredAndTheTreeIsTheFallbackReading(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	database := service.store
	seedServiceText(t, service, artifactID, "# Deferred\n")
	if err := service.VersionTreesStoredForTest(context.Background()); err != nil {
		t.Fatalf("wait for the seed's version tree: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	type answer struct {
		written WrittenText
		err     error
		took    time.Duration
	}
	upload := func(markdown string) <-chan answer {
		precondition := liveDocumentToken(t, service, artifactID)
		answered := make(chan answer, 1)
		go func() {
			start := time.Now()
			var written WrittenText
			err := joinedWrite(service, func(ctx context.Context) (err error) {
				written, err = WriteDocumentText(ctx, service, artifactID, markdown, alice, nil, false, precondition)
				return err
			})
			answered <- answer{written, err, time.Since(start)}
		}()
		return answered
	}

	hold := service.HoldVersionTreesForTest()
	defer hold.Release()
	pending := upload("# Deferred\n\nA **version** whose display tree is stored off the upload.\n")
	var got answer
	reached := false
	select {
	case got = <-pending:
	case own := <-hold.Reached:
		reached = true
		if own {
			hold.Release()
			t.Fatal("the upload stored its version tree on its own goroutine, before it answered")
		}
		got = testwait.Receive(t, "the upload to answer while version tree stores are held", pending)
	}
	if got.err != nil {
		t.Fatalf("upload: %v", got.err)
	}
	if !reached {
		if own := testwait.Receive(t, "the version tree's store to reach the hold", hold.Reached); own {
			t.Fatal("the upload stored its version tree on its own goroutine")
		}
	}
	t.Logf("the upload answered in %s with its version tree's store held", got.took.Round(time.Microsecond))
	if _, held := tableVersionTree(t, database, got.written.Markdown); held {
		t.Fatal("text_trees held the version's tree while its store was held")
	}

	hold.Release()
	if err := service.VersionTreesStoredForTest(context.Background()); err != nil {
		t.Fatalf("wait for the version tree's store: %v", err)
	}
	stored, held := tableVersionTree(t, database, got.written.Markdown)
	if !held {
		t.Fatal("text_trees holds no tree of the version once its store was released")
	}
	// The store reads through pmdoc.DisplayTreeToStore, which fills no cache, so this reads the
	// markdown afresh, as a reader before the store landed did.
	if _, cached := pmdoc.HeldDisplayTree(pmdoc.TextSum(got.written.Markdown), pmdoc.DisplayLatest); cached {
		t.Fatal("the store filled the process's display cache")
	}
	if fallback := pmdoc.DisplayJSON(got.written.Markdown, pmdoc.DisplayLatest); !bytes.Equal(stored, fallback) {
		t.Errorf("the stored tree is\n\t%s\nwant the reading of a reader with no row\n\t%s", stored, fallback)
	}

	service.versionTrees.drain(context.Background())
	control := service.HoldVersionTreesForTest()
	defer control.Release()
	answered := upload(strings.Replace(got.written.Markdown, "off the upload", "on the upload", 1))
	select {
	case own := <-control.Reached:
		if !own {
			t.Error("control: a drained store handed the version tree to a worker")
		}
	case early := <-answered:
		t.Fatalf("control: the upload answered (%v) before its own store reached the hold", early.err)
	}
	control.Release()
	if late := testwait.Receive(t, "the control upload to answer once released", answered); late.err != nil {
		t.Fatalf("control upload: %v", late.err)
	}
}
