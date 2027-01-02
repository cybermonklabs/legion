package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func longFileText(word string) string {
	return strings.Repeat(word+" stands in each line of this log\n", 3*filetext.FirstPart/2/(len(word)+34))
}

func writeLongFile(t *testing.T, store *Store, id, name string, number int, state string, text *string) string {
	t.Helper()
	if id == "" {
		id = seedFileTextArtifact(t, store, "file", name)
	}
	seedSearchItemsExec(t, store, "the text of "+name, `
		insert into file_text (artifact_id, number, state, text) values ($1, $2, $3, $4)
		on conflict (artifact_id) do update set number = excluded.number, state = excluded.state, text = excluded.text`, id, number, state, text)
	return id
}

func storeLongFileBefore(t *testing.T, store *Store, name string, ago time.Duration, state string, text *string) string {
	t.Helper()
	id := writeLongFile(t, store, "", name, 1, state, text)
	seedSearchItemsExec(t, store, "when "+name+" was stored", `update file_text set owed_at = now() - $2::interval where artifact_id = $1`, id, ago.String())
	seedSearchItemsExec(t, store, "a file from before the trigger", `delete from file_text_pieces_owed where artifact_id = $1`, id)
	return id
}

func filePiecesOwed(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(t.Context(), `
		select a.slug || case when o.stored_before then ' (stored before)' else '' end
		  from file_text_pieces_owed o join artifacts a on a.id = o.artifact_id order by o.owed_at desc`)
	if err != nil {
		t.Fatal(err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func piecesOf(t *testing.T, store *Store, id string) string {
	t.Helper()
	var pieces string
	if err := store.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(format('v%s × %s', number, pieces), ', ' order by number), 'none')
		  from (select number, count(*) as pieces from file_text_pieces where artifact_id = $1 group by number) versions`, id).Scan(&pieces); err != nil {
		t.Fatal(err)
	}
	return pieces
}

func requireParts(t *testing.T, store *Store, id string, segment int64) {
	t.Helper()
	rows, err := store.Pool.Query(t.Context(), `
		select format('in the first part %s: %s rows, its words %s, segments %s', in_first_part, count(part_words),
		              (select array_agg(distinct word % (1::bigint << 48) order by word % (1::bigint << 48)) from file_text_pieces q cross join unnest(q.part_words) as k(word) where q.artifact_id = $1 and q.in_first_part = p.in_first_part)
		              = (select array_agg(distinct word & ((1::bigint << 48) - 1) order by word & ((1::bigint << 48) - 1)) from file_text_pieces q cross join unnest(q.words) as k(word) where q.artifact_id = $1 and q.in_first_part = p.in_first_part),
		              (select array_agg(distinct word >> 48) from file_text_pieces q cross join unnest(q.part_words) as k(word) where q.artifact_id = $1 and q.in_first_part = p.in_first_part))
		  from file_text_pieces p where artifact_id = $1 group by in_first_part order by in_first_part`, id)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	line := "in the first part %s: 1 rows, its words t, segments {%d}"
	if want := []string{fmt.Sprintf(line, "f", segment), fmt.Sprintf(line, "t", segment)}; !slices.Equal(parts, want) {
		t.Errorf("the parts of the file are %q, want %q", parts, want)
	}
}

func requirePieces(t *testing.T, store *Store, what, id, want string) {
	t.Helper()
	if got := piecesOf(t, store, id); got != want {
		t.Errorf("%s: the file has the pieces %s, want %s", what, got, want)
	}
}

func writeFreshFilePieces(t *testing.T, store *Store) bool {
	t.Helper()
	wrote, err := store.WriteFreshFilePieces(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return wrote
}

func runFilePiecesTurn(t *testing.T, store *Store) {
	t.Helper()
	seedSearchItemsExec(t, store, "the end of the rest", `update file_text_pieces_fill set next_at = now()`)
	if err := store.RunFilePiecesFillTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func readFilePiecesFill(t *testing.T, store *Store) FilePiecesFill {
	t.Helper()
	fill, err := store.ReadFilePiecesFill(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return fill
}

// TestALongFileOwesItsPieces: each new text longer than the first part owes the file its pieces and notifies the loop
// that writes them, also where the file is owed already, and so does a text that leaves a file with pieces of an older
// one. A text that the first part holds whole owes none, and a version whose text is still to be read does not yet.
func TestALongFileOwesItsPieces(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	listener := connectForTest(t, t.Context(), store)
	if _, err := listener.Exec(t.Context(), `listen `+FilePiecesOwedChannel); err != nil {
		t.Fatal(err)
	}
	fits, tooLong := strings.Repeat("x", filetext.FirstPart), strings.Repeat("x", filetext.FirstPart+1)
	require := func(what string, want ...string) {
		t.Helper()
		if got := filePiecesOwed(t, store); !slices.Equal(got, want) {
			t.Errorf("%s: %q owe their pieces, want %q", what, got, want)
		}
		if _, err := listener.Exec(t.Context(), `select pg_notify($1, 'asked')`, FilePiecesOwedChannel); err != nil {
			t.Fatal(err)
		}
		notified := 0
		for {
			notification, err := listener.WaitForNotification(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if notification.Payload == "asked" {
				break
			}
			notified++
		}
		if notified != len(want) {
			t.Errorf("%s: the loop was notified %d times, want %d", what, notified, len(want))
		}
	}
	id := writeLongFile(t, store, "", "a.log", 1, "text", &fits)
	require("a text that the first part holds")
	writeLongFile(t, store, id, "a.log", 2, "text", &tooLong)
	require("a text one byte longer", "a.log")
	seedSearchItemsExec(t, store, "the owing of a stored file whose writes failed", `
		update file_text_pieces_owed set stored_before = true, claimed_at = now() + interval '1 day', failures = 9`)
	writeLongFile(t, store, id, "a.log", 3, "text", &tooLong)
	require("a newer text of a file that is owed", "a.log")
	if wait, owed, err := store.FreshFilePiecesDue(t.Context()); err != nil || !owed || wait > 0 {
		t.Errorf("after a newer text the pieces are due %v in %v (%v), want them due now", owed, wait, err)
	}
	if !writeFreshFilePieces(t, store) {
		t.Fatal("no pieces were written")
	}
	writeLongFile(t, store, id, "a.log", 4, "pending", nil)
	require("a version whose text is still to be read")
	writeLongFile(t, store, id, "a.log", 4, "not_text", nil)
	require("a binary version of a file with pieces", "a.log")
}

// TestTheWriterKeepsThePiecesOfTheNewestText: the pieces are those of filetext.Pieces, with the words of each, and a
// newer text's replace them in one commit, so no reader sees pieces of both or none. A short or binary version and the
// deletion of the file leave none.
func TestTheWriterKeepsThePiecesOfTheNewestText(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	first, second, short := longFileText("naïve"), longFileText("quokka")+longFileText("wombat"), "a short text"
	id := writeLongFile(t, store, "", "a.log", 1, "text", &first)
	if !writeFreshFilePieces(t, store) || writeFreshFilePieces(t, store) {
		t.Fatal("want the one file written once")
	}
	rows, err := store.Pool.Query(t.Context(), `
		select p.first_character, p.characters, p.in_first_part, substr(f.text, p.first_character, p.characters),
		       p.words @> `+FilePieceWordsSQL(`substr(f.text, p.first_character, p.characters)`)+`
		         and p.words @> array[`+FilePieceWordSQL(`'log'`)+`] and not p.words @> array[`+FilePieceWordSQL(`'quokka'`)+`]
		  from file_text_pieces p join file_text f using (artifact_id, number) where artifact_id = $1 order by p.piece`, id)
	if err != nil {
		t.Fatal(err)
	}
	var got []filetext.Piece
	var piece filetext.Piece
	var holdsItsWords bool
	if _, err := pgx.ForEachRow(rows, []any{&piece.First, &piece.Characters, &piece.InFirstPart, &piece.Text, &holdsItsWords}, func() error {
		got = append(got, piece)
		if !holdsItsWords {
			t.Errorf("piece %d does not hold the words of its text", len(got))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := filetext.Pieces(first); !slices.Equal(got, want) {
		t.Errorf("the %d stored pieces are not the %d of the text", len(got), len(want))
	}
	requireParts(t, store, id, 0)
	v1, v2 := fmt.Sprintf("v1 × %d", len(filetext.Pieces(first))), fmt.Sprintf("v2 × %d", len(filetext.Pieces(second)))

	seedSearchItemsExec(t, store, "put the next write in the third segment", `select setval('file_text_pieces_files', 1999)`)
	writeLongFile(t, store, id, "a.log", 2, "text", &second)
	holder, err := store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	claim, claimed, err := store.claimFilePieces(t.Context(), false)
	if err != nil || !claimed {
		t.Fatalf("claimed %v: %v", claimed, err)
	}
	if _, err := holder.Exec(t.Context(), `select from file_text_pieces_owed where artifact_id = $1 for update`, id); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- store.writeFilePieces(testwait.Context(t), claim) }()
	testwait.UntilBeforeAnswer(t, "the writer to wait at the end of its transaction", "the writer", wrote, func() (bool, bool) {
		var waits bool
		if err := holder.QueryRow(t.Context(), waitingBehind("pg_backend_pid()")+`select exists (select from waiting)`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	requirePieces(t, store, "while the newer pieces are written", id, v1)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the writer", wrote); err != nil {
		t.Fatal(err)
	}
	requirePieces(t, store, "once the newer pieces are written", id, v2)
	requireParts(t, store, id, 2)

	for what, version := range map[string]func(){
		"a short version":  func() { writeLongFile(t, store, id, "a.log", 3, "text", &short) },
		"a binary version": func() { writeLongFile(t, store, id, "a.log", 3, "not_text", nil) },
	} {
		writeLongFile(t, store, id, "a.log", 2, "text", &second)
		writeFreshFilePieces(t, store)
		requirePieces(t, store, "before "+what, id, v2)
		version()
		writeFreshFilePieces(t, store)
		requirePieces(t, store, "after "+what, id, "none")
		if owed := filePiecesOwed(t, store); len(owed) != 0 {
			t.Errorf("after %s %q owe their pieces, want none", what, owed)
		}
	}
	writeLongFile(t, store, id, "a.log", 4, "text", &first)
	writeFreshFilePieces(t, store)
	writeLongFile(t, store, id, "a.log", 5, "text", &second)
	seedSearchItemsExec(t, store, "the deletion of the file", `delete from artifacts where id = $1`, id)
	requirePieces(t, store, "after the deletion of the file", id, "none")
	if owed := filePiecesOwed(t, store); len(owed) != 0 {
		t.Errorf("after the deletion %q owe their pieces, want none", owed)
	}
}

// TestATextThatComesDuringAWriteIsWrittenNext: a writer that claimed a file before its newer text came ends no owing and
// leaves the pieces as they were, and the next writer claims the file at once. A writer of a file that is gone by then
// fails nothing.
func TestATextThatComesDuringAWriteIsWrittenNext(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	first, second := longFileText("first"), longFileText("second")+longFileText("third")
	id := writeLongFile(t, store, "", "a.log", 1, "text", &first)
	claim, claimed, err := store.claimFilePieces(t.Context(), false)
	if err != nil || !claimed {
		t.Fatalf("claimed %v: %v", claimed, err)
	}
	if writeFreshFilePieces(t, store) {
		t.Error("a second writer took a file within the minute of its claim")
	}
	writeLongFile(t, store, id, "a.log", 2, "text", &second)
	if err := store.writeFilePieces(t.Context(), claim); err != nil {
		t.Fatal(err)
	}
	requirePieces(t, store, "after the late write", id, "none")
	if !writeFreshFilePieces(t, store) {
		t.Fatal("the newer text is not owed")
	}
	requirePieces(t, store, "after the next write", id, fmt.Sprintf("v2 × %d", len(filetext.Pieces(second))))
}

// TestAFileWhosePiecesFailHoldsUpNoOther: a file that cannot be written waits a minute, doubled at each failure up to a
// day, and the next file is written meanwhile. Its first failure is an error in the log and each later one a warning.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAFileWhosePiecesFailHoldsUpNoOther(t *testing.T) {
	var records logtest.Recorder
	logtest.SetDefault(t, &records)
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	text := longFileText("word")
	good := writeLongFile(t, store, "", "good.log", 1, "text", &text)
	bad := writeLongFile(t, store, "", "bad.log", 1, "text", &text)
	seedSearchItemsExec(t, store, "a file that cannot be written", `alter table file_text_pieces add constraint refused check (artifact_id <> '`+bad+`')`)
	for round, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		if !writeFreshFilePieces(t, store) {
			t.Fatalf("round %d: the bad file was not tried", round)
		}
		var ahead float64
		if err := store.Pool.QueryRow(t.Context(), `select extract(epoch from claimed_at + interval '1 minute' - now())::float8 from file_text_pieces_owed where artifact_id = $1 and failures = $2`, bad, round+1).Scan(&ahead); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if wait := secondsOf(ahead); wait < want-20*time.Second || wait > want {
			t.Errorf("after failure %d the file waits %v, want %v", round+1, wait, want)
		}
		if round == 0 {
			if due, _, err := store.FreshFilePiecesDue(t.Context()); err != nil || due > 0 {
				t.Errorf("beside the failed file the other is due in %v (%v), want it due now", due, err)
			}
			writeFreshFilePieces(t, store)
			requirePieces(t, store, "the other file", good, fmt.Sprintf("v1 × %d", len(filetext.Pieces(text))))
		}
		if writeFreshFilePieces(t, store) {
			t.Errorf("after failure %d the file was tried again at once", round+1)
		}
		seedSearchItemsExec(t, store, "the end of the wait", `update file_text_pieces_owed set claimed_at = now() - interval '61 seconds'`)
	}
	seedSearchItemsExec(t, store, "many failures", `update file_text_pieces_owed set failures = 40`)
	writeFreshFilePieces(t, store)
	if due, owed, err := store.FreshFilePiecesDue(t.Context()); err != nil || !owed || due < 23*time.Hour || due > 24*time.Hour {
		t.Errorf("after 41 failures the file is due %v in %v (%v), want a day", owed, due, err)
	}
	var levels []slog.Level
	for _, record := range records.Records() {
		if strings.Contains(record.Message, "the pieces of a long file could not be written") {
			levels = append(levels, record.Level)
		}
	}
	if want := []slog.Level{slog.LevelError, slog.LevelWarn, slog.LevelWarn, slog.LevelWarn}; !slices.Equal(levels, want) {
		t.Errorf("the failures were logged as %v, want %v", levels, want)
	}
}

// TestTheFillWritesTheStoredFilesNewestFirst: the fill owes each long file stored before that has no pieces of its newest
// text, once however often it is asked, writes the newest first and one a turn, and ends. A file whose text comes
// meanwhile is not the fill's.
func TestTheFillWritesTheStoredFilesNewestFirst(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	text, short := longFileText("word"), "a short text"
	if fill := readFilePiecesFill(t, store); fill.Owes {
		t.Errorf("with no file the fill stands at %+v, want nothing owed", fill)
	}
	files := map[string]string{}
	for name, ago := range map[string]time.Duration{"old.log": 3 * time.Hour, "newest.log": time.Hour, "middle.log": 2 * time.Hour} {
		files[name] = storeLongFileBefore(t, store, name, ago, "text", &text)
	}
	storeLongFileBefore(t, store, "short.txt", 0, "text", &short)
	storeLongFileBefore(t, store, "binary.gz", 0, "not_text", nil)
	storeLongFileBefore(t, store, "unread.log", 0, "pending", nil)
	outdated := writeLongFile(t, store, "", "outdated.log", 1, "text", &text)
	writeFreshFilePieces(t, store)
	seedSearchItemsExec(t, store, "a text whose pieces are of an older one", `update file_text set number = 2, owed_at = now() - interval '4 hours' where artifact_id = $1`, outdated)
	seedSearchItemsExec(t, store, "a text from before the trigger", `delete from file_text_pieces_owed`)
	writeLongFile(t, store, "", "written.log", 1, "text", &text)
	writeFreshFilePieces(t, store)
	writeLongFile(t, store, "", "fresh.log", 1, "text", &text)
	for _, want := range []int64{4, 0} {
		if owed, err := store.OweFilePiecesOfStoredFiles(t.Context()); err != nil || owed != want {
			t.Fatalf("owed %d stored files (%v), want %d", owed, err, want)
		}
	}
	want := []string{"fresh.log", "newest.log (stored before)", "middle.log (stored before)", "old.log (stored before)", "outdated.log (stored before)"}
	for len(want) > 1 {
		if got := filePiecesOwed(t, store); !slices.Equal(got, want) {
			t.Fatalf("%q owe their pieces, want %q", got, want)
		}
		if left, err := store.StoredFilePiecesLeft(t.Context()); err != nil || left != int64(len(want)-1) {
			t.Errorf("the fill has %d files left (%v), want %d", left, err, len(want)-1)
		}
		if fill := readFilePiecesFill(t, store); !fill.Owes || fill.Paused {
			t.Errorf("the fill stands at %+v, want a file owed", fill)
		}
		runFilePiecesTurn(t, store)
		want = slices.Delete(want, 1, 2)
	}
	requirePieces(t, store, "a file of the fill", files["old.log"], fmt.Sprintf("v1 × %d", len(filetext.Pieces(text))))
	if fill := readFilePiecesFill(t, store); fill.Owes {
		t.Errorf("once it has written every stored file the fill stands at %+v, want nothing owed", fill)
	}
	if got := filePiecesOwed(t, store); !slices.Equal(got, want) {
		t.Errorf("after the fill %q owe their pieces, want %q, which the fill leaves alone", got, want)
	}
}

// TestTheFillTakesTurnsAtTheOperatorsPace: after each file the fill rests for its duty and for its rate of write-ahead
// log, as the control row says at that turn. Nobody writes a file of the fill during a rest, in a turn that another
// process holds, or while the fill is paused.
func TestTheFillTakesTurnsAtTheOperatorsPace(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	text := longFileText("word")
	const files = 6
	for i := range files {
		storeLongFileBefore(t, store, fmt.Sprintf("%d.log", i), time.Duration(i)*time.Hour, "text", &text)
	}
	if _, err := store.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireLeft := func(what string, want int64) {
		t.Helper()
		if left, err := store.StoredFilePiecesLeft(t.Context()); err != nil || left != want {
			t.Errorf("%s the fill has %d files left (%v), want %d", what, left, err, want)
		}
	}
	idles := func(what string) {
		t.Helper()
		if err := store.RunFilePiecesFillTurn(t.Context()); err != nil {
			t.Errorf("a turn %s: %v", what, err)
		}
	}
	pace := func(duty float64, walBytesPerSecond int64) time.Duration {
		t.Helper()
		seedSearchItemsExec(t, store, "the pace", `update file_text_pieces_fill set duty = $1, wal_bytes_per_second = $2`, duty, walBytesPerSecond)
		began := time.Now()
		runFilePiecesTurn(t, store)
		if took, rest := time.Since(began), readFilePiecesFill(t, store).Due; duty < 1 && rest > time.Duration(float64(took)/duty) {
			t.Errorf("with a duty of %v the fill rests %v after a turn of %v", duty, rest, took)
		}
		return readFilePiecesFill(t, store).Due
	}
	if rest := pace(1, 1<<40); rest > 0 {
		t.Errorf("with the whole time as its duty the fill rests %v, want no rest", rest)
	}
	requireLeft("after the first turn", files-1)
	if rest := pace(0.001, 1<<40); rest < time.Second {
		t.Errorf("with a thousandth of the time as its duty the fill rests %v, want a thousand times the file's time", rest)
	}
	idles("during the rest")
	requireLeft("after a turn during the rest", files-2)
	if rest := pace(1, 10); rest < 30*time.Second {
		t.Errorf("at 10 bytes of write-ahead log a second the fill rests %v, want the time of the file's log", rest)
	}
	requireLeft("after the third turn", files-3)

	seedSearchItemsExec(t, store, "the pause", `update file_text_pieces_fill set paused = true, next_at = now()`)
	idles("while paused")
	if fill := readFilePiecesFill(t, store); !fill.Paused || !fill.Owes {
		t.Errorf("while paused the fill stands at %+v", fill)
	}
	requireLeft("after a turn while paused", files-3)

	seedSearchItemsExec(t, store, "the end of the pause", `update file_text_pieces_fill set paused = false`)
	turns := make(chan error, 2)
	for range cap(turns) {
		go func() { turns <- store.RunFilePiecesFillTurn(testwait.Context(t)) }()
	}
	for range cap(turns) {
		if err := testwait.Receive(t, "a turn", turns); err != nil {
			t.Fatal(err)
		}
	}
	requireLeft("after two turns at once", files-4)
}

// TestTheFillWaitsForAReadReplica: while a physical replication slot is further behind than the control row allows, the
// fill writes no file, says so there and looks again in ten seconds, and it goes on once no slot is. A table stands in for
// the view of the slots, because a server whose wal_level is minimal makes none.
func TestTheFillWaitsForAReadReplica(t *testing.T) {
	t.Parallel()
	store := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog" })
	seedFileTextIssue(t, store)
	text := longFileText("word")
	id := storeLongFileBefore(t, store, "a.log", time.Hour, "text", &text)
	if _, err := store.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, store, "the slots", `create table public.pg_replication_slots (slot_type text, restart_lsn pg_lsn)`)
	seedSearchItemsExec(t, store, "a replica far behind, and slots that count for nothing", `
		insert into public.pg_replication_slots values ('physical', pg_current_wal_lsn()), ('physical', pg_current_wal_lsn() - 2000000), ('physical', null), ('logical', '0/1')`)
	seedSearchItemsExec(t, store, "the limit", `update file_text_pieces_fill set replica_behind_bytes = 2000000`)
	seedSearchItemsExec(t, store, "one more byte", `update public.pg_replication_slots set restart_lsn = restart_lsn - 1 where slot_type = 'physical'`)
	runFilePiecesTurn(t, store)
	requirePieces(t, store, "while the replica is behind", id, "none")
	if fill := readFilePiecesFill(t, store); fill.WaitsFor == "" || fill.Due < 5*time.Second || fill.Due > 10*time.Second {
		t.Errorf("while the replica is behind the fill stands at %+v, want it to wait for the replica and to look again in 10 s", fill)
	}
	seedSearchItemsExec(t, store, "the replica's progress, past what parallel tests write until the fill looks", `update public.pg_replication_slots set restart_lsn = pg_current_wal_lsn() + 1000000000000 where slot_type = 'physical' and restart_lsn is not null`)
	storeLongFileBefore(t, store, "b.log", 2*time.Hour, "text", &text)
	if _, err := store.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	runFilePiecesTurn(t, store)
	if fill := readFilePiecesFill(t, store); !fill.Owes || fill.WaitsFor != "" {
		t.Errorf("once the replica is close the fill stands at %+v, want it to wait for nothing", fill)
	}
	requirePieces(t, store, "once the replica is close", id, fmt.Sprintf("v1 × %d", len(filetext.Pieces(text))))
}

// TestTheFillWaitsForTheFillOfTheSearchResults: while a server that searches every file still owes the results a file
// stored before, the fill writes no file, says so and looks again in ten seconds. It goes on once the results owe none, and
// on a server that takes no stored file into the results.
func TestTheFillWaitsForTheFillOfTheSearchResults(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedFileTextIssue(t, store)
	text := longFileText("word")
	written := fmt.Sprintf("v1 × %d", len(filetext.Pieces(text)))
	ids := make([]string, 3)
	for at := range ids {
		ids[at] = storeLongFileBefore(t, store, fmt.Sprintf("%d.log", at), time.Duration(at+1)*time.Hour, "text", &text)
	}
	if _, err := store.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, store, "a pace without a rest", `update file_text_pieces_fill set duty = 1, wal_bytes_per_second = 1e15`)
	seedSearchItemsExec(t, store, "a file that the results owe", `insert into file_text_search_owed values ($1) on conflict do nothing`, ids[2])

	store.FileSearch = FileSearchAll
	runFilePiecesTurn(t, store)
	requirePieces(t, store, "while the results owe a file", ids[0], "none")
	if fill := readFilePiecesFill(t, store); fill.WaitsFor == "" || fill.Due < 5*time.Second || fill.Due > 10*time.Second {
		t.Errorf("while the results owe a file the fill stands at %+v, want it to wait for them and to look again in 10 s", fill)
	}

	store.FileSearch = FileSearchUploads
	seedSearchItemsExec(t, store, "the next look", `update file_text_pieces_fill set next_at = now()`)
	runFilePiecesTurn(t, store)
	requirePieces(t, store, "on a server that takes no stored file into the results", ids[0], written)

	store.FileSearch = FileSearchAll
	seedSearchItemsExec(t, store, "the end of what the results owe", `delete from file_text_search_owed`)
	seedSearchItemsExec(t, store, "the next look", `update file_text_pieces_fill set next_at = now()`)
	runFilePiecesTurn(t, store)
	requirePieces(t, store, "once the results owe nothing", ids[1], written)
	if fill := readFilePiecesFill(t, store); !fill.Owes || fill.WaitsFor != "" {
		t.Errorf("once the results owe nothing the fill stands at %+v, want it to wait for nothing", fill)
	}
}
