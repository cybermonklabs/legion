//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const searchBacklogMeasureEnv = "DISPATCH_SEARCH_BACKLOG_MEASURE"

func insertSearchFileVersion(artifact string, number int, text string) []searchItemsStatement {
	return []searchItemsStatement{searchItemsSQL(`
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, convert_to($3, 'UTF8'), 'text/plain', octet_length($3), encode(sha256(convert_to($3, 'UTF8')), 'hex'), '[]')`,
		artifact, number, text),
		searchItemsSQL(`
		insert into events (artifact_id, seq, type, actor, payload, notify)
		values ($1, $2, 'artifact.version', $3, '{}', false)`, artifact, number, searchItemsAuthorJSON)}
}

func insertSearchFile(id, slug, text string) []searchItemsStatement {
	return append([]searchItemsStatement{searchItemsSQL(`
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', $2, $2, 'file', $3)`, id, slug, searchItemsAuthorJSON)},
		insertSearchFileVersion(id, 1, text)...)
}

func deleteSearchFile(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from events where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

// TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency: writes of each of seven kinds reach
// search_items within 2 s at that kind's own 95th percentile, over at least 40 writes of it: an
// issue, a document, a comment, an ask, a message of the release before, which the table holds as
// its comment, a file through this build's upload route, and a file version of the release before,
// whose text the extractor writes. A file's deletions are counted apart. An upload's time starts at
// its request, and every other write's at its commit. It is a service level read on a quiet machine,
// so it runs only where DISPATCH_BENCH_TIMING is set (benchtime.Timing).
//
// Negative control: an extractor that takes its rows every 5 s (fileTextFreshGap) fails the versions
// of the release before.
//
//nolint:paralleltest // it times each write, and a parallel test's load would be in that time.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	run := newSearchLatencyRun(t)
	run.startFilePieces(t)
	followWritesWithinTheLatency(t, run, testwait.Poll, nil)
}

// TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatencyDuringTheFileTextBacklog: the same
// writes keep the same bound while the workers are busy with a backlog of files stored before them, each
// a service log of 1 MiB, the most that file_text keeps of a file. In one run the text of each is
// still to be read, from a file store that takes 200 ms a file; in the next it is stored, and the
// search table lacks the file, as after DISPATCH_FILE_SEARCH becomes all; in the third the file lacks
// only its pieces, and the fill writes them; in the last the search table lacks it and the writer of
// the pieces takes it as a new one, as when many long files come at once. Each upload is as long, so
// that writer has new files in every run. A write starts every quarter second, whether or not the ones
// before it have arrived, so the moments that a worker spends on a backlog file have their share of the
// writes.
//
// It takes eight minutes, so it runs only where DISPATCH_SEARCH_BACKLOG_MEASURE is 1.
//
// Negative control: a writer that does not rest after a new file (filePiecesFreshRest) fails the last run
// for the files.
//
//nolint:paralleltest // it times each write, and a parallel test's load would be in that time.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatencyDuringTheFileTextBacklog(t *testing.T) {
	if os.Getenv(searchBacklogMeasureEnv) != "1" {
		t.Skipf("set %s=1 to time each kind of write beside a backlog of files, eight minutes of wall clock", searchBacklogMeasureEnv)
	}
	body := serviceLogOf(filetext.TextLimit)
	sha := files.SHA256(body)
	storedTexts := []searchItemsStatement{
		searchItemsSQL(`update file_text set state = 'text', text = $1, owed_at = now() - interval '1 hour' where state = 'pending'`, string(body)),
		searchItemsSQL(`delete from search_items_queue`),
	}
	storedBefore := searchItemsSQL(`update file_text_pieces_owed set stored_before = true`)
	lackedBySearch := searchItemsSQL(`insert into file_text_search_owed (artifact_id) select artifact_id from file_text`)
	for _, backlog := range []struct {
		name  string
		files int
		owe   []searchItemsStatement
		left  string
	}{
		{"texts to read", 500,
			[]searchItemsStatement{searchItemsSQL(`update file_text set owed_at = now() - interval '1 hour' where state = 'pending'`)},
			`select count(*) from file_text where state = 'pending'`},
		{"stored texts that the search table lacks", 1000,
			append(slices.Clone(storedTexts), storedBefore, lackedBySearch),
			`select count(*) from file_text_search_owed`},
		{"stored texts that lack their pieces", 1000,
			append(slices.Clone(storedTexts), storedBefore),
			`select count(*) from file_text_pieces_owed where stored_before`},
		{"many new texts at once", 1000,
			append(slices.Clone(storedTexts), lackedBySearch),
			`select count(*) from file_text_pieces_owed where not stored_before`},
	} {
		t.Run(backlog.name, func(t *testing.T) {
			run := newSearchLatencyRun(t)
			if err := run.objects.Put(context.Background(), sha, "text/plain", body); err != nil {
				t.Fatal(err)
			}
			searchItemsCommit(t, run.database, "seed a backlog of owed files", append([]searchItemsStatement{
				searchItemsSQL(`
			with files as (
			  insert into artifacts (project_key, slug, name, kind, created_by)
			  select 'SRCH', 'backlog-' || n, 'backlog-' || n || '.txt', 'file', $1
			    from generate_series(1, $4::int) n
			  returning id)
			insert into artifact_versions (artifact_id, number, mime, size, sha256, authors)
			select id, 1, 'text/plain', $2, $3, '[]' from files`, searchItemsAuthorJSON, len(body), sha, backlog.files),
			}, backlog.owe...))
			run.startFilePieces(t)
			began := time.Now()
			followWritesWithinTheLatency(t, run, 250*time.Millisecond, body)
			var left, pieced int
			if err := run.database.Pool.QueryRow(context.Background(), `select (`+backlog.left+`), (select last_value from file_text_pieces_files)`).Scan(&left, &pieced); err != nil {
				t.Fatal(err)
			}
			t.Logf("the workers took %d of the backlog's files in %v, and the pieces of %d files were written", backlog.files-left, time.Since(began).Round(time.Second), pieced)
			if left == 0 || left == backlog.files {
				t.Fatalf("the workers left %d of %d files of the backlog, so the run was not timed beside it", left, backlog.files)
			}
			if pieced < 40 {
				t.Fatalf("the pieces of %d files were written, fewer than the 40 long uploads, so the run was not timed beside their writer", pieced)
			}
		})
	}
}

