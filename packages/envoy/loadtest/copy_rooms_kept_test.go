package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// roomsKeptText opens with a block of HTML, which the parser refuses, though a stored version can hold one.
const roomsKeptText = "<!-- quokkaroom -->\n\nAfter RFU-2.\n"

type roomsKeptCopy struct {
	*testing.T
	database  *store.Store
	opts      copyOptions
	documents int
}

// openRoomsKeptCopy writes three specs, each of which names another's issue, so each replica's text
// differs from its source's. The parser refuses the text of RFU-1 alone.
func openRoomsKeptCopy(t *testing.T) roomsKeptCopy {
	t.Helper()
	c := roomsKeptCopy{T: t, database: storetest.Open(t), opts: copyOptions{
		CopyID: "rooms-kept", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: t.TempDir(),
	}}
	writeSmallCopySource(t, c.database, "RFU", 3)
	for key, markdown := range map[string]string{"RFU-1": roomsKeptText, "RFU-2": "# Spec\n\nAfter RFU-1.\n", "RFU-3": "# Spec\n\nAfter RFU-2.\n"} {
		tag, err := c.database.Pool.Exec(t.Context(), `update artifact_versions v set markdown = $2::text, size = octet_length($2::text) from artifacts a
			where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, key, markdown)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write the text of %s: %d versions, %v; want its one version", key, tag.RowsAffected(), err)
		}
	}
	c.read(`select count(*) from artifacts where kind = 'doc'`, &c.documents)
	return c
}

func (c roomsKeptCopy) exec(sql string) {
	c.Helper()
	if _, err := c.database.Pool.Exec(c.Context(), sql); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
}

func (c roomsKeptCopy) read(sql string, into ...any) {
	c.Helper()
	if err := c.database.Pool.QueryRow(c.Context(), sql).Scan(into...); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
}

func (c roomsKeptCopy) room(key string) string {
	c.Helper()
	var room string
	if err := c.database.Pool.QueryRow(c.Context(), `select coalesce(string_agg(encode(u.update, 'escape'), ' ' order by u.version), '')
		from doc_updates u join artifacts a on a.id = u.artifact_id where a.is_primary and a.issue_key = $1`, key).Scan(&room); err != nil {
		c.Fatalf("read the room of %s: %v", key, err)
	}
	if room == "" {
		c.Fatalf("the spec of %s holds no room", key)
	}
	return room
}

// ends runs the copy to its end. Its record and copy.json then count the refused document of both replicas.
func (c roomsKeptCopy) ends(run string) (logged string) {
	c.Helper()
	rec, logged, err := copyWithLog(c.T, c.database, c.opts)
	if err != nil {
		c.Fatalf("%s ended with %v", run, err)
	}
	stored, err := readCopyRecordFile(c.opts.OutDir)
	if err != nil {
		c.Fatal(err)
	}
	want := &copyRoomsKept{Documents: 2, Refusals: map[string]int64{pmdoc.ErrBlockHTML.Error(): 2}}
	if !reflect.DeepEqual(rec.RoomsKept, want) {
		c.Errorf("%s records the rooms kept as %+v, want %+v", run, rec.RoomsKept, want)
	}
	if !reflect.DeepEqual(stored.RoomsKept, want) {
		c.Errorf("%s writes the rooms kept to copy.json as %+v, want %+v", run, stored.RoomsKept, want)
	}
	return logged
}

func (c roomsKeptCopy) requireLines(run, logged string) {
	c.Helper()
	for r := 1; r < c.opts.Multiple; r++ {
		if line := fmt.Sprintf("replica %d: 1 of its %d documents keep the room of their source, since the parser refuses their text (1: %v)\n", r, c.documents, pmdoc.ErrBlockHTML); !strings.Contains(logged, line) {
			c.Errorf("%s logs\n%s\nwant the line %q", run, logged, line)
		}
	}
}

func (c roomsKeptCopy) requireComplete(of string) {
	c.Helper()
	if _, err := copyDatabase(c.Context(), newStoreTestCopyTarget(c.T, c.database), copyOptions{CheckComplete: true, CopyID: c.opts.CopyID}); err != nil {
		c.Errorf("copy -check-complete on %s = %v, want nil", of, err)
	}
}

// TestARefusedDocumentKeepsItsSourcesRoomInEachReplica copies a refused text beside two that the parser
// reads. The copy ends, and each replica of the refused one holds its source's room byte for byte, while
// those of the others hold rooms that name the replica's own issues. The log and the records name the
// refusal and the count, and neither the document nor a word of it. -check-complete takes this copy, and
// one whose shards recorded no count, as a program without the count leaves them.
//
//nolint:paralleltest // The test reads the copy's log on os.Stderr.
func TestARefusedDocumentKeepsItsSourcesRoomInEachReplica(t *testing.T) {
	c := openRoomsKeptCopy(t)
	refused := c.room("RFU-1")
	var document string
	c.read(`select id::text from artifacts where issue_key = 'RFU-1' and is_primary`, &document)

	logged := c.ends("the copy")
	c.requireLines("the copy", logged)
	for r := 1; r < c.opts.Multiple; r++ {
		if key := replicaKey(t, "RFU-1", 3, r); c.room(key) != refused {
			t.Errorf("%s, a replica of the refused text, holds another room than its source", key)
		}
		for key, named := range map[string]string{"RFU-2": "RFU-1", "RFU-3": "RFU-2"} {
			key, named = replicaKey(t, key, 3, r), replicaKey(t, named, 3, r)
			if room := c.room(key); !strings.Contains(room, named) {
				t.Errorf("%s holds a room that does not name %s, as its text does: %q", key, named, room)
			}
		}
	}

	stored, err := os.ReadFile(filepath.Join(c.opts.OutDir, copyRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	var recorded string
	c.read(`select string_agg(record::text, ' ') from public.loadtest_copy_progress where step = 'rooms shard'`, &recorded)
	for where, held := range map[string]string{"the log": logged, "copy.json": string(stored), "the shards' record": recorded} {
		for _, told := range []string{"quokkaroom", document, copyReplicaUUID(document, 1), copyReplicaUUID(document, 2)} {
			if strings.Contains(held, told) {
				t.Errorf("%s holds %s, of the refused document", where, told)
			}
		}
	}

	c.requireComplete("the finished copy")
	c.ends("the finished copy, run again,")
	c.exec(`update public.loadtest_copy_progress set record = null where step = 'rooms shard'`)
	c.requireComplete("a finished copy whose shards recorded no count")
}

// TestAStopAmongTheRoomShardsLosesNoRefusedDocument stops a copy at its first shard of rooms, by an error
// of the database, which no refusal is, and writes the shards of replica 1 up to the refused document's.
// The second start skips them, and counts as a copy without a stop does.
//
//nolint:paralleltest // The test reads the copy's log on os.Stderr.
func TestAStopAmongTheRoomShardsLosesNoRefusedDocument(t *testing.T) {
	c := openRoomsKeptCopy(t)
	progress := copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}
	if err := progress.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> 'rooms shard')`)
	if _, _, err := copyWithLog(t, c.database, c.opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the copy to stop at its first shard of rooms ended with %v", err)
	}
	c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)

	mp := &copyMultiplier{db: c.database, progress: progress}
	var last int
	c.read(`select get_byte(uuid_send(id), 0) from artifacts where issue_key = 'RFU-1' and is_primary`, &last)
	for shard := range last + 1 {
		if err := mp.roomShard(t.Context(), 1, shard); err != nil {
			t.Fatalf("shard %02x of replica 1: %v", shard, err)
		}
	}
	var written, counted int
	c.read(`select count(*), count(record) from public.loadtest_copy_progress where step = 'rooms shard'`, &written, &counted)
	if written != last+1 || counted != 1 {
		t.Fatalf("the stopped copy holds %d shards of rooms, %d with a count; want %d and the refused document's", written, counted, last+1)
	}

	c.requireLines("the second start", c.ends("the second start"))
}

