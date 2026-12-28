package timelinefixture

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// writeStoreFiles writes a filled store's kind of tree under dir: real directories, and each file
// either as itself or, with link, as a link to the file of the same path under target.
func writeStoreFiles(t *testing.T, dir, target string, link bool) {
	t.Helper()
	for path, content := range map[string]string{
		"startup.json":                        `{"Rows":[]}`,
		"backup/.backup":                      "<config/>",
		"backup/data/events/timeline/1.bin":   "rows",
		"backup/metadata/events/timeline.sql": "CREATE TABLE",
		ReceiptFile:                           `{"Seal":""}`,
	} {
		file := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if link {
			if err := os.Symlink(filepath.Join(target, filepath.FromSlash(path)), file); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func digest(t *testing.T, dir string) string {
	t.Helper()
	sum, err := ArchiveDigest(dir)
	if err != nil {
		t.Fatalf("ArchiveDigest(%s): %v", dir, err)
	}
	return sum
}

// A test's runfiles hold the store as links to the build action's files (seen on GitHub Actions in
// run 52387760001): the digest of the links is the digest of the files.
func TestTheArchiveDigestOfLinksToTheStoreIsTheStoresDigest(t *testing.T) {
	files, links := t.TempDir(), t.TempDir()
	writeStoreFiles(t, files, "", false)
	writeStoreFiles(t, links, files, true)
	root := filepath.Join(t.TempDir(), "state_volume_timeline")
	if err := os.Symlink(links, root); err != nil {
		t.Fatal(err)
	}
	want := digest(t, files)
	if got := digest(t, links); got != want {
		t.Errorf("the digest of a tree of links is %s, of its files %s", got, want)
	}
	if got := digest(t, root); got != want {
		t.Errorf("the digest through a link to the tree is %s, of its files %s", got, want)
	}
	if err := os.WriteFile(filepath.Join(files, ReceiptFile), []byte(`{"Seal":"other"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := digest(t, links); got != want {
		t.Errorf("the receipt changed the digest: %s, want %s", got, want)
	}
	if err := os.WriteFile(filepath.Join(files, "backup", ".backup"), []byte("<other/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := digest(t, links); got == want {
		t.Errorf("a changed file left the digest at %s", got)
	}
}

func TestTheArchiveDigestRefusesWhatIsNoFileOrLinkToOne(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, path string){
		"a dangling link": func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(path), "absent"), path); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a directory": func(t *testing.T, path string) {
			if err := os.Symlink(t.TempDir(), path); err != nil {
				t.Fatal(err)
			}
		},
		"a named pipe": func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeStoreFiles(t, dir, "", false)
			plant(t, filepath.Join(dir, "backup", "planted"))
			if sum, err := ArchiveDigest(dir); err == nil {
				t.Fatalf("ArchiveDigest digested %s as %s", name, sum)
			} else if !strings.Contains(err.Error(), "planted") {
				t.Fatalf("ArchiveDigest refused %s without naming it: %v", name, err)
			}
		})
	}
}

// The seal covers each field of the receipt: a receipt with only ReadRows changed, on its own
// store, no longer has its seal.
func TestTheReceiptsSealCoversItsMeasuredFields(t *testing.T) {
	dir := t.TempDir()
	writeStoreFiles(t, dir, "", false)
	receipt := Receipt{ReadRows: 2587865, Peak: 109056286, Refreshes: 9, StoredIssues: 2001, Through: `('2026-12-28 20:35:24.677','','')`, Changes: 3262}
	if err := SealReceipt(dir, &receipt); err != nil {
		t.Fatal(err)
	}
	files := digest(t, dir)
	if got := sealOf(receipt, files); got != receipt.Seal {
		t.Fatalf("the sealed receipt's seal is %s, its fields give %s", receipt.Seal, got)
	}
	for name, change := range map[string]func(*Receipt){
		"ReadRows":      func(r *Receipt) { r.ReadRows++ },
		"Peak":          func(r *Receipt) { r.Peak++ },
		"Refreshes":     func(r *Receipt) { r.Refreshes++ },
		"StoredIssues":  func(r *Receipt) { r.StoredIssues++ },
		"Through":       func(r *Receipt) { r.Through += " " },
		"Changes":       func(r *Receipt) { r.Changes++ },
		"ChangesAgedBy": func(r *Receipt) { r.ChangesAgedBy = "744h0m0s" },
	} {
		changed := receipt
		change(&changed)
		if got := sealOf(changed, files); got == receipt.Seal {
			t.Errorf("a receipt with %s changed keeps the seal %s", name, got)
		}
	}
}
