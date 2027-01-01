package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// fileTextTableVersion creates file_text, and fileTextTriggerVersion adds the trigger on
// artifact_versions that owes each new file version its text and owes the latest version of each
// file stored before it.
const (
	fileTextTableVersion       = 20261224024523
	fileTextTriggerVersion     = 20261224024627
	fileTextSearchQueueVersion = 20261229151922
)

// fileTextRow is a file's row of file_text as a test reads it.
type fileTextRow struct {
	number  int
	state   string
	text    *string
	claimed bool
}

// readFileTextRow reads artifactID's row of file_text, and whether there is one.
func readFileTextRow(t *testing.T, store *Store, artifactID string) (fileTextRow, bool) {
	t.Helper()
	var row fileTextRow
	err := store.Pool.QueryRow(context.Background(), `
		select number, state, text, claimed_at is not null from file_text where artifact_id = $1
	`, artifactID).Scan(&row.number, &row.state, &row.text, &row.claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return fileTextRow{}, false
	}
	if err != nil {
		t.Fatalf("read the file_text row of %s: %v", artifactID, err)
	}
	return row, true
}

// requireFileText fails t unless artifactID's row of file_text is at version number in state,
// holding text where state is "text" and none otherwise.
func requireFileText(t *testing.T, store *Store, what, artifactID string, number int, state, text string) {
	t.Helper()
	row, ok := readFileTextRow(t, store, artifactID)
	if !ok {
		t.Fatalf("%s has no file_text row, want version %d in state %s", what, number, state)
	}
	if row.number != number || row.state != state {
		t.Fatalf("%s's file_text row is version %d in state %s, want version %d in state %s", what, row.number, row.state, number, state)
	}
	switch {
	case state == "text" && (row.text == nil || *row.text != text):
		t.Fatalf("%s's file_text row holds %v, want the text %q", what, row.text, text)
	case state != "text" && row.text != nil:
		t.Fatalf("%s's file_text row in state %s holds the text %q, want none", what, state, *row.text)
	}
}

// seedFileTextIssue stores project FT and its issue FT-1, which the tests' artifacts belong to.
func seedFileTextIssue(t *testing.T, store *Store) {
	t.Helper()
	seedSearchItemsExec(t, store, "the project", `insert into projects (key, name, default_assignee) values ('FT', 'File text', 'alice@d.example')`)
	seedSearchItemsExec(t, store, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FT-1', 'FT', 1, 'Files', '{"kind":"user","id":"alice@d.example"}', '00000001')`)
}

// seedFileTextArtifact stores an artifact of kind named name on FT-1 and answers its id.
func seedFileTextArtifact(t *testing.T, store *Store, kind, name string) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('FT-1', 'FT', $1, $1, $2, '{"kind":"user","id":"alice@d.example"}')
		returning id::text
	`, name, kind).Scan(&id); err != nil {
		t.Fatalf("seed the %s %s: %v", kind, name, err)
	}
	return id
}

// seedFileTextFileWithID stores a file named name on FT-1 under id, so a test sets where the
// file falls in key order.
func seedFileTextFileWithID(t *testing.T, store *Store, id, name string) {
	t.Helper()
	seedSearchItemsExec(t, store, "the file "+name, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'FT-1', 'FT', $2, $2, 'file', '{"kind":"user","id":"alice@d.example"}')`, id, name)
}

// seedSessionFile stores a file named name that the agent session session owns, the third owner
// of an artifact beside an issue and a project (migration 0071), and answers its id.
func seedSessionFile(t *testing.T, store *Store, session, name string) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, $2, $2, 'file', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, session, name).Scan(&id); err != nil {
		t.Fatalf("seed the session file %s: %v", name, err)
	}
	return id
}

