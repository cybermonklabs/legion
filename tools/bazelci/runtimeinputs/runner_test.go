package runtimeinputs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
		{"bin2/gofmt", "gofmt fixture\n", 0o755},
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

func TestRunnerIncludesFormatterBytes(t *testing.T) {
	root, host := fixtureRunner(t)
	formatter := root + "/bin1/gofmt"
	writeFixture(t, formatter, "formatter bytes one\n", 0o755)
	before, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	tools := before["tools"].(map[string]any)
	if tools["gofmt"] == nil {
		t.Fatal("the host formatter has no declared runtime input")
	}
	beforeID, err := inputidentity.Identity(before)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, formatter, "formatter bytes two\n", 0o755)
	after, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	afterID, err := inputidentity.Identity(after)
	if err != nil {
		t.Fatal(err)
	}
	if afterID == beforeID {
		t.Fatal("changed formatter bytes did not change the runner identity")
	}
}

// censusPrograms are host programs that cached tests run and no declared tool supplies, each
// beside a test that runs it: wrapper.sh's tee, database-skips.sh's awk, comm, wc and paste,
// repocache_test's stat, red_at_base_test's ls, wc, cat, env and sleep, harness_pool_test's stat,
// main_bypass_check_test's yq, release_push_test's changie and ssh, go_cache_working_set_test's go,
// workspace_test's codegraph, bun_test_harness's psql, test-fixtures'
// echo, Bazel's own test-setup.sh's whoami (every test), the wrapped Go tests' file, the dispatch
// e2e shards' locale, weed and wget, leakguard_test's tput and yes, ci_leg_test's df; and every
// other program the PATH-shim observation saw run, from a call it could tie to a test or not
// (getopt, lsb_release, stdbuf and tree among them), since a test that starts a program with an
// environment of its own hides the test's name from it. ldd, which the runner itself runs, is
// TestRunnerKeysTheLddItRuns's. The list is kept here, apart from runnerTools, on purpose: it is
// what fails when a name a test runs is dropped from runnerTools, which a copy read from
// runnerTools could never do.
var censusPrograms = []string{
	"awk", "base64", "basename", "bazel", "blkid", "bun", "bunx", "busybox", "bwrap", "cat", "changie",
	"cksum", "cmp", "codegraph", "comm", "crane", "cut", "dash", "date", "dd", "df", "diff", "du", "echo",
	"env", "false", "file", "getconf", "getent", "getopt", "gh", "go", "groups", "gzip", "head", "helm",
	"iconv", "id", "initdb", "install", "ip", "jj", "kill", "lake", "locale", "ls", "lsb_release",
	"lscpu", "mise", "mkfifo", "mkfs.ext4", "mount", "nice", "nm", "node", "nohup", "npm", "nproc", "od",
	"openssl", "paste", "patch", "perl", "pg_config", "pg_dump", "pg_isready", "pg_restore", "pkill",
	"printenv", "ps", "psql", "pulumi", "pulumi-language-go", "pulumi-language-yaml", "python", "quint",
	"readelf", "realpath", "rmdir", "setpriv", "setsid", "shasum", "sleep", "split", "ssh", "ssh-keygen",
	"stat", "stdbuf", "sudo", "systemd-run", "tac", "tail", "taskset", "tee", "test", "timeout", "tmux",
	"touch", "tput", "tr", "tree", "true", "umount", "uniq", "unshare", "wc", "weed", "wget", "whoami",
	"yes", "yq", "zsh",
}

// runner_tools.txt holds one program name to a line, each line ended by a newline. runner.go
// splits it on any white space and setup-bazel's warm-up reads it a line at a time, dropping a last
// line with no newline; only this format gives both the same names.
func TestRunnerToolsListHoldsOneNameALine(t *testing.T) {
	if err := oneNameALine(runnerToolsList); err != nil {
		t.Errorf("runner_tools.txt: %v", err)
	}
	for _, planted := range []string{
		"awk\nbase64 basename\n",
		"awk\n# the shared wrappers\n",
		"awk\n\nbash\n",
		"awk\n bash\n",
		"awk\nbash",
		"awk\nawk\n",
	} {
		if oneNameALine(planted) == nil {
			t.Errorf("%q passed", planted)
		}
	}
}

