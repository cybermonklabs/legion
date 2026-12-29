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
	*) echo "unexpected query: $expr" >&2; exit 2 ;;
	esac ;;
cquery) echo '@@//:gazelle_test' ;;
info)
	case ${*: -1} in
	bazel-testlogs|output_base) printf '%s\n' "$SPECIMEN_LOGS" ;;
	*) exit 2 ;;
	esac ;;
test)
	if [[ -n ${SPECIMEN_BAZEL_ARGS:-} ]]; then
		printf '%s\n' "$@" > "$SPECIMEN_BAZEL_ARGS"
	fi
	[[ ${*: -1} == //:gazelle_test ]]
	base='' metadata_base=''
	for arg; do
		case $arg in
		--build_event_json_file=*) bep=${arg#*=} ;;
		--build_metadata=COMMIT_SHA=*) commit=${arg#--build_metadata=COMMIT_SHA=} ;;
		--build_metadata=BASE_SHA=*) metadata_base=${arg#--build_metadata=BASE_SHA=} ;;
		--repo_env=LEGION_BASE_SHA=*) base=${arg#--repo_env=LEGION_BASE_SHA=} ;;
		--test_output=*) test_output=${arg#*=} ;;
		esac
	done
	jq -cn --argjson attempts "$SPECIMEN_ATTEMPTS" --argjson failure "${SPECIMEN_FAILURE:-null}" \
		--argjson build_exit "${SPECIMEN_BUILD_EXIT:-1}" \
		--arg stderr "file://$SPECIMEN_LOGS/action.stderr" --arg commit "$commit" --arg base "$base" --arg metadata_base "$metadata_base" --arg output "$test_output" '
		{"id":{"started":{}},"started":{"command":"test","workspaceDirectory":"."}},
		{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":$commit,"BASE_SHA":$metadata_base}}},
		{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":(
			[{"optionName":"test_output","optionValue":$output},{"optionName":"remote_header","optionValue":"Authorization=specimen-credential"},{"optionName":"build_event_json_file","optionValue":"/temporary/runner/bep.json"}] +
			(if $base != "" then [{"optionName":"repo_env","optionValue":("LEGION_BASE_SHA="+$base)}] else [] end) +
			(if $metadata_base != "" then [{"optionName":"build_metadata","optionValue":("BASE_SHA="+$metadata_base)}] else [] end)
		)}}]}},
		{"id":{"targetConfigured":{"label":"//:gazelle_test"}},"configured":{"targetKind":"sh_test rule"}},
		(if $failure == null then
			{"id":{"targetCompleted":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
			($attempts[] | {
				"id":{"testResult":{"label":"//:gazelle_test","configuration":{"id":"cfg"},"run":.run,"shard":.shard,"attempt":.attempt}},
				"testResult":{"status":.status,"testActionOutput":[.uri | select(. != null) | {"name":"test.log","uri":.}]}}),
			{"id":{"testSummary":{"label":"//:gazelle_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":($attempts | length),"failed":[$attempts[].uri | select(. != null) | {"name":"test.log","uri":.}]}},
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

type failedPartCommandFixture struct {
	dir, checkout, bin, commit, archive, digest string
}

func prepareFailedPartCommand(t *testing.T) failedPartCommandFixture {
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
	return failedPartCommandFixture{dir: dir, checkout: checkout, bin: bin, commit: commit, archive: archive, digest: sha256Hex(archiveBytes)}
}

func TestBuildFailedPartUsesPinnedWriter(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	dir, checkout, bin, commit, archive, digest := fixture.dir, fixture.checkout, fixture.bin, fixture.commit, fixture.archive, fixture.digest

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

	for _, tc := range []struct {
		name, digest string
		usable       bool
		emptyInputs  bool
		attempts     []logAttempt
		bytestream   bool
		logFault     string
		noHook       bool
		cache        bool
	}{
		{name: "verified_archive", digest: digest, usable: true, attempts: single},
		{name: "without_base_hook_or_tree_target", digest: digest, usable: true, attempts: single, noHook: true},
		{name: "with_shared_cache", digest: digest, usable: true, attempts: single, cache: true},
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
			specimen, specimenCommit := checkout, commit
			if tc.noHook {
				specimen = t.TempDir()
				runPartFixture(t, dir, "git", "clone", "-q", checkout, specimen)
				runPartFixture(t, specimen, "git", "rm", "--", "bazel/stage-change-base.py")
				runPartFixture(t, specimen, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "remove the base hook")
				specimenCommit = runPartFixture(t, specimen, "git", "rev-parse", "HEAD")
			}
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
			const cache = "grpcs://cache.example.invalid:443"
			const helper = "cache.example.invalid=/usr/local/bin/bazel-cache-credential"
			if tc.cache {
				settings.RemoteCache = cache
				settings.CacheCredentialHelper = helper
			}
			req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: "amd64", Part: 1, Parts: 1, Commit: specimenCommit, Base: strings.Repeat("b", 40)}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
			cmd.Dir = specimen
			cmd.Env = append(partFixtureGitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
				"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+archive)
			cmd.Env = append(cmd.Env, fmt.Sprintf("SPECIMEN_EMPTY_INPUTS=%t", tc.emptyInputs),
				"SPECIMEN_ATTEMPTS="+string(mustJSON(attempts)), "SPECIMEN_FAILURE=null")
			argLog := filepath.Join(tmp, "bazel-args")
			cmd.Env = append(cmd.Env, "SPECIMEN_BAZEL_ARGS="+argLog)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the part command: %v\n%s", err, out)
			}
			t.Logf("part output:\n%s", out)
			args, err := os.ReadFile(argLog)
			if err != nil {
				t.Fatalf("read target Bazel invocation: %v", err)
			}
			actual := strings.Split(string(args), "\n")
			if tc.cache {
				for _, want := range []string{"--remote_cache=" + cache, "--credential_helper=" + helper, "--remote_accept_cached=true", "--remote_upload_local_results=true"} {
					if !slices.Contains(actual, want) {
						t.Errorf("configured cache flag %q was absent from the Bazel test invocation", want)
					}
				}
			} else {
				for _, arg := range actual {
					for _, flag := range []string{"--remote_cache", "--credential_helper", "--remote_accept_cached", "--remote_upload_local_results"} {
						if strings.HasPrefix(arg, flag) {
							t.Errorf("with no remote_cache the Bazel test invocation has %q", arg)
						}
					}
				}
			}
			paths, records := []string{"BUILD.bazel"}, []string{"BUILD.bazel\n@@ -1 +1 @@\n-# before\n+# after"}
			if len(tc.attempts) > 1 {
				paths = append(paths, "pkg/BUILD.bazel")
				records = append(records, "pkg/BUILD.bazel\n@@ -1 +1 @@\n-# old\n+# new")
			}
			if tc.logFault != "" {
				paths, records = nil, nil
			}
			if tc.noHook {
				paths = nil
			}
			assertFailedPartUpload(t, uploads, req, tc.usable, !tc.noHook, paths, records)
		})
	}

	for _, tc := range []struct {
		name, class, detail, phase string
		exit                       int32
		verdict                    StagingVerdict
	}{
		{name: "worker_prepare_retries_same_staging", class: rigPrepareClass, detail: rigPrepareDetail, phase: "before action dispatch"},
		{name: "returned_action_failure_is_attributed", class: ownBuildFailureClass, detail: rigCompileDetail, exit: 1, verdict: StagingLeaves},
		{name: "ambiguous_worker_failure_is_red", class: "worker.REQUEST_FAILURE",
			detail: `{"message":"request write failed","worker":{"code":"REQUEST_FAILURE"}}`, verdict: StagingSplits},
		{name: "unknown_worker_failure_is_red", class: "worker.FUTURE_FAILURE",
			detail: `{"message":"unrecognized worker transition","worker":{"code":"FUTURE_FAILURE"}}`, verdict: StagingSplits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuildRig(t)
			r.s.SHA = commit
			r.targets = []buildTarget{{Label: "//:gazelle_test", Test: true}}
			r.baseFiles = map[string]string{"go.mod": sha256Hex([]byte("base\n"))}
			settings := &r.tester.Settings
			settings.Parts = 1
			settings.BazelOptions = []string{"--test_output=errors"}
			settings.WriterPin = map[string]WriterPin{BuildArchNative: {URL: "https://releases.example.invalid/merge-bot-check.tgz", SHA256: digest}}
			const label = "//:gazelle_test"
			const actionLog = "input.txt:1: compiler rejected this action"
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
				1: {Number: 1, Files: []string{"input.txt"}},
				2: {Number: 2, Files: []string{"other.txt"}},
			}}
			prefix := "automation/merge-bot/" + r.s.ID.String() + "/"
			r.push = StagingPush{N: 1, Run: 750, Ref: prefix + "1"}
			members := slices.Clone(r.s.Members)
			tries := 1
			if tc.phase != "" {
				tries = 3
			}
			for n := 1; n <= tries; n++ {
				job := r.toParts(jobRun{})[0]
				tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
				writePartFixture(t, logs, "action.stderr", actionLog+"\n")
				read := func(name string) []byte {
					data, err := os.ReadFile(filepath.Join(uploads, name))
					if err != nil {
						t.Fatal(err)
					}
					return data
				}
				r.run(job, jobRun{upload: func(pod BuildPod, workerUID string) []byte {
					req := buildJobRequest{Name: job, Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: r.s.SHA, Base: r.s.BaseSHA}
					cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
					cmd.Dir = checkout
					cmd.Env = append(partFixtureGitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp,
						"FAKE_UPLOADS="+uploads, "SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+archive,
						"SPECIMEN_EMPTY_INPUTS=false", "SPECIMEN_ATTEMPTS=[]", "SPECIMEN_FAILURE="+tc.detail)
					cmd.Env = append(cmd.Env, rigPodProofEnv(pod, workerUID)...)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("the part command: %v\n%s", err, out)
					}
					data := read(BuildManifestObject)
					var manifest buildManifest
					if err := json.Unmarshal(data, &manifest); err != nil {
						t.Fatal(err)
					}
					for _, obj := range manifest.Objects {
						r.bkt.writeGeneration(settings.object(job, obj.Name), obj.Generation, read(obj.Name))
					}
					return data
				}})
				r.stepBot(b)
				records := r.jr.kinds(BuildResult)
				if len(records) != n || len(records[n-1].FailedParts) != 1 || records[n-1].FailedParts[0].Job != job {
					t.Fatalf("results %+v; want the failed part %s on push %d", records, job, n)
				}
				result := records[n-1]
				file := result.FailedParts[0].File
				if file == nil || len(file.Targets) != 1 {
					t.Fatalf("failed part %+v; want one pinned-writer target", result.FailedParts[0])
				}
				target := file.Targets[0]
				if target.Label != label || target.Status != "FAILED_TO_BUILD" || target.Class != tc.class ||
					target.Exit != tc.exit || target.Log != actionLog || target.Infrastructure != (tc.exit == 0) {
					t.Fatalf("pinned-writer target %+v; want %s (%s), action exit %d and its stderr", target, label, tc.class, tc.exit)
				}
				writerDigest := sha256Hex(read(BuildFailedObject))
				if !slices.ContainsFunc(r.jr.kinds(BuildEvidence), func(e BuildEvent) bool {
					return e.Job == job && e.Push == n && e.Digest == sha256Hex(read(BuildManifestObject)) && e.GroupExit == "1" &&
						slices.ContainsFunc(e.Objects, func(obj BuildObjectRef) bool {
							return obj.Name == BuildFailedObject && obj.Generation == 7 && obj.SHA256 == writerDigest
						})
				}) {
					t.Fatalf("push %d lacks the published manifest and writer object: %+v", n, r.jr.kinds(BuildEvidence))
				}
				if tc.phase == "" {
					if result.Result != "failed" || result.TargetReportsDigest == "" || len(stagings.pushes) != 0 ||
						len(stagings.cancels) != 0 || !slices.Equal(stagings.ended, []StagingVerdict{tc.verdict}) {
						t.Fatalf("result %+v, pushes %v, ends %v; want %s without retry", result, stagings.pushes, stagings.ended, tc.verdict)
					}
					left := stagings.left[0]
					if tc.verdict == StagingLeaves {
						if len(left) != 1 || left[0].Number != 1 || left[0].Head != members[0].Head ||
							left[0].Reason != LeftOwnFailure || left[0].Test != label || left[0].Log != actionLog {
							t.Fatalf("departures %+v; want only member #1 at the tested head with the real action's failure", left)
						}
					} else if len(left) != 0 {
						t.Fatalf("ambiguous worker failure named members: %+v", left)
					}
					continue
				}
				if result.Result != "none" || result.Reason != "part 1 failed before any test attempt ("+tc.class+"): "+tc.phase ||
					result.TargetReportsDigest != "" || len(r.publications) != 0 || len(stagings.unknown) != 0 ||
					stagings.cancels[BuildServiceWork] != n ||
					!slices.EqualFunc(r.s.Members, members, func(a, b Member) bool { return a.Number == b.Number && a.Head == b.Head }) {
					t.Fatalf("push %d: result %+v, staging %+v, ends %v; want the bound setup diagnosis without attribution",
						n, result, r.s, stagings.ended)
				}
				if n < tries {
					if len(stagings.ended) != 0 || len(stagings.pushes) != n || len(stagings.left) != 0 {
						t.Fatalf("push %d: ends %v, pushes %v, departures %v; want just one more push", n, stagings.ended, stagings.pushes, stagings.left)
					}
					next := stagings.pushes[n-1]
					if next.N != n+1 || next.Reason != PushRunsAgain || next.Ref != fmt.Sprintf("%s%d", prefix, n+1) ||
						stagings.pushParents[n-1] != (buildPushParent{r.s.Repo, r.s.ID, n, r.push.Run}) {
						t.Fatalf("retry %+v of %+v is not the next push of the same staging", next, stagings.pushParents[n-1])
					}
					r.push = next
				} else {
					if len(stagings.pushes) != 2 || !slices.Equal(stagings.ended, []StagingVerdict{StagingCancelledThrice}) {
						t.Fatalf("pushes %v, ends %v; the third no-result must not submit a fourth push", stagings.pushes, stagings.ended)
					}
					if len(stagings.left) != 1 || !slices.EqualFunc(stagings.left[0], members, func(l StagingLeft, m Member) bool {
						return l.Number == m.Number && l.Head == m.Head && l.Reason == LeftCancelledThrice
					}) {
						t.Fatalf("departures %+v; want only the existing cancellation limit for the same members and heads", stagings.left)
					}
				}
			}
		})
	}
}

