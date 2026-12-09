package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Run the production entry point in a child, not a second interpreter in the
// test. This works for both go test and a Bazel-built test, without a host build.
func TestCICompositeProcess(t *testing.T) {
	if os.Getenv("CI_COMPOSITE_TEST_PROCESS") != "1" {
		return
	}
	for index, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"ci-composite"}, os.Args[index+1:]...)
			main()
		}
	}
	t.Fatal("missing command arguments")
}

type fixture struct {
	t            *testing.T
	root, action string
	env          []string
}

func newFixture(t *testing.T, body string) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, root: root, action: filepath.Join(root, "action")}
	for _, dir := range []string{f.action, filepath.Join(root, "home"), filepath.Join(root, "temp")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	f.write("action/action.yml", body, 0600)
	// Keep the host's tool PATH, but no credentials or runner context. Every
	// runner file and every install belongs to this fixture's directory.
	f.env = []string{"CI_COMPOSITE_TEST_PROCESS=1", "PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(root, "home"), "RUNNER_TEMP=" + filepath.Join(root, "temp"), "GITHUB_WORKSPACE=" + root, "GITHUB_JOB=fixture", "GITHUB_REF=refs/heads/fixture", "GITHUB_REPOSITORY=example/fixture"}
	for _, name := range runnerFiles {
		f.env = append(f.env, name+"="+filepath.Join(root, name))
	}
	return f
}

func (f *fixture) write(name, body string, mode os.FileMode) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run(want int, inputs ...string) string {
	f.t.Helper()
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	args := append([]string{"-test.run=^TestCICompositeProcess$", "--", f.action}, inputs...)
	cmd := exec.Command(binary, args...)
	cmd.Dir, cmd.Env = f.root, f.env
	body, err := cmd.CombinedOutput()
	status := 0
	if err != nil {
		if failed, ok := err.(*exec.ExitError); ok {
			status = failed.ExitCode()
		} else {
			f.t.Fatal(err)
		}
	}
	if status != want {
		f.t.Fatalf("exit %d, want %d:\n%s", status, want, body)
	}
	f.t.Logf("command exit %d:\n%s", status, body)
	return string(body)
}

func (f *fixture) output(file, name, want string) {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join(f.root, file))
	if err != nil {
		f.t.Fatal(err)
	}
	// Assert the actual caller-file bytes, without using the command's reader
	// to validate its own writer.
	lines := strings.Split(string(body), "\n")
	for index, line := range lines {
		if delimiter, ok := strings.CutPrefix(line, name+"<<"); ok {
			rest := strings.Join(lines[index+1:], "\n")
			if !strings.HasPrefix(rest, want+"\n"+delimiter+"\n") {
				f.t.Fatalf("%s %s: want %q, got %q", file, name, want, rest)
			}
			return
		}
	}
	f.t.Fatalf("%s has no output %s: %s", file, name, body)
}

