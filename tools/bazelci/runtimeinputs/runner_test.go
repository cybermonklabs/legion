package runtimeinputs

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const fixtureGCC = `#!/bin/sh
case "$1" in
-print-prog-name=cc1) printf '%s\n' "$FAKE_GCC_DIR/cc1" ;;
-print-prog-name=lto1) printf '%s\n' "$FAKE_GCC_DIR" ;;
-print-file-name=crtbegin.o) printf '%s\n' "$FAKE_GCC_DIR/link-crtbegin.o" ;;
-print-file-name=crtbeginS.o) printf '%s\n' "$FAKE_GCC_DIR/missing/crtbeginS.o" ;;
-print-file-name=crtendS.o) printf '%s\n' "$FAKE_GCC_DIR/sub/../crtendS.o" ;;
-print-file-name=libgcc.a) printf '%s\n' "$FAKE_GCC_DIR/libgcc.a" ;;
-print-file-name=liblto_plugin.so) printf '%s\n' "$FAKE_GCC_DIR/liblto_plugin.so" ;;
-E) printf '#include <...> search starts here:\n %s/include\nEnd of search list.\n' "$FAKE_GCC_DIR" >&2 ;;
-###) printf '"%s/../bin2/collect2"\n' "$FAKE_GCC_DIR" >&2 ;;
*) printf '%s\n' "${1#*=}" ;;
esac
`

const fixtureGit = "#!/bin/sh\nprintf '%s\\n' \"$FAKE_GIT_EXEC_PATH\"\n"
const fixtureLDD = "#!/bin/sh\nprintf '%s' \"$FAKE_LDD_OUTPUT\"\n"
const fixtureLDDOutput = "\tlinux-vdso.so.1 (0x00007ffc00000000)\n\tlibfake.so.1 => $ROOT/lib/libfake.so.1 (0x00007f0000000000)\n\t$ROOT/lib/ld-fake.so (0x00007f0000001000)\n"

// fixtureRunner covers lookup, symlinks followed before "..", loader-resolved libraries,
// recursive/hidden tree files, symlinked files versus directories and hard-linked aliases.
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
	writeFixture(t, root+"/gcc/include/stddef.h", "builtin header\n", 0o644)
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
	r := newRunner(host)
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
	r := newRunner(host)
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

func identityOf(t *testing.T, value any) string {
	t.Helper()
	id, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func pythonProbeJSON(t *testing.T, runtime map[string]any) string {
	t.Helper()
	encodePath := func(value any) any {
		if value == nil {
			return nil
		}
		return hex.EncodeToString([]byte(value.(string)))
	}
	document := map[string]any{"version_info": runtime["version_info"]}
	for _, key := range []string{"executable", "libpq"} {
		document[key] = encodePath(runtime[key])
	}
	modules := map[string]any{}
	for name, path := range runtime["modules"].(map[string]any) {
		modules[name] = encodePath(path)
	}
	document["modules"] = modules
	for _, key := range []string{"stdlib_roots", "site_roots", "yaml_roots"} {
		paths := []any{}
		for _, path := range runtime[key].([]any) {
			paths = append(paths, encodePath(path))
		}
		document[key] = paths
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestRunnerDeclaredToolBytes(t *testing.T) {
	for _, name := range runnerTools {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, name)
			body := "#!/bin/sh\nexit 0\n"
			switch name {
			case "git":
				body = "#!/bin/sh\nprintf '%s\\n' '" + root + "/absent-helpers'\n"
			case "python3":
				probe := pythonProbeJSON(t, map[string]any{
					"executable": path, "version_info": map[string]any{"major": 3}, "libpq": nil,
					"modules": map[string]any{}, "stdlib_roots": []any{}, "site_roots": []any{}, "yaml_roots": []any{},
				})
				body = "#!/bin/sh\nprintf '%s\\n' '" + probe + "'\n"
			case "docker":
				body = "#!/bin/sh\nprintf '{}\\n'\n"
			case "gcc":
				writeFixture(t, root+"/include/header.h", "header", 0o644)
				body = "#!/bin/sh\ncase \"$1\" in\n-E) printf '#include <...> search starts here:\\n " + root + "/include\\nEnd of search list.\\n' >&2 ;;\n-###) printf 'collect2\\n' >&2 ;;\n*) printf '%s\\n' \"${1#*=}\" ;;\nesac\n"
			}
			writeFixture(t, path, body, 0o755)
			host := Host{Path: root, GitTemplateDir: root + "/absent", Machine: "fixture"}
			before, err := Runner(host)
			if err != nil {
				t.Fatal(err)
			}
			if before["tools"].(map[string]any)[name] == nil {
				t.Fatal("selected executable recorded absent")
			}
			writeFixture(t, path, body+"\n# upgraded executable bytes\n", 0o755)
			after, err := Runner(host)
			if err != nil {
				t.Fatal(err)
			}
			if identityOf(t, before) == identityOf(t, after) {
				t.Fatal("executable byte mutation did not change runner identity")
			}
		})
	}
	root, host := fixtureRunner(t)
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	compiler := value["compiler"].(map[string]any)
	expected, err := newRunner(host).executableInputs(root + "/gcc/deep/crtendS.o")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(compiler["crtendS.o"], expected) {
		t.Fatal("compiler path cleaned before resolving its symlink")
	}
	files := value["git_helpers"].(map[string]string)
	for _, name := range []string{".hidden", "a/b/c/deep", "café", "bad\xff", "mergetools/link"} {
		if files[name] == "" {
			t.Errorf("missing helper %q", name)
		}
	}
	if _, exists := files["linkdir/meld"]; exists {
		t.Fatal("followed a Git helper directory symlink")
	}
	tools := value["tools"].(map[string]any)
	if !reflect.DeepEqual(tools["cc"], tools["gcc"]) {
		t.Fatal("tool symlink did not select actual executable bytes")
	}
	host.Path = root + "/absent"
	absent, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range absent["tools"].(map[string]any) {
		if value != nil {
			t.Errorf("absent %s is not null", name)
		}
	}
	for _, name := range []string{"omp", "python", "compiler", "git_helpers", "docker_daemon"} {
		if absent[name] != nil {
			t.Errorf("absent %s is not null", name)
		}
	}
}

