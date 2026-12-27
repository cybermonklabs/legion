package migrationsoverlay

import (
	"errors"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	kept     = "migrations/0001_a.up.sql"
	replaced = "migrations/0002_b.up.sql"
	hidden   = "migrations/0003_c.up.sql"
	added    = "migrations/0004_d.up.sql"
)

func embedded() fstest.MapFS {
	return fstest.MapFS{
		kept:             {Data: []byte("create table a ();\n"), Mode: 0o444},
		replaced:         {Data: []byte("create table b ();\n"), Mode: 0o444},
		hidden:           {Data: []byte("-- baseline\n"), Mode: 0o444},
		"other/kept.txt": {Data: []byte("kept\n"), Mode: 0o444},
	}
}

func overlayDir(leftOut string) fstest.MapFS {
	return fstest.MapFS{
		"0002_b.up.sql": {Data: []byte("create table b (id int);\n")},
		"0004_d.up.sql": {Data: []byte("create table d ();\n")},
		LeftOut:         {Data: []byte(leftOut)},
	}
}

func layered(t *testing.T) *FS {
	t.Helper()
	overlay, err := New(embedded(), "migrations", overlayDir("0003_c.up.sql\n"))
	if err != nil {
		t.Fatal(err)
	}
	return overlay
}

func TestTheLayeredSetPassesTheFileSystemChecks(t *testing.T) {
	t.Parallel()
	if err := fstest.TestFS(layered(t), kept, replaced, added, "other/kept.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestAnOverlayFileTheEmbedLacksIsAdded(t *testing.T) {
	t.Parallel()
	overlay := layered(t)
	if got, err := fs.ReadFile(overlay, added); err != nil || string(got) != "create table d ();\n" {
		t.Errorf("ReadFile(%s) = %q, %v; want the overlay's text", added, got, err)
	}
	if got, _, _ := overlay.Counts(); got != 1 {
		t.Errorf("added = %d, want 1", got)
	}
}

func TestAnOverlayFileOfAnEmbeddedNameReplacesIt(t *testing.T) {
	t.Parallel()
	overlay := layered(t)
	want := "create table b (id int);\n"
	if got, err := fs.ReadFile(overlay, replaced); err != nil || string(got) != want {
		t.Errorf("ReadFile(%s) = %q, %v; want the overlay's text %q", replaced, got, err, want)
	}
	file, err := overlay.Open(replaced)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got, err := io.ReadAll(file); err != nil || string(got) != want {
		t.Errorf("Open(%s) reads %q, %v; want the overlay's text %q", replaced, got, err, want)
	}
	if _, got, _ := overlay.Counts(); got != 1 {
		t.Errorf("replaced = %d, want 1", got)
	}
}

func TestEachLeftOutNameIsHidden(t *testing.T) {
	t.Parallel()
	overlay := layered(t)
	if _, err := fs.ReadFile(overlay, hidden); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadFile(%s) = %v, want fs.ErrNotExist", hidden, err)
	}
	if _, err := overlay.Open(hidden); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open(%s) = %v, want fs.ErrNotExist", hidden, err)
	}
	if _, err := fs.Stat(overlay, hidden); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat(%s) = %v, want fs.ErrNotExist", hidden, err)
	}
	if _, _, got := overlay.Counts(); got != 1 {
		t.Errorf("hidden = %d, want 1", got)
	}
}

func TestReadDirListsTheLayeredSetSorted(t *testing.T) {
	t.Parallel()
	overlay := layered(t)
	want := []string{"0001_a.up.sql", "0002_b.up.sql", "0004_d.up.sql"}
	entries, err := fs.ReadDir(overlay, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(entries); !slices.Equal(got, want) {
		t.Errorf("ReadDir(migrations) = %v, want %v", got, want)
	}
	dir, err := overlay.Open("migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	listed, err := dir.(fs.ReadDirFile).ReadDir(-1)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(listed); !slices.Equal(got, want) {
		t.Errorf("Open(migrations).ReadDir(-1) = %v, want %v", got, want)
	}
}

func TestGlobAndWalkDirAgreeWithReadDir(t *testing.T) {
	t.Parallel()
	overlay := layered(t)
	want := []string{kept, replaced, added}
	globbed, err := fs.Glob(overlay, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(globbed, want) {
		t.Errorf("Glob(migrations/*.up.sql) = %v, want %v", globbed, want)
	}
	var walked []string
	if err := fs.WalkDir(overlay, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			walked = append(walked, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(walked, want) {
		t.Errorf("WalkDir(migrations) = %v, want %v", walked, want)
	}
}

func TestALeftOutNameTheEmbedLacksIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"0009_missing.up.sql", "../migrations/0001_a.up.sql"} {
		overlay, err := New(embedded(), "migrations", overlayDir(name+"\n"))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("New with the left-out name %s, which the embed's directory lacks, = %v, %v; want a refusal naming it", name, overlay, err)
		}
	}
}

func TestANameTheOverlayBothHoldsAndLeavesOutIsRefused(t *testing.T) {
	t.Parallel()
	overlay, err := New(embedded(), "migrations", overlayDir("0002_b.up.sql\n"))
	if err == nil || !strings.Contains(err.Error(), "0002_b.up.sql") {
		t.Fatalf("New with a name both held and left out = %v, %v; want a refusal naming it", overlay, err)
	}
}

func TestTheDigestCoversTheNamesTheContentsAndTheLeftOutList(t *testing.T) {
	t.Parallel()
	digest := func(dir fstest.MapFS) string {
		t.Helper()
		overlay, err := New(embedded(), "migrations", dir)
		if err != nil {
			t.Fatal(err)
		}
		return overlay.Digest()
	}
	first := digest(overlayDir("0003_c.up.sql 0001_a.up.sql"))
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first) {
		t.Fatalf("digest %q is no SHA-256 in lower-case hex", first)
	}
	if again := digest(overlayDir("0001_a.up.sql\n0003_c.up.sql\n")); again != first {
		t.Errorf("the same left-out names in another order give digest %s, want %s", again, first)
	}
	changed := map[string]fstest.MapFS{
		"a changed text":    overlayDir("0003_c.up.sql 0001_a.up.sql"),
		"a renamed file":    overlayDir("0003_c.up.sql 0001_a.up.sql"),
		"another left-out":  overlayDir("0003_c.up.sql"),
		"a text split anew": overlayDir("0003_c.up.sql 0001_a.up.sql"),
	}
	changed["a changed text"]["0004_d.up.sql"] = &fstest.MapFile{Data: []byte("create table e ();\n")}
	changed["a renamed file"]["0005_d.up.sql"] = changed["a renamed file"]["0004_d.up.sql"]
	delete(changed["a renamed file"], "0004_d.up.sql")
	changed["a text split anew"]["0002_b.up.sql"] = &fstest.MapFile{Data: []byte("create table b (id int);\ncreate")}
	changed["a text split anew"]["0004_d.up.sql"] = &fstest.MapFile{Data: []byte(" table d ();\n")}
	for what, dir := range changed {
		if got := digest(dir); got == first {
			t.Errorf("%s leaves the digest %s", what, got)
		}
	}
}

func names(entries []fs.DirEntry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = entry.Name()
	}
	return out
}