// storeFileVersion inserts version number of artifactID holding body as the upload of a build
// before file_text stores it (api's queueFileVersion): the bytes in the row where inRow, as with
// no file store or while a server process has no bucket, and otherwise in objects alone, the row
// naming them by their hash. It writes no file text.
func storeFileVersion(t *testing.T, store *Store, objects *filestest.Memory, artifactID string, number int, body []byte, inRow bool) {
	t.Helper()
	ctx := context.Background()
	sha := files.SHA256(body)
	var content []byte
	if inRow {
		content = body
	} else if err := objects.Put(ctx, sha, "application/octet-stream", body); err != nil {
		t.Fatalf("put version %d of %s in the file store: %v", number, artifactID, err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, $3, 'application/octet-stream', $4, $5, '[{"kind":"user","id":"alice@d.example"}]')
	`, artifactID, number, content, len(body), sha); err != nil {
		t.Fatalf("insert version %d of %s: %v", number, artifactID, err)
	}
}

func extractFileTexts(t *testing.T, store *Store, objects files.Store) int {
	t.Helper()
	result, err := store.ExtractFileTexts(context.Background(), openerOf(objects), FileTextLane{})
	if err != nil {
		t.Fatalf("a batch of the file text extractor: %v", err)
	}
	return result.Claimed
}

// TestEachLaneClaimsItsOwnRowsAndNoRowTwice: the fresh lane (FileTextLane{Since}) claims only the
// rows owed at or after Since, the backlog lane (Backlog) only the rows owed before it, one at a
// time (fileTextBacklogBatch) and the latest owed first, and the zero lane every owed row; a row
// owed at exactly Since is the fresh lane's alone; and a row one lane claimed is claimed by no lane
// for a minute, though two lanes' predicates, a fresh lane of one process and a backlog lane of
// another with a later Since, both take it.
func TestEachLaneClaimsItsOwnRowsAndNoRowTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	file := func(name string, owedAgo time.Duration) string {
		t.Helper()
		id := seedFileTextArtifact(t, store, "file", name)
		storeFileVersion(t, store, nil, id, 1, []byte(name+" in its row\n"), true)
		seedSearchItemsExec(t, store, "when "+name+" became owed", `update file_text set owed_at = now() - $2::interval where artifact_id = $1`, id, owedAgo.String())
		return id
	}
	stored, owed := file("stored-before.txt", time.Hour), file("owed-now.txt", 0)
	older := file("stored-long-before.txt", 2*time.Hour)
	start, err := store.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	since := start.Add(-time.Minute)
	claimed := func(lane FileTextLane) []string {
		t.Helper()
		claims, err := store.claimFileTexts(ctx, lane)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(claims))
		for _, claim := range claims {
			ids = append(ids, claim.artifactID)
		}
		return ids
	}
	if got := claimed(FileTextLane{Since: since, Backlog: true}); !slices.Equal(got, []string{stored}) {
		t.Errorf("the backlog lane claimed %v, want only the latest owed of the files owed before Since, %s", got, stored)
	}
	if got := claimed(FileTextLane{Since: since}); !slices.Equal(got, []string{owed}) {
		t.Errorf("the fresh lane claimed %v, want only the file owed since Since, %s", got, owed)
	}
	if got := claimed(FileTextLane{}); !slices.Equal(got, []string{older}) {
		t.Errorf("the zero lane claimed %v within a minute of the lanes' claims, want only the row neither claimed, %s", got, older)
	}

	both := file("owed-between.txt", 0)
	if got := claimed(FileTextLane{Since: since}); !slices.Equal(got, []string{both}) {
		t.Fatalf("the first process's fresh lane claimed %v, want %s", got, both)
	}
	if got := claimed(FileTextLane{Since: start.Add(time.Hour), Backlog: true}); len(got) != 0 {
		t.Errorf("a later process's backlog lane claimed %v, which the first process's fresh lane claimed within the minute", got)
	}
	if got := claimed(FileTextLane{}); len(got) != 0 {
		t.Errorf("the zero lane claimed %v within the minute of their claims, want none", got)
	}

	exact := file("owed-at-since.txt", 0)
	seedSearchItemsExec(t, store, "the row owed at exactly Since", `update file_text set owed_at = $2 where artifact_id = $1`, exact, since)
	if got := claimed(FileTextLane{Since: since, Backlog: true}); len(got) != 0 {
		t.Errorf("the backlog lane claimed %v, want none: a row owed at Since is the fresh lane's", got)
	}
	if got := claimed(FileTextLane{Since: since}); !slices.Equal(got, []string{exact}) {
		t.Errorf("the fresh lane claimed %v, want the row owed at exactly Since, %s", got, exact)
	}
}

// TestALaneIsDueWhenItsNextRowIs: a lane that owes nothing is due never; one with an unclaimed row
// is due now; one whose rows are all claimed is due when the first claim ends, a minute after it
// was made, or later for a row whose read failed; and the backlog lane is due no sooner than its
// turn, and now for a file owed its search item alone.
func TestALaneIsDueWhenItsNextRowIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	since, err := store.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	require := func(what string, backlog, want bool, atLeast, atMost time.Duration) {
		t.Helper()
		wait, owed, err := store.FileTextDue(ctx, FileTextLane{Since: since, Backlog: backlog})
		if err != nil {
			t.Fatal(err)
		}
		if owed != want || owed && (wait < atLeast || wait > atMost) {
			t.Errorf("%s: due %v in %v, want %v in %v to %v", what, owed, wait, want, atLeast, atMost)
		}
	}
	exec := func(what, statement string, args ...any) {
		t.Helper()
		seedSearchItemsExec(t, store, what, statement, args...)
	}
	require("the fresh lane with nothing owed", false, false, 0, 0)
	require("the backlog lane with nothing owed", true, false, 0, 0)

	files := map[bool]string{}
	for backlog, name := range map[bool]string{false: "fresh.log", true: "old.log"} {
		files[backlog] = seedFileTextArtifact(t, store, "file", name)
		storeFileVersion(t, store, nil, files[backlog], 1, []byte(name+"\n"), true)
	}
	exec("the old file's owing", `update file_text set owed_at = $2 where artifact_id = $1`, files[true], since.Add(-time.Hour))
	for _, backlog := range []bool{false, true} {
		what := map[bool]string{false: "the fresh lane", true: "the backlog lane"}[backlog]
		require(what+" with an unclaimed row", backlog, true, -time.Second, 0)
		exec("a claim", `update file_text set claimed_at = now() - interval '20 seconds' where artifact_id = $1`, files[backlog])
		require(what+" beside a claim of 20 s ago", backlog, true, 30*time.Second, 40*time.Second)
		exec("a failed read", fileTextFailedQuery, files[backlog], 1)
		require(what+" after a failed read", backlog, true, 50*time.Second, time.Minute)
	}
	exec("a file owed its item", `insert into file_text_search_owed (artifact_id) values ($1)`, files[false])
	require("the backlog lane with a file owed its item", true, true, -time.Second, 0)
	exec("a turn held", `update file_text_backlog_turn set next_at = now() + interval '30 seconds'`)
	require("the backlog lane before its turn", true, true, 20*time.Second, 30*time.Second)
	exec("the end of the backlog's work", `delete from file_text_search_owed`)
	exec("the old file's text", WriteFileText, files[true], 1, "not_text", nil)
	require("the backlog lane before its turn with nothing owed", true, false, 0, 0)
}

func TestAFileWhoseReadsFailWaitsAMinuteDoubledUpToADay(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	id := seedFileTextArtifact(t, store, "file", "unreadable.log")
	storeFileVersion(t, store, nil, id, 1, []byte("unreadable\n"), true)
	for _, row := range []struct {
		failedBefore int
		wait         time.Duration
	}{{0, time.Minute}, {1, 2 * time.Minute}, {2, 4 * time.Minute}, {10, 1024 * time.Minute}, {11, 24 * time.Hour}, {40, 24 * time.Hour}} {
		if err := pgx.BeginFunc(t.Context(), store.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local time zone 'UTC'`); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `update file_text set failures = $2 where artifact_id = $1`, id, row.failedBefore); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), fileTextFailedQuery, id, 1); err != nil {
				return err
			}
			var seconds float64
			if err := tx.QueryRow(t.Context(), `select extract(epoch from claimed_at + `+fileTextClaimHold+` - now())::float8 from file_text where artifact_id = $1`, id).Scan(&seconds); err != nil {
				return err
			}
			if seconds != row.wait.Seconds() {
				t.Errorf("after %d failed reads the next one that fails waits %v seconds, want %v", row.failedBefore, seconds, row.wait.Seconds())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheTextFilesTheSearchTableLacksAreOwedTheirItems: OweFileSearchItemsMissing owes the item of
// a text file whose item the search table lost, as the release before's worker deletes it during a
// roll, and of no file whose item is there or that is not text, and owes each file once however
// many times it runs.
func TestTheTextFilesTheSearchTableLacksAreOwedTheirItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	kept := seedFileTextArtifact(t, store, "file", "kept.log")
	storeFileVersion(t, store, nil, kept, 1, []byte("a file whose item stays\n"), true)
	lost := seedFileTextArtifact(t, store, "file", "lost.log")
	storeFileVersion(t, store, nil, lost, 1, []byte("a file whose item the release before deleted\n"), true)
	binary := seedFileTextArtifact(t, store, "file", "dump.bin")
	storeFileVersion(t, store, nil, binary, 1, []byte("PK\x03\x04\x00\x00 an archive"), true)
	extractFileTexts(t, store, nil)
	drainSearchItems(t, store)
	seedSearchItemsExec(t, store, "the release before's delete of an item", `delete from search_items where kind = 'document' and id = $1`, lost)

	for run, want := range []int64{1, 0} {
		owed, err := store.OweFileSearchItemsMissing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if owed != want {
			t.Errorf("run %d owed %d files, want %d", run+1, owed, want)
		}
	}
	rows, err := store.Pool.Query(ctx, `select artifact_id::text from file_text_search_owed`)
	if err != nil {
		t.Fatal(err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(owed, []string{lost}) {
		t.Errorf("file_text_search_owed holds %v, want only the text file whose item is gone, %s", owed, lost)
	}
}

// TestFileSearchSaysWhichTextFilesTheSearchTableHolds: an old file, whose text was stored while no
// file was searched, and one uploaded under the tested value, after a run of the owing and of the
// backlog lane. Off holds neither, uploads the new one, and all both. At each value both files keep
// their file text and the search items queue ends empty, and a later process of the value all brings
// in what is missing.
func TestFileSearchSaysWhichTextFilesTheSearchTableHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		value    FileSearch
		old, new bool
	}{
		{"off", FileSearchOff, false, false},
		{"uploads", FileSearchUploads, false, true},
		{"all", FileSearchAll, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openTestStore(t)
			seedFileTextIssue(t, store)
			upload := func(name string) string {
				t.Helper()
				id := seedFileTextArtifact(t, store, "file", name)
				storeFileVersion(t, store, nil, id, 1, []byte("the wombat of "+name+"\n"), true)
				extractFileTexts(t, store, nil)
				drainSearchItems(t, store)
				return id
			}
			owe := func() {
				t.Helper()
				if _, err := store.OweFileSearchItemsMissing(ctx); err != nil {
					t.Fatal(err)
				}
				for {
					seedSearchItemsExec(t, store, "the end of the pause", `update file_text_backlog_turn set next_at = now()`)
					result, err := store.RunFileTextBacklogTurn(ctx, nil, time.Now().Add(time.Hour))
					if err != nil {
						t.Fatal(err)
					}
					if len(result.Wrote) == 0 {
						break
					}
				}
				drainSearchItems(t, store)
			}
			require := func(when, name, id string, want bool) {
				t.Helper()
				requireFileText(t, store, when+", "+name, id, 1, "text", "the wombat of "+name+"\n")
				if text, _, ok := readSearchItemOf(t, store, id); ok != want {
					t.Errorf("%s, %s has the search item %q (there: %v), want one: %v", when, name, text, ok, want)
				}
			}

			store.FileSearch = FileSearchOff
			before := upload("old.log")
			require("while no file is searched", "old.log", before, false)
			store.FileSearch = row.value
			uploaded := upload("new.log")
			owe()
			require("at "+row.name, "old.log", before, row.old)
			require("at "+row.name, "new.log", uploaded, row.new)
			var queued int
			if err := store.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil || queued != 0 {
				t.Errorf("at %s the search items queue ends with %d rows (%v), want none", row.name, queued, err)
			}

			store.FileSearch = FileSearchAll
			owe()
			require("once every file is searched", "old.log", before, true)
			require("once every file is searched", "new.log", uploaded, true)
		})
	}
}