func TestCompilerPayloadIdentities(t *testing.T) {
	root, host := fixtureRunner(t)
	for path, content := range map[string]string{
		"gcc/crti.o": "startup", "gcc/custom-start.o": "driver-selected startup", "gcc/libc.so.6": "runtime",
		"gcc/libc_nonshared.a": "!<arch>\narchive", "headers/features.h": "system header",
		"headers/sys/types.h": "nested header", "headers/header.gch/precompiled": "gch", "headers/header.pch": "pch",
		"external/target.h": "external header", "external/nested/deep.h": "external nested header",
		"headers/.cache/derived": "cache", "headers/__pycache__/derived": "cache", "headers/derived.pyc": "cache", "headers/derived.pyo": "cache",
	} {
		writeFixture(t, root+"/"+path, content, 0o644)
	}
	writeFixture(t, root+"/gcc/libc.so", "/* GNU ld script */ GROUP ( "+root+"/gcc/libc.so.6 AS_NEEDED ( "+root+"/gcc/libc_nonshared.a ) )\n", 0o644)
	if err := os.Symlink("sys", root+"/headers/sys-alias"); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{
		{"external-dir", "../external"}, {"external-file.h", "../external/target.h"},
		{"chain.h", "external-file.h"}, {"dangling.h", "../missing-header"},
	} {
		if err := os.Symlink(link[1], root+"/headers/"+link[0]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../target.h", root+"/external/nested/link.h"); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(fixtureGCC, "-print-prog-name=cc1)", "-print-file-name=crti.o) printf '%s\\n' \"$FAKE_GCC_DIR/crti.o\" ;;\n-print-file-name=libc.so) printf '%s\\n' \"$FAKE_GCC_DIR/libc.so\" ;;\n-print-prog-name=cc1)", 1)
	script = strings.Replace(script, "-E) printf", "-E) printf '%s\\n' \"$FAKE_HEADER_REPORT\" >&2 ;;\n-unused) printf", 1)
	script = strings.Replace(script, "-###) printf", "-###) printf '%s\\n' \"$FAKE_LINK_REPORT\" >&2 ;;\n-unused-link) printf", 1)
	writeFixture(t, root+"/bin1/gcc", script, 0o755)
	headerReport := "#include <...> search starts here:\n " + root + "/gcc/include\n " + root + "/headers\nEnd of search list."
	t.Setenv("FAKE_HEADER_REPORT", headerReport)
	linkReport := fmt.Sprintf("%q %q %q -lc -o /dev/null", root+"/bin2/collect2", root+"/gcc/custom-start.o", root+"/uncreated.o")
	t.Setenv("FAKE_LINK_REPORT", linkReport)
	compute := func(t *testing.T) map[string]any {
		t.Helper()
		value, err := newRunner(host).compiler(root + "/bin1/gcc")
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)
	}
	before := compute(t)
	links := before["link_inputs"].(map[string]any)
	for _, name := range []string{"custom-start.o", "libc.so.6", "libc_nonshared.a"} {
		if links[root+"/gcc/"+name] == nil {
			t.Errorf("missing selected link input %s", name)
		}
	}
	headers := before["headers"].([]any)[1].(map[string]any)["files"].(map[string]string)
	if headers["sys/types.h"] == "" || headers["sys/types.h"] != headers["sys-alias/types.h"] {
		t.Fatal("in-root directory alias lost header payload")
	}
	if headers["external-dir/target.h"] == "" || headers["external-dir/target.h"] != headers["external-file.h"] || headers["chain.h"] != headers["external-file.h"] || headers["external-dir/nested/deep.h"] == "" {
		t.Fatal("external directory, file or chained alias lost header bytes")
	}
	headerLinks := before["headers"].([]any)[1].(map[string]any)["links"].(map[string]any)
	dangling := headerLinks[root+"/headers/dangling.h"].(map[string]any)
	if dangling["text"] != "../missing-header" || dangling["target"] != nil || headers["dangling.h"] != "" {
		t.Fatal("dangling link lost its text or manufactured target bytes")
	}
	externalLink := headerLinks[root+"/headers/external-dir"].(map[string]any)
	chainLink := headerLinks[root+"/headers/chain.h"].(map[string]any)
	nestedLink := headerLinks[root+"/headers/external-dir/nested/link.h"].(map[string]any)
	if len(externalLink) != 2 || externalLink["text"] != "../external" || externalLink["target"] != root+"/external" ||
		chainLink["text"] != "external-file.h" || chainLink["target"] != root+"/external/target.h" ||
		nestedLink["text"] != "../target.h" || nestedLink["target"] != root+"/external/target.h" {
		t.Fatal("logical link path, text, resolved target or nested alias provenance omitted")
	}
	t.Run("reported_roots", func(t *testing.T) {
		if err := os.Symlink("headers", root+"/reported"); err != nil {
			t.Fatal(err)
		}
		paths := []string{root + "/reported", root + "/headers/./", root + "/reported"}
		value, err := newRunner(host).compilerHeaders(paths)
		if err != nil {
			t.Fatal(err)
		}
		if len(value) != len(paths) {
			t.Fatal("duplicate include roots were lost")
		}
		for i, entry := range value {
			projected := entry.(map[string]any)
			if len(projected) != 4 || projected["directory"] != root+"/headers" || projected["reported_directory"] != paths[i] {
				t.Fatal("ordered reported/resolved root contract changed")
			}
			if i != 1 {
				links := projected["links"].(map[string]any)
				link := links[root+"/reported"].(map[string]any)
				if link["text"] != "headers" || link["target"] != root+"/headers" || links[root+"/reported/external-dir"] == nil {
					t.Fatal("reported-root link or its alias's logical link path omitted")
				}
			}
		}
	})
	if before["libgcc_eh.a"] != nil {
		t.Fatal("missing support file was not null")
	}
	id := identityOf(t, before)
	t.Setenv("FAKE_LINK_REPORT", strings.Replace(linkReport, "uncreated.o", "different-temporary.o", 1))
	if identityOf(t, compute(t)) != id {
		t.Fatal("nonexistent temporary object affected identity")
	}
	t.Setenv("FAKE_HEADER_REPORT", "a different compiler banner\n"+headerReport)
	if identityOf(t, compute(t)) != id {
		t.Fatal("compiler banner affected identity")
	}
	for _, name := range []string{
		"gcc/cc1", "bin2/collect2", "gcc/crti.o", "gcc/crtbegin.o", "gcc/custom-start.o", "gcc/libc.so",
		"gcc/libc.so.6", "gcc/libc_nonshared.a", "gcc/include/stddef.h", "headers/features.h", "headers/sys/types.h",
		"headers/header.gch/precompiled", "headers/header.pch", "external/target.h", "external/nested/deep.h",
	} {
		t.Run("mutation/"+name, func(t *testing.T) {
			previous := id
			path := root + "/" + name
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, path, string(content)+"\n/* changed */\n", 0o755)
			id = identityOf(t, compute(t))
			if id == previous {
				t.Fatal("compiler payload mutation did not change identity")
			}
		})
	}
	for _, name := range []string{".cache/derived", "__pycache__/derived", "derived.pyc", "derived.pyo"} {
		writeFixture(t, root+"/headers/"+name, "changed derived bytes", 0o644)
	}
	if identityOf(t, compute(t)) != id {
		t.Fatal("derived compiler cache affected identity")
	}
	for _, link := range []struct{ name, target string }{
		{"external-dir", "../external/."}, {"dangling.h", "../another-missing-header"},
	} {
		if err := os.Remove(root + "/headers/" + link.name); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link.target, root+"/headers/"+link.name); err != nil {
			t.Fatal(err)
		}
		next := identityOf(t, compute(t))
		if next == id {
			t.Fatal("changed link text did not change identity")
		}
		id = next
	}
	writeFixture(t, root+"/external-copy/target.h", "same bytes", 0o644)
	writeFixture(t, root+"/external/target.h", "same bytes", 0o644)
	// Retarget an intermediate directory alias with identical bytes and outer file-link text.
	if err := os.Symlink(root+"/external", root+"/headers-base"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root+"/headers-base/target.h", root+"/headers/retarget.h"); err != nil {
		t.Fatal(err)
	}
	id = identityOf(t, compute(t))
	if err := os.Remove(root + "/headers-base"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root+"/external-copy", root+"/headers-base"); err != nil {
		t.Fatal(err)
	}
	next := identityOf(t, compute(t))
	if next == id {
		t.Fatal("resolved target change with identical bytes and outer link text was omitted")
	}
	id = next
	t.Setenv("FAKE_HEADER_REPORT", "#include <...> search starts here:\n "+root+"/headers\n "+root+"/gcc/include\nEnd of search list.")
	if identityOf(t, compute(t)) == id {
		t.Fatal("header search order did not change identity")
	}
	t.Run("refusals", func(t *testing.T) {
		host.Home = root
		if _, err := newRunner(host).compilerHeaders([]string{root}); err == nil {
			t.Fatal("accepted broad home root")
		}
		if err := os.Symlink(root, root+"/headers/broad"); err != nil {
			t.Fatal(err)
		}
		if _, err := newRunner(host).compilerHeaders([]string{root + "/headers"}); err == nil || !strings.Contains(err.Error(), "broad") {
			t.Fatalf("broad-target link: %v", err)
		}
		if err := os.Remove(root + "/headers/broad"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".", root+"/headers/cycle"); err != nil {
			t.Fatal(err)
		}
		if _, err := newRunner(host).compilerHeaders([]string{root + "/headers"}); err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Fatalf("directory alias cycle: %v", err)
		}
		writeFixture(t, root+"/gcc/unsupported.so", "GROUP ( libc.so ) SEARCH_DIR ( /usr/lib )", 0o644)
		if _, err := newRunner(host).compilerLinks(root+"/bin1/gcc", nil, []string{root + "/gcc/unsupported.so"}); err == nil {
			t.Fatal("accepted unsupported linker search directive")
		}
		writeFixture(t, root+"/gcc/cycle.so", "INPUT ( cycle.so )", 0o644)
		if _, err := newRunner(host).compilerLinks(root+"/bin1/gcc", nil, []string{root + "/gcc/cycle.so"}); err == nil {
			t.Fatal("accepted linker script cycle")
		}
	})
}

