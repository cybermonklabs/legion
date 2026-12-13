package runtimeinputs

import (
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const fixtureGCC = `#!/bin/sh
case "$1" in
-xc)
  [ "$*" = "-xc -E -v /dev/null" ] && [ "$LC_ALL" = C ] || exit 2
  printf '%s\n' "${FAKE_GCC_HEADERS-#include <...> search starts here:
End of search list.}" >&2
  exit "${FAKE_GCC_HEADER_EXIT:-0}"
  ;;
-print-prog-name=cc1) printf '%s\n' "$FAKE_GCC_DIR/cc1" ;;
-print-prog-name=lto1) printf '%s\n' "$FAKE_GCC_DIR" ;;
-print-file-name=crtbegin.o) printf '%s\n' "$FAKE_GCC_DIR/link-crtbegin.o" ;;
-print-file-name=crtbeginS.o) printf '%s\n' "$FAKE_GCC_DIR/missing/crtbeginS.o" ;;
-print-file-name=crtendS.o) printf '%s\n' "$FAKE_GCC_DIR/sub/../crtendS.o" ;;
-print-file-name=libgcc.a) printf '%s\n' "$FAKE_GCC_DIR/libgcc.a" ;;
-print-file-name=liblto_plugin.so) printf '%s\n' "$FAKE_GCC_DIR/liblto_plugin.so" ;;
*) printf '%s\n' "${1#*=}" ;;
esac
`

const fixtureGit = "#!/bin/sh\nprintf '%s\\n' \"$FAKE_GIT_EXEC_PATH\"\n"
const fixtureLDD = "#!/bin/sh\nprintf '%s' \"$FAKE_LDD_OUTPUT\"\n"
const fixtureLDDOutput = "\tlinux-vdso.so.1 (0x00007ffc00000000)\n\tlibfake.so.1 => $ROOT/lib/libfake.so.1 (0x00007f0000000000)\n\t$ROOT/lib/ld-fake.so (0x00007f0000001000)\n"

// fixtureRunner makes the exact layout the Python encoder read for pythonRunner. It covers
// executable lookup, the compiler's absolute, PATH and absent paths, symlinks followed before
// "..", shared libraries and their symlinks, recursive and hidden tree files, a symlinked file
// versus a symlinked directory, broken links, and hard links within and between the Git trees.
func fixtureRunner(t *testing.T) (string, Host) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name, contents string
		mode           os.FileMode
	}{
		{"bin1/gcc", fixtureGCC, 0o755},
		{"bin1/git", fixtureGit, 0o755},
		{"bin1/ldd", fixtureLDD, 0o755},
		{"bin1/curl", "\x7fELF fake curl\n", 0o755},
		{"bin1/jq", "not executable\n", 0o644},
		{"bin2/jq", "jq\n", 0o755},
		{"bin2/collect2", "collect2\n", 0o755},
		{"gcc/cc1", "cc1\n", 0o755},
		{"gcc/crtbegin.o", "crtbegin\n", 0o644},
		{"gcc/crtendS.o", "lexical\n", 0o644},
		{"gcc/deep/crtendS.o", "physical\n", 0o644},
		{"gcc/libgcc.a", "!<arch>\n", 0o644},
		{"gcc/liblto_plugin.so", "\x7fELF fake plugin\n", 0o755},
		{"lib/libfake.so.1.2", "fake library\n", 0o644},
		{"lib/ld-fake.so", "fake loader\n", 0o755},
		{"helpers/git-add", "git-add\n", 0o755},
		{"helpers/.hidden", "hidden\n", 0o644},
		{"helpers/mergetools/meld", "meld\n", 0o644},
		{"helpers/a/b/c/deep", "deep\n", 0o644},
		{"helpers/café", "cafe\n", 0o644},
		{"helpers/bad\xff", "bad\n", 0o644},
		{"templates/description", "Unnamed repository\n", 0o644},
		{"templates/info/exclude", "# exclude\n", 0o644},
	} {
		writeFixture(t, root+"/"+file.name, file.contents, file.mode)
	}
	for _, dir := range []string{"bin1/tar", "gcc/deep/inner", "helpers/empty", "templates/hooks", "work"} {
		if err := os.MkdirAll(root+"/"+dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{
		{"bin1/cc", "gcc"}, {"gcc/link-crtbegin.o", "crtbegin.o"}, {"gcc/sub", "deep/inner"},
		{"lib/libfake.so.1", "libfake.so.1.2"}, {"helpers/mergetools/link", "meld"},
		{"helpers/linkdir", "mergetools"}, {"helpers/broken", "missing"},
	} {
		if err := os.Symlink(link[1], root+"/"+link[0]); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"helpers/git-commit", "templates/hooks/pre-commit.sample"} {
		if err := os.Link(root+"/helpers/git-add", root+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	host := Host{Path: root + "/bin1:" + root + "/bin2", GitTemplateDir: root + "/templates", Machine: "x86_64"}
	t.Setenv("PATH", host.Path)
	t.Setenv("FAKE_GIT_EXEC_PATH", root+"/helpers")
	t.Setenv("FAKE_GCC_DIR", root+"/gcc")
	t.Setenv("FAKE_LDD_OUTPUT", strings.ReplaceAll(fixtureLDDOutput, "$ROOT", root))
	t.Chdir(root + "/work")
	return root, host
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

func TestRunnerMatchesPython(t *testing.T) {
	root, host := fixtureRunner(t)
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	got, err := inputidentity.Canonical(value)
	if err != nil {
		t.Fatal(err)
	}
	if normalized := strings.ReplaceAll(string(got), root, "$ROOT"); normalized != pythonRunner {
		t.Errorf("runner value:\n got %s\nwant %s", normalized, pythonRunner)
	}
}

func TestRunnerWithNoToolsMatchesPython(t *testing.T) {
	root, host := fixtureRunner(t)
	host.Path = root + "/empty-path"
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	got, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	const want = "v1:sha256:bc7675692750f261b5a6be91a1df1b863be89760095ccd6cbb32b6e9f18cfb66"
	if got != want {
		t.Errorf("runner identity %s, want Python's %s", got, want)
	}
}

func TestRunnerCompilerHeaderIdentity(t *testing.T) {
	identity := func(t *testing.T, host Host) string {
		t.Helper()
		value, err := Runner(host)
		if err != nil {
			t.Fatal(err)
		}
		id, err := inputidentity.Identity(value)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	search := func(t *testing.T, roots ...string) {
		t.Helper()
		t.Setenv("FAKE_GCC_HEADERS", "#include <...> search starts here:\n \n "+strings.Join(roots, "\n ")+"\nEnd of search list.")
	}
	t.Run("external directory symlink", func(t *testing.T) {
		root, host := fixtureRunner(t)
		writeFixture(t, root+"/outside/header.h", "before\n", 0o644)
		if err := os.Mkdir(root+"/include", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../outside", root+"/include/linked"); err != nil {
			t.Fatal(err)
		}
		search(t, root+"/include")
		before := identity(t, host)
		writeFixture(t, root+"/outside/header.h", "after\n", 0o644)
		if before == identity(t, host) {
			t.Fatal("changing a header reached through a directory symlink did not change the identity")
		}
	})
	t.Run("search order", func(t *testing.T) {
		root, host := fixtureRunner(t)
		for _, dir := range []string{"first", "second"} {
			writeFixture(t, root+"/"+dir+"/header.h", "same bytes\n", 0o644)
		}
		search(t, root+"/first", root+"/second")
		before := identity(t, host)
		search(t, root+"/second", root+"/first")
		if before == identity(t, host) {
			t.Fatal("swapping search roots did not change the identity")
		}
	})
	t.Run("absent empty and populated", func(t *testing.T) {
		root, host := fixtureRunner(t)
		search(t, root+"/include")
		absent := identity(t, host)
		if err := os.Mkdir(root+"/include", 0o755); err != nil {
			t.Fatal(err)
		}
		empty := identity(t, host)
		writeFixture(t, root+"/include/header.h", "present\n", 0o644)
		populated := identity(t, host)
		if absent == empty || absent == populated || empty == populated {
			t.Fatal("absent, empty and populated roots must have distinct identities")
		}
	})
	t.Run("cycle and file symlink", func(t *testing.T) {
		root, host := fixtureRunner(t)
		writeFixture(t, root+"/include/header.h", "before\n", 0o644)
		for _, link := range [][2]string{{"include/loop", "."}, {"include/alias.h", "header.h"}} {
			if err := os.Symlink(link[1], root+"/"+link[0]); err != nil {
				t.Fatal(err)
			}
		}
		search(t, root+"/include")
		before := identity(t, host)
		writeFixture(t, root+"/include/header.h", "after\n", 0o644)
		if before == identity(t, host) {
			t.Fatal("a cycle hid a reachable header")
		}
	})
	t.Run("unreadable directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory mode bits")
		}
		root, host := fixtureRunner(t)
		writeFixture(t, root+"/include/private/header.h", "private\n", 0o644)
		search(t, root+"/include")
		if err := os.Chmod(root+"/include/private", 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(root+"/include/private", 0o755) })
		if _, err := Runner(host); !os.IsPermission(err) {
			t.Fatalf("unreadable directory: got %v, want permission error", err)
		}
	})
	t.Run("probe output", func(t *testing.T) {
		_, host := fixtureRunner(t)
		t.Setenv("LC_ALL", "not-C")
		valid := identity(t, host)
		for _, text := range []string{"", "End of search list.", "#include <...> search starts here:\n"} {
			t.Setenv("FAKE_GCC_HEADERS", text)
			if _, err := Runner(host); err == nil {
				t.Errorf("malformed search list %q accepted", text)
			}
		}
		search(t)
		if valid != identity(t, host) {
			t.Fatal("blank lines in an empty search list changed the identity")
		}
		t.Setenv("FAKE_GCC_HEADER_EXIT", "1")
		if _, err := Runner(host); err == nil {
			t.Fatal("failed GCC probe accepted")
		}
	})
}

func TestUnresolvedLibraryFails(t *testing.T) {
	_, host := fixtureRunner(t)
	t.Setenv("FAKE_LDD_OUTPUT", "\tlibmissing.so.1 => not found\n")
	_, err := Runner(host)
	if err == nil || !strings.Contains(err.Error(), "unresolved runtime library: libmissing.so.1 => not found") {
		t.Fatalf("got %v, want the unresolved library", err)
	}
}

func TestLDDNonzeroExitAndMissingResolvedFile(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/bin1/ldd", "#!/bin/sh\nexit 1\n", 0o755)
	if _, err := Runner(host); err != nil {
		t.Fatalf("ldd with no libraries and a nonzero exit: %v", err)
	}
	writeFixture(t, root+"/bin1/ldd", fixtureLDD, 0o755)
	t.Setenv("FAKE_LDD_OUTPUT", "\tlibgone.so => "+root+"/lib/gone (0x1234)\n")
	if _, err := Runner(host); !os.IsNotExist(err) {
		t.Fatalf("got %v, want the missing library file", err)
	}
}

func TestCachesDigestHardlinksAndLibraries(t *testing.T) {
	root, host := fixtureRunner(t)
	r := &runner{host: host, digests: map[fileKey]fileDigest{}, libraries: map[string]map[string]string{}, hash: sha256.New(), buf: make([]byte, 1024)}
	for _, dir := range []string{"helpers", "templates"} {
		if _, err := r.tree(root + "/" + dir); err != nil {
			t.Fatal(err)
		}
	}
	// The helpers have six distinct files; templates add two, sharing their hook with git-add.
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
	root, host := fixtureRunner(t)
	r := &runner{host: host, digests: map[fileKey]fileDigest{}, hash: sha256.New(), buf: make([]byte, 1024)}
	for _, name := range []string{"missing", "helpers/git-add"} {
		got, err := r.tree(root + "/" + name)
		if err != nil || got != nil {
			t.Errorf("tree(%s) = %#v, %v; want null", name, got, err)
		}
	}
	empty, err := r.tree(root + "/helpers/empty")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := inputidentity.Canonical(empty); string(got) != "{}" {
		t.Errorf("empty directory = %s, want {}", got)
	}
	if err := os.Symlink("helpers", root+"/linked-helpers"); err != nil {
		t.Fatal(err)
	}
	plain, err := r.tree(root + "/helpers")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := r.tree(root + "/linked-helpers")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := inputidentity.Canonical(plain)
	b, _ := inputidentity.Canonical(linked)
	if string(a) != string(b) {
		t.Errorf("symlinked root differs:\n%s\n%s", a, b)
	}
}

func TestLookupAndKernelMachine(t *testing.T) {
	root, host := fixtureRunner(t)
	for _, c := range []struct{ name, want string }{
		{"jq", root + "/bin2/jq"}, {"tar", ""}, {"missing", ""}, {"cc", root + "/bin1/cc"},
		{root + "/bin1/jq", ""}, {root + "/bin1/gcc", root + "/bin1/gcc"},
	} {
		if got := lookPath(c.name, host.Path); got != c.want {
			t.Errorf("lookPath(%q) = %q, want %q", c.name, got, c.want)
		}
	}
	if got := lookPath("gcc", ""); got != "" {
		t.Errorf("empty PATH found %q", got)
	}
	// uname has to run on the real PATH, not the fixture's deliberately absent uname.
	uname, err := exec.Command("/usr/bin/uname", "-m").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", "")
	current, err := CurrentHost()
	if err != nil {
		t.Fatal(err)
	}
	if current.Machine != strings.TrimSpace(string(uname)) || current.Path != host.Path || current.GitTemplateDir != "" {
		t.Errorf("CurrentHost = %+v, uname -m = %q", current, uname)
	}
}

// Python's canonical value after reading fixtureRunner's layout; only its temporary absolute
// root has been replaced. No digest or projection is computed by the code under test here.
const pythonRunner = `{"compiler":{"Scrt1.o":null,"cc1":{"bytes":"6a9b62ed34f291a4eac3b0a5ae4e8c2329334ce6c94a74714d045b829809a34b","libraries":{}},"collect2":{"bytes":"b6783e8117ca9089c1c3c87ab1f295d4a76c2205f2bc26556a30569e036e0e04","libraries":{}},"crtbegin.o":{"bytes":"8b3fd87f69cc56b3db11ca3a08264b03acd56617ea28c7909d4ac51efda2ea31","libraries":{}},"crtbeginS.o":null,"crtend.o":null,"crtendS.o":{"bytes":"a686a2bb9313f0564abcb9cdeb359bc3c3e33e0ab43e235007790e1ad7b5ae02","libraries":{}},"crti.o":null,"crtn.o":null,"libc.so":null,"libc_nonshared.a":null,"libgcc.a":{"bytes":"f0a17a43c74d2fe5474fa2fd29c8f14799e777d7d75a2cc4d11c20a6e7b161c5","libraries":{}},"libgcc_s.so":null,"libgcc_s.so.1":null,"liblto_plugin.so":{"bytes":"a2760b3ad107a56d74b3a4429f4b432db50c18427a0064357b5c1b17093bba0c","libraries":{"$ROOT/lib/ld-fake.so":"a7b535ddecc78867166390caf10d3772a3b033a3161bb5703e8b0d6b6d78cc18","$ROOT/lib/libfake.so.1.2":"717e91cb3bfd776bfbd979fabeb2c0a0e5a7d49f1ff35ec8b0713f3cc30032ec"}},"libpthread.a":null,"libresolv.so":null,"lto-wrapper":null,"lto1":null,"specs":null},"compiler_headers":[],"git_helpers":{".hidden":"e084a3683ef795d1cdbf5e9b253f2ca1f783ae0d0d6e47e419acbbc4fc80bbfa","a/b/c/deep":"64896f89fd11190013b70103e603a1c5826e56b7fb7d2197ab279b0690043599","bad\udcff":"1d7a363ce12430881ec56c9cf1409c49c491043618e598c356e2959040872f5a","caf\u00e9":"f6c83e3641a08ec21aebc01296ff12f5a46780f0fbadb1c8101309123b95d2c6","git-add":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","git-commit":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","mergetools/link":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5","mergetools/meld":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5"},"git_templates":{"description":"699aea17cac71d0302d7979d92197faa9981524f6d2f10d6b7aedd6f55a18cce","hooks/pre-commit.sample":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","info/exclude":"7fe9659aaee5f225c10e7b1625369bfd2d59c82b4d446fb47b5505b8c6b40057"},"machine":"x86_64","schema":1,"tools":{"ar":null,"as":null,"bash":null,"cc":{"bytes":"db38e1178e0226c22cc28a3ee2ea3dc5c9a5c48f13a3aa02f98d9ae17794d3d7","libraries":{}},"chmod":null,"cp":null,"curl":{"bytes":"07912551645109ad90e181a16be432ba940e6aab1e839850748d04f620a9430d","libraries":{"$ROOT/lib/ld-fake.so":"a7b535ddecc78867166390caf10d3772a3b033a3161bb5703e8b0d6b6d78cc18","$ROOT/lib/libfake.so.1.2":"717e91cb3bfd776bfbd979fabeb2c0a0e5a7d49f1ff35ec8b0713f3cc30032ec"}},"dirname":null,"docker":null,"find":null,"flock":null,"gcc":{"bytes":"db38e1178e0226c22cc28a3ee2ea3dc5c9a5c48f13a3aa02f98d9ae17794d3d7","libraries":{}},"git":{"bytes":"6ae551e9f95d99cf7c23e51ebd919305b807d2ac6624a1f24e62fe7f1fbe5368","libraries":{}},"grep":null,"jq":{"bytes":"8196d23ac8c03c26070c76c0f35d4a0f0b79d0b6aaca2a3a91ab317524645c24","libraries":{}},"ld":null,"ln":null,"mkdir":null,"mktemp":null,"mv":null,"pgrep":null,"pkg-config":null,"python3":null,"readlink":null,"rm":null,"sed":null,"seq":null,"sh":null,"sha256sum":null,"sort":null,"strace":null,"tar":null,"uname":null,"unzip":null,"xargs":null}}`