func TestCompositeBashBoundary(t *testing.T) {
	f := newFixture(t, `inputs:
  word: {default: default-value}
  flag: {default: false}
  fallback: {default: default-value}
outputs:
  answer: {value: '${{ steps.read.outputs.answer }}'}
  multi: {value: '${{ steps.write.outputs.multi }}'}
runs:
  using: composite
  steps:
    - id: write
      shell: bash
      env:
        WORD: ${{ inputs.word }}
        TOKEN: ${{ github.token }}
      run: |
        test "$WORD" = 'override=kept'
        test '${{ inputs.flag }}' = false
        test '${{ inputs.fallback }}' = default-value
        test '${{ github.job }}' = fixture
        test '${{ github.ref }}' = refs/heads/fixture
        test '${{ github.repository }}' = example/fixture
        test "$TOKEN" = ''
        test '${{ github.event.pull_request.head.repo.full_name }}' = ''
        test '${{ runner.os }}' = Linux
        test '${{ runner.temp }}' = "$RUNNER_TEMP"
        test "$GITHUB_ACTION_PATH" = "$GITHUB_WORKSPACE/action"
        printf 'PROP<<END\nfirst\nsecond=two\nEND\n' >> "$GITHUB_ENV"
        printf '%s\n' "$GITHUB_WORKSPACE/one" "$GITHUB_WORKSPACE/two" >> "$GITHUB_PATH"
        printf 'multi<<END\nalpha\nbeta\nEND\n' >> "$GITHUB_OUTPUT"
        printf 'same=first\nsame=last\n' >> "$GITHUB_OUTPUT"
    - id: read
      if: "!false == true && inputs.word == 'OVERRIDE=KEPT' || false"
      shell: bash
      env:
        FROM_CONTEXT: ${{ env.PROP }}
      run: |
        test "$PROP" = $'first\nsecond=two'
        test "$FROM_CONTEXT" = "$PROP"
        test "${PATH%%:*}" = "$GITHUB_WORKSPACE/two"
        rest=${PATH#*:}
        test "${rest%%:*}" = "$GITHUB_WORKSPACE/one"
        test '${{ steps.write.outputs.multi }}' = $'alpha\nbeta'
        test '${{ steps.write.outputs.same }}' = last
        test '${{ null || false || inputs.word }}' = 'override=kept'
        test "${{ 'it''s' }}" = "it's"
        test '${{ startsWith('Straße', 'STRASS') }}' = true
        test '${{ false || true && false }}' = false
        test '${{ !(false || false) && (null == '' && true != false) }}' = true
        printf 'answer=%s\n' "$PROP" | { IFS= read -r first; printf 'answer<<END\n%s\n' "${first#answer=}"; cat; printf 'END\n'; } >> "$GITHUB_OUTPUT"
`)
	f.run(0, "word=override=kept")
	f.output("GITHUB_ENV", "PROP", "first\nsecond=two")
	f.output("GITHUB_OUTPUT", "answer", "first\nsecond=two")
	f.output("GITHUB_OUTPUT", "multi", "alpha\nbeta")
	path, err := os.ReadFile(filepath.Join(f.root, "GITHUB_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(f.root, "one") + "\n" + filepath.Join(f.root, "two") + "\n"; string(path) != want {
		t.Fatalf("GITHUB_PATH = %q, want %q", path, want)
	}
}

func TestCompositeFailureStatuses(t *testing.T) {
	f := newFixture(t, `outputs:
  outcome: {value: '${{ steps.soft.outcome }}'}
  conclusion: {value: '${{ steps.soft.conclusion }}'}
  skipped: {value: '${{ steps.skipped.outcome }}'}
  failed-output: {value: '${{ steps.hard.outputs.before }}'}
runs:
  using: composite
  steps:
    - id: soft
      continue-on-error: true
      shell: bash
      run: exit 17
    - if: success() && !failure() && steps.soft.outcome == 'failure' && steps.soft.conclusion == 'success'
      shell: bash
      run: echo soft-followed >> "$GITHUB_WORKSPACE/events"
    - if: failure()
      shell: bash
      run: exit 99
    - id: hard
      shell: bash
      run: |
        echo 'FAILED_ENV=kept' >> "$GITHUB_ENV"
        echo "$GITHUB_WORKSPACE/failed-bin" >> "$GITHUB_PATH"
        echo 'before=kept' >> "$GITHUB_OUTPUT"
        false | true
        exit 99
    - id: skipped
      shell: bash
      run: exit 99
    - if: "true"
      shell: bash
      run: exit 99
    - if: true
      shell: bash
      run: exit 99
    - if: failure()
      shell: bash
      run: |
        test "$FAILED_ENV" = kept
        test '${{ env.FAILED_ENV }}' = kept
        test "${PATH%%:*}" = "$GITHUB_WORKSPACE/failed-bin"
        test '${{ steps.hard.outcome }}' = failure
        test '${{ steps.hard.conclusion }}' = failure
        test '${{ steps.hard.outputs.before }}' = kept
        echo failure-followed >> "$GITHUB_WORKSPACE/events"
    - if: ${{ always() && !cancelled() }}
      shell: bash
      run: echo always-followed >> "$GITHUB_WORKSPACE/events"
    - if: false
      uses: unsupported/action@ref
`)
	log := f.run(1)
	if !strings.Contains(log, "hard exited 1") {
		t.Fatalf("Bash did not enforce pipefail/errexit:\n%s", log)
	}
	events, err := os.ReadFile(filepath.Join(f.root, "events"))
	if err != nil {
		t.Fatal(err)
	}
	if string(events) != "soft-followed\nfailure-followed\nalways-followed\n" {
		t.Fatalf("events = %q", events)
	}
	f.output("GITHUB_ENV", "FAILED_ENV", "kept")
	for name, want := range map[string]string{"outcome": "failure", "conclusion": "success", "skipped": "skipped", "failed-output": "kept"} {
		f.output("GITHUB_OUTPUT", name, want)
	}
}

func TestCompositeRefusesUnsupported(t *testing.T) {
	for _, test := range []struct{ name, step, input, diagnostic string }{
		{"expression", "shell: bash\n      run: echo ${{ hashFiles('anything') }}", "", "hashFiles()"},
		{"eager-expression", "if: false && unsupported.value\n      shell: bash\n      run: exit 99", "", "context unsupported"},
		{"input", "shell: bash\n      run: echo ${{ inputs.missing }}", "", "no input this action declares"},
		{"argument", "shell: bash\n      run: exit 99", "missing=value", "gives no input"},
		{"shell", "shell: sh\n      run: exit 99", "", "runs bash alone"},
		{"uses", "uses: actions/checkout@ref", "", "which this program does not run"},
		{"syntax", "shell: bash\n      run: echo ${{ 1 + 2 }}", "", "does not read"},
		{"runner-file", "shell: bash\n      run: printf 'BROKEN<<END\\nnever closed\\n' >> \"$GITHUB_ENV\"", "", "never ends"},
		{"bun-input", "uses: oven-sh/setup-bun@ref\n      with: {registries: example}", "", "input registries"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, "runs:\n  using: composite\n  steps:\n    - "+test.step+"\n")
			var args []string
			if test.input != "" {
				args = append(args, test.input)
			}
			log := f.run(2, args...)
			if !strings.Contains(log, test.diagnostic) {
				t.Fatalf("missing refusal %q:\n%s", test.diagnostic, log)
			}
		})
	}
}

