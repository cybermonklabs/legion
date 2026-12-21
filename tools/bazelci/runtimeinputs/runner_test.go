package runtimeinputs

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const fixtureLDD = "#!/bin/sh\nprintf '%s' \"$FAKE_LDD_OUTPUT\"\n"
const fixtureLDDOutput = "\tlinux-vdso.so.1 (0x00007ffc00000000)\n\tlibfake.so.1 => $ROOT/lib/libfake.so.1 (0x00007f0000000000)\n\t$ROOT/lib/ld-fake.so (0x00007f0000001000)\n"

// fixtureFiles makes the layout of what the browser service hashes and returns its root and a PATH
// of its two program directories. It covers program lookup on that PATH, an ELF program whose
// libraries the stand-in ldd names through a symlink and by the loader's own path, a symlinked
// script, recursive and hidden tree files, names that are not UTF-8, a symlinked file versus a
// symlinked directory, broken links, an empty directory, and hard links within and between two
// trees.
func fixtureFiles(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name, contents string
		mode           os.FileMode
	}{
		{"bin1/ldd", fixtureLDD, 0o755},
		{"bin1/curl", "\x7fELF fake curl\n", 0o755},
		{"bin1/gcc", "gcc\n", 0o755},
		{"bin1/jq", "not executable\n", 0o644},
		{"bin2/jq", "jq\n", 0o755},
		{"lib/libfake.so.1.2", "fake library\n", 0o644},
		{"lib/ld-fake.so", "fake loader\n", 0o755},
		{"tree/git-add", "git-add\n", 0o755},
		{"tree/.hidden", "hidden\n", 0o644},
		{"tree/mergetools/meld", "meld\n", 0o644},
		{"tree/a/b/c/deep", "deep\n", 0o644},
		{"tree/café", "cafe\n", 0o644},
		{"tree/bad\xff", "bad\n", 0o644},
		{"other/description", "Unnamed repository\n", 0o644},
		{"other/info/exclude", "# exclude\n", 0o644},
	} {
		writeFixture(t, root+"/"+file.name, file.contents, file.mode)
	}
	for _, dir := range []string{"bin1/tar", "tree/empty", "other/hooks"} {
		if err := os.MkdirAll(root+"/"+dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{
		{"bin1/cc", "gcc"}, {"lib/libfake.so.1", "libfake.so.1.2"}, {"tree/mergetools/link", "meld"},
		{"tree/linkdir", "mergetools"}, {"tree/broken", "missing"},
	} {
		if err := os.Symlink(link[1], root+"/"+link[0]); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tree/git-commit", "other/hooks/pre-commit.sample"} {
		if err := os.Link(root+"/tree/git-add", root+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_LDD_OUTPUT", strings.ReplaceAll(fixtureLDDOutput, "$ROOT", root))
	return root, root + "/bin1:" + root + "/bin2"
}

func writeFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(contents string) string {
	sum := sha256.Sum256([]byte(contents))
	return hex.EncodeToString(sum[:])
}

func TestTreesAndAnELFProgramMatchPython(t *testing.T) {
	root, path := fixtureFiles(t)
	r := newRunner(path)
	tree, err := r.tree(root + "/tree")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.tree(root + "/other")
	if err != nil {
		t.Fatal(err)
	}
	curl, err := r.executableInputs(root + "/bin1/curl")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		value any
		want  string
	}{
		{"tree", tree, pythonTree},
		{"other", other, pythonOther},
		{"curl", curl, pythonCurl},
	} {
		got, err := inputidentity.Canonical(c.value)
		if err != nil {
			t.Fatal(err)
		}
		if normalized := strings.ReplaceAll(string(got), root, "$ROOT"); normalized != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, normalized, c.want)
		}
	}
}

// A program run through a symlink is keyed by the file the symlink resolves to. A program that is
// not ELF has no libraries, and ldd does not run for it: an ldd that would fail is never asked.
func TestExecutableInputsOfASymlinkedScript(t *testing.T) {
	root, path := fixtureFiles(t)
	t.Setenv("FAKE_LDD_OUTPUT", "\tlibmissing.so.1 => not found\n")
	got, err := newRunner(path).executableInputs(root + "/bin1/cc")
	if err != nil {
		t.Fatal(err)
	}
	if libraries, ok := got["libraries"].(map[string]string); got["bytes"] != sha256Hex("gcc\n") || !ok || len(libraries) != 0 {
		t.Errorf("cc: %#v, want the bytes of gcc, which it links to, and no library", got)
	}
}

func TestUnresolvedLibraryFails(t *testing.T) {
	root, path := fixtureFiles(t)
	t.Setenv("FAKE_LDD_OUTPUT", "\tlibmissing.so.1 => not found\n")
	_, err := newRunner(path).executableInputs(root + "/bin1/curl")
	if err == nil || !strings.Contains(err.Error(), "unresolved runtime library: libmissing.so.1 => not found") {
		t.Fatalf("got %v, want the unresolved library", err)
	}
}

// An ELF program's libraries are resolved with the ldd first on the runner's PATH; with none there,
// the program's inputs are unknown.
func TestAnELFProgramNeedsAnLddOnPath(t *testing.T) {
	root, _ := fixtureFiles(t)
	_, err := newRunner(root + "/bin2").executableInputs(root + "/bin1/curl")
	if err == nil || !strings.Contains(err.Error(), "no ldd on PATH") {
		t.Fatalf("got %v, want the missing ldd", err)
	}
}

