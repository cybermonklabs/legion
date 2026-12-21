package storetest

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Open's store declares the largest schema version (declaresEveryVersion), so a test writes a
// document whatever its read floor, as a process of this release does, and so does a second
// process on it (SecondProcess); OpenWith's store declares what its options name: none where they
// name none, 19 where they name 19, and the storage guard refuses each of those a write to a
// document whose read floor is 20.
//
// Negative control: Open with no declaration of its own fails the row at Open's write.
func TestOpenDeclaresEveryVersionAndOpenWithWhatItIsGiven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	write := func(t *testing.T, database *store.Store) (string, error) {
		t.Helper()
		var declared *string
		if err := database.Pool.QueryRow(ctx, `select current_setting('`+store.SchemaVersionSetting+`', true)`).Scan(&declared); err != nil {
			t.Fatalf("read %s: %v", store.SchemaVersionSetting, err)
		}
		var document string
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('GUARD', 'Guarded', 'alice')`,
			`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('GUARD', 'floored', 'floored.md', 'doc', '{"kind":"user","id":"alice"}')`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("seed the floored document: %v", err)
			}
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into document_read_floors (artifact_id, read_version)
			select id, 20 from artifacts where slug = 'floored' returning artifact_id::text
		`).Scan(&document); err != nil {
			t.Fatalf("give the document its read floor: %v", err)
		}
		_, err := database.Pool.Exec(ctx, `insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x01')`, document)
		if declared == nil {
			return "none", err
		}
		return *declared, err
	}
	refused := func(err error) bool {
		var refusal *pgconn.PgError
		return errors.As(err, &refusal) && refusal.Code == store.StorageGuardRefused
	}

	opened := Open(t)
	if declared, err := write(t, opened); declared != strconv.Itoa(math.MaxInt32) || err != nil {
		t.Errorf("Open's store declares %s and its write to a document whose read floor is 20 answered %v; want %d and the write stored",
			declared, err, math.MaxInt32)
	}
	var second string
	if err := SecondProcess(t, opened).Pool.QueryRow(ctx, `select current_setting('`+store.SchemaVersionSetting+`')`).Scan(&second); err != nil || second != strconv.Itoa(math.MaxInt32) {
		t.Errorf("a second process on Open's clone declares %q (%v), want %d", second, err, math.MaxInt32)
	}
	for _, opened := range []struct {
		name, want string
		opts       []store.OpenOption
	}{
		{"OpenWith of no option", "none", nil},
		{"OpenWith of version 19", "19", []store.OpenOption{store.WithSchemaVersion(19)}},
	} {
		if declared, err := write(t, OpenWith(t, opened.opts...)); declared != opened.want || !refused(err) {
			t.Errorf("%s declares %s and its write to a document whose read floor is 20 answered %v; want %s and the storage guard's refusal (%s)",
				opened.name, declared, err, opened.want, store.StorageGuardRefused)
		}
	}
}