// named_runner_tools.txt holds one tool to a line, each line ended by a newline: its name, then
// the programs it is run by, one space between words, as runner-tool-shims.sh and setup-bazel's
// warm-up read it. A program is named once, in one tool, and in no line of runner_tools.txt: a
// program in both would put a named tool's bytes back in every test's key.
func TestNamedToolsListHoldsOneToolALine(t *testing.T) {
	if err := oneToolALine(namedRunnerToolsList, runnerToolsList); err != nil {
		t.Errorf("named_runner_tools.txt: %v", err)
	}
	for _, planted := range []struct{ named, base string }{
		{"node node npm\ngh gh", "awk\n"},
		{"node node npm\n\ngh gh\n", "awk\n"},
		{"node  node npm\n", "awk\n"},
		{"node\n", "awk\n"},
		{"node node npm\nnpm npm\n", "awk\n"},
		{"node node npm\nnode gh\n", "awk\n"},
		{"Node node\n", "awk\n"},
		{"node node npm\n", "awk\nnpm\n"},
	} {
		if oneToolALine(planted.named, planted.base) == nil {
			t.Errorf("%q beside %q passed", planted.named, planted.base)
		}
	}
	if len(namedRunnerTools) == 0 {
		t.Fatal("no named tool")
	}
	for _, tool := range NamedRunnerTools() {
		if !regexp.MustCompile(`^LEGION_RUNNER_TOOL_[A-Z0-9]+$`).MatchString(tool.Variable()) {
			t.Errorf("%s: variable %s", tool.Name, tool.Variable())
		}
	}
}

var toolName = regexp.MustCompile(`^[a-z0-9]+$`)

func oneToolALine(named, base string) error {
	if !strings.HasSuffix(named, "\n") {
		return errors.New("the last line has no newline")
	}
	inBase := map[string]bool{}
	for _, name := range strings.Fields(base) {
		inBase[name] = true
	}
	tools, programs := map[string]bool{}, map[string]bool{}
	for i, line := range strings.Split(strings.TrimSuffix(named, "\n"), "\n") {
		words := strings.Split(line, " ")
		if len(words) < 2 || !toolName.MatchString(words[0]) {
			return fmt.Errorf("line %d, %q, is not a tool name and its programs", i+1, line)
		}
		if tools[words[0]] {
			return fmt.Errorf("line %d names the tool %s again", i+1, words[0])
		}
		tools[words[0]] = true
		for _, program := range words[1:] {
			switch {
			case !programName.MatchString(program):
				return fmt.Errorf("line %d, %q: %q is not one program name", i+1, line, program)
			case programs[program]:
				return fmt.Errorf("line %d names the program %s again", i+1, program)
			case inBase[program]:
				return fmt.Errorf("line %d names %s, which runner_tools.txt holds too", i+1, program)
			}
			programs[program] = true
		}
	}
	return nil
}

func toolIdentity(t *testing.T, host Host, name string) string {
	t.Helper()
	for _, tool := range NamedRunnerTools() {
		if tool.Name != name {
			continue
		}
		value, err := RunnerTool(host, tool)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := inputidentity.Identity(value)
		if err != nil {
			t.Fatal(err)
		}
		return identity
	}
	t.Fatalf("no named tool %s", name)
	return ""
}

// A runner image update that moves node (runner images 20261207.207 and 20261213.212 differ in
// node, npm, gh, yq and pulumi) re-keys the tests that run node, which inherit
// LEGION_RUNNER_TOOL_NODE, and no other: LEGION_RUNNER_TOOLS and every other named identity stay.
func TestANamedToolsBytesMoveItsIdentityAlone(t *testing.T) {
	root, host := fixtureRunner(t)
	for _, tool := range NamedRunnerTools() {
		for _, program := range tool.Programs {
			writeFixture(t, root+"/bin2/"+program, program+" one\n", 0o755)
		}
	}
	identities := func() map[string]string {
		got := map[string]string{"LEGION_RUNNER_TOOLS": runnerIdentity(t, host)}
		for _, tool := range NamedRunnerTools() {
			got[tool.Variable()] = toolIdentity(t, host, tool.Name)
		}
		return got
	}
	before := identities()
	for _, program := range []string{"node", "npm"} {
		writeFixture(t, root+"/bin2/"+program, program+" two\n", 0o755)
		after := identities()
		for variable, identity := range after {
			moved := identity != before[variable]
			if want := variable == "LEGION_RUNNER_TOOL_NODE"; moved != want {
				t.Errorf("a changed %s moved %s: %v, want %v", program, variable, moved, want)
			}
		}
		writeFixture(t, root+"/bin2/"+program, program+" one\n", 0o755)
	}
	writeFixture(t, root+"/bin2/stat", "stat two\n", 0o755)
	after := identities()
	for variable, identity := range after {
		if moved, want := identity != before[variable], variable == "LEGION_RUNNER_TOOLS"; moved != want {
			t.Errorf("a changed stat moved %s: %v, want %v", variable, moved, want)
		}
	}
	// A named tool missing from the runner is null, so a test that skips without it is not served
	// on a runner that has it.
	if err := os.Remove(root + "/bin2/gh"); err != nil {
		t.Fatal(err)
	}
	if toolIdentity(t, host, "gh") == before["LEGION_RUNNER_TOOL_GH"] {
		t.Error("a runner with no gh gave the identity of one with gh")
	}
}

