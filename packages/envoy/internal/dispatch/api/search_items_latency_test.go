package api

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// insertSearchFileVersion stores version number of the file artifact holding text in its row, and
// writes no file text, as the release before this one does, so the extractor writes it
// (store.ExtractFileTexts).
func insertSearchFileVersion(artifact string, number int, text string) []searchItemsStatement {
	return []searchItemsStatement{searchItemsSQL(`
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, convert_to($3, 'UTF8'), 'text/plain', octet_length($3), encode(sha256(convert_to($3, 'UTF8')), 'hex'), '[]')`,
		artifact, number, text)}
}

// insertSearchFile stores a file of the project with one version holding text, as the release
// before this one does (insertSearchFileVersion).
func insertSearchFile(id, slug, text string) []searchItemsStatement {
	return append([]searchItemsStatement{searchItemsSQL(`
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', $2, $2, 'file', $3)`, id, slug, searchItemsAuthorJSON)},
		insertSearchFileVersion(id, 1, text)...)
}

// deleteSearchFile removes a file as the removal route does: its versions, then the artifact, whose
// delete takes its file_text row (20261224024523's key cascades).
func deleteSearchFile(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

// The latency the search items worker is held to: with two server processes' worker loops and file
// text extractors running on one database, as production's two app pods each run one of each, 210
// writes one after another, cycling through the five kinds and an uploaded
// file (INFRA-9261 R5: this build's upload, a request to the server's upload route, which writes
// the file text in the version's transaction, and the release before's, which leaves it to the
// extractor, in turn), and through an insert, a change of text and a deletion of each item, each
// timed from its commit, or an upload from its request, to the moment a read of the table every
// 10 ms shows it (followWritesWithinTheLatency). The 95th
// percentile, nearest rank, is at most 2 s, of every write and of the writes the extractor writes
// the text of. Then 42 more while the extractor reads a backlog of 2,000 files stored before, from
// a file store that takes 200 ms a file, as the first deploy's backfill does from a bucket, each a
// service log of 1 MiB, the most of a file search reads and among the costliest texts to index:
// inserts, changes and deletions of 14 files of the release before, each once the table shows the
// one before, 28 of them writes whose text the extractor writes, so that their p95 is a percentile
// of 28 samples. A newly owed version that waited for a backlog read, or a write that waited behind
// a queue of backlog items each holding the search items lock for about a second, would miss 2 s.
// The two processes' workers take the search items lock in turn, and their backlog lanes take the
// one turn they share (store.TakeFileTextBacklogTurn) in turn.
//
// Negative controls: a worker that drains every 5 s (searchItemsWorkerGap) fails the latency,
// its p95 near 5 s; an extractor that claims every 5 s (fileTextExtractorInterval) fails the
// latency of the writes it writes the text of; an extractor whose fresh lane takes no row, every
// owed row going through the backlog lane behind the backfill (store.FileTextLane), fails the
// latency of the backfill run's writes whose text the extractor writes; a backlog lane that neither
// waits for its last item nor pauses (extractFileTexts) fails the backfill run's latency; and two
// backlog lanes that each keep a turn of their own fail it too.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency(t *testing.T) {
	// Not parallel: the latency is the two seconds at p95 the worker is held to, and a parallel
	// test's load would be in it.
	objects := slowFileStore{filestest.NewMemory(), 200 * time.Millisecond}
	handler, database, _ := newTestServer(t, testServerOptions{files: objects})
	seedSearchItemsParent(t, database)
	issue := fileIssue(t, handler)
	second := storetest.SecondProcess(t, database)
	startSearchItemsWorker(t, database)
	startSearchItemsWorker(t, second)
	startFileTextExtractor(t, database, objects)
	startFileTextExtractor(t, second, objects)
	followWritesWithinTheLatency(t, database, handler, issue, 70, "", false)
	t.Run("while the file text extractor reads a backfill", func(t *testing.T) {
		// 2,000 files of the release before, their bytes in the file store and owed their text as
		// the migration owes the files stored before it: at 200 ms a file the extractor takes about
		// 400 s to read them, far longer than the run.
		body := serviceLogOf(filetext.TextLimit)
		sha := files.SHA256(body)
		if err := objects.Put(context.Background(), sha, "text/plain", body); err != nil {
			t.Fatal(err)
		}
		searchItemsCommit(t, database, "seed a backlog of owed files", []searchItemsStatement{
			searchItemsSQL(`
				with files as (
				  insert into artifacts (project_key, slug, name, kind, created_by)
				  select 'SRCH', 'backlog-' || n, 'backlog-' || n || '.txt', 'file', $1
				    from generate_series(1, 2000) n
				  returning id)
				insert into artifact_versions (artifact_id, number, mime, size, sha256, authors)
				select id, 1, 'text/plain', $2, $3, '[]' from files`, searchItemsAuthorJSON, len(body), sha),
			searchItemsSQL(`update file_text set owed_at = now() - interval '1 hour' where state = 'pending'`),
		})
		followWritesWithinTheLatency(t, database, handler, issue, 14, "backfill", true)
		var owed, read int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) filter (where f.state = 'pending'), count(*) filter (where f.state <> 'pending')
			  from file_text f join artifacts a on a.id = f.artifact_id where a.slug like 'backlog-%'`).Scan(&owed, &read); err != nil {
			t.Fatal(err)
		}
		t.Logf("the extractor read %d of the backlog's 2,000 files during the run", read)
		if owed == 0 {
			t.Fatal("the backlog was read before the run ended, so the run was not timed beside it")
		}
	})
}

// serviceLogOf is size bytes of a service's log: lines with a time, an id, a path and a status, as
// a log an agent uploads, whose paths and ids give the search vector and the word trigger many
// distinct words.
func serviceLogOf(size int) []byte {
	var log bytes.Buffer
	for n := 0; log.Len() < size; n++ {
		fmt.Fprintf(&log, "2026-12-18T%02d:%02d:%02d.%03dZ INFO dispatch request id=%08x path=/api/v2/issues/INFRA-%d/artifacts/%d status=%d dur=%dms\n",
			n/3600%24, n/60%60, n%60, n%1000, n*2654435761%(1<<32), n%9973, n%577, 200+n%3, n%997)
	}
	return log.Bytes()[:size]
}

// slowFileStore is a file store whose reads each take delay first: a bucket at a distance.
type slowFileStore struct {
	*filestest.Memory
	delay time.Duration
}

func (s slowFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.Memory.Get(ctx, sha)
}

// startFileTextExtractor runs the file text extractor as the boot runs it, over objects, until the
// test ends.
func startFileTextExtractor(t *testing.T, database *store.Store, objects files.Store) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunFileTextExtractor(ctx, database, objects, "")
	}()
	testcleanup.Add(t, func() {
		stop()
		<-stopped
	})
}

// searchItemsLatencyItem is one item of the latency run: the kind and id it is keyed by, and
// the statements of its insert, its change of text and its deletion, the first two each leaving a
// word of its own in its text. extracted is a file of the release before, whose insert and change
// reach the table only once the extractor writes their text. upload names a file this build
// uploads: its insert and its change are requests to the upload route (uploadFileVersion), whose
// answer gives the item its id, and its deletion is SQL, as the removal route's.
type searchItemsLatencyItem struct {
	key                      searchItemKey
	inserted, changed        string
	insert, change, deletion []searchItemsStatement
	extracted                bool
	upload                   string
}

// searchItemsLatencyItems is n items, the five kinds and an uploaded file in turn; the files
// alternate between this build's upload, through the upload route, and the release before's
// (insertSearchFileVersion). With
// previousBuildFiles every item is a file of the release before, whose insert and change reach the
// table only once the extractor writes their text, and tag keeps its slugs and words apart from
// another run's.
func searchItemsLatencyItems(n int, tag string, previousBuildFiles bool) []searchItemsLatencyItem {
	items := make([]searchItemsLatencyItem, 0, n)
	for i := range n {
		item := searchItemsLatencyItem{inserted: fmt.Sprintf("%sinserted%03d", tag, i), changed: fmt.Sprintf("%schanged%03d", tag, i)}
		kind := i % 6
		if previousBuildFiles {
			kind = 5
		}
		switch kind {
		case 0:
			number := 100 + i
			item.key = searchItemKey{"issue", fmt.Sprintf("SRCH-%d", number)}
			item.insert = []searchItemsStatement{insertSearchIssue(item.key.id, number, "Issue "+item.inserted)}
			item.change = []searchItemsStatement{searchItemsSQL(`update issues set title = $2 where key = $1`, item.key.id, "Issue "+item.changed)}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from issues where key = $1`, item.key.id)}
		case 1:
			item.key = searchItemKey{"document", uuid.NewString()}
			slug := fmt.Sprintf("latency-%03d", i)
			item.insert = insertSearchDocument(item.key.id, "", slug, slug+".md", "Notes, "+item.inserted+".")
			item.change = []searchItemsStatement{insertSearchVersion(item.key.id, 2, "Notes, "+item.changed+".")}
			item.deletion = deleteSearchDocument(item.key.id)
		case 2:
			item.key = searchItemKey{"comment", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchComment(item.key.id, "A comment, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, item.key.id, "A comment, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from comments where id = $1`, item.key.id)}
		case 3:
			item.key = searchItemKey{"ask", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchAsk(item.key.id, "An ask, "+item.inserted+"?")}
			item.change = []searchItemsStatement{settleSearchAsk(item.key.id, "An answer, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from asks where id = $1`, item.key.id)}
		case 4:
			item.key = searchItemKey{"message", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchMessage(item.key.id, "A message, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from messages where id = $1`, item.key.id)}
		case 5:
			item.key = searchItemKey{"document", uuid.NewString()}
			name := fmt.Sprintf("latency-%sfile-%03d.log", tag, i)
			if !previousBuildFiles && i/6%2 == 0 {
				item.key.id = ""
				item.upload = name
				break
			}
			item.extracted = true
			item.insert = insertSearchFile(item.key.id, name, "A log, "+item.inserted+".")
			item.change = insertSearchFileVersion(item.key.id, 2, "A log, "+item.changed+".")
			item.deletion = deleteSearchFile(item.key.id)
		}
		items = append(items, item)
	}
	return items
}