type searchLatencyRun struct {
	handler   http.Handler
	database  *store.Store
	processes []*store.Store
	objects   slowFileStore
	issue     string
}

func newSearchLatencyRun(t *testing.T) searchLatencyRun {
	t.Helper()
	objects := slowFileStore{filestest.NewMemory(), 200 * time.Millisecond}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: objects})
	seedSearchItemsParent(t, database)
	issue := testserver.FileIssue(t, handler)
	processes := []*store.Store{database, storetest.SecondProcess(t, database)}
	for _, process := range processes {
		testserver.StartSearchItemsWorker(t, process)
		testserver.StartFileTextExtractor(t, process, objects)
	}
	return searchLatencyRun{handler: handler, database: database, processes: processes, objects: objects, issue: issue}
}

// startFilePieces starts the writer of the long files' pieces in both processes. Its fill looks for the files stored
// before only as it starts, so a test seeds them first.
func (run searchLatencyRun) startFilePieces(t *testing.T) {
	t.Helper()
	for _, process := range run.processes {
		testserver.StartFilePieces(t, process, func(context.Context) error { return nil })
	}
}

func serviceLogOf(size int) []byte {
	var log bytes.Buffer
	for n := 0; log.Len() < size; n++ {
		fmt.Fprintf(&log, "2026-12-18T%02d:%02d:%02d.%03dZ INFO dispatch request id=%08x path=/api/v2/issues/INFRA-%d/artifacts/%d status=%d dur=%dms\n",
			n/3600%24, n/60%60, n%60, n%1000, n*2654435761%(1<<32), n%9973, n%577, 200+n%3, n%997)
	}
	return log.Bytes()[:size]
}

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

type searchItemsLatencyItem struct {
	kind                     string
	key                      searchItemKey
	inserted, changed        string
	insert, change, deletion []searchItemsStatement
	upload                   string
}

const searchItemsLatencyKinds = 7

