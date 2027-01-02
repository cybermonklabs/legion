//go:build testhooks

package artifacts_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fileTextState is a file's row of file_text as a test reads it: the version it is about, its
// state, and its text in state text.
type fileTextState struct {
	number int
	state  string
	text   *string
}

// readFileTextState reads artifactID's row of file_text, and whether there is one.
func readFileTextState(t *testing.T, database *store.Store, artifactID string) (fileTextState, bool) {
	t.Helper()
	var row fileTextState
	err := database.Pool.QueryRow(context.Background(), `select number, state, text from file_text where artifact_id = $1`, artifactID).
		Scan(&row.number, &row.state, &row.text)
	if errors.Is(err, pgx.ErrNoRows) {
		return fileTextState{}, false
	}
	if err != nil {
		t.Fatalf("read the file_text row of %s: %v", artifactID, err)
	}
	return row, true
}

// requireFileTextState fails t unless artifactID's row of file_text is at version number in
// state, holding text in state text and no text otherwise.
func requireFileTextState(t *testing.T, database *store.Store, what, artifactID string, number int, state, text string) {
	t.Helper()
	row, ok := readFileTextState(t, database, artifactID)
	switch {
	case !ok:
		t.Fatalf("%s has no file_text row, want version %d in state %s", what, number, state)
	case row.number != number || row.state != state:
		t.Fatalf("%s's file_text row is version %d in state %s, want version %d in state %s", what, row.number, row.state, number, state)
	case state == "text" && (row.text == nil || *row.text != text):
		t.Fatalf("%s's file_text row holds %d bytes of text, want the %d bytes of its file text", what, len(core.DerefForTest(row.text)), len(text))
	case state != "text" && row.text != nil:
		t.Fatalf("%s's file_text row in state %s holds %d bytes of text, want none", what, state, len(*row.text))
	}
}

