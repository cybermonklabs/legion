package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type copyTestRoom struct {
	rows          int
	head, written int64
}

func readCopyTestRoom(t *testing.T, ctx context.Context, database *store.Store, document string) copyTestRoom {
	t.Helper()
	var room copyTestRoom
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from doc_updates where artifact_id = $1::uuid) + (select count(*) from doc_snapshots where artifact_id = $1::uuid)
			+ (select count(*) from doc_checkpoints where artifact_id = $1::uuid),
		(select coalesce(max(version), 0) from doc_updates where artifact_id = $1::uuid),
		(select doc_update_version from artifact_versions where artifact_id = $1::uuid order by number desc limit 1)`,
		document).Scan(&room.rows, &room.head, &room.written); err != nil {
		t.Fatalf("read the room of document %s: %v", document, err)
	}
	return room
}

func plantCopyTestRoom(t *testing.T, ctx context.Context, database *store.Store, document, words string) {
	t.Helper()
	for _, statement := range []string{
		`insert into doc_snapshots (artifact_id, name, version, state) values ($1::uuid, 'planted', 1, convert_to($2, 'UTF8'))`,
		`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1::uuid, 1, convert_to($2, 'UTF8'))`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, document, words); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if room := readCopyTestRoom(t, ctx, database, document); room.rows < 3 || room.written == 0 {
		t.Fatalf("document %s has the room %+v before the copy, want an update, a snapshot and a checkpoint, and a version written at an update", document, room)
	}
}

func documentsWithoutRoom(t *testing.T, ctx context.Context, database *store.Store, copyID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(ctx, `select coalesce((record->>'documents_without_room')::integer, 0)
		from loadtest_copy_progress where copy_id = $1 and step = 'census'`, copyID).Scan(&count); err != nil {
		t.Fatalf("read the record of the copy %s: %v", copyID, err)
	}
	return count
}

func dumpHoldsName(dump, name string) bool {
	return strings.Contains(strings.ToLower(dump), strings.ToLower(name)) || strings.Contains(dump, hex.EncodeToString([]byte(name)))
}

// TestTheScrubLeavesADocumentOfARefusedTextWithoutARoom gives a private document, and a public one
// that names a private repository, a stored text that the reader of versions takes and the reader
// of docs.CopySeedUpdate refuses: a block whose opener has no attributes, as an older server wrote
// it. The copy at multiple 2 ends. Neither document has a row of its old room, the newest version
// of each counts as written at no update, so that a later edit counts, and the copy's record
// counts the two. A second document of each project has one new update, which the server reads as
// the text of the document's newest version, and the dump names neither the private words nor the
// repository.
func TestTheScrubLeavesADocumentOfARefusedTextWithoutARoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker, repository = "QuokkaRoomSentinel", "quokka-org/room-secret"
	writeSmallCopySource(t, database, "ROOMPRV", 1)
	writeSmallCopySource(t, database, "ROOMPUB", 1)
	documents := map[string]string{}
	words := map[string]string{"private": "The " + marker + " waits.", "public": "It runs in " + repository + "."}
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for project, issue := range map[string]string{"private": "ROOMPRV-1", "public": "ROOMPUB-1"} {
			for _, name := range []string{"refused", "good"} {
				documents[project+" "+name] = postCopyTestDocument(t, handler, issue, name+".md", "# "+name+"\n\n"+words[project]+"\n")
			}
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	for name, document := range documents {
		project, _, _ := strings.Cut(name, " ")
		plantCopyTestRoom(t, ctx, database, document, words[project])
		if strings.HasSuffix(name, " good") {
			continue
		}
		refused := ":::requirement\n" + words[project] + "\n:::\n"
		if _, err := pmdoc.VersionSource(refused); err != nil {
			t.Fatalf("the reader of versions refuses %q: %v", refused, err)
		}
		if _, err := docs.CopySeedUpdate(refused); err == nil {
			t.Fatalf("a room is made from %q, so the copy has no text to refuse", refused)
		}
		setCopyTestVersion(t, ctx, database, document, 1, refused)
	}
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'ROOMPRV'`,
		`update issues set repo = '` + repository + `' where key = 'ROOMPRV-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	opts := copyOptions{CopyID: "refused-rooms", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err != nil {
		var held bool
		if readErr := database.Pool.QueryRow(ctx, `select exists (select from projects where key = 'ROOMPRV')`).Scan(&held); readErr != nil {
			t.Fatal(readErr)
		}
		_, again := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		t.Fatalf("the copy stopped with %v\nthe scrub's texts and keys were committed: %t\nthe copy run again stopped with %v", err, !held, again)
	}
	for name, document := range documents {
		room, want := readCopyTestRoom(t, ctx, database, document), copyTestRoom{}
		if strings.HasSuffix(name, " good") {
			want = copyTestRoom{rows: 1, head: 1, written: 1}
		}
		if room != want {
			t.Errorf("the %s document has the room %+v after the copy, want %+v", name, room, want)
		}
	}
	if count := documentsWithoutRoom(t, ctx, database, opts.CopyID); count != 2 {
		t.Errorf("the copy's record counts %d documents without a room, want 2", count)
	}
	dump := dumpDataAsCopy(t, ctx, database)
	for _, name := range []string{marker, repository} {
		if dumpHoldsName(dump, name) {
			t.Errorf("the copy still holds %s", name)
		}
	}
	grantCopyTestReader(t, ctx, database.Pool, record.PrivateProjects)
	t.Run("read", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for name, document := range documents {
			var served struct {
				Markdown string `json:"markdown"`
			}
			if err := json.Unmarshal(copyTestRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", ""), &served); err != nil {
				t.Fatalf("decode the text read of the %s document: %v", name, err)
			}
			want := ""
			if strings.HasSuffix(name, " good") {
				want = mustReadContextVersion(t, database, document, 1).Text
			}
			if served.Markdown != want {
				t.Errorf("the server reads the %s document as %q, want %q", name, served.Markdown, want)
			}
		}
	})
}

// TestAnUnreadableNewestVersionLeavesItsDocumentWithoutARoom gives a private document one version,
// stored as a delta whose base the document lacks, which no reader rebuilds. The copy ends, the
// document has no row of its old room, the copy's record counts it, and the private words of the
// delta are in no row.
func TestAnUnreadableNewestVersionLeavesItsDocumentWithoutARoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "QuokkaLostSentinel"
	writeSmallCopySource(t, database, "ROOMLOST", 1)
	var document string
	t.Run("write", func(t *testing.T) {
		document = postCopyTestDocument(t, newCopyTestServer(t, database), "ROOMLOST-1", "lost.md", "The "+marker+" waits.\n")
	})
	if t.Failed() {
		t.FailNow()
	}
	plantCopyTestRoom(t, ctx, database, document, marker)
	for _, statement := range []string{
		`insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select id, 2, 2, jsonb_build_array(markdown), sha256(convert_to(markdown, 'UTF8')), octet_length(markdown) from artifact_versions where artifact_id = '` + document + `'
			on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
				text_sha256 = excluded.text_sha256, text_length = excluded.text_length`,
		`update artifact_versions set markdown = null, content = null where artifact_id = '` + document + `'`,
		`update projects set visibility = 'private' where key = 'ROOMLOST'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if stored, err := versions.Text(ctx, database.Pool, document, 1); err == nil {
		t.Fatalf("the version whose base the document lacks reads %+v", stored)
	}
	opts := copyOptions{CopyID: "unreadable-room", Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		_, again := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		t.Fatalf("the copy stopped with %v\nthe copy run again stopped with %v", err, again)
	}
	if room := readCopyTestRoom(t, ctx, database, document); room != (copyTestRoom{}) {
		t.Errorf("the document has the room %+v after the copy, want none", room)
	}
	if count := documentsWithoutRoom(t, ctx, database, opts.CopyID); count != 1 {
		t.Errorf("the copy's record counts %d documents without a room, want 1", count)
	}
	if dumpHoldsName(dumpDataAsCopy(t, ctx, database), marker) {
		t.Errorf("the copy still holds %s", marker)
	}
}

