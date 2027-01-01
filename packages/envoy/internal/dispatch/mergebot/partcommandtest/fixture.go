// Package partcommandtest holds the fixture that runs the build-service part command: a fake
// bazel and curl, a specimen checkout, and the merge-bot-check writer in a pinned archive.
package partcommandtest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// WriterURL is the release URL at which Curl serves the writer archive SPECIMEN_ARCHIVE.
const WriterURL = "https://releases.example.invalid/merge-bot-check.tgz"

// OtherLabel is the second failed test that Bazel runs when SPECIMEN_OTHER is true. Its log is
// pkg/other_test/test.log in SPECIMEN_LOGS, and it does not depend on //:tree.
const OtherLabel = "//pkg:other_test"

// Bazel is a fake bazel for the part command. Its part is //:gazelle_test, and also OtherLabel
// when SPECIMEN_OTHER is true. //:gazelle_test depends on //:tree where the checkout has the base
// hook, and fails with the attempts of SPECIMEN_ATTEMPTS, or with the build failure
// SPECIMEN_FAILURE. When SPECIMEN_OOM_KILL is true, its test run raises the out-of-memory kill
// count in the proc/vmstat of MB_TEST_OOM_ROOT from 0 to 1. Its test run writes its arguments, one
// per line, to SPECIMEN_BAZEL_ARGS, and its environment to SPECIMEN_BAZEL_ENV, where each is set.
// Its canonical command line carries the test's --test_output, LEGION_BASE_SHA and each REGISTRY_
// repository environment value, and the BASE_SHA build metadata, as Bazel's does.
// Where SPECIMEN_BAZEL_LOG is set, it appends each call's arguments there, one call to a line.
const Bazel = `#!/usr/bin/env bash
set -euo pipefail
[[ -z ${SPECIMEN_BAZEL_LOG:-} ]] || printf '%s\n' "$*" >>"$SPECIMEN_BAZEL_LOG"
labels=(//:gazelle_test)
if [[ ${SPECIMEN_OTHER:-} == true ]]; then labels+=(//pkg:other_test); fi
while [[ $1 == --* ]]; do shift; done
command=$1; shift
case $command in
query)
	case " $* " in
	*' --output=label_kind '*) printf 'sh_test rule %s\n' "${labels[@]}"; exit 0 ;;
	*' --output=streamed_jsonproto '*)
		echo '{"type":"RULE","rule":{"name":"//:gazelle_test","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":["no-sandbox"]}]}}'
		if [[ ${#labels[@]} == 2 ]]; then echo '{"type":"RULE","rule":{"name":"//pkg:other_test","ruleClass":"sh_test"}}'; fi
		exit 0 ;;
	esac
	expr=${*: -1}
	for arg; do [[ $arg != --query_file=* ]] || expr=$(cat "${arg#*=}"); done
	case $expr in
	*'//:gazelle_test'*'//:tree'*|*'//:tree'*'//:gazelle_test'*)
		if [[ -f bazel/stage-change-base.py ]]; then
			echo '//:gazelle_test'
		else
			[[ $expr == *'filter('* ]] || { echo 'no such target //:tree' >&2; exit 2; }
		fi
		;;
	*'//:gazelle_test'*'source file'*)
		if [[ $SPECIMEN_EMPTY_INPUTS != true ]]; then
			printf '%s\n' '//:BUILD.bazel' '//:input.txt'
		fi
		exit 0 ;;
	*'//pkg:other_test'*'source file'*) printf '%s\n' '//pkg:BUILD.bazel' '//pkg:other.txt'; exit 0 ;;
	*) echo "unexpected query: $expr" >&2; exit 2 ;;
	esac ;;
cquery) printf 'compatible <target @@%s>\n' "${labels[@]}" ;;
info)
	case ${*: -1} in
	bazel-testlogs|output_base) printf '%s\n' "$SPECIMEN_LOGS" ;;
	*) exit 2 ;;
	esac ;;
test)
	if [[ -n ${SPECIMEN_BAZEL_ARGS:-} ]]; then
		printf '%s\n' "$@" > "$SPECIMEN_BAZEL_ARGS"
	fi
	if [[ -n ${SPECIMEN_BAZEL_ENV:-} ]]; then
		env >"$SPECIMEN_BAZEL_ENV"
	fi
	if [[ ${SPECIMEN_OOM_KILL:-} == true ]]; then
		printf 'oom_kill 1\n' >"$MB_TEST_OOM_ROOT/proc/vmstat"
	fi
	[[ ${*: -${#labels[@]}} == "${labels[*]}" ]]
	base='' metadata_base='' other='' registry='[]'
	if [[ ${#labels[@]} == 2 ]]; then other=file://$SPECIMEN_LOGS/pkg/other_test/test.log; fi
	for arg; do
		case $arg in
		--build_event_json_file=*) bep=${arg#*=} ;;
		--build_metadata=COMMIT_SHA=*) commit=${arg#--build_metadata=COMMIT_SHA=} ;;
		--build_metadata=BASE_SHA=*) metadata_base=${arg#--build_metadata=BASE_SHA=} ;;
		--repo_env=LEGION_BASE_SHA=*) base=${arg#--repo_env=LEGION_BASE_SHA=} ;;
		--test_output=*) test_output=${arg#*=} ;;
		--repo_env=REGISTRY_*) registry=$(jq -c --arg v "${arg#--repo_env=}" '. + [{"optionName":"repo_env","optionValue":$v}]' <<<"$registry") ;;
		esac
	done
	jq -cn --argjson attempts "$SPECIMEN_ATTEMPTS" --argjson failure "${SPECIMEN_FAILURE:-null}" \
		--argjson build_exit "${SPECIMEN_BUILD_EXIT:-1}" --arg other "$other" \
		--arg stderr "file://$SPECIMEN_LOGS/action.stderr" --arg commit "$commit" --arg base "$base" --arg metadata_base "$metadata_base" --arg output "$test_output" --argjson registry "$registry" '
		{"id":{"started":{}},"started":{"command":"test","workspaceDirectory":"."}},
		{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":$commit,"BASE_SHA":$metadata_base}}},
		{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":(
			[{"optionName":"test_output","optionValue":$output},{"optionName":"remote_header","optionValue":"Authorization=specimen-credential"},{"optionName":"build_event_json_file","optionValue":"/temporary/runner/bep.json"}] +
			(if $base != "" then [{"optionName":"repo_env","optionValue":("LEGION_BASE_SHA="+$base)}] else [] end) +
			(if $metadata_base != "" then [{"optionName":"build_metadata","optionValue":("BASE_SHA="+$metadata_base)}] else [] end) +
			$registry
		)}}]}},
		{"id":{"targetConfigured":{"label":"//:gazelle_test"}},"configured":{"targetKind":"sh_test rule"}},
		(if $failure == null then
			{"id":{"targetCompleted":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
			($attempts[] | {
				"id":{"testResult":{"label":"//:gazelle_test","configuration":{"id":"cfg"},"run":.run,"shard":.shard,"attempt":.attempt}},
				"testResult":{"status":.status,"testActionOutput":[.uri | select(. != null) | {"name":"test.log","uri":.}]}}),
			{"id":{"testSummary":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":($attempts | length),"failed":[$attempts[].uri | select(. != null) | {"name":"test.log","uri":.}]}},
			(if $other == "" then empty else
				{"id":{"targetConfigured":{"label":"//pkg:other_test"}},"configured":{"targetKind":"sh_test rule"}},
				{"id":{"targetCompleted":{"label":"//pkg:other_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
				{"id":{"testResult":{"label":"//pkg:other_test","configuration":{"id":"cfg"},"run":1,"shard":1,"attempt":1}},
					"testResult":{"status":"FAILED","testActionOutput":[{"name":"test.log","uri":$other}]}},
				{"id":{"testSummary":{"label":"//pkg:other_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":1,"failed":[{"name":"test.log","uri":$other}]}}
			end),
			{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}
		else
			{"primaryOutput":"bazel-out/gazelle_test","label":"//:gazelle_test","configuration":{"id":"cfg"}} as $action |
			{"id":{"actionCompleted":$action},"action":{"exitCode":1,"failureDetail":$failure,"stderr":{"uri":$stderr}}},
			{"id":{"targetCompleted":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"children":[{"actionCompleted":$action}],"completed":{"failureDetail":$failure}},
			{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":(if $build_exit == 1 then "BUILD_FAILURE" else "INFRASTRUCTURE_FAILURE" end),"code":$build_exit},"failureDetail":$failure},"lastMessage":true}
		end)' >"$bep"
	[[ ${SPECIMEN_FAILURE:-null} == null ]] || exit "${SPECIMEN_BUILD_EXIT:-1}"
	exit 3 ;;
*) echo "unexpected bazel command: $command $*" >&2; exit 2 ;;
esac
`