// TestTheBacklogLaneLeavesFilesOwedTheirItemsUnlessAllAreSearched: at off and at uploads a file left
// in file_text_search_owed makes the backlog lane due never, its turn queues nothing for that file
// and leaves its row, and a file stored before the lane started still gets its file text.
func TestTheBacklogLaneLeavesFilesOwedTheirItemsUnlessAllAreSearched(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]FileSearch{"off": FileSearchOff, "uploads": FileSearchUploads} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openTestStore(t)
			store.FileSearch = value
			seedFileTextIssue(t, store)
			owed := seedFileTextArtifact(t, store, "file", "owed.log")
			storeFileVersion(t, store, nil, owed, 1, []byte("a file owed its item\n"), true)
			extractFileTexts(t, store, nil)
			seedSearchItemsExec(t, store, "the queue's rows", `delete from search_items_queue`)
			seedSearchItemsExec(t, store, "a file owed its item", `insert into file_text_search_owed (artifact_id) values ($1)`, owed)
			lane := FileTextLane{Since: time.Now().Add(time.Hour), Backlog: true}
			due := func() bool {
				t.Helper()
				_, due, err := store.FileTextDue(ctx, lane)
				if err != nil {
					t.Fatal(err)
				}
				return due
			}
			if due() {
				t.Error("the backlog lane is due for a file owed its item alone, want never")
			}

			pending := seedFileTextArtifact(t, store, "file", "pending.log")
			storeFileVersion(t, store, nil, pending, 1, []byte("a file whose text is owed\n"), true)
			if !due() {
				t.Error("the backlog lane is due never beside a file whose text is owed, want now")
			}
			result, err := store.RunFileTextBacklogTurn(ctx, nil, lane.Since)
			if err != nil || !slices.Equal(result.Wrote, []string{pending}) {
				t.Errorf("the backlog lane's turn wrote %v (%v), want the text of %s", result.Wrote, err, pending)
			}
			requireFileText(t, store, "the file whose text was owed", pending, 1, "text", "a file whose text is owed\n")
			if queued, err := store.DocumentItemsQueued(ctx, []string{owed}); err != nil || queued {
				t.Errorf("the item of the file left owed is queued: %v (%v), want it left", queued, err)
			}
			if due() {
				t.Error("the backlog lane is due again with no text owed, want never")
			}
			var left int
			if err := store.Pool.QueryRow(ctx, `select count(*) from file_text_search_owed where artifact_id = $1`, owed).Scan(&left); err != nil || left != 1 {
				t.Errorf("the turn left %d rows of the file owed its item (%v), want its row", left, err)
			}
		})
	}
}