func TestSetupBunReleaseBoundary(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("Bun supports only amd64 and arm64")
	}
	f := newFixture(t, `outputs:
  version: {value: '${{ steps.bun.outputs.bun-version }}'}
  revision: {value: '${{ steps.bun.outputs.bun-revision }}'}
  path: {value: '${{ steps.bun.outputs.bun-path }}'}
  hit: {value: '${{ steps.bun.outputs.cache-hit }}'}
runs:
  using: composite
  steps:
    - id: bun
      uses: oven-sh/setup-bun@pinned
      with: {bun-version-file: .bun-version, no-cache: true}
    - shell: bash
      run: |
        test "$(bun --revision)" = 1.2.3+fixture
        test "$(bunx --revision)" = 1.2.3+fixture
`)
	f.write(".bun-version", "1.2.3\n", 0600)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	// Whichever host CPU build is chosen, the fixture is an actual ZIP with an
	// executable member. The fake is curl's network, not the install or outputs.
	for _, asset := range []string{"bun-linux-x64", "bun-linux-x64-baseline", "bun-linux-aarch64"} {
		member, err := writer.Create(asset + "/bun")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(member, "#!/bin/bash\nprintf '1.2.3+fixture\\n'\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	f.write("release.zip", archive.String(), 0600)
	f.write("bin/curl", `#!/bin/bash
set -euo pipefail
printf '%s\n' "$@" > "$GITHUB_WORKSPACE/curl.args"
test "$1" = -fsSL && test "$2" = --retry && test "$3" = 2
test "$4" = --retry-delay && test "$5" = 5 && test "$6" = -o
cp "$GITHUB_WORKSPACE/release.zip" "$7"
`, 0755)
	f.env = append(f.env, "PATH="+filepath.Join(f.root, "bin")+":"+os.Getenv("PATH"))
	f.run(0)
	f.output("GITHUB_OUTPUT", "version", "1.2.3")
	f.output("GITHUB_OUTPUT", "revision", "1.2.3+fixture")
	f.output("GITHUB_OUTPUT", "path", filepath.Join(f.root, "home/.bun/bin/bun"))
	f.output("GITHUB_OUTPUT", "hit", "false")
	args, err := os.ReadFile(filepath.Join(f.root, "curl.args"))
	if err != nil {
		t.Fatal(err)
	}
	asset, err := bunAsset()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("https://github.com/oven-sh/bun/releases/download/bun-v1.2.3/%s.zip\n", asset); !strings.HasSuffix(string(args), want) {
		t.Fatalf("download args = %s, want URL %s", args, want)
	}
	// A second invocation keeps the installed revision and never calls curl.
	if err := os.Remove(filepath.Join(f.root, "curl.args")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.root, "GITHUB_OUTPUT")); err != nil {
		t.Fatal(err)
	}
	f.run(0)
	f.output("GITHUB_OUTPUT", "hit", "true")
	if _, err := os.Stat(filepath.Join(f.root, "curl.args")); !os.IsNotExist(err) {
		t.Fatalf("cache hit called curl: %v", err)
	}
}