// Curl is a fake curl. It answers the metadata server's token request, copies an upload to
// FAKE_UPLOADS under the object's base name, and serves SPECIMEN_ARCHIVE at WriterURL.
const Curl = `#!/usr/bin/env bash
url=${*: -1} body=""
for ((i = 1; i <= $#; i++)); do [[ ${!i} == --data-binary ]] && { j=$((i + 1)); body=${!j#@}; }; done
case $url in
` + WriterURL + `)
	for ((i = 1; i <= $#; i++)); do
		case ${!i} in -o|--output) j=$((i + 1)); cp "$SPECIMEN_ARCHIVE" "${!j}"; exit ;; esac
	done
	cat "$SPECIMEN_ARCHIVE" ;;
*metadata*) echo '{"access_token":"t"}' ;;
*upload*)
	name=$(printf '%s' "${url##*name=}" | sed 's/%2F/\//g')
	cp "$body" "$FAKE_UPLOADS/$(basename "$name")"
	printf '{"name":"%s","generation":"7"}\n' "$name"
	;;
esac
`

// Fixture is a specimen checkout at Commit with Bazel and Curl in Bin, and the writer archive
// Archive with its SHA-256 Digest.
type Fixture struct {
	Dir, Checkout, Bin, Commit, Archive, Digest string
}