var programName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

func oneNameALine(list string) error {
	if !strings.HasSuffix(list, "\n") {
		return errors.New("the last line has no newline")
	}
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSuffix(list, "\n"), "\n") {
		if !programName.MatchString(line) {
			return fmt.Errorf("line %d, %q, is not one program name", i+1, line)
		}
		if seen[line] {
			return fmt.Errorf("line %d, %q, repeats a name", i+1, line)
		}
		seen[line] = true
	}
	return nil
}

func sha256Hex(contents string) string {
	sum := sha256.Sum256([]byte(contents))
	return hex.EncodeToString(sum[:])
}

func runnerIdentity(t *testing.T, host Host) string {
	t.Helper()
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := inputidentity.Identity(value)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestRunnerKeysEachHostProgramTheTestsRun(t *testing.T) {
	root, host := fixtureRunner(t)
	for _, name := range censusPrograms {
		writeFixture(t, root+"/bin2/"+name, name+" bytes\n", 0o755)
	}
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	keyed := map[string]any{}
	for name, inputs := range value["tools"].(map[string]any) {
		keyed[name] = inputs
	}
	// A named tool's programs are keyed by its own identity, and not by LEGION_RUNNER_TOOLS.
	for _, tool := range NamedRunnerTools() {
		named, err := RunnerTool(host, tool)
		if err != nil {
			t.Fatal(err)
		}
		for name, inputs := range named["programs"].(map[string]any) {
			if _, twice := keyed[name]; twice {
				t.Errorf("%s: keyed by LEGION_RUNNER_TOOLS and by %s", name, tool.Variable())
			}
			keyed[name] = inputs
		}
	}
	for _, name := range censusPrograms {
		inputs, ok := keyed[name].(map[string]any)
		if !ok {
			t.Errorf("%s: %#v, want its bytes", name, keyed[name])
			continue
		}
		if got, want := inputs["bytes"], sha256Hex(name+" bytes\n"); got != want {
			t.Errorf("%s: bytes %v, want %s", name, got, want)
		}
	}
}

// The runner resolves each ELF program's libraries with the ldd first on PATH, so that ldd's own
// bytes are in the value too.
func TestRunnerKeysTheLddItRuns(t *testing.T) {
	_, host := fixtureRunner(t)
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	ldd, ok := value["tools"].(map[string]any)["ldd"].(map[string]any)
	if !ok || ldd["bytes"] != sha256Hex(fixtureLDD) {
		t.Errorf("ldd: %#v, want the bytes of the fixture's ldd", value["tools"].(map[string]any)["ldd"])
	}
}

// A copy of a program first on PATH, as the cache control plants one: its unchanged bytes give the
// runner the same identity, so a rerun reuses its results; one changed byte at the same path gives
// another.
func TestRunnerIdentityFollowsAProgramsBytesAtOnePath(t *testing.T) {
	root, host := fixtureRunner(t)
	host.Path = root + "/bin0:" + host.Path
	t.Setenv("PATH", host.Path)
	writeFixture(t, root+"/bin0/stat", "stat bytes\n", 0o755)
	before := runnerIdentity(t, host)
	writeFixture(t, root+"/bin0/stat", "stat bytes\n", 0o755)
	if again := runnerIdentity(t, host); again != before {
		t.Fatalf("the same bytes at the same path gave %s, then %s", before, again)
	}
	writeFixture(t, root+"/bin0/stat", "stat bytes\x00\n", 0o755)
	if changed := runnerIdentity(t, host); changed == before {
		t.Fatal("a changed stat at the same path did not change the runner identity")
	}
}

func TestASecondJJFirstOnPathChangesTheRunnerIdentity(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/bin2/jj", "jj one\n", 0o755)
	before := runnerIdentity(t, host)
	writeFixture(t, root+"/bin0/jj", "jj two\n", 0o755)
	host.Path = root + "/bin0:" + host.Path
	t.Setenv("PATH", host.Path)
	if after := runnerIdentity(t, host); after == before {
		t.Fatal("a second jj first on PATH did not change the runner identity")
	}
}

// A test that skips where a program is missing passes either way, so the runner without the
// program and the runner with it must give different identities: else a skip taken on the one is
// served on the other.
func TestAnAbsentProgramAndAPresentOneGiveDifferentIdentities(t *testing.T) {
	root, host := fixtureRunner(t)
	absent, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	if tools := absent["tools"].(map[string]any); tools["codegraph"] != nil {
		t.Fatalf("codegraph absent: %#v, want null", tools["codegraph"])
	}
	without := runnerIdentity(t, host)
	writeFixture(t, root+"/bin2/codegraph", "codegraph bytes\n", 0o755)
	if with := runnerIdentity(t, host); with == without {
		t.Fatal("a codegraph on PATH gave the identity of a runner with none")
	}
}

// A host initdb runs `locale -a` and creates a collation for each locale it lists, which glibc
// reads from <prefix>/lib/locale: the locale-archive and each locale's own directory. Those files
// are keyed, so a runner whose locales differ, and a test's sort order with them, reuses no result.
func TestRunnerKeysTheLocaleDataInitdbLists(t *testing.T) {
	root, host := fixtureRunner(t)
	prefix := root + "/usr"
	files := map[string]string{
		"lib/locale/locale-archive":         "\x00locale archive\n",
		"lib/locale/C.utf8/LC_CTYPE":        "C.utf8 ctype\n",
		"lib/locale/C.utf8/LC_MESSAGES/SYS": "C.utf8 messages\n",
	}
	for name, contents := range files {
		writeFixture(t, prefix+"/"+name, contents, 0o644)
	}
	locales := func() string {
		value, err := Runner(host)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inputidentity.Canonical(value["host_locales"])
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	if got := locales(); got != "null" {
		t.Errorf("no prefix: %s, want null", got)
	}
	host.PostgreSQLPrefix = root + "/missing"
	if got := locales(); got != "null" {
		t.Errorf("a prefix with no lib/locale: %s, want null", got)
	}
	host.PostgreSQLPrefix = prefix
	want := `{"C.utf8/LC_CTYPE":"` + sha256Hex(files["lib/locale/C.utf8/LC_CTYPE"]) +
		`","C.utf8/LC_MESSAGES/SYS":"` + sha256Hex(files["lib/locale/C.utf8/LC_MESSAGES/SYS"]) +
		`","locale-archive":"` + sha256Hex(files["lib/locale/locale-archive"]) + `"}`
	if got := locales(); got != want {
		t.Fatalf("host_locales:\n got %s\nwant %s", got, want)
	}
	before := runnerIdentity(t, host)
	writeFixture(t, prefix+"/lib/locale/locale-archive", files["lib/locale/locale-archive"]+"\x00", 0o644)
	if changed := runnerIdentity(t, host); changed == before {
		t.Error("a byte appended to the locale-archive did not change the runner identity")
	}
}

// Debian's and Ubuntu's PostgreSQL is off PATH: each major's programs under
// <prefix>/lib/postgresql/<major>/bin, its modules under .../lib and its extensions' files under
// <prefix>/share/postgresql/<major>/extension. The API's restore takes the newest major's, and
// /usr/bin/psql is a wrapper that runs the newest's psql.
// Every major's files are keyed, so whichever a test takes, and whether it finds one, is in the
// identity.
func TestRunnerKeysEachHostPostgreSQLMajor(t *testing.T) {
	root, host := fixtureRunner(t)
	prefix := root + "/usr"
	files := map[string]string{
		"lib/postgresql/16/bin/initdb":                     "initdb 16\n",
		"lib/postgresql/16/bin/postgres":                   "\x7fELF postgres 16\n",
		"lib/postgresql/16/lib/vector.so":                  "vector 16\n",
		"lib/postgresql/16/lib/bitcode/vector/x.bc":        "bitcode 16\n",
		"share/postgresql/16/extension/vector.control":     "default_version = '0.8.0'\n",
		"share/postgresql/16/extension/vector--0.8.0.sql":  "create function vector_in();\n",
		"lib/postgresql/18/bin/initdb":                     "initdb 18\n",
		"share/postgresql/17/extension/without-server.sql": "no lib/postgresql/17\n",
	}
	for name, contents := range files {
		writeFixture(t, prefix+"/"+name, contents, 0o755)
	}
	if err := os.Symlink("initdb", prefix+"/lib/postgresql/18/bin/initdb-link"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prefix+"/lib/postgresql/18/bin/subdir", 0o755); err != nil {
		t.Fatal(err)
	}
	postgresql := func() string {
		value, err := Runner(host)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inputidentity.Canonical(value["host_postgresql"])
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	if got := postgresql(); got != "null" {
		t.Errorf("no PostgreSQL prefix: %s, want null", got)
	}
	host.PostgreSQLPrefix = root + "/missing"
	if got := postgresql(); got != "{}" {
		t.Errorf("a prefix with no lib/postgresql: %s, want {}", got)
	}
	host.PostgreSQLPrefix = prefix
	digest := func(name string) string { return `"` + sha256Hex(files[name]) + `"` }
	libraries := `{"` + root + `/lib/ld-fake.so":"` + sha256Hex("fake loader\n") + `","` + root + `/lib/libfake.so.1.2":"` + sha256Hex("fake library\n") + `"}`
	initdb18 := `{"bytes":` + digest("lib/postgresql/18/bin/initdb") + `,"libraries":{}}`
	want := `{"16":{"bin":{"initdb":{"bytes":` + digest("lib/postgresql/16/bin/initdb") + `,"libraries":{}},` +
		`"postgres":{"bytes":` + digest("lib/postgresql/16/bin/postgres") + `,"libraries":` + libraries + `}},` +
		`"extension":{"vector--0.8.0.sql":` + digest("share/postgresql/16/extension/vector--0.8.0.sql") +
		`,"vector.control":` + digest("share/postgresql/16/extension/vector.control") + `},` +
		`"lib":{"bitcode/vector/x.bc":` + digest("lib/postgresql/16/lib/bitcode/vector/x.bc") +
		`,"vector.so":` + digest("lib/postgresql/16/lib/vector.so") + `}},` +
		`"18":{"bin":{"initdb":` + initdb18 + `,"initdb-link":` + initdb18 + `},"extension":null,"lib":null}}`
	if got := postgresql(); got != want {
		t.Fatalf("host_postgresql:\n got %s\nwant %s", got, want)
	}
	before := runnerIdentity(t, host)
	if again := runnerIdentity(t, host); again != before {
		t.Fatalf("unchanged files gave %s, then %s", before, again)
	}
	for _, name := range []string{"lib/postgresql/18/bin/initdb", "lib/postgresql/16/lib/vector.so", "share/postgresql/16/extension/vector.control"} {
		writeFixture(t, prefix+"/"+name, files[name]+"changed\n", 0o755)
		if changed := runnerIdentity(t, host); changed == before {
			t.Errorf("a changed %s did not change the runner identity", name)
		}
		writeFixture(t, prefix+"/"+name, files[name], 0o755)
	}
	writeFixture(t, prefix+"/lib/postgresql/19/bin/initdb", "initdb 19\n", 0o755)
	if newer := runnerIdentity(t, host); newer == before {
		t.Error("a newer major's programs did not change the runner identity")
	}
}

// fixturePython stands in for python3: it refuses any arguments but the runner's isolated script
// run and prints FAKE_PYTHON_OUTPUT, or exits with FAKE_PYTHON_EXIT.
const fixturePython = `#!/bin/sh
[ "$1 $2 $3" = "-I -B -c" ] || { echo "python3 stand-in: arguments $*" >&2; exit 3; }
[ -z "$FAKE_PYTHON_EXIT" ] || exit "$FAKE_PYTHON_EXIT"
printf '%s' "$FAKE_PYTHON_OUTPUT"
`

func TestRunnerKeysWhatPython3LoadsForPyYAMLAndLibpq(t *testing.T) {
	root, host := fixtureRunner(t)
	writeFixture(t, root+"/bin1/python3", fixturePython, 0o755)
	files := map[string]string{
		"site/yaml/__init__.py": "yaml init\n",
		"site/yaml/loader.py":   "yaml loader\n",
		"site/yaml/_yaml.so":    "\x7fELF fake yaml extension\n",
		"lib/libpq.so.5.16":     "\x7fELF fake libpq\n",
	}
	for name, contents := range files {
		writeFixture(t, root+"/"+name, contents, 0o644)
	}
	if err := os.Symlink("libpq.so.5.16", root+"/lib/libpq.so.5"); err != nil {
		t.Fatal(err)
	}
	output, err := json.Marshal(map[string]any{
		"yaml": map[string]string{
			"yaml":        root + "/site/yaml/__init__.py",
			"yaml.loader": root + "/site/yaml/loader.py",
			"yaml._yaml":  root + "/site/yaml/_yaml.so",
		},
		"libpq": root + "/lib/libpq.so.5",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PYTHON_OUTPUT", string(output))
	value, err := Runner(host)
	if err != nil {
		t.Fatal(err)
	}
	got, err := inputidentity.Canonical(value["python3_imports"])
	if err != nil {
		t.Fatal(err)
	}
	libraries := `{"` + root + `/lib/ld-fake.so":"` + sha256Hex("fake loader\n") + `","` + root + `/lib/libfake.so.1.2":"` + sha256Hex("fake library\n") + `"}`
	want := `{"libpq":{"bytes":"` + sha256Hex(files["lib/libpq.so.5.16"]) + `","libraries":` + libraries + `},` +
		`"yaml":{"yaml":{"bytes":"` + sha256Hex(files["site/yaml/__init__.py"]) + `","libraries":{}},` +
		`"yaml._yaml":{"bytes":"` + sha256Hex(files["site/yaml/_yaml.so"]) + `","libraries":` + libraries + `},` +
		`"yaml.loader":{"bytes":"` + sha256Hex(files["site/yaml/loader.py"]) + `","libraries":{}}}}`
	if string(got) != want {
		t.Fatalf("python3_imports:\n got %s\nwant %s", got, want)
	}
	before := runnerIdentity(t, host)
	for _, name := range []string{"site/yaml/loader.py", "lib/libpq.so.5.16"} {
		writeFixture(t, root+"/"+name, files[name]+"changed\n", 0o644)
		if changed := runnerIdentity(t, host); changed == before {
			t.Errorf("changed bytes of %s did not change the runner identity", name)
		}
		writeFixture(t, root+"/"+name, files[name], 0o644)
	}
}

func TestPython3ImportsThatAreNotThereAndPython3sThatFail(t *testing.T) {
	root, host := fixtureRunner(t)
	imports := func() (string, error) {
		value, err := Runner(host)
		if err != nil {
			return "", err
		}
		got, err := inputidentity.Canonical(value["python3_imports"])
		return string(got), err
	}
	if got, err := imports(); err != nil || got != "null" {
		t.Errorf("no python3: %s, %v; want null", got, err)
	}
	writeFixture(t, root+"/bin1/python3", fixturePython, 0o755)
	t.Setenv("FAKE_PYTHON_OUTPUT", `{"yaml": null, "libpq": null}`)
	if got, err := imports(); err != nil || got != `{"libpq":null,"yaml":null}` {
		t.Errorf("a python3 with neither: %s, %v", got, err)
	}
	t.Setenv("FAKE_PYTHON_OUTPUT", "not json")
	if _, err := imports(); err == nil {
		t.Error("a python3 that printed no JSON gave no error")
	}
	t.Setenv("FAKE_PYTHON_EXIT", "1")
	if _, err := imports(); err == nil {
		t.Error("a python3 that failed gave no error")
	}
}

// The script names a module's bytecode beside its source: python3 runs a module's cached bytecode
// whenever the bytecode's header matches the source's size and time, so changed bytecode beside
// the same source runs other code.
func TestPython3ImportsScriptNamesEachModulesSourceAndBytecode(t *testing.T) {
	python := lookPath("python3", os.Getenv("PATH"))
	if python == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no python3 on PATH, which every CI runner has")
		}
		t.Skip("no python3 on PATH")
	}
	site := t.TempDir()
	writeFixture(t, site+"/yaml/__init__.py", "from . import loader\n", 0o644)
	writeFixture(t, site+"/yaml/loader.py", "LOADED = True\n", 0o644)
	if out, err := exec.Command(python, "-m", "compileall", "-q", site+"/yaml/__init__.py").CombinedOutput(); err != nil {
		t.Fatalf("compileall: %v: %s", err, out)
	}
	bytecode, err := exec.Command(python, "-c", "import importlib.util, sys; print(importlib.util.cache_from_source(sys.argv[1]))", site+"/yaml/__init__.py").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Not isolated, so the planted package comes first on its path; the runner isolates it.
	cmd := exec.Command(python, "-B", "-c", python3ImportsScript)
	cmd.Env = append(os.Environ(), "PYTHONPATH="+site)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var named struct{ YAML map[string]string }
	if err := json.Unmarshal(out, &named); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]string{
		"yaml":          site + "/yaml/__init__.py",
		"yaml bytecode": strings.TrimSpace(string(bytecode)),
		"yaml.loader":   site + "/yaml/loader.py",
	}
	if len(named.YAML) != len(want) {
		t.Errorf("yaml: %v, want %v", named.YAML, want)
	}
	for label, path := range want {
		if named.YAML[label] != path {
			t.Errorf("yaml[%q] = %q, want %q", label, named.YAML[label], path)
		}
	}
}

// The runner's script on this machine's own python3, checked against what that python3 says when
// asked each question alone.
func TestPython3ImportsOnThisHost(t *testing.T) {
	path := os.Getenv("PATH")
	python := lookPath("python3", path)
	if python == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no python3 on PATH, which every CI runner has")
		}
		t.Skip("no python3 on PATH")
	}
	ask := func(script string) (string, bool) {
		out, err := exec.Command(python, "-I", "-c", script).Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	value, err := Runner(Host{Path: path, GitTemplateDir: t.TempDir() + "/none", Machine: "x86_64"})
	if err != nil {
		t.Fatal(err)
	}
	imports, ok := value["python3_imports"].(map[string]any)
	if !ok {
		t.Fatalf("python3_imports: %#v, want what %s loads", value["python3_imports"], python)
	}
	yamlFile, hasYAML := ask("import yaml; print(yaml.__file__)")
	yaml, _ := imports["yaml"].(map[string]any)
	switch {
	case hasYAML != (yaml != nil):
		t.Errorf("PyYAML imports: %v; python3_imports.yaml: %#v", hasYAML, imports["yaml"])
	case hasYAML:
		contents, err := os.ReadFile(yamlFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := yaml["yaml"].(map[string]any)["bytes"]; got != sha256Hex(string(contents)) {
			t.Errorf("yaml's bytes %v, want those of %s", got, yamlFile)
		}
		if _, ok := yaml["yaml.loader"]; !ok {
			t.Errorf("import yaml loaded no yaml.loader: %v", yaml)
		}
	}
	// As scripts/e2e/lib/loopback-dsn.py does: find it, load it, and take PQconninfoParse from it.
	soname, hasPQ := ask("import ctypes, ctypes.util, sys; name = ctypes.util.find_library('pq') or sys.exit(1); print(name); ctypes.CDLL(name).PQconninfoParse")
	libpq, _ := imports["libpq"].(map[string]any)
	if hasPQ != (libpq != nil) {
		t.Errorf("find_library('pq'): %q, %v; python3_imports.libpq: %#v", soname, hasPQ, imports["libpq"])
	}
	t.Logf("python3 %s: PyYAML %v (%s), libpq %v (%s)", python, hasYAML, yamlFile, hasPQ, soname)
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
	const want = "v1:sha256:51d793728d1f1472eab0c959acd340e96c3bb14f089d504c7469c2358e0cb107"
	if got != want {
		t.Errorf("runner identity %s, want Python's %s", got, want)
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
	if current.Machine != strings.TrimSpace(string(uname)) || current.Path != host.Path || current.GitTemplateDir != "" ||
		current.PostgreSQLPrefix != "/usr" {
		t.Errorf("CurrentHost = %+v, uname -m = %q", current, uname)
	}
}

// Python's json.dumps (sort_keys, compact separators, ASCII escapes) of the value fixtureRunner's
// layout gives; only its temporary absolute root has been replaced. No digest or projection is
// computed by the code under test here.
const pythonRunner = `{"compiler":{"cc1":{"bytes":"6a9b62ed34f291a4eac3b0a5ae4e8c2329334ce6c94a74714d045b829809a34b","libraries":{}},"collect2":{"bytes":"b6783e8117ca9089c1c3c87ab1f295d4a76c2205f2bc26556a30569e036e0e04","libraries":{}},"crtbegin.o":{"bytes":"8b3fd87f69cc56b3db11ca3a08264b03acd56617ea28c7909d4ac51efda2ea31","libraries":{}},"crtbeginS.o":null,"crtend.o":null,"crtendS.o":{"bytes":"a686a2bb9313f0564abcb9cdeb359bc3c3e33e0ab43e235007790e1ad7b5ae02","libraries":{}},"libgcc.a":{"bytes":"f0a17a43c74d2fe5474fa2fd29c8f14799e777d7d75a2cc4d11c20a6e7b161c5","libraries":{}},"libgcc_s.so.1":null,"liblto_plugin.so":{"bytes":"a2760b3ad107a56d74b3a4429f4b432db50c18427a0064357b5c1b17093bba0c","libraries":{"$ROOT/lib/ld-fake.so":"a7b535ddecc78867166390caf10d3772a3b033a3161bb5703e8b0d6b6d78cc18","$ROOT/lib/libfake.so.1.2":"717e91cb3bfd776bfbd979fabeb2c0a0e5a7d49f1ff35ec8b0713f3cc30032ec"}},"lto-wrapper":null,"lto1":null,"specs":null},"git_helpers":{".hidden":"e084a3683ef795d1cdbf5e9b253f2ca1f783ae0d0d6e47e419acbbc4fc80bbfa","a/b/c/deep":"64896f89fd11190013b70103e603a1c5826e56b7fb7d2197ab279b0690043599","bad\udcff":"1d7a363ce12430881ec56c9cf1409c49c491043618e598c356e2959040872f5a","caf\u00e9":"f6c83e3641a08ec21aebc01296ff12f5a46780f0fbadb1c8101309123b95d2c6","git-add":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","git-commit":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","mergetools/link":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5","mergetools/meld":"ffc4d59b64ec9cb285f4ea0b69799aab12dd05d4aefb8ab5694c5363ea02ecf5"},"git_templates":{"description":"699aea17cac71d0302d7979d92197faa9981524f6d2f10d6b7aedd6f55a18cce","hooks/pre-commit.sample":"0a18bec5e4bc66027ad63599f4ff2c31102274b6ecf596a0228dca6df5369ea6","info/exclude":"7fe9659aaee5f225c10e7b1625369bfd2d59c82b4d446fb47b5505b8c6b40057"},"host_locales":null,"host_postgresql":null,"machine":"x86_64","python3_imports":null,"schema":1,"tools":{"ar":null,"as":null,"awk":null,"base64":null,"basename":null,"bash":null,"bazel":null,"blkid":null,"bun":null,"bunx":null,"busybox":null,"bwrap":null,"cat":null,"cc":{"bytes":"42a063b9742244e42f9d95fb64afef33da4a80d63085909fe41506693bec26d7","libraries":{}},"changie":null,"chmod":null,"cksum":null,"cmp":null,"codegraph":null,"comm":null,"cp":null,"crane":null,"curl":{"bytes":"07912551645109ad90e181a16be432ba940e6aab1e839850748d04f620a9430d","libraries":{"$ROOT/lib/ld-fake.so":"a7b535ddecc78867166390caf10d3772a3b033a3161bb5703e8b0d6b6d78cc18","$ROOT/lib/libfake.so.1.2":"717e91cb3bfd776bfbd979fabeb2c0a0e5a7d49f1ff35ec8b0713f3cc30032ec"}},"cut":null,"dash":null,"date":null,"dd":null,"df":null,"diff":null,"dirname":null,"du":null,"echo":null,"env":null,"false":null,"file":null,"find":null,"flock":null,"gcc":{"bytes":"42a063b9742244e42f9d95fb64afef33da4a80d63085909fe41506693bec26d7","libraries":{}},"getconf":null,"getent":null,"getopt":null,"git":{"bytes":"6ae551e9f95d99cf7c23e51ebd919305b807d2ac6624a1f24e62fe7f1fbe5368","libraries":{}},"go":null,"gofmt":{"bytes":"3dcc864f7bcd960a1e1c9cf3cf46235d1f683e895e9740db28ccd644ff357bf1","libraries":{}},"grep":null,"groups":null,"gzip":null,"head":null,"iconv":null,"id":null,"initdb":null,"install":null,"ip":null,"jj":null,"jq":{"bytes":"8196d23ac8c03c26070c76c0f35d4a0f0b79d0b6aaca2a3a91ab317524645c24","libraries":{}},"kill":null,"lake":null,"ld":null,"ldd":{"bytes":"6439550f6827c8fa10771c57bf1981af43f9607edf7e58966cc72d3c831dbbe5","libraries":{}},"ln":null,"locale":null,"ls":null,"lsb_release":null,"lscpu":null,"mise":null,"mkdir":null,"mkfifo":null,"mkfs.ext4":null,"mktemp":null,"mount":null,"mv":null,"nice":null,"nm":null,"nohup":null,"nproc":null,"od":null,"openssl":null,"paste":null,"patch":null,"perl":null,"pg_config":null,"pg_dump":null,"pg_isready":null,"pg_restore":null,"pgrep":null,"pkg-config":null,"pkill":null,"printenv":null,"ps":null,"psql":null,"python":null,"python3":null,"quint":null,"readelf":null,"readlink":null,"realpath":null,"rm":null,"rmdir":null,"sed":null,"seq":null,"setpriv":null,"setsid":null,"sh":null,"sha256sum":null,"shasum":null,"sleep":null,"sort":null,"split":null,"ssh":null,"ssh-keygen":null,"stat":null,"stdbuf":null,"strace":null,"sudo":null,"systemd-run":null,"tac":null,"tail":null,"tar":null,"taskset":null,"tee":null,"test":null,"timeout":null,"tmux":null,"touch":null,"tput":null,"tr":null,"tree":null,"true":null,"umount":null,"uname":null,"uniq":null,"unshare":null,"unzip":null,"wc":null,"weed":null,"wget":null,"whoami":null,"xargs":null,"yes":null,"zsh":null}}`