// TestTheNewestFileOwedItsItemIsQueuedFirst: of the text files owed their search item, the one whose
// latest version is the newest is queued first, wherever its id falls and whenever it was owed, so
// a file uploaded during a roll does not wait behind the files stored before it. A file deleted
// since it was owed, which has no file_text row, comes last.
//
// Negative control: a take with no order queues the files as they were owed.
func TestTheNewestFileOwedItsItemIsQueuedFirst(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	const (
		gone  = "00000000-0000-4000-8000-000000000001"
		older = "00000000-0000-4000-8000-000000000002"
		newer = "00000000-0000-4000-8000-000000000003"
	)
	for id, name := range map[string]string{older: "older.log", newer: "newer.log"} {
		seedFileTextFileWithID(t, store, id, name)
		storeFileVersion(t, store, nil, id, 1, []byte(name+"\n"), true)
	}
	if claimed := extractFileTexts(t, store, nil); claimed != 2 {
		t.Fatalf("the extractor's batch claimed %d rows, want both files", claimed)
	}
	seedSearchItemsExec(t, store, "the older file's age", `update file_text set owed_at = now() - interval '27 days' where artifact_id = $1`, older)
	for _, id := range []string{gone, older, newer} {
		seedSearchItemsExec(t, store, "a file owed its item", `insert into file_text_search_owed (artifact_id) values ($1)`, id)
	}

	var queued []string
	for range 4 {
		result, err := store.queueOwedFileSearchItem(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		queued = append(queued, result.Wrote...)
	}
	if want := []string{newer, older, gone}; !slices.Equal(queued, want) {
		t.Errorf("queueOwedFileSearchItem queued %v over four calls, want the newest first and the deleted file last, %v", queued, want)
	}
}

// TestTheBacklogTurnIsOneAtATime: the turn every process's backlog lane shares is taken by one lane
// at a time, and while it is held, or until the pause its end set has passed, no lane takes it or
// writes its row; a turn ended with no pause is taken again at once; and the end of a turn whose
// hold another lane has since taken writes nothing.
func TestTheBacklogTurnIsOneAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	take := func(what string, want bool) time.Time {
		t.Helper()
		turn, took, err := store.takeFileTextBacklogTurn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if took != want {
			t.Errorf("%s: took the turn %v, want %v", what, took, want)
		}
		return turn
	}
	end := func(turn time.Time, pause time.Duration) {
		t.Helper()
		if err := store.endFileTextBacklogTurn(ctx, turn, pause); err != nil {
			t.Fatal(err)
		}
	}
	rowVersion := func() string {
		t.Helper()
		var xmin string
		if err := store.Pool.QueryRow(ctx, `select xmin::text from file_text_backlog_turn`).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}

	first := take("the first lane", true)
	held := rowVersion()
	take("another lane while the first holds it", false)
	if after := rowVersion(); after != held {
		t.Errorf("a lane that did not take the turn wrote its row (xmin %s, then %s), want no write", held, after)
	}
	end(first, 0)
	second := take("a lane once the turn ended with no pause", true)
	end(second, time.Hour)
	take("a lane during the pause", false)

	seedSearchItemsExec(t, store, "the pause's end", `update file_text_backlog_turn set next_at = now()`)
	late := take("a lane after the pause", true)
	seedSearchItemsExec(t, store, "the late lane's hold passing", `update file_text_backlog_turn set next_at = now()`)
	last := take("a lane once the late lane's hold passed", true)
	end(late, 0)
	take("a lane while the second still holds the turn, after the late lane's end", false)
	end(last, 0)
	take("a lane once the holder ended its turn", true)
}