// insertFileVersionAsThePreviousBuild inserts version number of artifactID holding body as the
// release before this one uploads it: the bytes in the file store where memory is one and in the
// row otherwise, and no file text written (queueFileVersion's insert, and nothing after it).
func insertFileVersionAsThePreviousBuild(t *testing.T, database *store.Store, memory *filestest.Memory, artifactID string, number int, body []byte) {
	t.Helper()
	ctx := context.Background()
	sha := files.SHA256(body)
	content := body
	if memory != nil {
		if err := memory.Put(ctx, sha, "text/plain", body); err != nil {
			t.Fatalf("put version %d in the file store: %v", number, err)
		}
		content = nil
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, $3, 'text/plain', $4, $5, '[{"kind":"user","id":"alice"}]')
	`, artifactID, number, content, len(body), sha); err != nil {
		t.Fatalf("insert version %d of %s as the previous build: %v", number, artifactID, err)
	}
}

// TestSearchSkipsFilesThatAreNotText: a file with a phrase and then, after byte 512, a NUL byte,
// and one with a phrase and a Latin-1 byte, are each stored, their downloads answer the bytes
// uploaded, their file text is not_text, and a search finds neither by its phrase. A 2 MiB text
// file's file text is its first 1 MiB: a search finds it by a word of that MiB and not by a word
// only after it. That of a file whose character crosses the 1 MiB point stops before that
// character, and a search finds it by no word after the point. With every upload's bytes in its
// row, and beside a file store.
func TestSearchSkipsFilesThatAreNotText(t *testing.T) {
	t.Parallel()
	firstMiB := strings.Repeat("a first MiB phrase ", filetext.TextLimit/19+1)[:filetext.TextLimit]
	uploads := []struct {
		name, declared string
		content        []byte
		state, text    string
		found, missed  []string
	}{
		{"nul.log", "text/plain", []byte("a nulzebra phrase before the NUL byte " + strings.Repeat("x", 600) + "\x00 and after it"), "not_text", "", nil, []string{"nulzebra"}},
		{"latin1.txt", "text/plain", []byte("caf\xe9 au lait, a latinquoll phrase in Latin-1\n"), "not_text", "", nil, []string{"latinquoll"}},
		{"large.txt", "text/plain", []byte(firstMiB + strings.Repeat("an afterwombat phrase only after the first MiB ", filetext.TextLimit/46)), "text", firstMiB, []string{"first"}, []string{"afterwombat"}},
		{"crossing.txt", "application/octet-stream", []byte(firstMiB[:filetext.TextLimit-1] + "é crossmarten past the point"), "text", firstMiB[:filetext.TextLimit-1], []string{"first"}, []string{"crossmarten"}},
	}
	forEachFileStore(t, func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, _ *filestest.Memory) {
		for _, file := range uploads {
			t.Run(file.name, func(t *testing.T) {
				artifactID, number := testserver.UploadFileVersion(t, handler, issueKey, file.name, file.declared, file.content)
				downloaded := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/versions/1", nil, "alice")
				if downloaded.Code != http.StatusOK || !bytes.Equal(downloaded.Body.Bytes(), file.content) {
					t.Fatalf("download: status=%d with %d bytes, want 200 with the %d bytes uploaded", downloaded.Code, downloaded.Body.Len(), len(file.content))
				}
				requireFileTextState(t, database, file.name, artifactID, number, file.state, file.text)
				for _, word := range file.found {
					if _, ok := searchFileHit(t, handler, word, artifactID); !ok {
						t.Errorf("a search for %s does not find %s", word, file.name)
					}
				}
				for _, word := range file.missed {
					if _, ok := searchFileHit(t, handler, word, artifactID); ok {
						t.Errorf("a search for %s finds %s, whose file text does not hold it", word, file.name)
					}
				}
			})
		}
	})
}

// gatedFileStore is a file store whose Get first says it was reached and then waits for release:
// an extractor held between the claim of a version and its write.
type gatedFileStore struct {
	*filestest.Memory
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (g *gatedFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	g.once.Do(func() { close(g.reached) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Memory.Get(ctx, sha)
}

// TestSearchReadsTheLatestFileVersionOnly: version 1 of data.txt holds one word and version 2
// another, and the file text and a search follow each; version 3 is binary, its file text is
// not_text, and a search finds data.txt by neither word. An extractor that claimed a version 2 the
// previous build inserted, and read its bytes, before an upload of a binary version 3, then writes
// its result: the file text is still version 3's not_text, and a search finds the file by no word
// of version 2.
func TestSearchReadsTheLatestFileVersionOnly(t *testing.T) {
	t.Parallel()
	gated := &gatedFileStore{Memory: filestest.NewMemory(), reached: make(chan struct{}), release: make(chan struct{})}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: gated})
	issue := testserver.FileIssue(t, handler)
	binary := []byte("\x00\x01\x02 a binary version")
	searchFinds := func(word, artifactID string, want bool) {
		t.Helper()
		if _, found := searchFileHit(t, handler, word, artifactID); found != want {
			t.Errorf("a search for %s finds the file: %v, want %v", word, found, want)
		}
	}

	data, _ := testserver.UploadFileVersion(t, handler, issue, "data.txt", "text/plain", []byte("alphaquince of version one\n"))
	requireFileTextState(t, database, "data.txt at version 1", data, 1, "text", "alphaquince of version one\n")
	searchFinds("alphaquince", data, true)
	testserver.UploadFileVersion(t, handler, issue, "data.txt", "text/plain", []byte("betaquince of version two\n"))
	requireFileTextState(t, database, "data.txt at version 2", data, 2, "text", "betaquince of version two\n")
	searchFinds("betaquince", data, true)
	searchFinds("alphaquince", data, false)
	testserver.UploadFileVersion(t, handler, issue, "data.txt", "application/octet-stream", binary)
	requireFileTextState(t, database, "data.txt at its binary version 3", data, 3, "not_text", "")
	searchFinds("alphaquince", data, false)
	searchFinds("betaquince", data, false)
	raced, _ := testserver.UploadFileVersion(t, handler, issue, "raced.txt", "text/plain", []byte("phrase A of version one\n"))
	insertFileVersionAsThePreviousBuild(t, database, gated.Memory, raced, 2, []byte("previousquince the previous build stored\n"))
	requireFileTextState(t, database, "raced.txt at the previous build's version 2", raced, 2, "pending", "")
	type batch struct {
		claimed int
		err     error
	}
	done := make(chan batch, 1)
	go func() {
		result, err := database.ExtractFileTexts(testwait.Context(t), documents.FileObjectOpenerForTest(gated), store.FileTextLane{})
		done <- batch{result.Claimed, err}
	}()
	testwait.Receive(t, "the extractor's read of version 2 from the file store", gated.reached)
	testserver.UploadFileVersion(t, handler, issue, "raced.txt", "application/octet-stream", binary)
	requireFileTextState(t, database, "raced.txt at its binary version 3", raced, 3, "not_text", "")
	close(gated.release)
	if result := testwait.Receive(t, "the extractor's batch", done); result.err != nil || result.claimed != 1 {
		t.Fatalf("the extractor's batch = (%d, %v), want it to have claimed version 2", result.claimed, result.err)
	}
	requireFileTextState(t, database, "raced.txt after the extractor's late write of version 2", raced, 3, "not_text", "")
	searchFinds("previousquince", raced, false)
}

var unreadableFileText = strings.Repeat("1a@", 50_000)

func withStatementsEndedSoon(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = "3000"
	})
}

// A file is replaced by unreadableFileText. By its build, PostgreSQL's parser either passes its stack on
// the first 64 KiB of that text at once or reads on past the statement_timeout, which is 3 s here. So the
// worker cannot write the file's item, the search finds the file by neither version, and the file stays
// queued. A third version that the parser reads is found once the worker's wait before the retry of the
// file is over.
//
// Negative control: a worker that moves the queue row alone leaves the first version's item, and the
// search finds the file by a word that it no longer holds.
func TestSearchDropsTheOldVersionOfAFileItCannotRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory(), SearchItemsWorkerRuns: true})
	issue := testserver.FileIssue(t, handler)
	fake := clocktest.New(fileTextClockStart)
	worker := search.SearchItemsWorkerForTest(withStatementsEndedSoon(t, database), nil, fake)
	for _, version := range []struct {
		text    string
		written bool
		found   map[string]bool
	}{
		{"the oldquokka of version one\n", true, map[string]bool{"oldquokka": true, "newquokka": false}},
		{"the unreadquokka of version two " + unreadableFileText, false, map[string]bool{"oldquokka": false, "unreadquokka": false}},
		{"the newquokka of version three\n", true, map[string]bool{"oldquokka": false, "newquokka": true}},
	} {
		file, number := testserver.UploadFileVersion(t, handler, issue, "data.txt", "text/plain", []byte(version.text))
		requireFileTextState(t, database, fmt.Sprintf("data.txt at version %d", number), file, number, "text", version.text)
		next := worker.Pass(ctx)
		if next.IsZero() != version.written {
			t.Errorf("after its pass over version %d the worker asks to run again at %v, want a rest: %v", number, next, version.written)
		}
		if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); (queued == 0) != version.written {
			t.Errorf("after the pass over version %d the queue holds %d rows, want it empty: %v", number, queued, version.written)
		}
		for word, want := range version.found {
			if _, found := searchFileHit(t, handler, word, file); found != want {
				t.Errorf("at version %d a search for %s finds the file: %v, want %v", number, word, found, want)
			}
		}
		if !next.IsZero() {
			fake.Set(next)
		}
	}
}

// TestAFileWhoseItemAMoveHoldsDelaysNoOtherRow: a file is replaced by unreadableFileText, and another
// file and a comment are queued behind it. An open transaction holds the first
// file's search item, as the write that moves a document to another project does until it commits. The
// worker's pass cannot write the new item and passes over the old one: its queue rows go to the end,
// and the other file and the comment are written in the same pass. Until the retry the search finds
// the file by its old text. The transaction ends, and the retry, which the parser ends again, takes the
// old item out. A third version that the parser reads is found.
//
// Negative control: a worker that waits for the held item fails its pass, and the other file is not
// written.
func TestAFileWhoseItemAMoveHoldsDelaysNoOtherRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory(), SearchItemsWorkerRuns: true})
	issue := testserver.FileIssue(t, handler)
	fake := clocktest.New(fileTextClockStart)
	worker := search.SearchItemsWorkerForTest(withStatementsEndedSoon(t, database), nil, fake)
	upload := func(name, text string) string {
		t.Helper()
		file, number := testserver.UploadFileVersion(t, handler, issue, name, "text/plain", []byte(text))
		requireFileTextState(t, database, fmt.Sprintf("%s at version %d", name, number), file, number, "text", text)
		return file
	}
	requireFound := func(when, word, file string, want bool) {
		t.Helper()
		if _, found := searchFileHit(t, handler, word, file); found != want {
			t.Errorf("%s a search for %s finds its file: %v, want %v", when, word, found, want)
		}
	}
	held := upload("held.txt", "the oldquokka of version one\n")
	if next := worker.Pass(ctx); !next.IsZero() {
		t.Fatalf("after its pass over the first version the worker asks to run again at %v, want a rest", next)
	}

	upload("held.txt", "the unreadquokka of version two "+unreadableFileText)
	other := upload("other.txt", "the numbat of another file\n")
	execFileText(t, database, "write a comment behind the files", `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'About the wombat.')`, issue)
	last := apitest.CountRows(t, database, `select max(id) from search_items_queue`)
	move, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move of held.txt: %v", err)
	}
	defer move.Rollback(ctx)
	if _, err := move.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatalf("let the move of held.txt stay open: %v", err)
	}
	if moved, err := move.Exec(ctx, `update search_items set subject_project = subject_project where kind = 'document' and id = $1`, held); err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("hold the search item of held.txt: %d rows, %v, want 1", moved.RowsAffected(), err)
	}

	retry := worker.Pass(ctx)
	requireNextIn(t, "after its pass beside the held item the worker", fake, retry, time.Second, time.Second)
	if kept := apitest.CountRows(t, database, `select count(*) from search_items_queue where id <= $1`, last); kept != 0 {
		t.Errorf("after the pass %d rows stand where they stood in the queue, want none", kept)
	}
	if waiting := apitest.CountRows(t, database, `select count(*) from search_items_queue where kind = 'document' and item_id = $1`, held); waiting == 0 {
		t.Error("after the pass no row of held.txt waits in the queue")
	}
	if beside := apitest.CountRows(t, database, `select count(*) from search_items_queue where item_id <> $1`, held); beside != 0 {
		t.Errorf("after the pass %d rows of other items wait in the queue, want none", beside)
	}
	if comments := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment'`); comments != 1 {
		t.Errorf("after the pass the search table holds %d comments, want the one behind the files", comments)
	}
	requireFound("while the move is open", "numbat", other, true)
	requireFound("while the move is open", "oldquokka", held, true)

	if err := move.Commit(ctx); err != nil {
		t.Fatalf("end the move of held.txt: %v", err)
	}
	fake.Set(retry)
	retry = worker.Pass(ctx)
	requireNextIn(t, "after the retry that the parser ended the worker", fake, retry, 2*time.Second, 2*time.Second)
	requireFound("after the retry", "oldquokka", held, false)

	upload("held.txt", "the newquokka of version three\n")
	fake.Set(retry)
	if next := worker.Pass(ctx); !next.IsZero() {
		t.Errorf("after its pass over the third version the worker asks to run again at %v, want a rest", next)
	}
	requireFound("after the third version", "newquokka", held, true)
}