func TestCompilerHeaderClosureBounds(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root+"/include/header.h", "1234", 0o644)
	host := Host{}
	compute := func(entries, bytes int64) ([]any, error) {
		return newRunner(host).compilerHeadersWithin([]string{root + "/include"}, entries, bytes)
	}
	if _, err := compute(2, 4); err != nil {
		t.Fatalf("exact entry/byte boundary: %v", err)
	}
	for _, limit := range []struct {
		name           string
		entries, bytes int64
	}{{"entries", 1, 4}, {"bytes", 2, 3}} {
		t.Run(limit.name, func(t *testing.T) {
			value, err := compute(limit.entries, limit.bytes)
			if err == nil || value != nil || !strings.Contains(err.Error(), "header.h") || !strings.Contains(err.Error(), "limit exceeded") {
				t.Fatalf("over-bound file: %#v, %v", value, err)
			}
		})
	}
	t.Run("streamed_bytes_exceed_stat", func(t *testing.T) {
		path := root + "/growing.h"
		writeFixture(t, path, "1", 0o644)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, path, "12345", 0o644)
		if _, err := newRunner(host).digestWithin(path, info, 4); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("stat size bypassed actual-byte bound: %v", err)
		}
	})
	t.Run("combined_roots_share_bounds", func(t *testing.T) {
		writeFixture(t, root+"/second/header.h", "5678", 0o644)
		paths := []string{root + "/include", root + "/second"}
		if _, err := newRunner(host).compilerHeadersWithin(paths, 4, 8); err != nil {
			t.Fatalf("exact combined-root boundary: %v", err)
		}
		for _, bounds := range [][2]int64{{3, 8}, {4, 7}} {
			if _, err := newRunner(host).compilerHeadersWithin(paths, bounds[0], bounds[1]); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
				t.Fatalf("include roots reset the shared bound: %v", err)
			}
		}
	})
	t.Run("dangling_links_count", func(t *testing.T) {
		dir := root + "/dangling"
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"one", "two"} {
			if err := os.Symlink("missing-"+name, dir+"/"+name); err != nil {
				t.Fatal(err)
			}
		}
		value, err := newRunner(host).compilerHeadersWithin([]string{dir}, 3, 0)
		if err != nil {
			t.Fatal(err)
		}
		entry := value[0].(map[string]any)
		links := entry["links"].(map[string]any)
		if len(entry["files"].(map[string]string)) != 0 || len(links) != 2 {
			t.Fatal("dangling links manufactured bytes or lost provenance")
		}
		for _, name := range []string{"one", "two"} {
			link := links[dir+"/"+name].(map[string]any)
			if link["text"] != "missing-"+name || link["target"] != nil {
				t.Fatal("dangling link metadata changed")
			}
		}
		if _, err := newRunner(host).compilerHeadersWithin([]string{dir}, 2, 0); err == nil {
			t.Fatal("dangling links bypassed entry bound")
		}
	})
	t.Run("cached_aliases_count", func(t *testing.T) {
		if err := os.Symlink("header.h", root+"/include/alias.h"); err != nil {
			t.Fatal(err)
		}
		if _, err := compute(4, 8); err != nil {
			t.Fatalf("exact alias entry/byte boundary: %v", err)
		}
		for _, bounds := range [][2]int64{{3, 8}, {4, 7}} {
			if _, err := compute(bounds[0], bounds[1]); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
				t.Fatalf("alias bypassed bound: %v", err)
			}
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		path := root + "/unsupported/fifo.h"
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := newRunner(host).compilerHeaders([]string{filepath.Dir(path)}); err == nil || !strings.Contains(err.Error(), "fifo.h") {
			t.Fatalf("unsupported header input: %v", err)
		}
	})
	t.Run("link_cycle", func(t *testing.T) {
		path := root + "/link-cycle"
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, link := range [][2]string{{"a", "b"}, {"b", "a"}} {
			if err := os.Symlink(link[1], filepath.Join(path, link[0])); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := newRunner(host).compilerHeaders([]string{path}); err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Fatalf("file link cycle: %v", err)
		}
	})
}