// TestATextTheScrubMakesRefusedStopsTheCopyBeforeItsCommit gives a private document an ask of
// 11,000 characters of three bytes each. A room is made from it, and none from the made-up text of
// as many bytes, whose question is past the bound of an ask's wording, which counts characters. The
// copy stops, and so does the copy run again: each names the document and the reason and quotes no
// text, and each leaves every version, room and key as the source holds it. With a text that a room
// is made from, the same copy then ends.
func TestATextTheScrubMakesRefusedStopsTheCopyBeforeItsCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "ROOMWIDE", 1)
	var document string
	t.Run("write", func(t *testing.T) {
		document = postCopyTestDocument(t, newCopyTestServer(t, database), "ROOMWIDE-1", "wide.md", "Notes.\n")
	})
	if t.Failed() {
		t.FailNow()
	}
	wide := ":::ask{#wide urgency=\"med\" multiple=\"false\"}\n" + strings.Repeat("語", 11_000) + "\n:::\n"
	if _, err := docs.CopySeedUpdate(wide); err != nil {
		t.Fatalf("no room is made from the source's own text: %v", err)
	}
	setCopyTestVersion(t, ctx, database, document, 1, wide)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'ROOMWIDE'`); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(ctx, `select concat_ws(e'\n',
			(select string_agg(key, ' ' order by key) from issues),
			(select string_agg(concat_ws(' ', artifact_id, number, doc_update_version, md5(markdown)), e'\n' order by artifact_id, number) from artifact_versions),
			(select string_agg(concat_ws(' ', artifact_id, version, md5(update)), e'\n' order by artifact_id, version) from doc_updates))`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	source := stored()
	opts := copyOptions{CopyID: "made-refused", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	const reason = "the write would leave an ask block unreadable"
	for _, run := range []string{"the copy", "the copy run again"} {
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		if err == nil || !strings.Contains(err.Error(), "document "+document+": ") || !strings.HasSuffix(err.Error(), ": "+reason) {
			t.Errorf("%s ended with %v, want a refusal that names document %s and ends with the reason %q", run, err, document, reason)
		}
		if held := stored(); held != source {
			t.Errorf("%s left the keys, versions and updates\n%s\nwant the source's\n%s", run, held, source)
		}
	}
	setCopyTestVersion(t, ctx, database, document, 1, "Notes.\n")
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the copy of a text that a room is made from: %v", err)
	}
	if room, want := readCopyTestRoom(t, ctx, database, document), (copyTestRoom{rows: 1, head: 1, written: 1}); room != want {
		t.Errorf("the document has the room %+v after the copy, want %+v", room, want)
	}
	if count := documentsWithoutRoom(t, ctx, database, opts.CopyID); count != 0 {
		t.Errorf("the copy's record counts %d documents without a room, want none", count)
	}
}
