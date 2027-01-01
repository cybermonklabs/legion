package docs

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newHeldCompactionDocument(t *testing.T) (*store.Store, *PgVersioned, string) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "one")
	writer := newProofHistory(t, 101)
	appendUpdates(t, versioned, artifactID,
		writer.write("one\n"), writer.write("one\n\ntwo\n"), writer.write("three\n"),
		writer.write("three\n\nfour\n"), writer.write("five\n"))
	ageUpdatesThrough(t, database, artifactID, 4, time.Hour)
	return database, versioned, artifactID
}

func writeRoomRows(t *testing.T, service *Service, artifactID string) int64 {
	t.Helper()
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	editLiveTree(t, service, artifactID, appendBlocks(t, "Third.\n"))
	waitForLandedAppends(t, service, artifactID)
	rows := storedRows(t, service.store, artifactID)
	if len(rows) < 3 {
		t.Fatalf("the room stored %d rows, want at least the seed and two edits", len(rows))
	}
	return rows[len(rows)-2].version
}

const everyVersion int64 = math.MaxInt64

func ageUpdatesThrough(t *testing.T, database *store.Store, artifactID string, through int64, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update doc_updates set created_at = now() - make_interval(secs => $3) where artifact_id = $1 and version <= $2
	`, artifactID, through, age.Seconds()); err != nil {
		t.Fatalf("age document updates: %v", err)
	}
}

func compactUnderTail(t *testing.T, versioned *PgVersioned, artifactID string) compactResult {
	t.Helper()
	result, err := versioned.compactRoom(context.Background(), artifactID, tailRule, true)
	if err != nil {
		t.Fatalf("compact the document: %v", err)
	}
	return result
}

func compactAged(t *testing.T, versioned *PgVersioned, database *store.Store, artifactID string) compactResult {
	t.Helper()
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	return compactUnderTail(t, versioned, artifactID)
}

type compacted struct {
	done   chan struct{}
	result compactResult
	err    error
}

func (c *compacted) returned() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *compacted) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, c.done)
}

type updateRow struct {
	version        int64
	xmin           string
	update         []byte
	contentChanged bool
}

func storedRows(t *testing.T, database *store.Store, artifactID string) []updateRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select version, xmin::text, update, content_changed from doc_updates where artifact_id = $1 order by version
	`, artifactID)
	if err != nil {
		t.Fatalf("read document rows: %v", err)
	}
	defer rows.Close()
	var stored []updateRow
	for rows.Next() {
		var row updateRow
		if err := rows.Scan(&row.version, &row.xmin, &row.update, &row.contentChanged); err != nil {
			t.Fatalf("scan document row: %v", err)
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document rows: %v", err)
	}
	return stored
}

func requireRowsAsStored(t *testing.T, database *store.Store, artifactID string, want []updateRow) {
	t.Helper()
	got := storedRows(t, database, artifactID)
	if len(got) != len(want) {
		t.Fatalf("the document holds %d rows, want the %d stored", len(got), len(want))
	}
	for index := range want {
		if !sameRow(got[index], want[index]) {
			t.Fatalf("row %d is version %d under %s, want version %d under %s as stored", index, got[index].version, got[index].xmin, want[index].version, want[index].xmin)
		}
	}
}

func requireCompactedFrom(t *testing.T, database *store.Store, artifactID string, before []updateRow, foldPoint, cursor int64) []updateRow {
	t.Helper()
	contentChanged := false
	var newer []updateRow
	for _, row := range before {
		if row.version <= foldPoint {
			contentChanged = contentChanged || (row.version > cursor && row.contentChanged)
		} else {
			newer = append(newer, row)
		}
	}
	got := storedRows(t, database, artifactID)
	if len(got) != 1+len(newer) || got[0].version != foldPoint {
		t.Fatalf("the document holds rows %v, want the fold point %d and the %d rows above it", rowVersions(got), foldPoint, len(newer))
	}
	if got[0].contentChanged != contentChanged {
		t.Fatalf("the folded row's content_changed = %v, want %v for cursor %d", got[0].contentChanged, contentChanged, cursor)
	}
	for index, row := range newer {
		if !sameRow(got[index+1], row) {
			t.Fatalf("row %d was rewritten: version %d under %s, want version %d under %s as written", row.version, got[index+1].version, got[index+1].xmin, row.version, row.xmin)
		}
	}
	return got
}

func sameRow(a, b updateRow) bool {
	return a.version == b.version && a.xmin == b.xmin && a.contentChanged == b.contentChanged && bytes.Equal(a.update, b.update)
}

func rowVersions(rows []updateRow) []int64 {
	versions := make([]int64, 0, len(rows))
	for _, row := range rows {
		versions = append(versions, row.version)
	}
	return versions
}

func storedReading(t *testing.T, versioned *PgVersioned, artifactID string) string {
	t.Helper()
	loaded := loadDocument(t, versioned, artifactID)
	if loaded.Doc == nil {
		return ""
	}
	return docMarkdown(loaded.Doc) + "\n" + rawReading(t, loaded.Doc)
}

func settlementCursor(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((
			select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1
		), 0)
	`, artifactID).Scan(&cursor); err != nil {
		t.Fatalf("read the settlement cursor: %v", err)
	}
	return cursor
}

func holdDocumentLock(t testing.TB, database *store.Store, artifactID string) (unlock func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection that holds the document's lock: %v", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, artifactID); err != nil {
		conn.Release()
		t.Fatalf("take the document's session lock: %v", err)
	}
	unlock = sync.OnceFunc(func() {
		defer conn.Release()
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock(hashtext($1))`, artifactID); err != nil {
			t.Errorf("release the document's session lock: %v", err)
		}
	})
	testcleanup.Add(t, unlock)
	return unlock
}

func storeAgedRows(t *testing.T, database *store.Store, rows int, age time.Duration) string {
	t.Helper()
	artifactID := createDocument(t, database, "aged")
	versioned := NewPgVersioned(database)
	writer := newProofHistory(t, 101)
	for index := range rows {
		appendUpdates(t, versioned, artifactID, writer.write(fmt.Sprintf("Row %d.\n", index)))
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, age)
	return artifactID
}
