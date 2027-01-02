//go:build testhooks

package artifacts_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var longFile = []byte(strings.Repeat("a line of a long log\n", 2*filetext.FirstPart/21))

func hasPieces(t *testing.T, database *store.Store, id string, number int) bool {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from file_text_pieces where artifact_id = $1 and number = $2`, id, number) > 0
}

func storeBeforeThePieces(t *testing.T, database *store.Store, id string) {
	t.Helper()
	execFileText(t, database, "a file from before the pieces", `delete from file_text_pieces_owed where artifact_id = $1`, id)
}

// TestANewLongFileGetsItsPiecesWhateverTheFillDoes: the worker's loop writes the pieces of each text that comes, of an
// upload through the API and of a version that the file text extractor reads, which appends no event, while the database's
// load holds the fill of the files stored before, outside its turn. Once the load allows it, the fill writes those too. All
// of it holds with file search off, where the results take in no stored file that the fill would wait for.
func TestANewLongFileGetsItsPiecesWhateverTheFillDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	database.FileSearch = store.FileSearchOff
	issue := testserver.FileIssue(t, handler)
	stored, _ := testserver.UploadFileVersion(t, handler, issue, "stored.log", "text/plain", longFile)
	storeBeforeThePieces(t, database, stored)
	extracted, _ := testserver.UploadFileVersion(t, handler, issue, "extracted.log", "text/plain", []byte("a short first version\n"))
	asks, allowed := make(chan struct{}), make(chan struct{})
	pause := func(ctx context.Context) error {
		for {
			select {
			case asks <- struct{}{}:
			case <-allowed:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	testserver.StartFilePieces(t, database, pause)
	testwait.Receive(t, "the fill to ask whether the load allows a file", asks)
	testserver.StartFileTextExtractor(t, database, nil)

	uploaded, _ := testserver.UploadFileVersion(t, handler, issue, "uploaded.log", "text/plain", longFile)
	testwait.Eventually(t, "the pieces of an upload", func() bool { return hasPieces(t, database, uploaded, 1) })
	insertFileVersionAsThePreviousBuild(t, database, nil, extracted, 2, longFile)
	testwait.Eventually(t, "the pieces of a text that the extractor wrote", func() bool { return hasPieces(t, database, extracted, 2) })
	if hasPieces(t, database, stored, 1) {
		t.Error("the fill wrote a file while the load held it")
	}
	if free := apitest.CountRows(t, database, `select count(*) from file_text_pieces_fill where next_at <= now()`); free != 1 {
		t.Error("the fill holds its turn while the load holds it, want the turn free for another process")
	}
	close(allowed)
	testwait.Eventually(t, "the pieces of the stored file", func() bool { return hasPieces(t, database, stored, 1) })
}

// TestTheFreshPiecesLaneRestsUntilAFileOwesItsPieces: with nothing owed the lane asks for no further pass, beside another
// process's claim it asks for one at that claim's end, and while the database fails it waits a second, doubled each time.
func TestTheFreshPiecesLaneRestsUntilAFileOwesItsPieces(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	fake := clocktest.New(fileTextClockStart)
	fresh, _ := documents.FilePiecesLanesForTest(database, fake)
	if next := fresh.Pass(t.Context()); !next.IsZero() {
		t.Errorf("with nothing owed the lane asks to run again at %v, want never", next)
	}
	id, _ := testserver.UploadFileVersion(t, handler, issue, "claimed.log", "text/plain", longFile)
	execFileText(t, database, "another process's claim", `update file_text_pieces_owed set claimed_at = now() - interval '20 seconds'`)
	requireNextIn(t, "the lane beside another claim", fake, fresh.Pass(t.Context()), 30*time.Second, 40*time.Second)
	if hasPieces(t, database, id, 1) {
		t.Error("the lane wrote a file that another process had claimed")
	}
	execFileText(t, database, "the end of the claim", `update file_text_pieces_owed set claimed_at = now() - interval '2 minutes'`)
	if next := fresh.Pass(t.Context()); !next.IsZero() || !hasPieces(t, database, id, 1) {
		t.Errorf("after the claim's end the lane asks to run again at %v, want the file written and no further pass", next)
	}

	unreachable := storetest.SecondProcess(t, database)
	unreachable.Pool.Close()
	failing, _ := documents.FilePiecesLanesForTest(unreachable, fake)
	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		if wait := failing.Pass(t.Context()).Sub(fake.Now()); wait != want {
			t.Errorf("a lane that keeps failing waits %v, want %v", wait, want)
		}
	}
}

// TestTheFreshPiecesLaneRestsThreeTimesAsLongAsAFileTook: of two files that wait, the lane writes the newest at once and
// the other only when its rest has passed, also when a further file wakes it before. Each reading of the clock takes a
// second here, so each file takes one.
func TestTheFreshPiecesLaneRestsThreeTimesAsLongAsAFileTook(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	upload := func(name string) string {
		t.Helper()
		id, _ := testserver.UploadFileVersion(t, handler, issue, name, "text/plain", longFile)
		return id
	}
	fake := clocktest.New(fileTextClockStart)
	fresh, _ := documents.FilePiecesLanesForTest(database, clocktest.WithNow(fake, func() time.Time {
		fake.Advance(time.Second)
		return fake.Now()
	}))
	older, newer := upload("older.log"), upload("newer.log")
	next := fresh.Pass(t.Context())
	if !hasPieces(t, database, newer, 1) || hasPieces(t, database, older, 1) {
		t.Fatal("the lane did not write the newest file, and that one alone, before its first rest")
	}
	requireNextIn(t, "the lane, a second after its file,", fake, next, 2*time.Second, 2*time.Second)
	newest := upload("newest.log")
	if again := fresh.Pass(t.Context()); !again.Equal(next) || hasPieces(t, database, newest, 1) {
		t.Errorf("a file that comes in the rest makes the lane run again at %v, want it to wait until %v", again, next)
	}
	fake.Set(next)
	fresh.Pass(t.Context())
	if !hasPieces(t, database, newest, 1) || hasPieces(t, database, older, 1) {
		t.Error("the lane did not write the newest file, and that one alone, once its rest had passed")
	}
	fake.Advance(time.Minute)
	if next := fresh.Pass(t.Context()); !next.IsZero() || !hasPieces(t, database, older, 1) {
		t.Errorf("with its last file written the lane asks to run again at %v, want never", next)
	}
}

// TestTheFillOfThePiecesSaysHowItGoes: the fill's lane goes on with what the operator sets, without a restart: it looks
// at a pause every 30 s and rests between two files. It logs each change once: that it is paused, that it began, that it
// waits for a read replica and that it is done, and every minute how many files are left.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestTheFillOfThePiecesSaysHowItGoes(t *testing.T) {
	var records logtest.Recorder
	logtest.SetDefault(t, &records)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	for _, name := range []string{"one.log", "two.log", "three.log"} {
		id, _ := testserver.UploadFileVersion(t, handler, issue, name, "text/plain", longFile)
		storeBeforeThePieces(t, database, id)
	}
	fake := clocktest.New(fileTextClockStart)
	_, fill := documents.FilePiecesLanesForTest(database, fake)
	control := func(what, set string) {
		t.Helper()
		execFileText(t, database, what, `update file_text_pieces_fill set `+set)
	}
	pass := func(what string, atLeast, atMost time.Duration) {
		t.Helper()
		for range 2 {
			requireNextIn(t, what, fake, fill.Pass(t.Context()), atLeast, atMost)
		}
	}
	control("a pause, and a pace that rests long after each file", `paused = true, duty = 1, wal_bytes_per_second = 1`)
	pass("a paused fill", 30*time.Second, 30*time.Second)
	control("the end of the pause", `paused = false`)
	pass("the fill after its first file", 10*time.Minute, 1e6*time.Hour)
	fake.Advance(time.Minute)
	pass("the fill a minute later", 10*time.Minute, 1e6*time.Hour)
	control("a replica behind", `waits_for = 'a read replica'`)
	pass("the fill that waits", 10*time.Minute, 1e6*time.Hour)
	control("a pace without a rest", `waits_for = null, next_at = now(), wal_bytes_per_second = 1e15`)
	if next := fill.Pass(t.Context()); !next.IsZero() {
		t.Errorf("once no file is left the fill asks to run again at %v, want never", next)
	}
	var said []string
	for _, record := range records.Records() {
		if line, ours := strings.CutPrefix(record.Message, "dispatch: the fill of the long files' pieces "); ours {
			line, _, _ = strings.Cut(line, ";")
			said = append(said, line)
		}
	}
	if want := []string{"is paused", "began", "is running", "waits", "is done"}; !slices.Equal(said, want) {
		t.Errorf("the fill said %q, want %q", said, want)
	}
	if left := apitest.CountRows(t, database, `select count(*) from file_text f where not exists (select from file_text_pieces p where p.artifact_id = f.artifact_id)`); left != 0 {
		t.Errorf("%d files have no pieces once the fill is done", left)
	}
}
