package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// checkout is a repository with the two scripts, two Go modules and stand-ins for all programs that the scripts start. Each stand-in writes what it
// was asked into the file asked.
type checkout struct {
	t    *testing.T
	root string
}

func newCheckout(t *testing.T) checkout {
	t.Helper()
	c := checkout{t, t.TempDir()}
	for name, at := range map[string]string{"../on-main.sh": "tools/incremental/on-main.sh", "before-bazel.sh": "tools/incremental/leaveout/before-bazel.sh"} {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		c.write(at, string(text))
	}
	for _, name := range []string{"a/go.mod", "a/one/BUILD.bazel", "a/one/one_test.go", "a/two/BUILD.bazel", "b/go.mod", "b/BUILD.bazel", "b/b_test.go", "state/store/empty"} {
		c.write(name, "")
	}
	c.write("bin/bazel", `#!/bin/bash
verb=$1; shift
echo "bazel $verb $*" >> "$ASKED"
case $verb in
  query) [[ -z ${QUERY_ENDS:-} ]] || exit "$QUERY_ENDS"; printf '%s\n' //a/one:held //a/one:changed //a/two:broken //b:held ;;
  info) echo /base ;;
  test)
    for arg; do case $arg in --target_pattern_file=*) sed 's/^/tests /' "${arg#*=}" >> "$ASKED" ;; --build_event_json_file=*) echo events > "${arg#*=}" ;; esac; done
    exit "${TEST_ENDS:-0}" ;;
esac
`)
	c.write("bin/targets", `#!/bin/bash
echo "targets $MODULE" >> "$ASKED"
[[ $MODULE != "${BREAKS:-}" ]] || exit 1
while (($#)); do case $1 in -out) out=$2 ;; -tests) tests=$2 ;; esac; shift; done
if [[ -n ${tests:-} ]]; then echo '{}' > "$out"; else printf '\texample.com/plain\n-race\texample.com/%s\n' "$MODULE" > "$out"; fi
`)
	c.write("bin/gotests", "#!/bin/bash\necho \"gotests $*\" >> \"$ASKED\"; cat > /dev/null; echo 'example.com/x TestA: TestA'\n")
	c.write("bin/incremental-engine", "#!/bin/bash\necho \"engine $1 in ${PWD##*/}\" >> \"$ASKED\"\n[[ $1 != run ]] || exit \"${ENGINE_ENDS:-0}\"\n")
	c.write("bin/leaveout", `#!/bin/bash
echo "leaveout $*" >> "$ASKED"
while (($#)); do case $1 in -list) list=$2 ;; -report) report=$2 ;; -parts) parts=$2 ;; esac; shift; done
sed -i "\#^//$MODULE.*:held\$#d" "$list"; echo "some hold" > "$report"
[[ -z ${parts:-} ]] || printf '//%s:part\tTestA\tstored pass recorded at c1\n' "$MODULE" > "$parts"
`)
	c.write("bin/passed", "#!/bin/bash\necho \"passed $(grep -o -- -targets <<< \"$*\" | wc -l)\" >> \"$ASKED\"\n")
	return c
}

func (c checkout) write(name, text string) {
	c.t.Helper()
	at := filepath.Join(c.root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(text), 0o755)); err != nil {
		c.t.Fatal(err)
	}
}

// onMain runs on-main.sh and gives what it printed, what its programs were asked, and how it ended.
func (c checkout) onMain(environment []string, args ...string) (out, asked string, err error) {
	c.t.Helper()
	at := filepath.Join(c.t.TempDir(), "asked")
	cmd := exec.Command("bash", append([]string{filepath.Join(c.root, "tools/incremental/on-main.sh")}, args...)...)
	cmd.Dir = c.root
	stand := []string{"PATH=" + filepath.Join(c.root, "bin") + ":" + os.Getenv("PATH"), "BAZEL=" + filepath.Join(c.root, "bin/bazel"), "ASKED=" + at, "BAZEL_FLAGS=--config=ci"}
	for _, name := range []string{"RUN", "MODULE", "WITHOUT", "P", "TARGETS_OUT", "GOFLAGS", "TEST_ENDS", "ENGINE_ENDS", "BREAKS", "QUERY_ENDS"} {
		stand = append(stand, name+"=")
	}
	cmd.Env = append(os.Environ(), append(stand, environment...)...)
	var said strings.Builder
	cmd.Stdout, cmd.Stderr = &said, c.t.Output()
	err = cmd.Run()
	text, _ := os.ReadFile(at)
	return said.String(), string(text), err
}

