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
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
		artifact, number, text)}
}

func insertSearchFile(id, slug, text string) []searchItemsStatement {
	return append([]searchItemsStatement{searchItemsSQL(`
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', $2, $2, 'file', $3)`, id, slug, searchItemsAuthorJSON)},
		insertSearchFileVersion(id, 1, text)...)
}

func deleteSearchFile(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

// TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency: writes of each of seven kinds reach
// search_items within 2 s at that kind's own 95th percentile, over at least 40 writes of it: an
// issue, a document, a comment, an ask, a message, a file through this build's upload route, and a
// file version of the release before, whose text the extractor writes. A file's deletions are
// counted apart. An upload's time starts at its request, and every other write's at its commit. It is
// a service level read on a quiet machine, so it runs only where
// DISPATCH_BENCH_TIMING is set (benchtime.Timing).
//
// Negative control: an extractor that takes its rows every 5 s (fileTextFreshGap) fails the versions
// of the release before.
//
//nolint:paralleltest // it times each write, and a parallel test's load would be in that time.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	run := newSearchLatencyRun(t)
	followWritesWithinTheLatency(t, run, testwait.Poll)
}

// TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatencyDuringTheFileTextBacklog: the same
// writes keep the same bound while the extractors work on a backlog of files stored before them, each
// a service log of 1 MiB, the most that file_text keeps of a file. In one run the text of each is
// still to be read, from a file store that takes 200 ms a file; in the other it is stored, and the
// search table lacks the file, as after DISPATCH_FILE_SEARCH becomes all. A write starts every quarter
// second, whether or not the ones before it have arrived, so the moments that the worker spends on a
// backlog file have their share of the writes.
//
// It takes four minutes, so it runs only where DISPATCH_SEARCH_BACKLOG_MEASURE is 1.
//
//nolint:paralleltest // it times each write, and a parallel test's load would be in that time.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatencyDuringTheFileTextBacklog(t *testing.T) {
	if os.Getenv(searchBacklogMeasureEnv) != "1" {
		t.Skipf("set %s=1 to time each kind of write beside a backlog of files, four minutes of wall clock", searchBacklogMeasureEnv)
	}
	body := serviceLogOf(filetext.TextLimit)
	sha := files.SHA256(body)
	for _, backlog := range []struct {
		name  string
		files int
		owe   []searchItemsStatement
		left  string
	}{
		{"texts to read", 500,
			[]searchItemsStatement{searchItemsSQL(`update file_text set owed_at = now() - interval '1 hour' where state = 'pending'`)},
			`select count(*) from file_text where state = 'pending'`},
		{"stored texts that the search table lacks", scratchNumber("SCRATCH_FILES", 6000),
			[]searchItemsStatement{
				searchItemsSQL(`update file_text set state = 'text', text = $1, owed_at = now() - interval '1 hour' where state = 'pending'`, string(body[:scratchNumber("SCRATCH_BYTES", 70_000)])),
				searchItemsSQL(`delete from search_items_queue`),
				searchItemsSQL(`insert into file_text_search_owed (artifact_id) select artifact_id from file_text`),
			},
			`select count(*) from file_text_search_owed`},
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
			if os.Getenv("SCRATCH_JOINS") == "manual" {
				if err := run.database.LeaveSearchIndexJoinsToSteps(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			for _, statement := range []string{
				`create table scratch_log (n bigserial, at timestamptz default clock_timestamp(), pid int default pg_backend_pid(), tx bigint default txid_current(), what text, kind text, id text, more text)`,
				`create function scratch_note() returns trigger language plpgsql security definer as $$ begin
				  if tg_table_name = 'search_items_queue' then
				    if tg_op = 'DELETE' then insert into scratch_log (what, kind, id, more) values ('queue delete', old.kind, old.item_id, old.id::text); else insert into scratch_log (what, kind, id, more) values ('queue ' || lower(tg_op), new.kind, new.item_id, new.id::text); end if;
				  elsif tg_table_name = 'search_items' then
				    if tg_op = 'DELETE' then insert into scratch_log (what, kind, id, more) values ('item delete', old.kind, old.id, left(old.text, 80)); else insert into scratch_log (what, kind, id, more) values ('item ' || lower(tg_op), new.kind, new.id, left(new.text, 80)); end if;
				  else insert into scratch_log (what, kind, id, more) values ('version ' || lower(tg_op), 'document', new.artifact_id::text, new.number || ' ' || new.created_at); end if;
				  return null; end $$`,
				`create trigger zz_scratch after insert or update or delete on search_items_queue for each row execute function scratch_note()`,
				`create trigger zz_scratch after insert or update or delete on search_items for each row execute function scratch_note()`,
				`create trigger zz_scratch after insert or update on artifact_versions for each row execute function scratch_note()`,
			} {
				if _, err := run.database.Pool.Exec(context.Background(), statement); err != nil {
					t.Fatalf("SCRATCH %v", err)
				}
			}
			began := time.Now()
			followWritesWithinTheLatency(t, run, 250*time.Millisecond)
			var left int
			if err := run.database.Pool.QueryRow(context.Background(), backlog.left).Scan(&left); err != nil {
				t.Fatal(err)
			}
			t.Logf("the extractors took %d of the backlog's files in %v", backlog.files-left, time.Since(began).Round(time.Second))
			if left == backlog.files {
				t.Fatalf("the extractors left %d of %d files of the backlog, so the run was not timed beside it", left, backlog.files)
			}
		})
	}
}

