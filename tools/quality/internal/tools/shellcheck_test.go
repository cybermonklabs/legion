package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// shellcheckTestdata reads a captured output of testdata/shellcheck.
func shellcheckTestdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "shellcheck", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const shellcheckSC2086 = "Double quote to prevent globbing and word splitting."

func TestShellCheckParsesJSON1(t *testing.T) {
	// testdata/shellcheck/sc2086.stdout is what
	//   docker run --rm -v <dir>:/repo -w /repo --entrypoint shellcheck <ShellCheckImage> --norc --severity=style --format=json1 -- scripts/greet.sh 'scripts/a[1] b.sh'
	// printed, where each of the two files is `#!/bin/sh` and `echo $1`. It exited 1.
	findings, err := shellcheckParse(output{Stdout: shellcheckTestdata(t, "sc2086.stdout"), Exit: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{
		{Tool: census.ShellCheck, Rule: "SC2086", Path: "scripts/a[1] b.sh", Line: 2, Message: shellcheckSC2086},
		{Tool: census.ShellCheck, Rule: "SC2086", Path: "scripts/greet.sh", Line: 2, Message: shellcheckSC2086},
	}
	if !reflect.DeepEqual(findings, want) {
		t.Fatalf("findings = %#v\nwant %#v", findings, want)
	}
}

func TestShellCheckExit3IsUnreadable(t *testing.T) {
	// testdata/shellcheck/unknown-option.stderr is what the command of TestShellCheckParsesJSON1
	// printed on standard error with --no-such-option added before the files. It exited 3.
	_, err := shellcheckParse(output{Stderr: shellcheckTestdata(t, "unknown-option.stderr"), Exit: 3})
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, part := range []string{"exited 3", "unrecognized option `--no-such-option'"} {
		if !strings.Contains(unreadable.Reason, part) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, part)
		}
	}
}

func TestShellCheckOutputThatDoesNotParseIsUnreadable(t *testing.T) {
	for name, stdout := range map[string]string{"empty": "", "no comments list": `{"files":[]}`} {
		_, err := shellcheckParse(output{Stdout: []byte(stdout)})
		var unreadable *run.Unreadable
		if !errors.As(err, &unreadable) {
			t.Errorf("%s: err = %v, want *run.Unreadable", name, err)
		}
	}
}

func TestShellCheckVersionIsItsVersionLine(t *testing.T) {
	// testdata/shellcheck/version.stdout is what
	//   docker run --rm --entrypoint shellcheck <ShellCheckImage> --version
	// printed.
	version, err := shellcheckVersionOf(shellcheckTestdata(t, "version.stdout"))
	if err != nil {
		t.Fatal(err)
	}
	if version != shellcheckVersion {
		t.Fatalf("version = %q, want %q", version, shellcheckVersion)
	}
	if _, err := shellcheckVersionOf([]byte("ShellCheck\n")); err == nil {
		t.Fatal("an output with no version line read as a version")
	}
}

// TestShellCheckLoopRunsOneProcessPerFile runs ShellCheck without docker against a stub shellcheck
// on PATH (with /bin kept for sh), so the loop and the parser that reads its output run together.
// The stub finds one finding on its last argument and carries all its arguments in the message:
// a path with glob characters and a space comes back whole, each file has its own process with
// the severity, and a file whose process exits 137 is named alone.
func TestShellCheckLoopRunsOneProcessPerFile(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/bin/sh
for f; do :; done
case $f in *killed*) exit 137;; esac
printf '{"comments":[{"file":"%s","line":1,"code":2086,"message":"%s"}]}' "$f" "$*"
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "shellcheck"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/bin")
	files := []string{"scripts/a[1] b.sh", "c.sh"}
	got, err := shellcheckRun(context.Background(), t.TempDir(), false, files, "error")
	if err != nil {
		t.Fatal(err)
	}
	var want []diag.Finding
	for _, f := range files {
		want = append(want, diag.Finding{Tool: census.ShellCheck, Rule: "SC2086", Path: f, Line: 1, Message: "--norc --severity=error --format=json1 -- " + f})
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %#v\nwant %#v", got, want)
	}
	_, err = shellcheckRun(context.Background(), t.TempDir(), false, []string{"a.sh", "killed.sh"}, "error")
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.HasPrefix(unreadable.Reason, "killed.sh: shellcheck exited 137") || strings.Contains(unreadable.Reason, "a.sh") {
		t.Fatalf("err = %v, want *run.Unreadable naming killed.sh's exit 137 alone", err)
	}
}