func oweFileVersion(t *testing.T, handler http.Handler, database *store.Store, issue, name string, body []byte, owedAgo time.Duration) string {
	t.Helper()
	id, _ := testserver.UploadFileVersion(t, handler, issue, name, "text/plain", []byte("version one\n"))
	insertFileVersionAsThePreviousBuild(t, database, nil, id, 2, body)
	execFileText(t, database, "date the owed version", `update file_text set owed_at = clock_timestamp() - make_interval(secs => $2) where artifact_id = $1`, id, owedAgo.Seconds())
	return id
}

func execFileText(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func requireNextIn(t *testing.T, what string, c clock.Clock, next time.Time, atLeast, atMost time.Duration) {
	t.Helper()
	if in := next.Sub(c.Now()); next.IsZero() || in < atLeast || in > atMost {
		t.Fatalf("%s asks to run again in %v (never: %v), want in %v to %v", what, in, next.IsZero(), atLeast, atMost)
	}
}

var fileTextClockStart = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// TestTheBacklogLaneWaitsForItsOwnItemAndPausesByItsText: a pass of the backlog lane reads one owed
// file, the latest owed, though the search items queue holds people's writes, and asks to run again
// at the end of the pause that the first 64 KiB of its text give, a second for each 250,000 bytes, which
// it sets on the turn every process's lane shares: another process's lane reads nothing until then, and
// asks for the same time. While the queue holds the item of the file it wrote, the lane reads nothing
// more and asks to run again at once, which its gap holds to a second; once the item is gone it reads
// the next.
// Files owed their search items alone go before the owed versions, several in one turn, with the same
// wait and the pause of the text that a search reads of them.
func TestTheBacklogLaneWaitsForItsOwnItemAndPausesByItsText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	text := []byte(strings.Repeat("a line of a log stored before\n", 1<<16)[:1<<20])
	fake := clocktest.New(fileTextClockStart)
	lane := documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(database, "", fake), ctx, nil, nil).Pass
	other := documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(database, "", fake), ctx, nil, nil).Pass
	for name, pass := range map[string]func(context.Context) time.Time{"the lane": lane, "another process's lane": other} {
		if next := pass(ctx); !next.IsZero() {
			t.Fatalf("with nothing owed %s asks to run again at %v, want never", name, next)
		}
	}
	first := oweFileVersion(t, handler, database, issue, "first.log", text, 2*time.Hour)
	second := oweFileVersion(t, handler, database, issue, "second.log", text, time.Hour)
	textRows := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select count(*) from file_text where number = 2 and state = 'text'`)
	}
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued == 0 {
		t.Fatal("the search items queue is empty, want the uploads' rows, which the lane must not wait for")
	}
	const pause = filetext.SearchLimit * time.Second / 250_000
	itemWritten := func(id string) {
		t.Helper()
		execFileText(t, database, "write the item, as the worker does", `delete from search_items_queue where kind = 'document' and item_id = $1`, id)
	}
	pauseOver := func() {
		t.Helper()
		execFileText(t, database, "end the pause", `update file_text_backlog_turn set next_at = now()`)
	}

	began, err := database.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := lane(ctx)
	requireFileTextState(t, database, "the latest owed file", second, 2, "text", string(text))
	if wrote := textRows(); wrote != 1 {
		t.Fatalf("one pass wrote %d texts, want 1", wrote)
	}
	requireNextIn(t, "the lane that wrote 1 MiB, of which a search reads 64 KiB", fake, next, -5*time.Second, pause)
	if paused := apitest.CountRows(t, database, `select count(*) from file_text_backlog_turn where next_at >= $1::timestamptz + make_interval(secs => $2)`, began, pause.Seconds()); paused != 1 {
		t.Fatalf("the turn of the lane that wrote 1 MiB ends within %v of its start, want the pause of 64 KiB", pause)
	}
	execFileText(t, database, "a longer pause", `update file_text_backlog_turn set next_at = now() + interval '1 minute'`)
	next = other(ctx)
	if wrote := textRows(); wrote != 1 {
		t.Fatalf("during the pause another process's lane wrote a text: %d are written", wrote)
	}
	requireNextIn(t, "another process's lane during the pause", fake, next, 50*time.Second, time.Minute)

	pauseOver()
	next = lane(ctx)
	if wrote := textRows(); wrote != 1 {
		t.Fatalf("with its own item in the queue the lane wrote another text: %d are written", wrote)
	}
	requireNextIn(t, "the lane whose own item is queued", fake, next, -time.Second, 0)

	itemWritten(second)
	lane(ctx)
	requireFileTextState(t, database, "the next file once the item was written", first, 2, "text", string(text))

	itemWritten(first)
	pauseOver()
	execFileText(t, database, "owe two files their items", `insert into file_text_search_owed (artifact_id) values ($1), ($2)`, first, second)
	third := oweFileVersion(t, handler, database, issue, "third.log", text, 30*time.Minute)
	next = lane(ctx)
	for _, id := range []string{first, second} {
		if waiting, err := database.DocumentItemsQueued(ctx, []string{id}); err != nil || !waiting {
			t.Fatalf("the item of the owed file %s is queued: %v (%v), want it queued", id, waiting, err)
		}
	}
	requireFileTextState(t, database, "the owed version beside a file owed its item", third, 2, "pending", "")
	requireNextIn(t, "the lane that queued the items of two files, each cut to 64 KiB", fake, next, -5*time.Second, 2*pause)
}

// TestTheBacklogLaneStandsStillWhileTheDatabaseIsBusy: the backlog lane takes no turn until its pause
// returns, and the fresh lane reads a new version meanwhile. A pause that fails ends the pass, and the
// lane asks to run again.
//
// Negative control: a lane that does not call its pause reads the older file at once.
func TestTheBacklogLaneStandsStillWhileTheDatabaseIsBusy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	stored := oweFileVersion(t, handler, database, issue, "stored.log", []byte("the wombat\n"), time.Hour)
	fake := clocktest.New(fileTextClockStart)
	busy, calm := make(chan struct{}), make(chan error)
	extractor := documents.NewPausedFileTextExtractorForTest(database, func(ctx context.Context) error {
		busy <- struct{}{}
		return <-calm
	}, fake)
	lane := documents.FileTextExtractorBacklogForTest(extractor, ctx, nil, nil).Pass
	passed := make(chan time.Time, 1)
	pass := func() {
		t.Helper()
		go func() { passed <- lane(ctx) }()
		select {
		case <-busy:
		case next := <-passed:
			t.Fatalf("the lane ended its pass, to run again at %v, without a call of its pause", next)
		}
	}

	pass()
	requireFileTextState(t, database, "the stored file while the database is busy", stored, 2, "pending", "")
	fresh := oweFileVersion(t, handler, database, issue, "fresh.log", []byte("the quokka\n"), 0)
	documents.FileTextExtractorFreshForTest(extractor, nil).Pass(ctx)
	requireFileTextState(t, database, "a new version while the database is busy", fresh, 2, "text", "the quokka\n")
	calm <- errors.New("the load cannot be read")
	requireNextIn(t, "the lane whose pause failed", fake, <-passed, searchkit.SearchItemsWorkerRetry, searchkit.SearchItemsWorkerRetry)
	requireFileTextState(t, database, "the stored file after the failed pause", stored, 2, "pending", "")

	pass()
	calm <- nil
	<-passed
	requireFileTextState(t, database, "the stored file once the database is calm", stored, 2, "text", "the wombat\n")
}

// TestTheBacklogLaneTakesNoFileOnceARollBeganInItsPause: a process of another build registers while the
// backlog lane waits for the database to be calm. Once the pause returns, the lane takes no turn and reads
// no file, and its next pass waits for the end of the roll. The pause signals the change twice, since the
// second signal is taken only after the lane has noted the first.
//
// Negative control: a lane that looks for other builds only before its pause reads the file.
func TestTheBacklogLaneTakesNoFileOnceARollBeganInItsPause(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	stored := oweFileVersion(t, handler, database, issue, "stored.log", []byte("the wombat\n"), time.Hour)
	fake := clocktest.New(fileTextClockStart)
	membership := make(chan struct{})
	extractor := documents.NewPausedFileTextExtractorForTest(database, func(context.Context) error {
		execFileText(t, database, "register a process of the release before", `
			insert into server_processes (instance, commit, heartbeat_at, owner_lock_protocol, schema_version)
			values (gen_random_uuid(), 'the-release-before', now() + interval '1 hour', $1, 25)`, store.OwnerLockProtocol)
		for range 2 {
			membership <- struct{}{}
		}
		return nil
	}, fake)
	lane := documents.FileTextExtractorBacklogForTest(extractor, ctx, nil, membership).Pass

	requireNextIn(t, "the lane whose pause a roll began in", fake, lane(ctx), 0, 0)
	requireFileTextState(t, database, "the stored file after that pause", stored, 2, "pending", "")
	if n := apitest.CountRows(t, database, `select count(*) from file_text_backlog_turn where next_at > now()`); n != 0 {
		t.Error("after that pause the lane took the backlog's turn")
	}
	requireNextIn(t, "the lane during the roll", fake, lane(ctx), documents.FileTextRollRetryForTest, documents.FileTextRollRetryForTest)
}

// TestTheBacklogLaneGoesOnPastAnItemThatStaysQueued: the search items worker cannot write the item of
// the lane's last file, so its row stays in the queue. The lane waits for it for
// fileTextBacklogItemWait and then reads the next file, so it does not stop at such a file.
//
// Negative control: a lane that waits until the item is written never reads the second file.
func TestTheBacklogLaneGoesOnPastAnItemThatStaysQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	next := oweFileVersion(t, handler, database, issue, "next.log", []byte("the quokka\n"), 2*time.Hour)
	stuck := oweFileVersion(t, handler, database, issue, "stuck.log", []byte("the wombat\n"), time.Hour)
	fake := clocktest.New(fileTextClockStart)
	lane := documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(database, "", fake), ctx, nil, nil).Pass
	pass := func() {
		t.Helper()
		execFileText(t, database, "end the pause", `update file_text_backlog_turn set next_at = now()`)
		lane(ctx)
	}

	pass()
	requireFileTextState(t, database, "the latest owed file", stuck, 2, "text", "the wombat\n")
	fake.Advance(documents.FileTextBacklogItemWaitForTest - time.Second)
	pass()
	requireFileTextState(t, database, "the next file while the lane waits for its last item", next, 2, "pending", "")
	fake.Advance(time.Second)
	pass()
	if waiting, err := database.DocumentItemsQueued(ctx, []string{stuck}); err != nil || !waiting {
		t.Fatalf("the last file's item is queued: %v (%v), want it still queued", waiting, err)
	}
	requireFileTextState(t, database, "the next file after the wait", next, 2, "text", "the quokka\n")
}

// TestTheBacklogLaneNeitherWaitsNorPausesAfterABinaryFile: one pass of the backlog lane reads two
// binary files, the latest owed, writes each not_text with its empty search item queued, and goes
// on at once to the text file owed before them.
func TestTheBacklogLaneNeitherWaitsNorPausesAfterABinaryFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	text := oweFileVersion(t, handler, database, issue, "notes.log", []byte("a line of a log stored before\n"), 3*time.Hour)
	older := oweFileVersion(t, handler, database, issue, "archive.gz", []byte("\x1f\x8b\x08\x00 a gzip stream"), 2*time.Hour)
	newer := oweFileVersion(t, handler, database, issue, "blob.bin", []byte("PK\x03\x04\x00\x00 an archive"), time.Hour)
	execFileText(t, database, "empty the queue", `delete from search_items_queue`)

	documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(database, "", clocktest.New(fileTextClockStart)), ctx, nil, nil).Pass(ctx)
	for _, binary := range []string{newer, older} {
		requireFileTextState(t, database, "the binary file", binary, 2, "not_text", "")
		if waiting, err := database.DocumentItemsQueued(ctx, []string{binary}); err != nil || !waiting {
			t.Errorf("the binary file %s's empty item is queued: %v (%v), want it queued", binary, waiting, err)
		}
	}
	requireFileTextState(t, database, "the text file", text, 2, "text", "a line of a log stored before\n")
}

// TestTheFreshLaneAsksToRunWhenAClaimEnds: a version another process claimed 20 s ago is not read,
// and the pass asks to run again at the end of that claim, 40 s on; a version whose bytes cannot be
// read is asked for again after its backoff, a minute after its first failure and two after its
// second.
func TestTheFreshLaneAsksToRunWhenAClaimEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	fake := clocktest.New(fileTextClockStart)
	lane := documents.FileTextExtractorFreshForTest(documents.NewFileTextExtractorForTest(database, "", fake), nil).Pass
	if next := lane(ctx); !next.IsZero() {
		t.Fatalf("with nothing owed the fresh lane asks to run again at %v, want never", next)
	}
	claimed := oweFileVersion(t, handler, database, issue, "claimed.log", []byte("claimed elsewhere\n"), 0)
	execFileText(t, database, "claim the version", `update file_text set claimed_at = now() - interval '20 seconds' where artifact_id = $1`, claimed)
	requireNextIn(t, "the fresh lane beside another claim", fake, lane(ctx), 30*time.Second, 40*time.Second)
	requireFileTextState(t, database, "the version claimed elsewhere", claimed, 2, "pending", "")
	execFileText(t, database, "end the claim", `update file_text set claimed_at = now() - interval '2 minutes' where artifact_id = $1`, claimed)
	if next := lane(ctx); !next.IsZero() {
		t.Fatalf("once it read the last owed version the fresh lane asks to run again at %v, want never", next)
	}
	requireFileTextState(t, database, "the version whose claim ended", claimed, 2, "text", "claimed elsewhere\n")

	lost := oweFileVersion(t, handler, database, issue, "lost.log", []byte("bytes that go\n"), 0)
	execFileText(t, database, "lose the bytes", `update artifact_versions set content = null, sha256 = null where artifact_id = $1 and number = 2`, lost)
	requireNextIn(t, "the fresh lane after a first failed read", fake, lane(ctx), 50*time.Second, time.Minute)
	execFileText(t, database, "end the backoff", `update file_text set claimed_at = now() - interval '2 minutes' where artifact_id = $1`, lost)
	requireNextIn(t, "the fresh lane after a second failed read", fake, lane(ctx), 110*time.Second, 2*time.Minute)
}

// TestAnIdleFileTextExtractorSendsNoStatement: with no text owed each lane rests after its first
// pass and holds no timer, and an hour on its clock sends nothing. A wake that owes nothing costs a
// lane one statement.
func TestAnIdleFileTextExtractorSendsNoStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, name := range []string{"fresh", "backlog"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			counter := &storetest.StatementCounter{}
			counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
			fake := clocktest.New(fileTextClockStart)
			wake := make(chan struct{}, 1)
			run := apitest.RunWokenLoop(t, func(ctx context.Context) duty.WokenLoop {
				extractor := documents.NewFileTextExtractorForTest(counted, "", fake)
				if name == "fresh" {
					return documents.FileTextExtractorFreshForTest(extractor, wake)
				}
				return documents.FileTextExtractorBacklogForTest(extractor, ctx, wake, nil)
			})
			apitest.RestAfter(t, run, 1, "the lane's wait after its first pass")
			atRest := counter.Count()
			run.Release(t)
			fake.Advance(time.Hour)
			wake <- struct{}{}
			apitest.RestAfter(t, run, 2, "the lane's wait after a wake that owes it nothing")
			if sent := counter.Count() - atRest; sent != 1 {
				t.Errorf("an hour at rest and one wake that owes nothing sent %d statements, want 1", sent)
			}
		})
	}
}

func TestAFileTextLaneThatKeepsFailingWaitsASecondDoubledUpToAMinute(t *testing.T) {
	t.Parallel()
	unreachable := storetest.SecondProcess(t, storetest.Open(t))
	unreachable.Pool.Close()
	fake := clocktest.New(fileTextClockStart)
	lane := documents.FileTextExtractorFreshForTest(documents.NewFileTextExtractorForTest(unreachable, "", fake), nil)
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
	}
	var got []time.Duration
	for range want {
		got = append(got, lane.Pass(t.Context()).Sub(fake.Now()))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a file text lane that keeps failing waits %v, want %v", got, want)
	}
}

// TestASecondVersionBeforeTheFirstIsReadWakesTheExtractor: the insert of each version of the release
// before this one queues a row of search_items_queue, on which an events.LogWaker wakes the extractor
// (events.SearchQueueChannel), a second version of a file whose first still owes its text too, whose
// row stays pending with no text; and a claim queues none.
func TestASecondVersionBeforeTheFirstIsReadWakesTheExtractor(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	id := oweFileVersion(t, handler, database, issue, "twice.log", []byte("version two\n"), 0)
	requireFileTextState(t, database, "the first owed version", id, 2, "pending", "")
	execFileText(t, database, "empty the queue", `delete from search_items_queue`)
	execFileText(t, database, "claim the version", `update file_text set claimed_at = now(), failures = 1 where artifact_id = $1`, id)
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 0 {
		t.Errorf("a claim of an owed version queued %d rows, want none, since each wakes the extractor", queued)
	}
	insertFileVersionAsThePreviousBuild(t, database, nil, id, 3, []byte("version three\n"))
	requireFileTextState(t, database, "the second owed version", id, 3, "pending", "")
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue where kind = 'document' and item_id = $1`, id); queued == 0 {
		t.Error("a second version of a file whose text is still owed queued no row, so nothing wakes the extractor")
	}
}