func TestLDDNonzeroExitAndMissingResolvedFile(t *testing.T) {
	root, path := fixtureFiles(t)
	writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nexit 1\n", 0o755)
	if _, err := newRunner(path).executableInputs(root + "/bin1/curl"); err != nil {
		t.Fatalf("ldd with no libraries and a nonzero exit: %v", err)
	}
	writeFixture(t, root+"/bin1/ldd", fixtureLDD, 0o755)
	t.Setenv("FAKE_LDD_OUTPUT", "\tlibgone.so => "+root+"/lib/gone (0x1234)\n")
	if _, err := newRunner(path).executableInputs(root + "/bin1/curl"); !os.IsNotExist(err) {
		t.Fatalf("got %v, want the missing library file", err)
	}
}

func TestCachesDigestHardlinksAndLibraries(t *testing.T) {
	root, path := fixtureFiles(t)
	r := newRunner(path)
	for _, dir := range []string{"tree", "other"} {
		if _, err := r.tree(root + "/" + dir); err != nil {
			t.Fatal(err)
		}
	}
	// tree has six distinct files; other adds two, sharing its hook with git-add.
	if len(r.digests) != 8 {
		t.Fatalf("%d digests for the trees, want eight distinct inodes", len(r.digests))
	}
	if _, err := r.executableInputs(root + "/bin1/curl"); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nexit 99\n", 0o755)
	t.Setenv("FAKE_LDD_OUTPUT", "libmissing.so => not found\n")
	cached, err := r.executableInputs(root + "/bin1/curl")
	if err != nil {
		t.Fatalf("cached libraries were resolved again: %v", err)
	}
	if libraries := cached["libraries"].(map[string]string); len(libraries) != 2 {
		t.Errorf("cached libraries replaced: %#v", libraries)
	}
	if len(r.digests) != 11 || len(r.libraries) != 1 {
		t.Errorf("caches: %d digests, %d library sets; want 11 and 1", len(r.digests), len(r.libraries))
	}
}

func TestTreeAbsentEmptyAndSymlinkedRoot(t *testing.T) {
	root, path := fixtureFiles(t)
	r := newRunner(path)
	for _, name := range []string{"missing", "tree/git-add"} {
		got, err := r.tree(root + "/" + name)
		if err != nil || got != nil {
			t.Errorf("tree(%s) = %#v, %v; want null", name, got, err)
		}
	}
	empty, err := r.tree(root + "/tree/empty")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := inputidentity.Canonical(empty); string(got) != "{}" {
		t.Errorf("empty directory = %s, want {}", got)
	}
	if err := os.Symlink("tree", root+"/linked-tree"); err != nil {
		t.Fatal(err)
	}
	plain, err := r.tree(root + "/tree")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := r.tree(root + "/linked-tree")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := inputidentity.Canonical(plain)
	b, _ := inputidentity.Canonical(linked)
	if string(a) != string(b) {
		t.Errorf("symlinked root differs:\n%s\n%s", a, b)
	}
}

func TestLookPath(t *testing.T) {
	root, path := fixtureFiles(t)
	for _, c := range []struct{ name, want string }{
		{"jq", root + "/bin2/jq"}, {"tar", ""}, {"missing", ""}, {"cc", root + "/bin1/cc"},
		{root + "/bin1/jq", ""}, {root + "/bin1/gcc", root + "/bin1/gcc"},
	} {
		if got := lookPath(c.name, path); got != c.want {
			t.Errorf("lookPath(%q) = %q, want %q", c.name, got, c.want)
		}
	}
	if got := lookPath("gcc", ""); got != "" {
		t.Errorf("empty PATH found %q", got)
	}
}

// Python's json.dumps (sort_keys, compact separators, ASCII escapes) of each tree fixtureFiles lays
// out and of its ELF program's executable inputs; only the temporary absolute root has been
// replaced. No digest or projection is computed by the code under test here.
const (
	pythonTree  = `{".hidden":"e084a3683ef795d1cdbf5e9b253f2ca1f783ae0d0d6e47e419acbbc4fc80bbfa","a/b/c/deep":"64896f89fd11190013b70103e603a1c5826e56b7fb7d2197ab279b0690043599","bad\udcff":"1d7a363ce12430881ec56c9cf1409c49c491043618e598c356e2959040872f5a","caf\u00e9":"f6c83e3641a08ec21aebc01296ff12f5a46780f0fbadb1c8101309123b95d2c6","git-add":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","git-commit":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","mergetools/link":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5","mergetools/meld":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5"}`
	pythonOther = `{"description":"699aea17cac71d0302d7979d92197faa9981524f6d2f10d6b7aedd6f55a18cce","hooks/pre-commit.sample":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","info/exclude":"7fe9659aaee5f225c10e7b1625369bfd2d59c82b4d446fb47b5505b8c6b40057"}`
	pythonCurl  = `{"bytes":"07912551645109ad90e181a16be432ba940e6aab1e839850748d04f620a9430d","libraries":{"$ROOT/lib/ld-fake.so":"a7b535ddecc78867166390caf10d3772a3b033a3161bb5703e8b0d6b6d78cc18","$ROOT/lib/libfake.so.1.2":"717e91cb3bfd776bfbd979fabeb2c0a0e5a7d49f1ff35ec8b0713f3cc30032ec"}}`
)