func TestBuildServicePartCarriesTheFailureDetailAndStderr(t *testing.T) {
	t.Parallel()
	fixture := prepareFailedPartCommand(t)
	const label = "//:gazelle_test"
	const failure = `{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":7}}`
	const stderr = "input.txt:2: invalid declaration"
	req := buildJobRequest{Name: "mbb-1-part", Role: BuildRolePart, Arch: BuildArchNative, Part: 1, Parts: 1, Commit: fixture.commit, Base: strings.Repeat("b", 40)}
	settings := BuildSettings{
		Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
		WriterPin: map[string]WriterPin{req.Arch: {URL: "https://releases.example.invalid/merge-bot-check.tgz", SHA256: fixture.digest}},
	}
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	run := func(t *testing.T, exit string) (string, string, buildManifest) {
		t.Helper()
		tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
		writePartFixture(t, logs, "action.stderr", "\n  "+stderr+"\nsecond line\n")
		cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(req))
		cmd.Dir = fixture.checkout
		cmd.Env = append(partFixtureGitEnv(), "PATH="+fixture.bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp,
			"FAKE_UPLOADS="+uploads, "SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.archive,
			"SPECIMEN_EMPTY_INPUTS=false", "SPECIMEN_ATTEMPTS=[]", "SPECIMEN_FAILURE="+failure, "SPECIMEN_BUILD_EXIT="+exit)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the part command: %v\n%s", err, out)
		}
		if got := strings.Fields(string(read(t, filepath.Join(uploads, BuildExitObject)))); len(got) == 0 || got[0] != exit {
			t.Fatalf("published Bazel exit %q, want %s", got, exit)
		}
		var manifest buildManifest
		if err := json.Unmarshal(read(t, filepath.Join(uploads, BuildManifestObject)), &manifest); err != nil {
			t.Fatal(err)
		}
		return tmp, uploads, manifest
	}
	tmp, uploads, manifest := run(t, "1")
	verdictPaths, err := filepath.Glob(filepath.Join(tmp, "mb-failure.*", "verdict.json"))
	if err != nil || len(verdictPaths) != 1 {
		t.Fatalf("part writer verdict paths = %v, %v, want one recorded verdict", verdictPaths, err)
	}
	var verdict struct {
		Complete bool
		Targets  []struct {
			Label, Status string
			Failure       struct {
				Class string
				Exit  int
				Log   string
			}
		}
	}
	if err := json.Unmarshal(read(t, verdictPaths[0]), &verdict); err != nil {
		t.Fatal(err)
	}
	if len(verdict.Targets) != 1 {
		t.Fatalf("part writer received %d targets, want one", len(verdict.Targets))
	}
	target := verdict.Targets[0]
	t.Run("real_part_command", func(t *testing.T) {
		if !verdict.Complete || target.Label != label || target.Status != "FAILED_TO_BUILD" {
			t.Fatalf("part writer verdict = %+v, want complete build failure for %s", verdict, label)
		}
		payload := read(t, filepath.Join(uploads, BuildFailedObject))
		if !slices.ContainsFunc(manifest.Objects, func(object buildManifestObject) bool {
			return object.Name == BuildFailedObject && object.Size == int64(len(payload)) && object.SHA256 == sha256Hex(payload)
		}) {
			t.Fatalf("manifest does not bind the posted %s: %+v", BuildFailedObject, manifest.Objects)
		}
		for _, exit := range []string{"34", "36", "39"} {
			t.Run("bazel_exit_"+exit, func(t *testing.T) {
				_, uploads, manifest := run(t, exit)
				if slices.ContainsFunc(manifest.Objects, func(object buildManifestObject) bool { return object.Name == BuildFailedObject }) {
					t.Fatalf("Bazel exit %s published failed-target evidence: %+v", exit, manifest.Objects)
				}
				if _, err := os.Stat(filepath.Join(uploads, BuildFailedObject)); !os.IsNotExist(err) {
					t.Fatalf("Bazel exit %s left a failed-target upload, stat error = %v", exit, err)
				}
			})
		}
	})
	t.Run("detail_kept", func(t *testing.T) {
		if target.Failure.Class != "spawn.NON_ZERO_EXIT" || target.Failure.Exit != 7 {
			t.Fatalf("part writer received class %q and spawn exit %d, want spawn.NON_ZERO_EXIT and 7", target.Failure.Class, target.Failure.Exit)
		}
	})
	t.Run("stderr_kept", func(t *testing.T) {
		if target.Failure.Log != stderr {
			t.Fatalf("part writer received stderr %q, want %q", target.Failure.Log, stderr)
		}
	})
}

func assertFailedPartUpload(t *testing.T, uploads string, req buildJobRequest, usable, hasHook bool, wantPaths, wantRecords []string) {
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
	if len(objects[BuildBEPObject]) == 0 {
		t.Fatal("the failed part published no build events")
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
	if manifest.Commit != req.Commit || manifest.TargetsSHA256 != part.TargetsSHA256 {
		t.Fatalf("manifest %+v does not describe the published part %+v", manifest, part)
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
	if target.WholeTree != hasHook || !slices.Equal(target.NamedPaths, wantPaths) || !slices.Equal(target.Records, wantRecords) ||
		slices.Contains(target.Inputs, "bazel/stage-change-base.py") != hasHook || !slices.Contains(target.Inputs, "input.txt") ||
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
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file",
		"PROOF_POD_NAME=fixture-pod", "PROOF_POD_UID=fixture-pod-uid", "PROOF_JOB_UID=fixture-job-uid")
}