func TestTheOtherRunLeavesOutWhatThisOneTakes(t *testing.T) {
	c := newCheckout(t)
	for _, text := range []string{"", "# a/one\n\n"} {
		c.write("tools/incremental/on-main.txt", text)
		if out, _, err := c.onMain(nil, "patterns"); out != "" || err != nil {
			t.Errorf("with %q in the list the patterns are %q (%v), want none", text, out, err)
		}
	}
	c.write("tools/incremental/on-main.txt", "a/one\na/gone\nb since today\n")
	if out, _, err := c.onMain(nil, "patterns"); out != "-//a/one:all\n-//b:all\n" || err != nil {
		t.Errorf("the patterns are %q (%v)", out, err)
	}
}

func TestPackagesWithAndWithoutOptionsAreAskedFor(t *testing.T) {
	c := newCheckout(t)
	c.write("tools/incremental/on-main.txt", "a/one\n")
	_, asked, err := c.onMain(nil, "run", "state", "report")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gotests -keep ", "-list example.com/plain\n", "gotests -race -keep ", "-list example.com/a\n"} {
		if !strings.Contains(asked, want) {
			t.Errorf("nothing was asked with %q:\n%s", want, asked)
		}
	}
}

func TestBazelTestsOnMainWhatDoesNotHold(t *testing.T) {
	c := newCheckout(t)
	c.write("tools/incremental/on-main.txt", "a/one\na/two\nb\n")
	tests := func(asked string) string {
		var out []string
		for line := range strings.Lines(asked) {
			if label, ok := strings.CutPrefix(strings.TrimSpace(line), "tests "); ok {
				out = append(out, label)
			}
		}
		return strings.Join(out, " ")
	}
	const held, broken = "some hold\n", "on-main: the step for %s ended with 1, so Bazel tests all of it\n"
	for _, one := range []struct {
		name        string
		environment []string
		tests, note string
		ends        int
		reports     string
	}{
		{"all goes well", nil, "//a/one:changed //a/two:broken", "passed 2", 0, held + held},
		{"a test fails in Bazel", []string{"TEST_ENDS=3"}, "//a/one:changed //a/two:broken", "passed 2", 3, held + held},
		{"a test fails in the engine", []string{"ENGINE_ENDS=1"}, "//a/one:changed //a/two:broken", "passed 2", 0, held + held},
		{"the last module cannot be read", []string{"BREAKS=b"}, "//a/one:changed //a/two:broken //b:held", "passed 1", 0, held + fmt.Sprintf(broken, "b")},
		{"the first module cannot be read", []string{"BREAKS=a"}, "//a/one:held //a/one:changed //a/two:broken", "passed 1", 0, fmt.Sprintf(broken, "a") + held},
		{"Bazel cannot name the tests", []string{"QUERY_ENDS=2"}, "", "bazel query", 2, ""},
	} {
		t.Run(one.name, func(t *testing.T) {
			_, asked, err := c.onMain(one.environment, "run", "state", "report")
			ends := 0
			if failed := (*exec.ExitError)(nil); errors.As(err, &failed) {
				ends = failed.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if got := tests(asked); got != one.tests || ends != one.ends || !strings.Contains(asked, one.note) {
				t.Errorf("bazel tests %q and the end is %d, want %q and %d, with %q in what was asked:\n%s", got, ends, one.tests, one.ends, one.note, asked)
			}
			report, err := os.ReadFile(filepath.Join(c.root, "report"))
			first, rest, _ := strings.Cut(string(report), "\n")
			if one.ends == 2 {
				first, rest = "4 targets in 3 packages: ", ""
				if !strings.Contains(string(report), "stopped before") {
					t.Errorf("after a stop the report is %q (%v)", report, err)
				}
			}
			if err != nil || !strings.HasPrefix(first, "4 targets in 3 packages: ") || rest != one.reports {
				t.Errorf("the report is %q (%v), want the first line and then\n%s", report, err, one.reports)
			}
		})
	}
}

func TestWithNoPackageNothingRunsOnMain(t *testing.T) {
	c := newCheckout(t)
	_, asked, err := c.onMain(nil, "run", "state", "report")
	if asked != "" || err != nil {
		t.Errorf("without a list the programs were asked %q (%v), want nothing", asked, err)
	}
}

func TestAPackageOutsideAnyGoModuleIsTestedWhole(t *testing.T) {
	c := newCheckout(t)
	c.write("c/BUILD.bazel", "")
	c.write("tools/incremental/on-main.txt", "c\n")
	_, asked, err := c.onMain(nil, "run", "state", "report")
	report, readErr := os.ReadFile(filepath.Join(c.root, "report"))
	want := "tests //a/one:held\ntests //a/one:changed\ntests //a/two:broken\ntests //b:held\n"
	if err != nil || readErr != nil || !strings.Contains(asked, want) || !strings.Contains(string(report), "no package here is in a Go module") {
		t.Errorf("the end is %v, the report %q (%v), and the programs were asked\n%s", err, report, readErr, asked)
	}
}

// beforeBazel runs before-bazel.sh for one module, and gives what its programs were asked.
func (c checkout) beforeBazel(environment ...string) string {
	c.t.Helper()
	at := filepath.Join(c.t.TempDir(), "asked")
	c.write("list", "//a/one:held\n//a/one:changed\n//b:held\n")
	cmd := exec.Command("bash", filepath.Join(c.root, "tools/incremental/leaveout/before-bazel.sh"), "list", "state", "report")
	cmd.Dir = c.root
	stand := []string{"PATH=" + filepath.Join(c.root, "bin") + ":" + os.Getenv("PATH"), "BAZEL=" + filepath.Join(c.root, "bin/bazel"), "ASKED=" + at, "BAZEL_FLAGS=--config=ci"}
	for _, name := range []string{"RUN", "PARTS", "P", "TARGETS_OUT", "GOFLAGS"} {
		stand = append(stand, name+"=")
	}
	cmd.Env = append(os.Environ(), append(stand, environment...)...)
	cmd.Stdout, cmd.Stderr = c.t.Output(), c.t.Output()
	if err := cmd.Run(); err != nil {
		c.t.Fatal(err)
	}
	text, _ := os.ReadFile(at)
	return string(text)
}

func TestWithPartsTheStepMakesTheRepositoryOfTheListsAndAddsToIt(t *testing.T) {
	c := newCheckout(t)
	if asked := c.beforeBazel("MODULE=a"); strings.Contains(asked, "-parts") {
		t.Errorf("without PARTS leaveout was asked for parts:\n%s", asked)
	}
	dir := filepath.Join(t.TempDir(), "stored-passes")
	c.beforeBazel("MODULE=a", "PARTS="+dir)
	c.beforeBazel("MODULE=b", "PARTS="+dir)
	want := map[string]string{
		"REPO.bazel":  "",
		"BUILD.bazel": "exports_files([\"lists.tsv\"])\n",
		"lists.tsv":   "//a:part\tTestA\tstored pass recorded at c1\n//b:part\tTestA\tstored pass recorded at c1\n",
	}
	for name, text := range want {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != text {
			t.Errorf("%s holds %q (%v), want %q", name, got, err, text)
		}
	}
}