// TestShellCheckEachParseReadsEachFilesStatus: the container prints each file's json1 output and
// then its exit status, so a file killed at the memory limit, or an answer for fewer files than
// were asked, is unreadable and named; the other files' findings are read as they are.
func TestShellCheckEachParseReadsEachFilesStatus(t *testing.T) {
	comment := `{"comments":[{"file":"a.sh","line":2,"code":1087,"message":"braces"}]}`
	findings, err := shellcheckEachParse(output{Stdout: []byte(comment + "\n{\"status\":1}\n{\"comments\":[]}\n{\"status\":0}\n")}, []string{"a.sh", "b.sh"})
	if err != nil || len(findings) != 1 || findings[0].Path != "a.sh" || findings[0].Rule != "SC1087" {
		t.Fatalf("findings %+v, err %v; want the SC1087 of a.sh alone", findings, err)
	}
	for name, c := range map[string]struct {
		stdout string
		parts  []string
	}{
		"killed": {comment + "\n{\"status\":1}\n\n{\"status\":137}\n", []string{"big.sh", "exited 137", "8g"}},
		"short":  {comment + "\n{\"status\":1}\n", []string{"1 of 2 files"}},
	} {
		_, err := shellcheckEachParse(output{Stdout: []byte(c.stdout)}, []string{"a.sh", "big.sh"})
		var unreadable *run.Unreadable
		if !errors.As(err, &unreadable) {
			t.Errorf("%s: err = %v, want *run.Unreadable", name, err)
			continue
		}
		for _, part := range c.parts {
			if !strings.Contains(unreadable.Reason, part) {
				t.Errorf("%s: reason %q does not name %q", name, unreadable.Reason, part)
			}
		}
	}
}

// TestShellCheckRunsTheImageWhenDockerIsOnPath: with docker, the program runs as the entrypoint of
// one container of the image, with its limits and the tree mounted as its working directory;
// without docker, the program on PATH runs with the same arguments.
func TestShellCheckRunsTheImageWhenDockerIsOnPath(t *testing.T) {
	loop := []string{"-c", shellcheckLoop, "sh", "error", "a.sh", "b.sh"}
	name, args := shellcheckCommand("/work/repo", true, "sh", loop)
	want := append([]string{
		"run", "--rm", "--cpus", "1", "--memory", "8g", "--mount", "type=bind,src=/work/repo,dst=/repo", "-w", "/repo",
		"--entrypoint", "sh", ShellCheckImage,
	}, loop...)
	if name != "docker" || !reflect.DeepEqual(args, want) {
		t.Errorf("command = %s %q, want docker %q", name, args, want)
	}
	if name, args := shellcheckCommand("/work/repo", false, "shellcheck", []string{"--version"}); name != "shellcheck" || !reflect.DeepEqual(args, []string{"--version"}) {
		t.Errorf("command = %s %q, want shellcheck [--version]", name, args)
	}
}

func TestShellCheckKilledIsUnreadableAndNamesTheMemoryLimit(t *testing.T) {
	_, err := shellcheckParse(output{Exit: 137})
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, part := range []string{"exited 137", "8g"} {
		if !strings.Contains(unreadable.Reason, part) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, part)
		}
	}
}