type searchLatencyRun struct {
	handler  http.Handler
	database *store.Store
	objects  slowFileStore
	issue    string
}

func newSearchLatencyRun(t *testing.T) searchLatencyRun {
	t.Helper()
	objects := slowFileStore{filestest.NewMemory(), 200 * time.Millisecond}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: objects})
	seedSearchItemsParent(t, database)
	issue := testserver.FileIssue(t, handler)
	for _, process := range []*store.Store{database, storetest.SecondProcess(t, database)} {
		testserver.StartSearchItemsWorker(t, process)
		testserver.StartFileTextExtractor(t, process, objects)
	}
	return searchLatencyRun{handler: handler, database: database, objects: objects, issue: issue}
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
			item.kind, item.key = "a message", searchItemKey{"message", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchMessage(item.key.id, "A message, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from messages where id = $1`, item.key.id)}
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

func followWritesWithinTheLatency(t *testing.T, server searchLatencyRun, every time.Duration) {
	t.Helper()
	reads := time.NewTicker(testwait.Poll)
	defer reads.Stop()
	giveUpAt, bounded := testwait.GiveUpAt(t)
	rounds := 20
	if n, err := strconv.Atoi(os.Getenv("SCRATCH_ROUNDS")); err == nil {
		rounds = n
	}
	run := searchItemsLatencyItems(rounds * searchItemsLatencyKinds)
	dumped := 0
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
		}, nil, func(_ searchItemsLatencyItem, _ searchItemState, held bool) bool { return !held }},
	} {
		var waiting []pending
		began := time.Now()
		for next := 0; next < len(run) || len(waiting) > 0; {
			if next < len(run) && time.Since(began) >= time.Duration(next)*every {
				item := &run[next]
				next++
				sent := time.Now()
				if item.upload != "" && stage.text != nil {
					item.key.id, _ = testserver.UploadFileVersion(t, server.handler, server.issue, item.upload, "text/plain", []byte(stage.text(*item)))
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
					if late := read.Sub(write.sent); late > time.Duration(20*(dumped+1))*time.Second {
						dumped++
						t.Logf("SCRATCH the %s of %s %s is %v late; %d writes wait", stage.name, write.item.key.kind, write.item.key.id, late.Round(time.Second), len(waiting))
						scratchItem(t, server.database, write.item.key.id)
						scratchDump(t, server.database, dumped == 2)
						if dumped == 5 {
							t.Fatalf("SCRATCH stalled")
						}
					}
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

func scratchDump(t *testing.T, database *store.Store, stacks bool) {
	t.Helper()
	for _, q := range []string{
		`select format('advisory: pid %s %s/%s %s granted=%s state=%s wait=%s/%s xact=%s | %s', l.pid, l.classid, l.objid, l.mode, l.granted, a.state, a.wait_event_type, a.wait_event, clock_timestamp() - a.xact_start, left(a.query, 120)) from pg_locks l left join pg_stat_activity a using (pid) where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())`,
		`select format('locks of the longest statement: %s %s %s granted=%s', l.pid, coalesce(l.relation::regclass::text, l.locktype), l.mode, l.granted) from pg_locks l where l.pid = (select pid from pg_stat_activity where datname = current_database() and state = 'active' and pid <> pg_backend_pid() order by query_start limit 1)`,
		`select format('other backend: pid %s %s db=%s %s wait=%s/%s | %s', pid, backend_type, datname, state, wait_event_type, wait_event, left(query, 160)) from pg_stat_activity where datname is distinct from current_database() and state is distinct from 'idle'`,
		`select format('%s %s levels %s options %s', c.relname, pg_size_pretty(pg_relation_size(c.oid)), bm25_level_counts(c.oid::regclass)::text, c.reloptions) from pg_class c join pg_am am on am.oid = c.relam where am.amname = 'bm25' and c.relkind = 'i' order by pg_relation_size(c.oid) desc limit 4`,
		`select format('pid %s %s wait=%s/%s xact=%s query=%s | %s', pid, state, wait_event_type, wait_event, now() - xact_start, now() - query_start, left(regexp_replace(query, '\s+', ' ', 'g'), 220)) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() order by state, query_start`,
		`select format('not granted: pid %s %s %s blocked by %s', pid, locktype, mode, pg_blocking_pids(pid)) from pg_locks where not granted`,
		`select format('queue rows=%s min=%s max=%s, items=%s, owed=%s, now=%s, turn next_at=%s', (select count(*) from search_items_queue), (select min(id) from search_items_queue), (select max(id) from search_items_queue), (select count(*) from search_items), (select count(*) from file_text_search_owed), clock_timestamp(), (select next_at from file_text_backlog_turn))`,
		`select format('queue row %s %s %s', id, kind, item_id) from search_items_queue order by id limit 12`,
		`select format('%s %s', relname, pg_size_pretty(pg_relation_size(oid))) from pg_class where relkind = 'i' and relname like 'search_items%' order by pg_relation_size(oid) desc limit 6`,
	} {
		rows, err := database.Pool.Query(context.Background(), q)
		if err != nil {
			t.Logf("SCRATCH %v", err)
			continue
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err == nil {
				t.Logf("SCRATCH %s", line)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Logf("SCRATCH %v", err)
		}
	}
	logs, _ := filepath.Glob(filepath.Join(os.TempDir(), "dispatch-api-default-logger-*.log"))
	for _, log := range logs {
		content, _ := os.ReadFile(log)
		lines := strings.Split(string(content), "\n")
		kept := []string{}
		for _, line := range lines {
			if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") || strings.Contains(line, "search item") {
				kept = append(kept, line)
			}
		}
		t.Logf("SCRATCH default log %s: %d lines, %d of them warnings, errors or of search items", log, len(lines), len(kept))
		for _, line := range kept[max(0, len(kept)-8):] {
			t.Logf("SCRATCH log %s", line[:min(len(line), 700)])
		}
	}
	if stacks {
		buffer := make([]byte, 4<<20)
		for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
			if strings.Contains(stack, "earchItems") || strings.Contains(stack, "ileText") {
				t.Logf("SCRATCH stack %s", stack)
			}
		}
	}
}

func scratchNumber(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func scratchItem(t *testing.T, database *store.Store, id string) {
	t.Helper()
	for _, q := range []string{
		`select format('ITEM log %s %s pid=%s tx=%s %s %s | %s', n, at, pid, tx, what, kind, more) from scratch_log where id = $1 order by n`,
		`select format('ITEM version %s %s markdown=%s', number, created_at, left(markdown, 60)) from artifact_versions where artifact_id = $1::text::uuid order by number`,
		`select format('ITEM document_search number=%s %s search=%s', number, created_at, left(search::text, 60)) from document_search where artifact_id = $1::text::uuid`,
		`select format('ITEM stored ctid=%s xmin=%s xmax=%s kind=%s written_at=%s text=%s', ctid, xmin, xmax, kind, written_at, left(text, 80)) from search_items where id = $1`,
		`select format('ITEM stored by kind and id: ctid=%s text=%s', ctid, left(text, 80)) from search_items where kind = 'document' and id = $1`,
		`select format('ITEM log near it %s %s pid=%s tx=%s %s %s %s', n, at, pid, tx, what, kind, id) from scratch_log where n between (select max(n) - 25 from scratch_log where id = $1) and (select max(n) + 25 from scratch_log where id = $1) order by n`,
	} {
		rows, err := database.Pool.Query(context.Background(), q, id)
		if err != nil {
			t.Logf("SCRATCH %v", err)
			continue
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err == nil {
				t.Logf("SCRATCH %s", line)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Logf("SCRATCH %v", err)
		}
	}
}