// openerOf opens objects' objects for the extractor, as api's fileObjectOpener does; nil where
// objects is.
func openerOf(objects files.Store) FileObjectOpener {
	if objects == nil {
		return nil
	}
	return func(ctx context.Context, sha string) (io.ReadCloser, int64, error) {
		object, err := objects.Get(ctx, sha)
		if err != nil {
			return nil, 0, err
		}
		return object.Body, object.Size, nil
	}
}

// TestFileTextReachesFilesFromBeforeTheChange: files stored before the migration, one with its
// bytes in its version rows (a server with no bucket) and one with them in the file store, are
// owed the text of their latest version by the migration, and the extractor writes it, and
// writes not_text for a binary file; an image and a document are owed nothing. The search queue's
// migration, which runs after a release with the extractor may have written that text, queues
// none of their items, so no person's write waits behind them. OweFileSearchItemsMissing then owes
// each text file its item in file_text_search_owed; queued one at a time (queueOwedFileSearchItem),
// both text files reach the search table and the binary file does not. After the migrations, a version the previous
// build inserts, writing no file text, is owed by the trigger, and the extractor's next batch
// writes its text, which the search table then holds.
func TestFileTextReachesFilesFromBeforeTheChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, fileTextTableVersion-1)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	inRow := seedFileTextArtifact(t, store, "file", "audit.sql")
	storeFileVersion(t, store, objects, inRow, 1, []byte("-- the version the second replaced\n"), true)
	storeFileVersion(t, store, objects, inRow, 2, []byte("-- whose project label differs from its owner\n"), true)
	inStore := seedFileTextArtifact(t, store, "file", "notes.jsonl")
	storeFileVersion(t, store, objects, inStore, 1, []byte("{\"note\":\"a phrase kept in the bucket\"}\n"), false)
	binary := seedFileTextArtifact(t, store, "file", "dump.bin")
	storeFileVersion(t, store, objects, binary, 1, []byte("PK\x03\x04\x00\x00 an archive"), false)
	image := seedFileTextArtifact(t, store, "image", "photo.png")
	storeFileVersion(t, store, objects, image, 1, []byte("\x89PNG\r\n\x1a\n not text either way"), true)
	document := seedFileTextArtifact(t, store, "doc", "design.md")
	seedSearchItemsExec(t, store, "the document's version", `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, '# Design', '[]')`, document)

	if err := store.migrate(ctx, migrationsThrough(t, fileTextTriggerVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", fileTextTriggerVersion, err)
	}
	requireFileText(t, store, "the file with its bytes in its rows", inRow, 2, "pending", "")
	requireFileText(t, store, "the file with its bytes in the file store", inStore, 1, "pending", "")
	requireFileText(t, store, "the binary file", binary, 1, "pending", "")
	for what, id := range map[string]string{"the image": image, "the document": document} {
		if row, ok := readFileTextRow(t, store, id); ok {
			t.Errorf("%s has the file_text row %+v, want none: only a file has a file text", what, row)
		}
	}

	drainSearchItems(t, store)
	if claimed := extractFileTexts(t, store, objects); claimed != 3 {
		t.Fatalf("the extractor's batch claimed %d rows, want the 3 the migration owed", claimed)
	}
	requireFileText(t, store, "the file with its bytes in its rows", inRow, 2, "text", "-- whose project label differs from its owner\n")
	requireFileText(t, store, "the file with its bytes in the file store", inStore, 1, "text", "{\"note\":\"a phrase kept in the bucket\"}\n")
	requireFileText(t, store, "the binary file", binary, 1, "not_text", "")

	if err := store.migrate(ctx, migrationsThrough(t, fileTextSearchQueueVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", fileTextSearchQueueVersion, err)
	}
	var queued int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_items_queue where kind = 'document' and item_id = any($1)`,
		[]string{inRow, inStore, binary}).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Errorf("the migration queued %d items of the files whose text was written before it, want none: the backlog lane queues them one at a time", queued)
	}
	if owed, err := store.OweFileSearchItemsMissing(ctx); err != nil || owed != 2 {
		t.Fatalf("OweFileSearchItemsMissing owed %d files (%v), want the two text files", owed, err)
	}
	var owedItems []string
	for range 3 {
		result, err := store.queueOwedFileSearchItem(ctx)
		if err != nil {
			t.Fatal(err)
		}
		owedItems = append(owedItems, result.Wrote...)
	}
	want := []string{inRow, inStore}
	slices.Sort(owedItems)
	slices.Sort(want)
	if !slices.Equal(owedItems, want) {
		t.Errorf("queueOwedFileSearchItem queued %v over three calls, want each text file once, %v", owedItems, want)
	}
	drainSearchItems(t, store)
	for what, file := range map[string]struct{ id, text string }{
		"the file with its bytes in its rows":       {inRow, "-- whose project label differs from its owner\n"},
		"the file with its bytes in the file store": {inStore, "{\"note\":\"a phrase kept in the bucket\"}\n"},
	} {
		if text, _, ok := readSearchItemOf(t, store, file.id); !ok || !strings.Contains(text, file.text) {
			t.Errorf("%s: search item %q (there: %v), want one holding its file text %q", what, text, ok, file.text)
		}
	}
	if text, _, ok := readSearchItemOf(t, store, binary); ok {
		t.Errorf("the binary file has the search item %q, want none", text)
	}

	storeFileVersion(t, store, objects, inStore, 2, []byte("a phrase the previous build stored\n"), false)
	requireFileText(t, store, "the version the previous build inserted", inStore, 2, "pending", "")
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the version the previous build inserted", inStore, 2, "text", "a phrase the previous build stored\n")
	drainSearchItems(t, store)
	if text, _, ok := readSearchItemOf(t, store, inStore); !ok || !strings.Contains(text, "a phrase the previous build stored") {
		t.Errorf("the version the previous build inserted: search item %q (there: %v), want its file text", text, ok)
	}
}

// TestAFileTextRowTakesOnlyAVersionAtLeastItsOwn: the trigger owes a file the text of a version
// it inserts only when that version is at least the one its row holds, and then clears the row's
// text and its claim, so the newer version is extracted at once; a version below the row's leaves
// the row as it is.
func TestAFileTextRowTakesOnlyAVersionAtLeastItsOwn(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "data.txt")
	storeFileVersion(t, store, objects, file, 1, []byte("version one\n"), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "version 1", file, 1, "text", "version one\n")

	// A stand-in for a row a later version wrote: the trigger is the row's only writer that moves
	// it to a version, and the versions a server inserts come in order.
	seedSearchItemsExec(t, store, "the row at version 3", `update file_text set number = 3 where artifact_id = $1`, file)
	storeFileVersion(t, store, objects, file, 2, []byte("version two\n"), true)
	requireFileText(t, store, "the row after version 2, below its own", file, 3, "text", "version one\n")

	seedSearchItemsExec(t, store, "a claim of the row", `update file_text set claimed_at = now() where artifact_id = $1`, file)
	storeFileVersion(t, store, objects, file, 3, []byte("version three\n"), true)
	row, _ := readFileTextRow(t, store, file)
	if row.number != 3 || row.state != "pending" || row.text != nil || row.claimed {
		t.Fatalf("the row after version 3, its own number = %+v, want version 3 pending with no text and no claim", row)
	}
	storeFileVersion(t, store, objects, file, 4, []byte("version four\n"), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "version 4", file, 4, "text", "version four\n")
}

// gatedObjects is a file store whose Get of any object first says it was reached, then waits for
// release: an extractor held between its claim of a row and its write.
type gatedObjects struct {
	*filestest.Memory
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (g *gatedObjects) Get(ctx context.Context, sha string) (*files.Object, error) {
	g.once.Do(func() { close(g.reached) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Memory.Get(ctx, sha)
}

// TestAnExtractorThatReadAnOlderVersionDoesNotWriteItsText: an extractor that claimed version 1
// and read its bytes while the previous build inserted version 2 writes nothing, since its write
// names version 1; the row stays owed at version 2, whose text the next batch writes. With no
// version in the write's condition, version 1's text would stand for a file whose latest version
// is binary.
func TestAnExtractorThatReadAnOlderVersionDoesNotWriteItsText(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	objects := &gatedObjects{Memory: filestest.NewMemory(), reached: make(chan struct{}), release: make(chan struct{})}
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "data.txt")
	storeFileVersion(t, store, objects.Memory, file, 1, []byte("phrase A of version one\n"), false)

	type batch struct {
		claimed int
		err     error
	}
	done := make(chan batch, 1)
	go func() {
		result, err := store.ExtractFileTexts(testwait.Context(t), openerOf(objects), FileTextLane{})
		done <- batch{result.Claimed, err}
	}()
	testwait.Receive(t, "the extractor's read of version 1 from the file store", objects.reached)
	storeFileVersion(t, store, objects.Memory, file, 2, []byte("\x00\x01 a binary version two"), true)
	close(objects.release)
	if result := testwait.Receive(t, "the extractor's batch", done); result.err != nil || result.claimed != 1 {
		t.Fatalf("the extractor's batch = (%d, %v), want it to have claimed version 1's row", result.claimed, result.err)
	}
	requireFileText(t, store, "the row after the late write of version 1", file, 2, "pending", "")
	extractFileTexts(t, store, objects.Memory)
	requireFileText(t, store, "the binary version 2", file, 2, "not_text", "")
}

// TestAClaimedFileTextIsTakenAgainOnlyAfterItsClaimLapses: a row whose bytes the extractor could
// not read (here, its object is not in the file store) stays owed and claimed, so the next batch,
// in this process or another, passes it over rather than reading it again at once; once its claim
// is older than a minute, as a claim a stopped process left is, a batch takes it again.
func TestAClaimedFileTextIsTakenAgainOnlyAfterItsClaimLapses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "late.txt")
	body := []byte("bytes the bucket did not hold at first\n")
	storeFileVersion(t, store, objects, file, 1, body, false)
	objects.Delete(files.SHA256(body))

	if claimed := extractFileTexts(t, store, objects); claimed != 1 {
		t.Fatalf("the first batch claimed %d rows, want 1", claimed)
	}
	if row, _ := readFileTextRow(t, store, file); row.state != "pending" || !row.claimed {
		t.Fatalf("the row whose bytes could not be read = %+v, want it still owed and claimed", row)
	}
	if claimed := extractFileTexts(t, store, objects); claimed != 0 {
		t.Fatalf("a batch within the claim claimed %d rows, want none", claimed)
	}
	if err := objects.Put(ctx, files.SHA256(body), "text/plain", body); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, store, "a claim past a minute", `update file_text set claimed_at = now() - interval '61 seconds' where artifact_id = $1`, file)
	if claimed := extractFileTexts(t, store, objects); claimed != 1 {
		t.Fatalf("a batch after the claim lapsed claimed %d rows, want 1", claimed)
	}
	requireFileText(t, store, "the row taken again", file, 1, "text", string(body))
}

// TestAFileWhoseBytesCannotBeReadIsReadLessOftenEachTime: each failed read of a row's bytes waits
// twice as long as the one before, 1, 2, 4 minutes and so on up to a day, before any batch reads
// it again (fileTextFailedQuery), so a file whose object is gone for good costs about a read a
// day; and a new version of the file starts the count again, since its bytes are other bytes.
func TestAFileWhoseBytesCannotBeReadIsReadLessOftenEachTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "gone.txt")
	body := []byte("bytes the bucket lost\n")
	storeFileVersion(t, store, objects, file, 1, body, false)
	objects.Delete(files.SHA256(body))
	// wait reads the row's failures and how long until a batch may claim it again: none where no
	// claim holds it.
	wait := func() (failures int, ahead time.Duration) {
		t.Helper()
		var seconds float64
		if err := store.Pool.QueryRow(ctx, `select failures, coalesce(extract(epoch from claimed_at + interval '1 minute' - now()), 0)::float8 from file_text where artifact_id = $1`, file).Scan(&failures, &seconds); err != nil {
			t.Fatal(err)
		}
		return failures, time.Duration(seconds * float64(time.Second))
	}
	for round, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		if round > 0 {
			seedSearchItemsExec(t, store, "the backoff ended", `update file_text set claimed_at = now() - interval '61 seconds' where artifact_id = $1`, file)
		}
		if claimed := extractFileTexts(t, store, objects); claimed != 1 {
			t.Fatalf("read %d: the batch claimed %d rows, want 1", round+1, claimed)
		}
		failures, ahead := wait()
		if failures != round+1 || ahead < want-10*time.Second || ahead > want+10*time.Second {
			t.Fatalf("after failed read %d: failures = %d and the next read in %v, want %d and %v", round+1, failures, ahead, round+1, want)
		}
		if claimed := extractFileTexts(t, store, objects); claimed != 0 {
			t.Fatalf("after failed read %d: a batch at once claimed %d rows, want none", round+1, claimed)
		}
	}
	storeFileVersion(t, store, objects, file, 2, []byte("a new version, in its row\n"), true)
	if failures, _ := wait(); failures != 0 {
		t.Fatalf("a new version left failures = %d, want 0", failures)
	}
	if claimed := extractFileTexts(t, store, objects); claimed != 1 {
		t.Fatalf("the batch after a new version claimed %d rows, want 1", claimed)
	}
	requireFileText(t, store, "the new version", file, 2, "text", "a new version, in its row\n")
}

// TestAVersionOwedNowIsClaimedBeforeTheBackfill: while the rows the migration owes for files
// stored before it are still pending, more of them than one batch claims, two versions inserted
// after the extractor started, by the release before this one, get their text in the next batch of
// the fresh lane, though one file comes before every backfilled file in key order and the other
// after. The batch claims no other row: an upload during the first deploy's backfill waits for none
// of it.
//
// Negative control: a batch that claims whatever is owed reads the backfill's files too.
func TestAVersionOwedNowIsClaimedBeforeTheBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, fileTextTableVersion-1)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	backfill := fileTextBatch + 4
	for index := range backfill {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
		seedFileTextFileWithID(t, store, id, fmt.Sprintf("old-%02d.txt", index))
		storeFileVersion(t, store, objects, id, 1, []byte(fmt.Sprintf("a file stored before the change, number %d\n", index)), true)
	}
	if err := store.migrate(ctx, migrationsThrough(t, fileTextTriggerVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", fileTextTriggerVersion, err)
	}
	since, err := store.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const first, last = "00000000-0000-4000-8000-000000000000", "ffffffff-ffff-4fff-bfff-ffffffffffff"
	for _, id := range []string{first, last} {
		seedFileTextFileWithID(t, store, id, "new-"+id[:1]+".txt")
		storeFileVersion(t, store, objects, id, 1, []byte("a version the previous build stored during the backfill\n"), true)
	}

	if result, err := store.ExtractFileTexts(ctx, openerOf(objects), FileTextLane{Since: since}); err != nil || result.Claimed != 2 {
		t.Fatalf("the fresh lane's batch claimed %d rows (%v), want the 2 owed since it started", result.Claimed, err)
	}
	requireFileText(t, store, "the version owed after the migration, first in key order", first, 1, "text", "a version the previous build stored during the backfill\n")
	requireFileText(t, store, "the version owed after the migration, last in key order", last, 1, "text", "a version the previous build stored during the backfill\n")
	var pending int
	if err := store.Pool.QueryRow(ctx, `select count(*) from file_text where state = 'pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != backfill {
		t.Fatalf("%d rows are still owed after the fresh lane's batch, want the backfill's %d", pending, backfill)
	}
}