// TestTheBacklogLaneRepairsSearchAfterEachRoll: while a process of another build serves, the backlog
// lane reads no file and owes no item, takes no turn, and asks to run again in 10 s. Once that
// process is gone it owes each text file the search table lacks its item, and reads the backlog. A
// failed owing is tried again, and so is every later change of the registry's members: an item that
// a process of the release before deletes when it comes back is owed again once it has left.
func TestTheBacklogLaneRepairsSearchAfterEachRoll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	taken, _ := testserver.UploadFileVersion(t, handler, issue, "taken.log", "text/plain", []byte("an upload whose item the release before deletes\n"))
	owed := oweFileVersion(t, handler, database, issue, "backlog.log", []byte("a version owed before the extractor starts\n"), time.Hour)
	execFileText(t, database, "take the queue as the release before does", `delete from search_items_queue`)
	joins := func() {
		t.Helper()
		execFileText(t, database, "register a process of the release before", `
			insert into server_processes (instance, commit, heartbeat_at, owner_lock_protocol, schema_version)
			values (gen_random_uuid(), 'the-release-before', now() + interval '1 hour', $1, 25)`, store.OwnerLockProtocol)
	}
	leaves := func() {
		t.Helper()
		execFileText(t, database, "end the release before", `delete from server_processes where commit = 'the-release-before'`)
	}
	queued := func(id string) bool {
		t.Helper()
		waiting, err := database.DocumentItemsQueued(ctx, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	fake := clocktest.New(fileTextClockStart)
	extractor := documents.NewFileTextExtractorForTest(database, "this-release", fake)
	membership := make(chan struct{}, 1)
	run := apitest.RunWokenLoop(t, func(ctx context.Context) duty.WokenLoop {
		return documents.FileTextExtractorBacklogForTest(extractor, ctx, nil, membership)
	})
	joins()
	run.Next(t, "the lane's wait before its first pass")
	held := run.Next(t, "the lane's wait during the roll")
	if !held.OK || held.At.Sub(fake.Now()) != documents.FileTextRollRetryForTest {
		t.Fatalf("during the roll the lane waits %+v, want a timer in %v", held, documents.FileTextRollRetryForTest)
	}
	requireFileTextState(t, database, "the backlog during the roll", owed, 2, "pending", "")
	if n := apitest.CountRows(t, database, `select count(*) from file_text_search_owed`); n != 0 || queued(taken) {
		t.Fatalf("during the roll the lane owed %d items and queued the taken one: %v, want neither", n, queued(taken))
	}
	if n := apitest.CountRows(t, database, `select count(*) from file_text_backlog_turn where next_at > now()`); n != 0 {
		t.Fatal("during the roll the lane took the backlog's turn")
	}

	leaves()
	execFileText(t, database, "break the owing", `alter table file_text_search_owed rename to file_text_search_owed_gone`)
	run.Release(t)
	fake.Advance(documents.FileTextRollRetryForTest)
	failed := run.Next(t, "the lane's wait after a failed owing")
	if !failed.OK || failed.At.Sub(fake.Now()) != searchkit.SearchItemsWorkerRetry {
		t.Fatalf("after a failed owing the lane waits %+v, want a retry in %v", failed, searchkit.SearchItemsWorkerRetry)
	}
	execFileText(t, database, "mend the owing", `alter table file_text_search_owed_gone rename to file_text_search_owed`)
	run.Release(t)
	fake.Advance(searchkit.SearchItemsWorkerRetry)
	run.Next(t, "the lane's wait after the owing was tried again")
	if !queued(taken) {
		t.Fatal("once the roll ended and the owing was tried again, the taken upload's item is not queued")
	}

	execFileText(t, database, "take the queue as the release before does", `delete from search_items_queue`)
	joins()
	leaves()
	execFileText(t, database, "end the pause", `update file_text_backlog_turn set next_at = now()`)
	membership <- struct{}{}
	run.Release(t)
	for !queued(taken) {
		run.Next(t, "the lane's wait after the release before came back and left")
		execFileText(t, database, "end the pause", `update file_text_backlog_turn set next_at = now()`)
		run.Release(t)
		fake.Advance(time.Minute)
	}
}

// TestSearchFindsAFileOnceAllFilesAreSearched: at off a search finds no uploaded file, and the
// backlog lane rests with a file left in file_text_search_owed. A process of the value all then
// queues the file's item. A process of the value off that takes the queue row before it stops leaves
// the file out again, and the change of the live processes that its stop makes brings the file back.
func TestSearchFindsAFileOnceAllFilesAreSearched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	database.FileSearch = store.FileSearchOff
	off, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := testserver.FileIssue(t, off)
	id, _ := testserver.UploadFileVersion(t, off, issue, "audit.log", "text/plain", []byte("the quokkaline ledger balances\n"))
	found := func(handler http.Handler) bool {
		t.Helper()
		_, ok := searchFileHit(t, handler, "quokkaline", id)
		return ok
	}
	if found(off) {
		t.Fatal("at off a search finds the uploaded file")
	}
	requireFileTextState(t, database, "the upload at off", id, 1, "text", "the quokkaline ledger balances\n")
	execFileText(t, database, "leave the file owed its item", `insert into file_text_search_owed (artifact_id) values ($1)`, id)
	resting := apitest.RunWokenLoop(t, func(ctx context.Context) duty.WokenLoop {
		return documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(database, "", clocktest.New(fileTextClockStart)), ctx, nil, nil)
	})
	apitest.RestAfter(t, resting, 1, "the lane's wait at off with a file owed its item")

	later := storetest.SecondProcess(t, database)
	later.FileSearch = store.FileSearchAll
	all, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: later})
	fake := clocktest.New(fileTextClockStart)
	membership := make(chan struct{}, 1)
	run := apitest.RunWokenLoop(t, func(ctx context.Context) duty.WokenLoop {
		return documents.FileTextExtractorBacklogForTest(documents.NewFileTextExtractorForTest(later, "", fake), ctx, nil, membership)
	})
	awaitQueued := func(when string) {
		t.Helper()
		for {
			run.Next(t, when)
			if queued, err := later.DocumentItemsQueued(ctx, []string{id}); err != nil {
				t.Fatal(err)
			} else if queued {
				return
			}
			execFileText(t, database, "end the pause", `update file_text_backlog_turn set next_at = now()`)
			run.Release(t)
			fake.Advance(time.Minute)
		}
	}
	awaitQueued("the lane's wait after it queued the file at all")
	if found(off) {
		t.Fatal("a process at off that took the file's queue row wrote its item")
	}
	if found(all) {
		t.Fatal("a search finds the file though a process at off took its queue row")
	}
	membership <- struct{}{}
	awaitQueued("the lane's wait after the process at off left")
	if !found(all) {
		t.Fatal("at all a search does not find the file that was uploaded at off")
	}
}