func TestARefusedTextIsCountedByAFixedWord(t *testing.T) {
	t.Parallel()
	_, refusal := docs.CopySeedUpdate(roomsKeptText)
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a text that the parser refuses", refusal, pmdoc.ErrBlockHTML.Error()},
		{"a panic of the parser", fmt.Errorf("%w: reading markdown: quokka prose", pmdoc.ErrPanic), "panic"},
		{"an error of no class", errors.New("quokka prose"), copyRoomOtherRefusal},
	} {
		if got := copyRoomRefusal(c.err); got != c.want {
			t.Errorf("%s, %v, is counted as %q, want %q", c.name, c.err, got, c.want)
		}
	}
}

func TestTheCopysLogNamesOnlyTheTypeOfAPanicsValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		value any
		want  string
	}{
		{"quokka prose", "string"},
		{errors.New("quokka prose"), "*errors.errorString"},
	} {
		var logged bytes.Buffer
		slog.New(copyLogHandler(&logged)).Error("pmdoc: reading markdown panicked", "panic", c.value, "stack", "goroutine 7")
		line := logged.String()
		if strings.Contains(line, "quokka") || !strings.Contains(line, `msg="pmdoc: reading markdown panicked" panic=`+c.want+` stack="goroutine 7"`) {
			t.Errorf("a panic with a %T logs %q, want its type %s and not its words", c.value, line, c.want)
		}
	}
}