// TestTheBackfillReadsTheNewestFilesFirst: the migration owes each file stored before it at the
// time its latest version was created, so the backlog lane reads the newest first, one a batch,
// whatever their key order: here the oldest files come first in key order, and a backfill owed all
// at one time would read them first.
func TestTheBackfillReadsTheNewestFilesFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, fileTextTableVersion-1)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	const backfill = 4
	ids := make([]string, backfill)
	for index := range backfill {
		// Key order is age order: the first id is the oldest file, created backfill hours ago.
		ids[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
		seedFileTextFileWithID(t, store, ids[index], fmt.Sprintf("stored-%02d.txt", index))
		storeFileVersion(t, store, objects, ids[index], 1, []byte(fmt.Sprintf("a file stored before the change, number %d\n", index)), true)
		seedSearchItemsExec(t, store, "the version's age", `update artifact_versions set created_at = now() - make_interval(hours => $2) where artifact_id = $1`, ids[index], backfill-index)
	}
	if err := store.migrate(ctx, migrationsThrough(t, fileTextTriggerVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", fileTextTriggerVersion, err)
	}

	since, err := store.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	for range backfill {
		result, err := store.ExtractFileTexts(ctx, openerOf(objects), FileTextLane{Since: since, Backlog: true})
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, result.Wrote...)
	}
	slices.Reverse(ids)
	if !slices.Equal(read, ids) {
		t.Errorf("the backlog lane read %v over %d batches, want one file a batch, the newest first: %v", read, backfill, ids)
	}
}