// followWritesWithinTheLatency makes the latency run of items items (searchItemsLatencyItems, with
// tag and previousBuildFiles): every item's insert, then every item's
// change, then every item's deletion, one write after another with a read of the table every
// 10 ms between them, so a write of an item comes only once the table shows its write before.
// Each write is timed from its commit to the first read that shows it, and an upload, a request
// to handler's upload route on issue, from the moment the request is sent, which is before its
// commit. The reads are the
// measurement, so they keep their own pace, and the loop has no bound of its own: a write the
// table has not shown once the moment every testwait wait gives up has passed (testwait.GiveUpAt)
// fails the test, and a write that is only slow is timed as it is.
func followWritesWithinTheLatency(t *testing.T, database *store.Store, handler http.Handler, issue string, items int, tag string, previousBuildFiles bool) {
	t.Helper()
	const poll = 10 * time.Millisecond
	giveUpAt, bounded := testwait.GiveUpAt(t)
	run := searchItemsLatencyItems(items, tag, previousBuildFiles)
	type pending struct {
		item      searchItemsLatencyItem
		committed time.Time
	}
	var latencies, extracted []time.Duration
	for _, stage := range []struct {
		name  string
		write func(searchItemsLatencyItem) []searchItemsStatement
		text  func(searchItemsLatencyItem) string
		shows func(item searchItemsLatencyItem, state searchItemState, held bool) bool
	}{
		{"insert", func(item searchItemsLatencyItem) []searchItemsStatement { return item.insert },
			func(item searchItemsLatencyItem) string { return "A log, " + item.inserted + ".\n" },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.inserted)
			}},
		{"change", func(item searchItemsLatencyItem) []searchItemsStatement { return item.change },
			func(item searchItemsLatencyItem) string { return "A log, " + item.changed + ".\n" },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.changed)
			}},
		{"deletion", func(item searchItemsLatencyItem) []searchItemsStatement {
			if item.upload != "" {
				return deleteSearchFile(item.key.id)
			}
			return item.deletion
		}, nil, func(_ searchItemsLatencyItem, _ searchItemState, held bool) bool { return !held }},
	} {
		var waiting []pending
		for next := 0; next < len(run) || len(waiting) > 0; {
			// The backfill run commits one write at a time, each once the table shows the one
			// before, so that each arrives at a moment of its own in the extractor's work on the
			// backlog and its 28 timings are 28 samples, not the two moments a stage's writes
			// arrive at together.
			if next < len(run) && (!previousBuildFiles || len(waiting) == 0) {
				item := &run[next]
				next++
				sent := time.Now()
				if item.upload != "" && stage.text != nil {
					id, _ := uploadFileVersion(t, handler, issue, item.upload, "text/plain", []byte(stage.text(*item)))
					item.key.id = id
				} else {
					searchItemsCommit(t, database, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(*item))
					sent = time.Now()
				}
				waiting = append(waiting, pending{item: *item, committed: sent})
			}
			time.Sleep(poll)
			ids := make([]string, 0, len(run))
			for _, item := range run {
				if item.key.id != "" {
					ids = append(ids, item.key.id)
				}
			}
			stored := storedSearchItems(t, database, `where id = any($1)`, ids)
			read := time.Now()
			kept := waiting[:0]
			for _, write := range waiting {
				state, held := stored[write.item.key]
				switch {
				case stage.shows(write.item, state, held):
					latencies = append(latencies, read.Sub(write.committed))
					if write.item.extracted && stage.name != "deletion" {
						extracted = append(extracted, read.Sub(write.committed))
					}
				case bounded && read.After(giveUpAt):
					t.Fatalf("the %s of %s %s is not in search_items %v after its commit, and the test binary's deadline is near",
						stage.name, write.item.key.kind, write.item.key.id, read.Sub(write.committed).Round(time.Millisecond))
				default:
					kept = append(kept, write)
				}
			}
			waiting = kept
		}
	}
	if len(latencies) != 3*items {
		t.Fatalf("timed %d writes, want %d", len(latencies), 3*items)
	}
	p95 := func(of []time.Duration) time.Duration {
		slices.Sort(of)
		return of[int(math.Ceil(0.95*float64(len(of))))-1]
	}
	all := p95(latencies)
	p50, worst := latencies[int(math.Ceil(0.50*float64(len(latencies))))-1], latencies[len(latencies)-1]
	t.Logf("%d writes from commit to search_items, with the worker draining every %v: p50 %v, p95 %v, max %v",
		len(latencies), searchItemsWorkerGap, p50, all, worst)
	if all > 2*time.Second {
		t.Errorf("the 95th percentile of a write's way to search_items is %v, past the bound of 2 s", all)
	}
	switch {
	case len(extracted) == 0:
		t.Fatal("no write of the run waited for the extractor, so its latency is not measured")
	case previousBuildFiles && len(extracted) < 20:
		t.Fatalf("%d writes of the run waited for the extractor, fewer than the 20 its p95 is read over", len(extracted))
	}
	if of := p95(extracted); of > 2*time.Second {
		t.Errorf("the 95th percentile of the %d writes whose text the extractor writes is %v, past the bound of 2 s", len(extracted), of)
	} else {
		t.Logf("%d writes whose text the extractor writes: p95 %v", len(extracted), of)
	}
}