// Prepare builds the fixture. The writer is the runfile that MERGE_BOT_CHECK_TEST_RUNFILE names,
// or else is built from module, the path from the test's directory to the Go module root. The
// specimen's own writer source does not compile, so a part that builds the writer from its
// checkout fails.
func Prepare(t *testing.T, module string) Fixture {
	t.Helper()
	for _, tool := range []string{"bash", "git", "jq", "python3", "tar", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("the part needs %s: %v", tool, err)
		}
	}
	dir := t.TempDir()
	archiveDir, checkout, bin := filepath.Join(dir, "release"), filepath.Join(dir, "specimen"), filepath.Join(dir, "bin")
	for _, path := range []string{archiveDir, checkout, bin} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writer := filepath.Join(archiveDir, "merge-bot-check")
	if runfile := os.Getenv("MERGE_BOT_CHECK_TEST_RUNFILE"); runfile != "" {
		Run(t, archiveDir, "cp", filepath.Join(os.Getenv("TEST_SRCDIR"), runfile), writer)
	} else {
		Run(t, module, "go", "build", "-buildvcs=false", "-o", writer, "./cmd/merge-bot-check")
	}
	archive := filepath.Join(dir, "merge-bot-check.tgz")
	Write(t, archiveDir, "THIRD_PARTY_NOTICES", "fixture\n")
	Run(t, archiveDir, "tar", "-czf", archive, "merge-bot-check", "THIRD_PARTY_NOTICES")
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	const brokenSource = "package main\nfunc main( {\n"
	const brokenPath = "packages/envoy/cmd/merge-bot-check/main.go"
	Write(t, checkout, brokenPath, brokenSource)
	if _, err := parser.ParseFile(token.NewFileSet(), brokenPath, brokenSource, 0); err == nil {
		t.Fatal("control: the specimen writer source must fail to compile")
	}
	Write(t, checkout, "BUILD.bazel", "# specimen\n")
	Write(t, checkout, "pkg/BUILD.bazel", "# another package\n")
	Write(t, checkout, "pkg/other.txt", "other input\n")
	Write(t, checkout, "MODULE.bazel", "module(name = \"specimen\")\n")
	Write(t, checkout, "input.txt", "input\n")
	Write(t, checkout, "bazel/stage-change-base.py", "import pathlib, sys\np = pathlib.Path(sys.argv[-1])\np.mkdir(parents=True)\n(p / 'go.mod').write_text('base\\n')\n")
	Run(t, checkout, "git", "init", "-q")
	Run(t, checkout, "git", "add", ".")
	Run(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "break specimen writer")
	commit := Run(t, checkout, "git", "rev-parse", "HEAD")
	for name, body := range map[string]string{"bazel": Bazel, "curl": Curl} {
		if err := testexec.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(archiveBytes)
	return Fixture{Dir: dir, Checkout: checkout, Bin: bin, Commit: commit, Archive: archive, Digest: hex.EncodeToString(sum[:])}
}

// Write writes content to name under dir, making its directories.
func Write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// OOMRoot writes the files that the part command reads the kernel's out-of-memory kill counts
// from, proc/vmstat, proc/self/cgroup and the job cgroup's memory.events, under a new directory,
// each count at 0, and returns the directory. The part command reads them there when MB_TEST_OOM_ROOT
// names it, so the counts do not come from the machine that runs the test: a gVisor sandbox has
// none, and another process's kill would change them.
func OOMRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	Write(t, root, "proc/vmstat", "nr_free_pages 1\noom_kill 0\n")
	Write(t, root, "proc/self/cgroup", "0::/specimen\n")
	Write(t, root, "sys/fs/cgroup/specimen/memory.events", "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n")
	return root
}

// Run runs name with args in dir, git with GitEnv, and returns its trimmed output.
func Run(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if name == "git" {
		cmd.Env = GitEnv()
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(fmt.Errorf("%s %q: %w\n%s", name, args, err, out))
	}
	return strings.TrimSpace(string(out))
}

// GitEnv is the environment without GIT_ variables, with no system or global Git configuration
// and only the file protocol, and with a fixture pod identity for the part command's manifest.
func GitEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file",
		"PROOF_POD_NAME=fixture-pod", "PROOF_POD_UID=fixture-pod-uid", "PROOF_JOB_UID=fixture-job-uid")
}