func TestSetupBunDownloadFailureBoundary(t *testing.T) {
	f := newFixture(t, `outputs:
  outcome: {value: '${{ steps.bun.outcome }}'}
  conclusion: {value: '${{ steps.bun.conclusion }}'}
runs:
  using: composite
  steps:
    - id: bun
      uses: oven-sh/setup-bun@pinned
      continue-on-error: true
      env: {https_proxy: 'http://127.0.0.1:1'}
      with: {bun-version-file: .bun-version}
    - shell: bash
      run: |
        test "${PATH%%:*}" = "$HOME/.bun/bin"
        test ! -e "$HOME/.bun/bin/bun"
        test -L "$HOME/.bun/bin/bunx"
        test '${{ steps.bun.outputs.cache-hit }}' = ''
`)
	f.write(".bun-version", "1.2.3\n", 0600)
	f.write("bin/curl", "#!/bin/bash\ntest \"$https_proxy\" = 'http://127.0.0.1:1' || exit 99\nexit 22\n", 0755)
	f.env = append(f.env, "PATH="+filepath.Join(f.root, "bin")+":"+os.Getenv("PATH"))
	log := f.run(0)
	if !strings.Contains(log, "curl exited 22") {
		t.Fatalf("the real fetch failure was not reported:\n%s", log)
	}
	f.output("GITHUB_OUTPUT", "outcome", "failure")
	f.output("GITHUB_OUTPUT", "conclusion", "success")
}

func TestCompositeScalarAndLineEndingsBoundary(t *testing.T) {
	f := newFixture(t, `inputs:
  flag: {default: on}
  version: {default: 1.0}
outputs:
  absent: {}
  explicit-null: {value: null}
  answer: {value: '${{ steps.read.outputs.answer }}'}
runs:
  using: composite
  steps:
    - if: yes
      continue-on-error: on
      shell: bash
      env: {RAW_BOOL: true, RAW_NULL: null}
      run: |
        test "$RAW_BOOL" = True
        test "$RAW_NULL" = None
        test '${{ inputs.flag }}' = true
        test '${{ inputs.version }}' = 1.0
        printf 'CRLF<<END\r\nfirst\rsecond\r\nEND\r\n' >> "$GITHUB_ENV"
        printf '%s\r\n' "$GITHUB_WORKSPACE/bin" >> "$GITHUB_PATH"
        exit 17
    - id: read
      shell: bash
      run: |
        test "$CRLF" = $'first\nsecond'
        test "${PATH%%:*}" = "$GITHUB_WORKSPACE/bin"
        printf 'answer=kept\r\n' >> "$GITHUB_OUTPUT"
`)
	f.run(0)
	f.output("GITHUB_ENV", "CRLF", "first\nsecond")
	f.output("GITHUB_OUTPUT", "absent", "")
	f.output("GITHUB_OUTPUT", "explicit-null", "None")
	f.output("GITHUB_OUTPUT", "answer", "kept")
}

