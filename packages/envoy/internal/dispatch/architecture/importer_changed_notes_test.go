package architecture

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func numberedNotes(from, to int) map[string]string {
	files := map[string]string{}
	for i := from; i < to; i++ {
		files[fmt.Sprintf("part-%04d.md", i)] = fmt.Sprintf("---\ntitle: Part %d\n---\nPart %d.\n", i, i)
	}
	return files
}

func requireSnapshot(t *testing.T, database *store.Store, commit string, want map[string]string) {
	t.Helper()
	var got map[string]string
	if err := database.Pool.QueryRow(context.Background(),
		`select files from architecture_snapshots where project_key = 'CORE' and commit = $1`, commit).Scan(&got); err != nil {
		t.Fatalf("read the snapshot of %s: %v", commit, err)
	}
	either := maps.Clone(want)
	maps.Copy(either, got)
	for _, name := range slices.Sorted(maps.Keys(either)) {
		if got[name] != want[name] {
			t.Errorf("the snapshot of %s holds %s as %q, want %q", commit, name, got[name], want[name])
		}
	}
}

func TestAnImportReadsOnlyTheNotesWhoseBlobChanged(t *testing.T) {
	t.Parallel()
	const count = 80
	ctx := context.Background()
	fake := &fakeSource{t: t, files: numberedNotes(0, count)}
	importer, database := newImporterFixture(t, fake)
	if first := syncCore(ctx, importer); first.err != nil {
		t.Fatalf("the first import: %v", first.err)
	}
	for _, step := range []struct {
		what, commit string
		change       func(files map[string]string)
	}{
		{"one changed note", commitTwo, func(files map[string]string) {
			files["part-0007.md"] = "---\ntitle: Seven\n---\nSeven, changed.\n"
		}},
		{"one note in place of another", commitThree, func(files map[string]string) {
			delete(files, "part-0008.md")
			maps.Copy(files, numberedNotes(count, count+1))
		}},
	} {
		files := maps.Clone(fake.files)
		step.change(files)
		trees, blobs := fake.reads()
		fake.commit, fake.files = step.commit, files
		if synced := syncCore(ctx, importer); synced.err != nil {
			t.Fatalf("the import of %s: %v", step.what, synced.err)
		}
		requireSnapshot(t, database, step.commit, files)
		if got := len(componentRows(t, database)); got != count {
			t.Errorf("%d components after %s, want %d", got, step.what, count)
		}
		requireReadsSince(t, fake, fmt.Sprintf("the import of %s among %d", step.what, count), trees, blobs, 2, 1)
	}
}

func TestAnImportWithNoStoredSnapshotReadsEveryNote(t *testing.T) {
	t.Parallel()
	const count = 80
	fake := &fakeSource{t: t, files: numberedNotes(0, count)}
	importer, database := newImporterFixture(t, fake)
	if first := syncCore(context.Background(), importer); first.err != nil {
		t.Fatalf("the first import: %v", first.err)
	}
	requireReadsSince(t, fake, "the first import of a source", 0, 0, 2, count)
	requireSnapshot(t, database, commitOne, fake.files)
}

func TestASetThatGrowsPastItsLimitAfterAGoodImportIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: numberedNotes(0, 2)}
	importer, database := newImporterFixture(t, fake)
	if first := syncCore(ctx, importer); first.err != nil {
		t.Fatalf("the first import: %v", first.err)
	}
	before := componentRows(t, database)
	trees, blobs := fake.reads()

	fake.commit, fake.files = commitTwo, numberedNotes(0, notes.MaxFiles+1)
	grown := syncCore(ctx, importer)
	requireReadsSince(t, fake, "the import of a set over its limit", trees, blobs, 2, 0)
	want := fmt.Sprintf("set too large: %s holds %d files (limit %d)", SourceDir, notes.MaxFiles+1, notes.MaxFiles)
	if grown.err == nil || grown.lastError != want {
		t.Errorf("the import of a set over its limit = last_error %q, %v; want %q", grown.lastError, grown.err, want)
	}
	if kind := recordedKind(t, database); kind != failedSetSize {
		t.Errorf("the refusal is recorded as %q, want %q", kind, failedSetSize)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Errorf("the refused set changed the components to %v, want %v", got, before)
	}
}