func TestCompilerHeaderUnreadableInputs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files and directories whatever their modes")
	}
	root := t.TempDir()
	writeFixture(t, root+"/file/blocked.h", "unreadable header", 0o000)
	writeFixture(t, root+"/targets/blocked-directory/header.h", "unreadable directory", 0o644)
	blocked := root + "/targets/blocked-directory"
	if err := os.Chmod(blocked, 0o000); err != nil {
		t.Fatal(err)
	}
	// Registered after TempDir's own cleanup, so it runs first and lets that removal read it.
	t.Cleanup(func() {
		if err := os.Chmod(blocked, 0o755); err != nil {
			t.Error(err)
		}
	})
	for _, link := range []struct{ directory, name, target string }{
		{"linked-file", "blocked.h", "../file/blocked.h"},
		{"linked-directory", "blocked", "../targets/blocked-directory"},
	} {
		dir := filepath.Join(root, link.directory)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link.target, filepath.Join(dir, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"file", "linked-file", "linked-directory"} {
		t.Run(name, func(t *testing.T) {
			value, err := newRunner(Host{}).compilerHeaders([]string{root + "/" + name})
			if value != nil || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "blocked") {
				t.Fatalf("unreadable compiler header: %#v, %v", value, err)
			}
		})
	}
}