// The job token reaches a step through github.token alone. The command reads the file
// CI_COMPOSITE_GITHUB_TOKEN_FILE names when it evaluates the step's expression, and here the
// action's first step writes that file after the command started. The second step reads a
// local API as mise reads GitHub's, with the token as its bearer only where it has one, so the
// server reports what the step authenticated with. No output of the command holds the token.
func TestCompositeGitHubTokenFileBoundary(t *testing.T) {
	const token = "fixture-job-token"
	for _, test := range []struct {
		// file is "" for no file named, else "absent", "written", "blank" (written, holding only
		// whitespace) or "directory".
		name, file string
		actions    bool
		status     int
		// seen is what the API server answered, one word a request.
		seen, diagnostic string
	}{
		{"written-while-running-in-ci", "written", true, 0, "authenticated", ""},
		{"absent-off-ci", "absent", false, 0, "anonymous", ""},
		{"absent-in-ci", "absent", true, 1, "", "holds no job token"},
		{"blank-in-ci", "blank", true, 1, "", "holds no job token"},
		{"unnamed-in-ci", "", true, 1, "", "CI_COMPOSITE_GITHUB_TOKEN_FILE names no file"},
		{"unreadable", "directory", false, 1, "", "is a directory"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := "anonymous"
				switch r.Header.Get("Authorization") {
				case "":
				case "Bearer " + token:
					answer = "authenticated"
				default:
					answer = "refused"
					w.WriteHeader(http.StatusUnauthorized)
				}
				mu.Lock()
				seen = append(seen, answer)
				mu.Unlock()
			}))
			defer api.Close()
			f := newFixture(t, `runs:
  using: composite
  steps:
    - name: Write the job token after the command started
      shell: bash
      run: |
        if [ -e "$GITHUB_WORKSPACE/staged-token" ]; then
          cp "$GITHUB_WORKSPACE/staged-token" "$CI_COMPOSITE_GITHUB_TOKEN_FILE"
        fi
    - name: Read the API as mise does
      shell: bash
      env:
        MISE_GITHUB_TOKEN: ${{ github.token }}
      run: |
        if [ -n "$MISE_GITHUB_TOKEN" ]; then
          printf 'Authorization: Bearer %s\n' "$MISE_GITHUB_TOKEN" | curl -fsS -H @- -o /dev/null "$API_URL"
        else
          curl -fsS -o /dev/null "$API_URL"
        fi
`)
			path := filepath.Join(f.root, "job", "github-token")
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			switch test.file {
			case "written":
				f.write("staged-token", token+"\n", 0600)
			case "blank":
				f.write("staged-token", " \n", 0600)
			case "directory":
				path = filepath.Dir(path)
			}
			if test.file != "" {
				f.env = append(f.env, githubTokenFile+"="+path)
			}
			if test.actions {
				f.env = append(f.env, "GITHUB_ACTIONS=true")
			}
			f.env = append(f.env, "API_URL="+api.URL)
			log := f.run(test.status)
			mu.Lock()
			answered := strings.Join(seen, ",")
			mu.Unlock()
			if answered != test.seen {
				t.Fatalf("the API answered %q, want %q:\n%s", answered, test.seen, log)
			}
			if !strings.Contains(log, test.diagnostic) || test.status != 0 && test.file != "" && !strings.Contains(log, path) {
				t.Fatalf("missing diagnostic %q naming %s:\n%s", test.diagnostic, path, log)
			}
			held := log
			for _, name := range runnerFiles {
				body, err := os.ReadFile(filepath.Join(f.root, name))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				held += string(body)
			}
			if strings.Contains(held, token) {
				t.Fatal("the command's output or a runner file holds the job token")
			}
		})
	}
}