// TestTheFileTextExtractorWritesTheTextOfAVersionThePreviousBuildInserted: the worker the server
// runs (RunFileTextExtractor) writes the text of a version the release before this one inserted,
// which writes none, from its row and from the file store, with no search or other read asking for
// it, and a search then finds the file by a phrase of that version. The search items worker runs
// beside it, as the boot runs both: the version may be owed before the extractor's lanes start, and
// the backlog lane claims its next row only once that worker has written the item of the file it
// last wrote.
func TestTheFileTextExtractorWritesTheTextOfAVersionThePreviousBuildInserted(t *testing.T) {
	t.Parallel()
	for _, withStore := range []bool{false, true} {
		t.Run(map[bool]string{false: "bytes in the row", true: "bytes in the file store"}[withStore], func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			var memory *filestest.Memory
			if withStore {
				memory = filestest.NewMemory()
				options.Files = memory
			}
			handler, database, deps := testserver.NewTestServer(t, options)
			issue := testserver.FileIssue(t, handler)
			file, _ := testserver.UploadFileVersion(t, handler, issue, "audit.sql", "application/x-sql", []byte("-- version one\n"))
			testserver.StartSearchItemsWorker(t, database)
			testserver.StartFileTextExtractor(t, database, deps.Files)
			const phrase = "-- whose project label differs from its owner\n"
			insertFileVersionAsThePreviousBuild(t, database, memory, file, 2, []byte(phrase))
			testwait.Until(t, "the extractor's write of version 2's text", func() (fileTextState, bool) {
				row, _ := readFileTextState(t, database, file)
				return row, row.number == 2 && row.state == "text"
			})
			requireFileTextState(t, database, "the version the previous build inserted", file, 2, "text", phrase)
			if _, ok := searchFileHit(t, handler, `"whose project label differs from its owner"`, file); !ok {
				t.Error("a search for a phrase of the version the previous build inserted does not find the file")
			}
		})
	}
}