func TestOMPPayloadIdentities(t *testing.T) {
	root := t.TempDir()
	host := Host{Path: root + "/absent", Home: root + "/home"}
	compute := func(path string) any {
		t.Helper()
		value, err := newRunner(host).omp(path)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if compute("") != nil {
		t.Fatal("optional OMP is not null")
	}
	writeFixture(t, root+"/not-executable", "not executable", 0o644)
	for _, path := range []string{root, root + "/missing", root + "/not-executable"} {
		if _, err := newRunner(host).omp(path); err == nil || !strings.Contains(err.Error(), "LEGION_TEST_OMP") {
			t.Errorf("invalid OMP %q: %v", path, err)
		}
	}
	for _, shape := range []string{"direct", "prefix-local", "outer-payload", "external"} {
		t.Run(shape, func(t *testing.T) {
			base := filepath.Join(root, shape)
			exe := base + "/install/bin/omp"
			writeFixture(t, exe, "executable", 0o755)
			payload := base + "/install/lib/payload.js"
			writeFixture(t, payload, "payload", 0o644)
			selection := exe
			switch shape {
			case "prefix-local":
				exe = base + "/shared-interpreter"
				writeFixture(t, exe, "shared executable", 0o755)
				if err := os.Remove(selection); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(exe, selection); err != nil {
					t.Fatal(err)
				}
			case "outer-payload":
				exe = base + "/install/lib/package/bin/omp"
				writeFixture(t, exe, "nested executable", 0o755)
				if err := os.Remove(selection); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(exe, selection); err != nil {
					t.Fatal(err)
				}
			case "external":
				selection = base + "/omp-link"
				if err := os.Symlink(exe, selection); err != nil {
					t.Fatal(err)
				}
				if identityOf(t, compute(selection)) != identityOf(t, compute(exe)) {
					t.Fatal("external symlink selected a different payload")
				}
			}
			before := compute(selection).(map[string]any)
			if before["install_tree"].(map[string]string)["lib/payload.js"] == "" {
				t.Fatal("install payload omitted")
			}
			id := identityOf(t, before)
			writeFixture(t, payload, "changed payload", 0o644)
			after := identityOf(t, compute(selection))
			if after == id {
				t.Fatal("payload mutation did not change OMP identity")
			}
			writeFixture(t, exe, "changed executable", 0o755)
			if identityOf(t, compute(selection)) == after {
				t.Fatal("executable mutation did not change OMP identity")
			}
		})
	}
	writeFixture(t, host.Home+"/.local/bin/omp", "shared-prefix executable", 0o755)
	writeFixture(t, host.Home+"/.local/unrelated", "unrelated", 0o644)
	selected := compute("~/.local/bin/omp").(map[string]any)
	if selected["install_tree"] != nil {
		t.Fatal("shared local prefix included")
	}
	id := identityOf(t, selected)
	writeFixture(t, host.Home+"/.local/unrelated", "unrelated changed", 0o644)
	if identityOf(t, compute("~/.local/bin/omp")) != id {
		t.Fatal("unrelated shared-prefix bytes affected OMP")
	}
	writeFixture(t, root+"/standalone", "standalone", 0o755)
	if compute(root + "/standalone").(map[string]any)["install_tree"] != nil {
		t.Fatal("standalone OMP gained an install tree")
	}
	t.Setenv("HOME", "")
	expanded, err := newRunner(Host{}).omp("~" + root + "/standalone")
	if err != nil {
		t.Fatal(err)
	}
	if identityOf(t, expanded) != identityOf(t, compute(root+"/standalone")) {
		t.Fatal("empty HOME did not preserve Python-compatible ~ expansion")
	}
}

func TestPythonPayloadIdentities(t *testing.T) {
	root, host := fixtureRunner(t)
	for name, content := range map[string]string{
		"python-real": "interpreter", "libpq.so": "loaded libpq", "_ctypes.so": "\x7fELF extension",
		"runtime/json/__init__.py": "json", "runtime/json/decoder.py": "decoder", "runtime/ctypes/util.py": "resolver",
		"runtime/urllib/parse.py": "parser", "runtime/ipaddress.py": "dependency", "runtime/re/_compiler.py": "regex",
		"runtime/lib-dynload/extension.so": "extension", "site/yaml/__init__.py": "yaml", "site/yaml/loader.py": "loader",
		"runtime/bad\xff.py":                   "module with filesystem-byte path",
		"runtime/json/__pycache__/decoder.pyc": "cache", "runtime/json/decoder.pyc": "cache", "runtime/json/decoder.pyo": "cache",
		"runtime/site-packages/other.py": "application", "runtime/dist-packages/other.py": "application", "runtime/vendor/other.py": "application",
		"site/yaml/__pycache__/loader.pyc": "cache",
	} {
		writeFixture(t, root+"/"+name, content, 0o755)
	}
	if err := os.Symlink("python-real", root+"/python-link"); err != nil {
		t.Fatal(err)
	}
	probe := map[string]any{
		"executable": root + "/python-link", "version_info": map[string]any{"major": 3, "minor": 12, "micro": 1, "releaselevel": "final", "serial": 0},
		"libpq": root + "/libpq.so", "modules": map[string]any{"_ctypes": root + "/_ctypes.so", "json": root + "/runtime/json/__init__.py", "yaml": root + "/site/yaml/__init__.py", "byte_path": root + "/runtime/bad\xff.py", "optional": nil},
		"stdlib_roots": []any{root + "/runtime"}, "site_roots": []any{root + "/runtime/vendor"}, "yaml_roots": []any{root + "/site/yaml"},
	}
	probeFile := root + "/python-probe.json"
	writeProbe := func() {
		t.Helper()
		writeFixture(t, probeFile, pythonProbeJSON(t, probe), 0o644)
	}
	writeProbe()
	writeFixture(t, root+"/bin1/python3", "#!/bin/sh\n[ \"$1\" = -I ] && [ \"$2\" = -c ] || exit 8\nexec /bin/cat '"+probeFile+"'\n", 0o755)
	compute := func(t *testing.T) map[string]any {
		t.Helper()
		value, err := newRunner(host).python(root + "/bin1/python3")
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)
	}
	before := compute(t)
	modules := before["modules"].(map[string]any)
	if modules["optional"] != nil || modules["_ctypes"].(map[string]any)["libraries"].(map[string]string)[root+"/lib/libfake.so.1.2"] == "" {
		t.Fatal("optional module or loaded extension dependency changed")
	}
	payloads := before["payloads"].(map[string]any)
	if payloads["stdlib"].([]any)[0].(map[string]any)["json/decoder.py"] == nil || payloads["yaml"].([]any)[0].(map[string]any)["loader.py"] == nil {
		t.Fatal("nested Python payload omitted")
	}
	encoded, err := inputidentity.Canonical(before)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `bad\udcff.py`) {
		t.Fatal("Python filesystem-byte path was replaced during introspection")
	}
	id := identityOf(t, before)
	for _, name := range []string{
		"python-real", "libpq.so", "_ctypes.so", "lib/libfake.so.1.2", "runtime/json/__init__.py", "runtime/json/decoder.py",
		"runtime/ctypes/util.py", "runtime/urllib/parse.py", "runtime/ipaddress.py", "runtime/re/_compiler.py",
		"runtime/lib-dynload/extension.so", "site/yaml/__init__.py", "site/yaml/loader.py",
		"runtime/bad\xff.py",
	} {
		t.Run("mutation/"+name, func(t *testing.T) {
			previous := id
			content, err := os.ReadFile(root + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, root+"/"+name, string(content)+" upgraded", 0o755)
			id = identityOf(t, compute(t))
			if id == previous {
				t.Fatal("Python runtime byte mutation did not change identity")
			}
		})
	}
	for _, name := range []string{"runtime/json/__pycache__/decoder.pyc", "runtime/json/decoder.pyc", "runtime/json/decoder.pyo", "runtime/site-packages/other.py", "runtime/dist-packages/other.py", "runtime/vendor/other.py", "site/yaml/__pycache__/loader.pyc"} {
		writeFixture(t, root+"/"+name, "changed irrelevant bytes", 0o644)
	}
	if identityOf(t, compute(t)) != id {
		t.Fatal("cache or unrelated installed application affected Python identity")
	}
	probe["version_info"].(map[string]any)["micro"] = 2
	writeProbe()
	if identityOf(t, compute(t)) == id {
		t.Fatal("interpreter version tuple omitted")
	}
	probe["libpq"] = nil
	probe["yaml_roots"] = []any{}
	writeProbe()
	absent := compute(t)
	if absent["libpq"] != nil || absent["payloads"].(map[string]any)["yaml"] != nil {
		t.Fatal("optional libpq/PyYAML not null")
	}
	host.Home = root
	if _, err := newRunner(host).pythonTree(root, nil); err == nil {
		t.Fatal("accepted broad Python home root")
	}
	if _, err := newRunner(host).pythonTree(root+"/runtime", []string{root + "/runtime"}); err == nil {
		t.Fatal("accepted site root as runtime payload")
	}
	if err := os.Symlink(root+"/site", root+"/runtime/linked"); err != nil {
		t.Fatal(err)
	}
	if _, err := newRunner(host).pythonTree(root+"/runtime", nil); err == nil {
		t.Fatal("accepted Python payload directory symlink")
	}
	probe["modules"].(map[string]any)["json"] = root + "/runtime/json/decoder.pyc"
	writeProbe()
	if _, err := newRunner(host).python(root + "/bin1/python3"); err == nil {
		t.Fatal("accepted imported bytecode")
	}
	if value, err := newRunner(host).python(""); err != nil || value != nil {
		t.Fatalf("absent Python: %v, %v", value, err)
	}
}