func searchItemsLatencyItems(n int) []searchItemsLatencyItem {
	items := make([]searchItemsLatencyItem, 0, n)
	for i := range n {
		item := searchItemsLatencyItem{inserted: fmt.Sprintf("inserted%03d", i), changed: fmt.Sprintf("changed%03d", i)}
		switch i % searchItemsLatencyKinds {
		case 0:
			number := 100 + i
			item.kind, item.key = "an issue", searchItemKey{"issue", fmt.Sprintf("SRCH-%d", number)}
			item.insert = []searchItemsStatement{insertSearchIssue(item.key.id, number, "Issue "+item.inserted)}
			item.change = []searchItemsStatement{searchItemsSQL(`update issues set title = $2 where key = $1`, item.key.id, "Issue "+item.changed)}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from issues where key = $1`, item.key.id)}
		case 1:
			item.kind, item.key = "a document", searchItemKey{"document", uuid.NewString()}
			slug := fmt.Sprintf("latency-%03d", i)
			item.insert = insertSearchDocument(item.key.id, "", slug, slug+".md", "Notes, "+item.inserted+".")
			item.change = []searchItemsStatement{insertSearchVersion(item.key.id, 2, "Notes, "+item.changed+".")}
			item.deletion = deleteSearchDocument(item.key.id)
		case 2:
			item.kind, item.key = "a comment", searchItemKey{"comment", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchComment(item.key.id, "A comment, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, item.key.id, "A comment, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from comments where id = $1`, item.key.id)}
		case 3:
			item.kind, item.key = "an ask", searchItemKey{"ask", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchAsk(item.key.id, "An ask, "+item.inserted+"?")}
			item.change = []searchItemsStatement{settleSearchAsk(item.key.id, "An answer, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from asks where id = $1`, item.key.id)}
		case 4:
			item.kind, item.key = "a message of the release before", searchItemKey{"comment", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchMessage(item.key.id, "A message, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`update messages set body = '', deleted_at = now(), deleted_by = author where id = $1`, item.key.id)}
		case 5:
			item.kind, item.key = "an upload", searchItemKey{kind: "document"}
			item.upload = fmt.Sprintf("latency-upload-%03d.log", i)
		case 6:
			item.kind, item.key = "a file version of the release before", searchItemKey{"document", uuid.NewString()}
			item.insert = insertSearchFile(item.key.id, fmt.Sprintf("latency-file-%03d.log", i), "A log, "+item.inserted+".")
			item.change = insertSearchFileVersion(item.key.id, 2, "A log, "+item.changed+".")
			item.deletion = deleteSearchFile(item.key.id)
		}
		items = append(items, item)
	}
	return items
}

// followWritesWithinTheLatency starts a write of each item in turn every every, and holds each kind to the bound. An
// upload's text ends with behind.
func followWritesWithinTheLatency(t *testing.T, server searchLatencyRun, every time.Duration, behind []byte) {
	t.Helper()
	reads := time.NewTicker(testwait.Poll)
	defer reads.Stop()
	giveUpAt, bounded := testwait.GiveUpAt(t)
	run := searchItemsLatencyItems(20 * searchItemsLatencyKinds)
	type pending struct {
		item searchItemsLatencyItem
		sent time.Time
	}
	latencies := map[string][]time.Duration{}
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
		}, nil, func(_ searchItemsLatencyItem, state searchItemState, held bool) bool {
			return !held || strings.TrimSpace(state.text) == ""
		}},
	} {
		var waiting []pending
		began := time.Now()
		for next := 0; next < len(run) || len(waiting) > 0; {
			if next < len(run) && time.Since(began) >= time.Duration(next)*every {
				item := &run[next]
				next++
				sent := time.Now()
				if item.upload != "" && stage.text != nil {
					item.key.id, _ = testserver.UploadFileVersion(t, server.handler, server.issue, item.upload, "text/plain", append([]byte(stage.text(*item)), behind...))
				} else {
					searchItemsCommit(t, server.database, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(*item))
					sent = time.Now()
				}
				waiting = append(waiting, pending{item: *item, sent: sent})
			}
			<-reads.C
			ids := make([]string, 0, len(waiting))
			for _, write := range waiting {
				ids = append(ids, write.item.key.id)
			}
			stored := storedSearchItems(t, server.database, `where id = any($1)`, ids)
			read := time.Now()
			kept := waiting[:0]
			for _, write := range waiting {
				state, held := stored[write.item.key]
				switch {
				case stage.shows(write.item, state, held):
					kind := write.item.kind
					if stage.name == "deletion" && (write.item.upload != "" || kind == "a file version of the release before") {
						kind = "a file's deletion"
					}
					latencies[kind] = append(latencies[kind], read.Sub(write.sent))
				case bounded && read.After(giveUpAt):
					t.Fatalf("the %s of %s %s is not in search_items %v after it was sent, and the test binary's deadline is near",
						stage.name, write.item.key.kind, write.item.key.id, read.Sub(write.sent).Round(time.Millisecond))
				default:
					kept = append(kept, write)
				}
			}
			waiting = kept
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(latencies)) {
		of, from := latencies[kind], "its commit"
		if kind == "an upload" {
			from = "its request"
		}
		slices.Sort(of)
		p95 := of[int(math.Ceil(0.95*float64(len(of))))-1]
		t.Logf("%s: %d writes, each from %s to search_items, p50 %v, p95 %v, max %v", kind, len(of), from, of[len(of)/2].Round(time.Millisecond), p95.Round(time.Millisecond), of[len(of)-1].Round(time.Millisecond))
		if len(of) < 40 {
			t.Errorf("%s: %d writes timed, fewer than the 40 its 95th percentile is read over", kind, len(of))
		}
		if p95 > 2*time.Second {
			t.Errorf("%s: the 95th percentile is %v, past the bound of 2 s", kind, p95)
		}
	}
	if len(latencies) != searchItemsLatencyKinds+1 {
		t.Errorf("%d kinds of write were timed, want %d and the files' deletions", len(latencies), searchItemsLatencyKinds)
	}
}