// TestShellCheckWithoutDockerRefusesAShellCheckOffItsPin: with no docker, ShellCheck runs the
// shellcheck on PATH, so it holds that one to the pin before it reads any file.
func TestShellCheckWithoutDockerRefusesAShellCheckOffItsPin(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'ShellCheck - shell script analysis tool\\nversion: 0.10.0\\n'; exit 0; fi\necho '{\"comments\":[]}'\n"
	if err := os.WriteFile(filepath.Join(bin, "shellcheck"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, err := ShellCheck(context.Background(), t.TempDir(), []string{"a.sh"}, "error")
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(unreadable.Reason, "0.10.0") || !strings.Contains(unreadable.Reason, shellcheckVersion) {
		t.Fatalf("err = %v, want *run.Unreadable naming 0.10.0 and the pin %s", err, shellcheckVersion)
	}
}

// shellcheckRequire skips an integration test unless QUALITY_REQUIRE_TOOLS=1, and fails it on
// GitHub Actions instead (requireTools); with it set, it fails the test when neither docker,
// which runs ShellCheckImage, nor shellcheck is on PATH.
func shellcheckRequire(t *testing.T) {
	t.Helper()
	requireTools(t)
	if !onPath("docker") && !onPath("shellcheck") {
		t.Fatal("QUALITY_REQUIRE_TOOLS=1 and neither docker nor shellcheck is on PATH")
	}
}

func TestIntegrationShellCheck(t *testing.T) {
	shellcheckRequire(t)
	// The planted file's name holds glob characters and a space, and the file its glob would
	// match is clean: a path that a shell expanded would lint that file and miss the finding.
	const planted = "scripts/a[1] b.sh"
	repo := testgit.Init(t, map[string]string{
		".gitattributes":  "*.sh quality-class=shell\n",
		planted:           "#!/bin/sh\necho \"$1\"\n",
		"scripts/a1 b.sh": "#!/bin/sh\necho \"$1\"\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{planted: "#!/bin/sh\necho $1\n"}, nil, "drop the quotes")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	env := run.Env{
		Repo: repo, BaseRoot: baseRoot, HeadRoot: repo, Base: base, Head: head,
		Temp: t.TempDir(), Cache: t.TempDir(), Deadline: 6 * time.Minute,
	}
	tool := NewShellCheck()
	ctx := context.Background()
	changed := []string{planted}
	plan, err := tool.Plan(ctx, env, changed, changed, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Pin != shellcheckVersion {
		t.Fatalf("plan pin %q, want %q", plan.Pin, shellcheckVersion)
	}
	results := map[string]run.Result{}
	for name, root := range map[string]string{"base": baseRoot, "head": repo} {
		result, err := tool.Run(ctx, env, run.Side{Name: name, Root: root, Files: changed}, plan)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.Version != plan.Pin || result.Inputs != 1 {
			t.Fatalf("%s: version %q, inputs %d; want %q, 1", name, result.Version, result.Inputs, plan.Pin)
		}
		results[name] = result
	}
	if len(results["base"].Findings) != 0 {
		t.Errorf("base findings = %+v, want none", results["base"].Findings)
	}
	want := []diag.Finding{{Tool: census.ShellCheck, Rule: "SC2086", Path: planted, Line: 2, Message: shellcheckSC2086}}
	if !reflect.DeepEqual(results["head"].Findings, want) {
		t.Errorf("head findings = %+v\nwant %+v", results["head"].Findings, want)
	}
}

// TestIntegrationShellCheckAtErrorSeverityFindsTheErrorAlone: the replay of the lint job's error
// gate runs ShellCheck at error severity, which leaves a warning out.
func TestIntegrationShellCheckAtErrorSeverityFindsTheErrorAlone(t *testing.T) {
	shellcheckRequire(t)
	dir := t.TempDir()
	testgit.Write(t, dir, map[string]string{
		"0/new/e.sh": "#!/bin/sh\nesc=$(printf '\\033')\nprintf '%s\\n' \"$esc[0m\"\n",
		"0/new/w.sh": "#!/bin/sh\necho $1\n",
	})
	got, err := ShellCheck(context.Background(), dir, []string{"0/new/e.sh", "0/new/w.sh"}, "error")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "0/new/e.sh" || got[0].Line != 3 || got[0].Rule != "SC1087" || !strings.Contains(got[0].Message, "braces") {
		t.Fatalf("ShellCheck = %+v, want the SC1087 of 0/new/e.sh:3 alone (SC2086 is below error severity)", got)
	}
}