// TestAFileAnAgentsConversationOwnsHasNoFileText: search reads the files of issues and projects
// alone (INFRA-9261's decision d-scope), so a text file uploaded to an agent's conversation is
// stored and served as before and has no file_text row, while the same bytes uploaded to an issue
// have their text.
func TestAFileAnAgentsConversationOwnsHasNoFileText(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	content := []byte("a note a person put in front of an agent\n")
	response := apitest.MultipartRequest(t, handler, "/api/v2/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "note.txt"}, "note.txt", "text/plain", content, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload to the conversation: status=%d body=%s", response.Code, response.Body.String())
	}
	conversation := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact
	served := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+conversation.ID+"/versions/1", nil, "alice")
	if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), content) {
		t.Fatalf("download from the conversation: status=%d with %d bytes, want 200 with the %d bytes uploaded", served.Code, served.Body.Len(), len(content))
	}
	if row, ok := readFileTextState(t, database, conversation.ID); ok {
		t.Fatalf("the conversation's file has the file_text row %+v, want none", row)
	}
	onIssue, number := testserver.UploadFileVersion(t, handler, issue, "note.txt", "text/plain", content)
	requireFileTextState(t, database, "the issue's file", onIssue, number, "text", string(content))
}

// TestAFileThatBecomesADocumentHasNoFileText: an issue's verification.md that a release before
// the document roles stored as a text file has file text; the upload that makes it the issue's
// Verification document deletes that row in the same write, so search reads the document's
// Markdown alone and never the old file's text beside it (file_text holds the files alone).
func TestAFileThatBecomesADocumentHasNoFileText(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	file := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue, "verification.md", "file", "text/plain", []byte("an old text file\n"))
	if _, ok := readFileTextState(t, database, file); !ok {
		t.Fatal("the seeded text file has no file_text row, so the test reads nothing")
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", map[string]any{
		"name": "verification.md", "content": "# Verification\n\nThe document the file becomes.\n",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload the Verification document onto the file: status=%d body=%s", response.Code, response.Body.String())
	}
	if row, ok := readFileTextState(t, database, file); ok {
		t.Fatalf("the file that became the Verification document keeps the file_text row %+v, want none", row)
	}
}