func TestDockerDaemonIdentity(t *testing.T) {
	version := object(t, `{"Version":"28","ApiVersion":"1.48","MinAPIVersion":"1.24","GitCommit":"build","GoVersion":"go1","Os":"linux","Arch":"amd64","Components":[{"Name":"Engine","Version":"28","Details":{"GitCommit":"engine","BuildTime":"excluded-time","Endpoint":"excluded-endpoint"}},{"Name":"containerd","Version":"2","Details":{"GitCommit":"containerd"}}]}`)
	info := object(t, `{"Architecture":"x86_64","OSType":"linux","KernelVersion":"6.8","OperatingSystem":"Ubuntu","ServerVersion":"28","Driver":"overlay2","CgroupDriver":"systemd","CgroupVersion":"2","DefaultRuntime":"runc","InitBinary":"docker-init","InitCommit":{"ID":"init"},"ContainerdCommit":{"ID":"containerd"},"RuncCommit":{"ID":"runc"},"LiveRestoreEnabled":false,"Isolation":"default","Runtimes":{"runc":{"path":"runc","runtimeArgs":[],"runtimeType":"runc","options":{},"status":"excluded-runtime-id"}},"SecurityOptions":["name=seccomp","name=cgroupns"],"ID":"excluded-id","Name":"excluded-host","HTTPProxy":"excluded-credential"}`)
	compute := func(version, info map[string]any) any {
		t.Helper()
		value, err := daemonInputs(version, info)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	baseline := identityOf(t, compute(version, info))
	slices.Reverse(version["Components"].([]any))
	slices.Reverse(info["SecurityOptions"].([]any))
	for _, key := range []string{"ID", "Name", "SystemTime", "Containers", "ContainersRunning", "ContainersPaused", "ContainersStopped", "Images", "MemTotal", "NCPU", "HTTPProxy", "Labels", "DockerRootDir"} {
		info[key] = "different excluded value"
	}
	if identityOf(t, compute(version, info)) != baseline {
		t.Fatal("daemon ordering or volatile fields changed identity")
	}
	encoded, err := inputidentity.Canonical(compute(version, info))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "excluded-") {
		t.Fatal("daemon projection contains excluded metadata")
	}
	clone := func(value map[string]any) map[string]any {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return object(t, string(data))
	}
	for _, key := range serverFields {
		changed := clone(version)
		changed[key] = "changed stable field"
		if identityOf(t, compute(changed, info)) == baseline {
			t.Errorf("server %s did not affect identity", key)
		}
	}
	for _, key := range append(slices.Clone(daemonFields), "Runtimes", "SecurityOptions") {
		changed := clone(info)
		switch key {
		case "Runtimes":
			changed[key].(map[string]any)["runc"].(map[string]any)["path"] = "new-runc"
		case "SecurityOptions":
			changed[key] = append(changed[key].([]any), "name=changed")
		case "LiveRestoreEnabled":
			changed[key] = true
		default:
			changed[key] = "changed stable field"
		}
		if identityOf(t, compute(version, changed)) == baseline {
			t.Errorf("daemon %s did not affect identity", key)
		}
	}
	for _, key := range []string{"Name", "Version", "Details"} {
		changed := clone(version)
		component := changed["Components"].([]any)[0].(map[string]any)
		if key == "Details" {
			component[key].(map[string]any)["GitCommit"] = "new-commit"
		} else {
			component[key] = "changed"
		}
		if identityOf(t, compute(changed, info)) == baseline {
			t.Errorf("component %s omitted", key)
		}
	}
	root := t.TempDir()
	host := Host{Path: root, GitTemplateDir: root + "/absent"}
	for _, body := range []string{"exit 1", "printf 'null\\n'", "if [ \"$1\" = version ]; then printf '{}\\n'; else exit 1; fi"} {
		writeFixture(t, root+"/docker", "#!/bin/sh\n"+body+"\n", 0o755)
		value, err := Runner(host)
		if err != nil {
			t.Fatal(err)
		}
		if value["tools"].(map[string]any)["docker"] == nil || value["docker_daemon"] != nil {
			t.Fatal("Docker client presence manufactured daemon availability")
		}
	}
	writeFixture(t, root+"/docker", "#!/bin/sh\nexec /bin/sleep 30\n", 0o755)
	timedOut, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	if timedOut["tools"].(map[string]any)["docker"] == nil || timedOut["docker_daemon"] != nil {
		t.Fatal("timed-out optional daemon was not explicitly absent")
	}
	if daemon, err := newRunner(host).dockerDaemon(""); err != nil || daemon != nil {
		t.Fatalf("absent daemon: %v, %v", daemon, err)
	}
}

