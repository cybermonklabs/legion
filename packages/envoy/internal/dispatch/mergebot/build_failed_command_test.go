package mergebot

import (
	"encoding/json"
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

const failedPartBazel = `#!/usr/bin/env bash
set -euo pipefail
while [[ $1 == --* ]]; do shift; done
command=$1; shift
case $command in
query)
	case " $* " in
	*' --output=label_kind '*) echo 'sh_test rule //:gazelle_test'; exit 0 ;;
	*' --output=streamed_jsonproto '*)
		echo '{"type":"RULE","rule":{"name":"//:gazelle_test","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":["no-sandbox"]}]}}'
		exit 0 ;;
	esac
	expr=${*: -1}
	for arg; do [[ $arg != --query_file=* ]] || expr=$(cat "${arg#*=}"); done
	case $expr in
	*'//:gazelle_test'*'//:tree'*|*'//:tree'*'//:gazelle_test'*) echo '//:gazelle_test' ;;
	*'//:gazelle_test'*'source file'*)
		if [[ $SPECIMEN_EMPTY_INPUTS != true ]]; then
			printf '%s\n' '//:BUILD.bazel' '//:input.txt'
		fi
		exit 0 ;;
	*) echo "unexpected query: $expr" >&2; exit 2 ;;
	esac ;;
cquery) echo '@@//:gazelle_test' ;;
info)
	case ${*: -1} in
	bazel-testlogs|output_base) printf '%s\n' "$SPECIMEN_LOGS" ;;
	*) exit 2 ;;
	esac ;;
test)
	[[ ${*: -1} == //:gazelle_test ]]
	for arg; do
		case $arg in
		--build_event_json_file=*) bep=${arg#*=} ;;
		--build_metadata=COMMIT_SHA=*) commit=${arg#--build_metadata=COMMIT_SHA=} ;;
		--repo_env=LEGION_BASE_SHA=*) base=${arg#--repo_env=} ;;
		--test_output=*) test_output=${arg#*=} ;;
		esac
	done
	jq -cn --argjson attempts "$SPECIMEN_ATTEMPTS" --arg commit "$commit" --arg base "$base" --arg output "$test_output" '
		{"id":{"started":{}},"started":{"command":"test","workspaceDirectory":"."}},
		{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":$commit}}},
		{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"test_output","optionValue":$output},{"optionName":"repo_env","optionValue":$base},{"optionName":"remote_header","optionValue":"Authorization=specimen-credential"},{"optionName":"build_event_json_file","optionValue":"/temporary/runner/bep.json"}]}}]}},
		{"id":{"targetConfigured":{"label":"//:gazelle_test"}},"configured":{"targetKind":"sh_test rule"}},
		{"id":{"targetCompleted":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
		($attempts[] | {
			"id":{"testResult":{"label":"//:gazelle_test","configuration":{"id":"cfg"},"run":.run,"shard":.shard,"attempt":.attempt}},
			"testResult":{"status":.status,"testActionOutput":[.uri | select(. != null) | {"name":"test.log","uri":.}]}}),
		{"id":{"testSummary":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":($attempts | length),"failed":[$attempts[].uri | select(. != null) | {"name":"test.log","uri":.}]}},
		{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}' >"$bep"
	exit 3 ;;
*) echo "unexpected bazel command: $command $*" >&2; exit 2 ;;
esac
`

func TestBuildFailedPartUsesPinnedWriter(t *testing.T) {
	t.Parallel()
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
		runPartFixture(t, archiveDir, "cp", filepath.Join(os.Getenv("TEST_SRCDIR"), runfile), writer)
	} else {
		runPartFixture(t, "../../..", "go", "build", "-buildvcs=false", "-o", writer, "./cmd/merge-bot-check")
	}
	archive := filepath.Join(dir, "merge-bot-check.tgz")
	writePartFixture(t, archiveDir, "THIRD_PARTY_NOTICES", "fixture\n")
	runPartFixture(t, archiveDir, "tar", "-czf", archive, "merge-bot-check", "THIRD_PARTY_NOTICES")
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	const brokenSource = "package main\nfunc main( {\n"
	const brokenPath = "packages/envoy/cmd/merge-bot-check/main.go"
	writePartFixture(t, checkout, brokenPath, brokenSource)
	if _, err := parser.ParseFile(token.NewFileSet(), brokenPath, brokenSource, 0); err == nil {
		t.Fatal("control: the specimen writer source must fail to compile")
	}
	writePartFixture(t, checkout, "BUILD.bazel", "# specimen\n")
	writePartFixture(t, checkout, "pkg/BUILD.bazel", "# another package\n")
	writePartFixture(t, checkout, "MODULE.bazel", "module(name = \"specimen\")\n")
	writePartFixture(t, checkout, "input.txt", "input\n")
	writePartFixture(t, checkout, "bazel/stage-change-base.py", "import pathlib, sys\np = pathlib.Path(sys.argv[-1])\np.mkdir(parents=True)\n(p / 'go.mod').write_text('base\\n')\n")
	runPartFixture(t, checkout, "git", "init", "-q")
	runPartFixture(t, checkout, "git", "add", ".")
	runPartFixture(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "break specimen writer")
	commit := runPartFixture(t, checkout, "git", "rev-parse", "HEAD")
	curl := strings.Replace(fakeCurl, `case $url in`, `case $url in
https://releases.example.invalid/merge-bot-check.tgz)
	for ((i = 1; i <= $#; i++)); do
		case ${!i} in -o|--output) j=$((i + 1)); cp "$SPECIMEN_ARCHIVE" "${!j}"; exit ;; esac
	done
	cat "$SPECIMEN_ARCHIVE" ;;`, 1)
	for name, body := range map[string]string{"bazel": failedPartBazel, "curl": curl} {
		if err := testexec.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const rootLog = "--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after\n"
	const packageLog = "--- pkg/BUILD.bazel\n+++ pkg/BUILD.bazel\n@@ -1 +1 @@\n-# old\n+# new\n"
	type logAttempt struct {
		run, shard, attempt int
		path, text          string
	}
	single := []logAttempt{{1, 1, 1, "test.log", rootLog}}
	shards := []logAttempt{
		{1, 1, 1, "shard_1_of_2/test.log", rootLog},
		{1, 2, 1, "shard_2_of_2/test.log", packageLog},
	}
	shardsAndRuns := []logAttempt{
		{1, 1, 1, "shard_1_of_2_run_1_of_2/test.log", rootLog},
		{1, 2, 1, "", ""},
		{2, 1, 1, "", ""},
		{2, 2, 1, "shard_2_of_2_run_2_of_2/test.log", packageLog},
	}
	retry := []logAttempt{
		{1, 1, 1, "test_attempts/attempt_1.log", rootLog},
		{1, 1, 2, "test.log", packageLog},
	}
	digest := sha256Hex(archiveBytes)

	for _, tc := range []struct {
		name, digest string
		usable       bool
		emptyInputs  bool
		attempts     []logAttempt
		bytestream   bool
		logFault     string
	}{
		{name: "verified_archive", digest: digest, usable: true, attempts: single},
		{name: "two_failed_shards", digest: digest, usable: true, attempts: shards},
		{name: "unreadable_shard_log", digest: digest, usable: true, attempts: shards, logFault: "missing"},
		{name: "bytestream_single_log", digest: digest, usable: true, attempts: single, bytestream: true},
		{name: "two_bytestream_shards", digest: digest, usable: true, attempts: shards, bytestream: true},
		{name: "bytestream_shards_and_runs", digest: digest, usable: true, attempts: shardsAndRuns, bytestream: true},
		{name: "bytestream_failed_retry", digest: digest, usable: true, attempts: retry, bytestream: true},
		{name: "bytestream_wrong_digest", digest: digest, usable: true, attempts: shards, bytestream: true, logFault: "digest"},
		{name: "bytestream_wrong_size", digest: digest, usable: true, attempts: shards, bytestream: true, logFault: "size"},
		{name: "nonlocal_file_uri", digest: digest, usable: true, attempts: single, logFault: "authority"},
		{name: "wrong_archive_digest", digest: strings.Repeat("0", 64), attempts: single},
		{name: "empty_input_query", digest: digest, emptyInputs: true, attempts: single},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp, uploads := t.TempDir(), t.TempDir()
			logs := t.TempDir()
			attempts := make([]map[string]any, 0, len(tc.attempts))
			for i, log := range tc.attempts {
				event := map[string]any{"run": log.run, "shard": log.shard, "attempt": log.attempt, "status": "PASSED"}
				if log.path != "" {
					fault := ""
					if i == len(tc.attempts)-1 {
						fault = tc.logFault
					}
					name := filepath.Join("gazelle_test", log.path)
					if fault != "missing" {
						writePartFixture(t, logs, name, log.text)
					}
					uri := "file://" + filepath.Join(logs, name)
					if fault == "authority" {
						uri = "file://cache.example.invalid" + filepath.Join(logs, name)
					}
					if tc.bytestream {
						hash, size := sha256Hex([]byte(log.text)), len(log.text)
						if fault == "digest" {
							hash = strings.Repeat("0", 64)
						}
						if fault == "size" {
							size++
						}
						uri = fmt.Sprintf("bytestream://cache.example.invalid/blobs/%s/%d", hash, size)
					}
					event["status"], event["uri"] = "FAILED", uri
				}
				attempts = append(attempts, event)
			}
			settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
				WriterPin: map[string]WriterPin{"amd64": {URL: "https://releases.example.invalid/merge-bot-check.tgz", SHA256: tc.digest}}}
			req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: "amd64", Part: 1, Parts: 1, Commit: commit, Base: strings.Repeat("b", 40)}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
			cmd.Dir = checkout
			cmd.Env = append(partFixtureGitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
				"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+archive, "PROOF_POD_NAME=pod", "PROOF_POD_UID=uid-pod", "PROOF_JOB_UID=uid-job")
			cmd.Env = append(cmd.Env, fmt.Sprintf("SPECIMEN_EMPTY_INPUTS=%t", tc.emptyInputs),
				"SPECIMEN_ATTEMPTS="+string(mustJSON(attempts)))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the part command: %v\n%s", err, out)
			}
			paths, records := []string{"BUILD.bazel"}, []string{"BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after"}
			if len(tc.attempts) > 1 {
				paths = append(paths, "pkg/BUILD.bazel")
				records = append(records, "pkg/BUILD.bazel\n@@ -1 +1 @@\n-# old\n+# new")
			}
			if tc.logFault != "" {
				paths, records = nil, nil
			}
			assertFailedPartUpload(t, uploads, tmp, req, tc.usable, paths, records)
		})
	}
}