// TestAFileAnAgentSessionOwnsHasNoFileText: search reads the files of issues and projects alone
// (INFRA-9261's decision d-scope), so a file an agent session owns is owed no file text, neither
// by the migration, for one stored before it, nor by the trigger, for a version inserted after it,
// while a project's file stored beside it is.
func TestAFileAnAgentSessionOwnsHasNoFileText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, fileTextTableVersion-1)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	session := seedSessionFile(t, store, "01a2b3c4-session", "notes.txt")
	storeFileVersion(t, store, objects, session, 1, []byte("a session's note\n"), true)
	var project string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('FT', 'report.txt', 'report.txt', 'file', '{"kind":"user","id":"alice@d.example"}')
		returning id::text
	`).Scan(&project); err != nil {
		t.Fatalf("seed the project's file: %v", err)
	}
	storeFileVersion(t, store, objects, project, 1, []byte("a project's report\n"), true)
	if err := store.migrate(ctx, migrationsThrough(t, fileTextTriggerVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", fileTextTriggerVersion, err)
	}
	requireFileText(t, store, "the project's file stored before the migration", project, 1, "pending", "")
	storeFileVersion(t, store, objects, session, 2, []byte("a session's second note\n"), true)
	storeFileVersion(t, store, objects, project, 2, []byte("a project's second report\n"), true)
	requireFileText(t, store, "the project's file after its version 2", project, 2, "pending", "")
	if row, ok := readFileTextRow(t, store, session); ok {
		t.Fatalf("the session's file has the file_text row %+v, want none", row)
	}
}