func TestRuntimeCommandDeadlineAndSanitization(t *testing.T) {
	_, _, err := commandWithin(30*time.Millisecond, t.TempDir(), nil, "/bin/sh", "-c", "exec /bin/sleep 5", "excluded-container-id", "credential-value")
	if err == nil || inspectionError(err).Error() != "runtime input inspection timed out" {
		t.Fatalf("deadline: %v", err)
	}
	for _, cause := range []error{err, errors.New("excluded-container-id credential-value")} {
		for _, text := range []string{"excluded-container-id", "credential-value"} {
			if strings.Contains(inspectionError(cause).Error(), text) {
				t.Fatal("command error leaked arguments")
			}
		}
	}
}

func TestRuntimeCommandOutputBound(t *testing.T) {
	const timeout = 2 * time.Second
	for _, redirect := range []string{"", " >&2"} {
		t.Run("redirect="+redirect, func(t *testing.T) {
			start := time.Now()
			out, diagnostic, err := commandWithinLimit(timeout, 32, t.TempDir(), nil, "/bin/sh", "-c", "printf '%033d' 0"+redirect+"; exec /bin/sleep 5", "excluded-container-id", "credential-value")
			if !errors.Is(err, errInspectionOutputLimit) {
				t.Fatalf("output overflow waited for the deadline or succeeded: %v", err)
			}
			if time.Since(start) >= timeout {
				t.Fatal("output overflow did not stop the inspection before its deadline")
			}
			if len(out) != 0 || len(diagnostic) != 0 {
				t.Fatal("output overflow returned a truncated capture")
			}
			for _, text := range []string{"excluded-container-id", "credential-value"} {
				if strings.Contains(inspectionError(err).Error(), text) {
					t.Fatal("bounded command error leaked arguments")
				}
			}
		})
	}
	out, diagnostic, err := commandWithinLimit(timeout, 32, t.TempDir(), nil, "/bin/sh", "-c", "printf '%032d' 0; printf '%032d' 0 >&2")
	if err != nil || string(out) != strings.Repeat("0", 32) || string(diagnostic) != strings.Repeat("0", 32) {
		t.Fatalf("exact output allowance was refused or truncated: %q, %q, %v", out, diagnostic, err)
	}
}