func assertFailedPartUpload(t *testing.T, uploads, tmp string, req buildJobRequest, usable bool, wantPaths, wantRecords []string) {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(uploads, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	objects := map[string][]byte{
		BuildPartObject: read(BuildPartObject), BuildBEPObject: read(BuildBEPObject), BuildExitObject: read(BuildExitObject),
		buildTargetTags: read(buildTargetTags),
	}
	if fields := strings.Fields(string(objects[BuildExitObject])); len(fields) == 0 || fields[0] != "3" {
		t.Fatalf("recorded Bazel exit %q, want 3", objects[BuildExitObject])
	}
	var part buildPart
	if err := json.Unmarshal(objects[BuildPartObject], &part); err != nil {
		t.Fatal(err)
	}
	var manifest buildManifest
	manifestBytes := read(BuildManifestObject)
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	podDigest, err := os.ReadFile(filepath.Join(tmp, "legion-remote-test-manifest.sha256"))
	if err != nil || strings.TrimSpace(string(podDigest)) != sha256Hex(manifestBytes) {
		t.Fatalf("finish digest %q (%v) does not bind the manifest", podDigest, err)
	}
	index := slices.IndexFunc(manifest.Objects, func(ref buildManifestObject) bool { return ref.Name == BuildFailedObject })
	if index >= 0 {
		data := read(BuildFailedObject)
		if strings.Contains(string(data), "specimen-credential") || strings.Contains(string(data), "/temporary/runner/") {
			t.Fatal("published evidence contains a Bazel credential or per-job path")
		}
		ref := manifest.Objects[index]
		if ref.Generation != 7 || ref.SHA256 != sha256Hex(data) || ref.Size != int64(len(data)) {
			t.Fatalf("failed-target manifest entry %+v does not bind the uploaded bytes", ref)
		}
		objects[BuildFailedObject] = data
	} else if usable {
		t.Fatalf("part with the pinned writer uploaded no %s: %+v", BuildFailedObject, manifest.Objects)
	}
	planPart := buildPlanPart{Part: 1, Arch: req.Arch, Targets: []string{"//:gazelle_test"}}
	plan := buildPlan{Base: req.Base, BaseFiles: part.BaseFiles, TargetsSHA256: part.TargetsSHA256, BazelOptions: []string{"--test_output=errors"}, Targets: []buildTarget{{Label: "//:gazelle_test", Test: true}}}
	outcome, why := checkPart(Staging{SHA: req.Commit}, plan, planPart, map[string]bool{"//:gazelle_test": true}, objects)
	if why != "" {
		t.Fatalf("Dispatch refused the part: %s", why)
	}
	cause := FindStagingCause([]FailedJob{{Name: req.Name, Evidence: outcome.evidence}}, []MemberChange{{Number: 1, Files: []string{"BUILD.bazel"}}}, nil)
	verdict, named := cause.Verdict()
	if !usable {
		if cause.Unknown == "" || len(named) != 0 {
			t.Fatalf("unusable failed-target evidence gave cause %+v, want explicit unknown", cause)
		}
		return
	}
	file := outcome.evidence.File
	wantOptions := []string{"sha256:" + sha256Hex([]byte(`[["test_output","errors"]]`))}
	if file == nil || cause.Unknown != "" || verdict != CauseLeaves || !slices.Equal(named, []int{1}) ||
		len(file.Targets) != 1 || !slices.Equal(file.BazelOptions, wantOptions) {
		t.Fatalf("released writer evidence %+v, cause %+v", outcome.evidence, cause)
	}
	target := file.Targets[0]
	if !target.WholeTree || !slices.Equal(target.NamedPaths, wantPaths) ||
		!slices.Equal(target.Records, wantRecords) ||
		!slices.Contains(target.Inputs, "bazel/stage-change-base.py") || !slices.Contains(target.Inputs, "input.txt") ||
		!slices.Contains(target.Defects, "no-sandbox") {
		t.Fatalf("released writer target %+v lacks its own log, rule or checkout inputs", target)
	}
}

func writePartFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runPartFixture(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if name == "git" {
		cmd.Env = partFixtureGitEnv()
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(fmt.Errorf("%s %q: %w\n%s", name, args, err, out))
	}
	return strings.TrimSpace(string(out))
}

func partFixtureGitEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file")
}
