package mergebot

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/partcommandtest"
)

// fakeBazel stands in for Bazel in the plan's command. It logs each call to FAKE_LOG where that is
// set. Like Bazel, it refuses a --platforms label that provides no PlatformInfo, such as one of
// rules_go's go/platform config settings, and a cquery fails the analysis of //m:manual_library, a
// manual target that nothing builds, as the repository's manual control_sources targets fail with
// the default //bazel/control:patch. Like Bazel on the repository, its cquery runs out of memory
// (exit 33) unless a startup option gives the server a heap of 4 GiB or more: the workspace's
// .bazelrc gives 1 GiB. In the alias fixture, like Bazel on the repository, its cquery gives an
// alias's target.label as the label of the target the alias names, here in an external
// repository, and prints a file label beside a go_control_run_test target; str(target) names the
// alias itself ("<alias target //t:tool of ...>").
const fakeBazel = `#!/usr/bin/env bash
[[ -z ${FAKE_LOG:-} ]] || printf '%s\n' "$*" >>"$FAKE_LOG"
heap=1g
while [[ $1 == --* ]]; do
	case $1 in --host_jvm_args=-Xmx*) heap=${1#--host_jvm_args=-Xmx} ;; esac
	shift
done
for arg; do
	case $arg in
	--platforms=@rules_go//go/platform:*)
		echo "ERROR: Target ${arg#--platforms=} was referenced as a platform, but does not provide PlatformInfo" >&2
		exit 2
		;;
	esac
done
case $1 in
query)
	expr=${*: -1}
	if [[ $expr == attr\(tags,* ]]; then
		printf '%s\n' '{"rule":{"name":"//m:manual_library","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:inner_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:tools_inner_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:db_inner_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}'
		if [[ $FAKE_PLAN_CASE == manual_test ]]; then
			printf '%s\n' '{"rule":{"name":"//m:manual_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}'
		fi
		if [[ $FAKE_PLAN_CASE == suite ]]; then
			printf '%s\n' '{"rule":{"name":"//a:manual_like_test","attribute":[{"name":"tags","stringListValue":["manual-fast"]}]}}' \
				'{"rule":{"name":"//s:suite_member","attribute":[{"name":"tags","stringListValue":["manual"]}]}}'
		fi
		exit 0
	fi
	if [[ " $* " == *" --output=streamed_jsonproto "* ]]; then
		cat <<'JSON'
{"type":"RULE","rule":{"name":"//a:a_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/go:wrapper.sh"]},{"name":"args","stringListValue":["$(rootpath //m:inner_test)","$(rootpath //m:manual_test)"]},{"name":"data","stringListValue":["//m:inner_test","//m:manual_test"]}]}}
{"type":"RULE","rule":{"name":"//m:inner_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual","ci-inner"]}]}}
{"type":"RULE","rule":{"name":"//m:manual_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual","ci-inner"]}]}}
{"type":"RULE","rule":{"name":"//d:tools_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:deadline.sh"]},{"name":"args","stringListValue":["60","$(rootpath //bazel/tools:with-tools.sh)","--shard","0","2","$(rootpath //m:tools_inner_test)"]},{"name":"env","stringDictValue":[{"key":"LEGION_WRAPPED_TEST","value":"$(rlocationpath //bazel/go:wrapper.sh)"}]}]}}
{"type":"RULE","rule":{"name":"//m:tools_inner_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual","ci-inner"]}]}}
{"type":"RULE","rule":{"name":"//s:db_test","ruleClass":"timed_service_test","attribute":[{"name":"service","stringValue":"//s:db_service"},{"name":"args","stringListValue":["60","$(rootpath //s:db_service)","--check","$(rootpath //s:check.sh)","$(rootpath //m:db_inner_test)"]}]}}
{"type":"RULE","rule":{"name":"//s:db_service","ruleClass":"service_test_binary","attribute":[{"name":"tags","stringListValue":["ci-service-inner"]},{"name":"args","stringListValue":["$(rootpath //m:manual_test)"]},{"name":"test","stringValue":"//s:db_run"}]}}
{"type":"RULE","rule":{"name":"//s:db_run","ruleClass":"sh_binary","attribute":[{"name":"srcs","stringListValue":["//bazel/go:service-test-run.sh"]},{"name":"env","stringDictValue":[{"key":"SERVICE_TEST_INNER","value":"$(rlocationpath //bazel/go:wrapper.sh)"}]}]}}
{"type":"RULE","rule":{"name":"//m:db_inner_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual","ci-inner"]}]}}
JSON
		exit 0
	fi
	printf '%s\n' 'sh_test rule //a:a_test' 'go_library rule //a:lib' 'sh_test rule //d:tools_test' 'go_library rule //i:incompat_lib' 'timed_service_test rule //s:db_test'
	case $FAKE_PLAN_CASE in
	arm|arm_unavailable|incompatible_test|manual_test) printf '%s\n' 'go_test rule //r:arm_only_test' ;;
	esac
	[[ $FAKE_PLAN_CASE != incompatible_test ]] || printf '%s\n' 'go_test rule //i:incompat_test'
	[[ $FAKE_PLAN_CASE != alias ]] || printf '%s\n' 'alias rule //t:tool' '_go_control_run_test rule //c:control_test'
	if [[ $FAKE_PLAN_CASE == suite ]]; then
		printf '%s\n' 'test_suite rule //s:public'
		case $expr in
		--query_file=*)
			query=$(< "${expr#*=}")
			[[ $query == *'"//a:manual_like_test"'* ]] || printf '%s\n' 'go_test rule //a:manual_like_test'
			if [[ $query == *'union tests('* || $query != *'"//s:suite_member"'* ]]; then
				printf '%s\n' 'go_test rule //s:suite_member'
			fi
			;;
		'//...') printf '%s\n' 'go_test rule //a:manual_like_test' 'go_test rule //s:suite_member' ;;
		esac
	fi
	if [[ $expr == '//...' ]]; then
		printf '%s\n' 'go_library rule //m:manual_library' 'go_test rule //m:inner_test' 'go_test rule //m:tools_inner_test' 'go_test rule //m:db_inner_test'
		[[ $FAKE_PLAN_CASE != manual_test ]] || printf '%s\n' 'go_test rule //m:manual_test'
	fi
	;;
cquery)
	case $heap in
	[4-9]g | [1-9][0-9]g) ;;
	*)
		echo 'FATAL: bazel ran out of memory and crashed. Printing stack trace:' >&2
		echo 'java.lang.OutOfMemoryError: Java heap space' >&2
		exit 33
		;;
	esac
	file="" expr="" platform=""
	for arg; do
		case $arg in --query_file=*) file=${arg#*=} ;; --starlark:expr=*) expr=${arg#*=} ;; --platforms=*) platform=${arg#*=} ;; esac
	done
	if grep -q '"//m:manual_library"' "$file"; then
		echo "ERROR: /src/m/BUILD.bazel:1:1: Analysis of target '//m:manual_library' failed" >&2
		exit 1
	fi
	case $expr in
	'"" if "IncompatiblePlatformProvider" in providers(target) else str(target.label)') form=label ;;
	'("incompatible" if "IncompatiblePlatformProvider" in providers(target) else "compatible") + " " + str(target)') form=verdict ;;
	*) echo "fake bazel: no answer for --starlark:expr=$expr" >&2; exit 2 ;;
	esac
	arch=${FAKE_HOST_ARCH:-amd64}
	if [[ -n $platform ]]; then
		arch=amd64
		[[ $platform != *linux_arm64 ]] || arch=arm64
	fi
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		incompatible=0
		[[ $label == //i:incompat_lib || $label == //i:incompat_test ]] && incompatible=1
		[[ $label == //r:arm_only_test && ($arch != arm64 || $FAKE_PLAN_CASE == arm_unavailable) ]] && incompatible=1
		actual=$label repr="<target $label>" beside=""
		if [[ $label == //t:tool ]]; then
			actual="+_repo_rules+tool_linux_$arch//:tool" repr="<alias target $label of @@+_repo_rules+tool_linux_$arch//:tool>"
		fi
		[[ $label != //c:control_test ]] || beside=//c:faults/control.patch
		if [[ $form == label ]]; then
			if ((incompatible)); then echo; else echo "@@$actual"; fi
			[[ -z $beside ]] || echo "@@$beside"
		else
			if ((incompatible)); then echo "incompatible $repr"; else echo "compatible $repr"; fi
			[[ -z $beside ]] || echo "compatible <input file target $beside>"
		fi
	done
	;;
*) echo "fake bazel: $*" >&2; exit 2 ;;
esac
`

const bazelWithoutBaseHook = `#!/usr/bin/env bash
set -euo pipefail
while [[ $1 == --* ]]; do shift; done
for arg; do
	case $arg in
		--config=ci|--repo_env=LEGION_BASE_*) echo "unexpected repository option: $arg" >&2; exit 2 ;;
	esac
done
case $1 in
query)
	case " $* " in
		*"attr(tags,"*) ;;
		*" --output=streamed_jsonproto "*) echo '{"type":"RULE","rule":{"name":"//:sample_test","ruleClass":"sh_test"}}' ;;
		*) echo 'sh_test rule //:sample_test' ;;
	esac
	;;
cquery) echo 'compatible <target //:sample_test>' ;;
info) exit 1 ;;
test)
	bep='' commit='' base='' platforms=()
	for arg; do
		case $arg in
			--build_event_json_file=*) bep=${arg#*=} ;;
			--build_metadata=COMMIT_SHA=*) commit=${arg#--build_metadata=COMMIT_SHA=} ;;
			--build_metadata=BASE_SHA=*) base=${arg#--build_metadata=BASE_SHA=} ;;
			--platforms=*) platforms+=("${arg#--platforms=}") ;;
		esac
	done
	[[ ${*: -1} == //:sample_test ]]
	options=$(jq -nc '$ARGS.positional | map({optionName: "platforms", optionValue: .})' --args "${platforms[@]}")
	jq -cn --arg commit "$commit" --arg base "$base" --argjson options "$options" '
		{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":$commit,"BASE_SHA":$base}}},
		{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":$options}}]}},
		{"id":{"targetCompleted":{"label":"//:sample_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
		{"id":{"testSummary":{"label":"//:sample_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"PASSED"}},
		{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":0}},"lastMessage":true}
	' >"$bep"
	;;
*) echo "unexpected Bazel command: $*" >&2; exit 2 ;;
esac
`

func TestBuildServiceGivesVerdictWithoutBaseHook(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"bash", "git", "jq", "python3", "sha256sum", "stat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
	checkout, bin := t.TempDir(), t.TempDir()
	partcommandtest.Write(t, checkout, "BUILD.bazel", "sh_test(name = \"sample_test\", srcs = [\"test.sh\"])\n")
	partcommandtest.Write(t, checkout, "test.sh", "#!/usr/bin/env bash\nexit 0\n")
	partcommandtest.Run(t, checkout, "git", "init", "-q")
	partcommandtest.Run(t, checkout, "git", "add", ".")
	partcommandtest.Run(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "sample repository")
	for name, text := range map[string]string{"bazel": bazelWithoutBaseHook, "curl": partcommandtest.Curl} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	r := newBuildRig(t)
	r.s.SHA = partcommandtest.Run(t, checkout, "git", "rev-parse", "HEAD")
	r.targets = []buildTarget{{Label: "//:sample_test", Test: true}}
	r.baseFiles = nil
	r.tester.Settings.Parts = 1
	run := func(job string) jobRun {
		return jobRun{upload: func(pod BuildPod, workerUID string) []byte {
			ref, script := BuildPlanCheckoutForTest(t, r.tester, r.jobName(job))
			if ref != r.s.SHA || script == "" {
				t.Fatalf("submitted Job %s has ref %q and a command present %t", job, ref, script != "")
			}
			uploads := t.TempDir()
			temp := t.TempDir()
			cmd := exec.CommandContext(t.Context(), "bash", "-c", strings.ReplaceAll(script, "$$", "$"))
			cmd.Dir = checkout
			cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads)
			cmd.Env = append(cmd.Env, rigPodProofEnv(pod, workerUID)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("Job %s in a repository without the base hook: %v\n%s", job, err, out)
			}
			read := func(name string) []byte {
				data, err := os.ReadFile(filepath.Join(uploads, name))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			data := read(BuildManifestObject)
			var manifest buildManifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			checkCommandManifest(t, temp, data)
			for _, obj := range manifest.Objects {
				r.bkt.writeGeneration(r.tester.Settings.object(job, obj.Name), obj.Generation, read(obj.Name))
			}
			return data
		}}
	}
	if read := r.read(); read.State != BuildPending {
		t.Fatalf("submitted plan: state %v (%s), want pending", read.State, read.Reason)
	}
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("submitted %d plan Jobs, want one", len(plans))
	}
	r.run(plans[0], run(plans[0]))
	inventory := r.jobsOf(BuildRoleInventory)[0]
	r.run(inventory, run(inventory))
	read := r.read()
	parts := r.jobsOf(BuildRolePart)
	if read.State != BuildPending || len(parts) != 1 {
		t.Fatalf("completed plan: state %v (%s) and %d part Jobs, want pending with one part", read.State, read.Reason, len(parts))
	}
	r.run(parts[0], run(parts[0]))
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("completed part: state %v (%s), want passed", read.State, read.Reason)
	}
}

// The part copies every JUnit root the checker reads (internal/junit): one with a default
// namespace, and one whose names have another case. It joins the retries of one run and shard
// into one report. The joined root drops each retry's suite-list attributes, so it does not join
// retries whose suite list carries an attribute the checker refuses; it drops any other, such as
// the name and tests bun always writes. A report it drops leaves no result.
func TestBuildPartExportsEveryJUnitRootTheCheckerReads(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 on PATH")
	}
	_, rest, opened := strings.Cut(buildPartScript, "<<'PY'\n")
	exporter, _, closed := strings.Cut(rest, "\nPY\n")
	if !opened || !closed {
		t.Fatal("part.sh holds no exporter")
	}
	const first = `<testsuite name="first"><testcase name="good"/></testsuite>`
	for _, row := range []struct {
		name string
		xmls []string // one per attempt; the last is test.xml, the others test_attempts/attempt_<n>.xml
		want []string // the exported report holds each; nil wants no report
	}{
		{"plain", []string{first}, []string{first}},
		{"default_namespace", []string{`<testsuite xmlns="urn:report"><testcase name="good"/></testsuite>`}, []string{`<testsuite xmlns="urn:report"><testcase name="good"/></testsuite>`}},
		{"other_case", []string{`<TestSuites><TestSuite><testcase name="good"/></TestSuite></TestSuites>`}, []string{`<TestSuites><TestSuite><testcase name="good"/></TestSuite></TestSuites>`}},
		{"retries_join", []string{first, `<testsuites><testsuite name="second"><testcase name="good"/></testsuite></testsuites>`}, []string{`<testsuites>`, `name="first"`, `name="second"`}},
		{"list_root_attributes", []string{`<testsuites status="notrun"><testsuite name="second"><testcase name="good"/></testsuite></testsuites>`, first}, nil},
		{"list_root_unreadable_count", []string{`<testsuites skipped="some"><testsuite name="second"><testcase name="good"/></testsuite></testsuites>`, first}, nil},
		{"list_root_true_nil", []string{`<testsuites xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:nil="true"><testsuite name="second"><testcase name="good"/></testsuite></testsuites>`, first}, nil},
		{"bun_list_root_joins", []string{`<testsuites name="bun test" tests="1" skipped="0"><testsuite name="second"><testcase name="good"/></testsuite></testsuites>`, first}, []string{`<testsuites>`, `name="first"`, `name="second"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out, testlogs := t.TempDir(), t.TempDir()
			partcommandtest.Write(t, out, "target-tags.json", `{"//a:a_test":[]}`)
			var bep strings.Builder
			for i, xml := range row.xmls {
				name := "a/a_test/test.xml"
				if i < len(row.xmls)-1 {
					name = fmt.Sprintf("a/a_test/test_attempts/attempt_%d.xml", i+1)
				}
				partcommandtest.Write(t, testlogs, name, xml)
				uri := (&url.URL{Scheme: "file", Path: filepath.Join(testlogs, filepath.FromSlash(name))}).String()
				fmt.Fprintf(&bep, `{"id":{"testResult":{"label":"//a:a_test","run":1,"shard":1,"attempt":%d}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":%q}]}}`+"\n", i+1, uri)
			}
			partcommandtest.Write(t, out, "bep.json", bep.String())
			cmd := exec.CommandContext(t.Context(), "python3", "-", out, testlogs, "1000000", "1000000")
			cmd.Stdin = strings.NewReader(exporter)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("exporter: %v\n%s", err, output)
			}
			got, err := os.ReadFile(filepath.Join(out, "testlogs", "a", "a_test", "test.xml"))
			if row.want == nil {
				if !os.IsNotExist(err) {
					t.Fatalf("exported report = %q (%v), want none", got, err)
				}
				return
			}
			if err != nil || len(row.xmls) == 1 && string(got) != row.xmls[0] {
				t.Fatalf("exported report = %q (%v), want the %s report %q", got, err, row.name, row.xmls[0])
			}
			for _, part := range row.want {
				if !strings.Contains(string(got), part) {
					t.Errorf("exported report = %q, want it to hold %q", got, part)
				}
			}
		})
	}
}

type planCommandCase struct {
	name              string
	fixture           string
	dirty             bool
	wantArmPart       bool
	wantDroppedTest   buildDropped
	wantCoverageError string
	missingPodUID     bool
}

func TestBuildPlanSelectsTheTargetsFullSuiteRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []planCommandCase{
		{name: "an Arm part", fixture: "arm", wantArmPart: true},
		{name: "no Arm part", fixture: "native"},
		{name: "suite expansion and exact manual tag", fixture: "suite"},
		{
			name:              "test incompatible on both runners",
			fixture:           "incompatible_test",
			wantArmPart:       true,
			wantDroppedTest:   buildDropped{Label: "//i:incompat_test", Reason: "incompatible"},
			wantCoverageError: "test //i:incompat_test has no compatible runner",
		},
		{
			name:              "Arm unavailable leaves a test uncovered",
			fixture:           "arm_unavailable",
			wantDroppedTest:   buildDropped{Label: "//r:arm_only_test", Reason: "incompatible"},
			wantCoverageError: "test //r:arm_only_test has no compatible runner",
		},
		{name: "dirty checkout", fixture: "arm", dirty: true},
		{name: "missing pod UID", fixture: "native", missingPodUID: true},
		{
			name:              "manual test makes coverage incomplete",
			fixture:           "manual_test",
			wantArmPart:       true,
			wantDroppedTest:   buildDropped{Label: "//m:manual_test", Reason: "manual"},
			wantCoverageError: "test //m:manual_test is tagged manual; the full run would omit it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planCommandOnCheckout(t, tc)
		})
	}
}

// The plan and inventory Jobs ask Bazel which targets a native part runs on Bazel's default
// platform, the one main's full suite tests on, and which of the rest run on
// DefaultBuildArmPlatform. Like Bazel, the fake refuses a --platforms label that provides no
// PlatformInfo: Bazel refused rules_go's go/platform config settings, the old defaults, on the
// repository.
func TestBuildPlanQueriesPlatformsThatBazelAccepts(t *testing.T) {
	t.Parallel()
	for role, calls := range planningCommandCalls(t) {
		var platforms []string
		for _, call := range calls {
			_, command, args := splitBazelCall(call)
			if command != "cquery" {
				continue
			}
			platform := ""
			for _, arg := range args {
				if value, ok := strings.CutPrefix(arg, "--platforms="); ok {
					platform = value
				}
			}
			platforms = append(platforms, platform)
		}
		if want := []string{"", DefaultBuildArmPlatform}; !slices.Equal(platforms, want) {
			t.Errorf("the %s Job's cquery platforms = %q, want Bazel's default and then %q", role, platforms, DefaultBuildArmPlatform)
		}
	}
}

// Each Bazel command of the plan and inventory Jobs starts Bazel's server with the 4 GiB heap that
// main's hosted CI setup gives the full CI graph. On the repository, the plan's and the
// inventory's cqueries ran out of memory (exit 33) with the 1 GiB heap of the workspace's
// .bazelrc, and the fake's cquery does the same.
func TestBuildPlanGivesBazelTheHeapOfMainsCI(t *testing.T) {
	t.Parallel()
	for role, calls := range planningCommandCalls(t) {
		if len(calls) == 0 {
			t.Errorf("control: the %s command ran no Bazel command", role)
		}
		for _, call := range calls {
			if startup, command, _ := splitBazelCall(call); !slices.Equal(startup, []string{"--host_jvm_args=-Xmx4g"}) {
				t.Errorf("the %s Job's bazel %s has the startup options %q, want only --host_jvm_args=-Xmx4g", role, command, startup)
			}
		}
	}
}

// An alias runs on a part by its own label, a part runs only targets that the plan's queries gave,
// and the inventory gives an alias the platform of the target it names. On the repository, Bazel's
// cquery gave each alias's target.label as the label of the target it names, such as
// +_repo_rules+docker_compose_2_40_3_linux_amd64//file:file, which a part's target pattern cannot
// name, so the part's bazel test failed in analysis. It also printed the patch file labels of
// go_control_run_test targets beside them. The plan dropped the 110 aliases as incompatible and
// gave their external labels and the patch files to the parts (run
// 20270101T014052Z-91da83b52291-8659). The fake's alias fixture does the same.
func TestBuildPlanRunsEachTargetByTheLabelItsQueryGave(t *testing.T) {
	t.Parallel()
	_, p, inventory := planningCommandRun(t, "alias")
	listed := map[string]bool{}
	for _, target := range p.Targets {
		listed[target.Label] = true
	}
	placed := map[string]string{}
	for _, part := range p.Parts {
		for _, label := range part.Targets {
			if !listed[label] {
				t.Errorf("part %d holds %q, which is not a target of the plan's list", part.Part, label)
			}
			placed[label] = part.Arch
		}
	}
	platforms := map[string]string{}
	for _, target := range inventory {
		platforms[target.Label] = target.Platform
	}
	for _, label := range []string{"//t:tool", "//c:control_test", "//a:a_test"} {
		if placed[label] != BuildArchNative || platforms[label] != BuildArchNative {
			t.Errorf("%s is on a part of arch %q and on platform %q in the inventory, want a native part and amd64", label, placed[label], platforms[label])
		}
	}
	for _, dropped := range p.Dropped {
		if dropped.Label == "//t:tool" {
			t.Errorf("the plan drops the alias: %+v", dropped)
		}
	}
}

// The plan records the platforms it read its targets' compatibility on, which its parts test on
// whatever the settings give when Dispatch sends them.
func TestBuildPlanRecordsThePlatformsItRead(t *testing.T) {
	t.Parallel()
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", NativePlatform: "//bazel/remote:linux_x86_64"}.WithDefaults()
	_, p, _ := planningCommandRunWith(t, "arm", settings)
	if want := (BuildPlatforms{Native: "//bazel/remote:linux_x86_64", Arm: DefaultBuildArmPlatform}); p.Platforms != want {
		t.Fatalf("the plan records the platforms %+v, want the ones it read, %+v", p.Platforms, want)
	}
}

// The Arm part tests the share of the stored plan that Dispatch gives it, and selects no targets
// again: without native_platform the plan reads the native parts' targets on Bazel's default
// platform, that of its amd64 host, and on the Arm part's arm64 host that default is arm64, so a
// selection there gives the native parts other targets. The part reads the kinds of its share's
// targets and names the plan's list digest. Like Bazel, the fake's cquery answers for the host's
// platform where it gets no --platforms.
func TestBuildArmPartTestsTheShareItsPlanGave(t *testing.T) {
	t.Parallel()
	_, p, _ := planningCommandRun(t, "arm")
	if len(p.Parts) != 3 || p.Parts[2].Arch != BuildArchArm || len(p.Parts[2].Targets) == 0 {
		t.Fatalf("control: the plan's parts %+v have no Arm part with targets", p.Parts)
	}
	arm := p.Parts[2]
	bin, checkout, commit := fakeBazelCheckout(t)
	temp, log := t.TempDir(), filepath.Join(t.TempDir(), "bazel.log")
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/"}.WithDefaults()
	command := settings.command(buildJobRequest{
		Name: "mbb-1-p3", Role: BuildRolePart, Arch: BuildArchArm, Part: arm.Part, Parts: len(p.Parts) - 1, Commit: commit,
		Base: strings.Repeat("b", 40), Platforms: p.Platforms, Labels: arm.Targets, TargetsSHA256: p.TargetsSHA256,
	})
	selection, _, found := strings.Cut(command, buildFailedTargetsScript)
	if !found {
		t.Fatal("the part's command holds no failed-targets script after its selection")
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", selection+`
printf 'digest %s\n' "$(cat "$out/targets.sha256")"
sed 's/^/split /' "$out/split"
sed 's/^/kind /' "$out/label-kinds"
`)
	cmd.Dir = checkout
	cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp,
		"FAKE_PLAN_CASE=arm", "FAKE_HOST_ARCH=arm64", "FAKE_LOG="+log)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the Arm part's selection: %v\n%s", err, out)
	}
	var digest string
	var share []string
	kinds := map[string]string{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == "digest":
			digest = fields[1]
		case len(fields) == 3 && fields[0] == "split":
			if fields[1] != fmt.Sprint(arm.Part) {
				t.Errorf("the Arm part's split gives %s to part %s; it tests only its own share, part %d", fields[2], fields[1], arm.Part)
			}
			share = append(share, fields[2])
		case len(fields) >= 3 && fields[0] == "kind":
			kinds[fields[len(fields)-1]] = fields[1]
		}
	}
	if want := slices.Sorted(slices.Values(arm.Targets)); !slices.Equal(slices.Sorted(slices.Values(share)), want) {
		t.Errorf("the Arm part tests %q, want the share its plan gave, %q", share, want)
	}
	if digest != p.TargetsSHA256 {
		t.Errorf("the Arm part names the list digest %q, want its plan's %q", digest, p.TargetsSHA256)
	}
	for _, label := range arm.Targets {
		if kinds[label] == "" {
			t.Errorf("the Arm part read no kind of %s, which it tests", label)
		}
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range strings.FieldsFunc(string(calls), func(r rune) bool { return r == '\n' }) {
		if _, command, _ := splitBazelCall(call); command == "cquery" || strings.Contains(call, "linux_x86_64") {
			t.Errorf("the Arm part runs bazel %s; it selects no targets again", call)
		}
	}
}

// planningCommandCalls runs the plan and inventory commands of the arm fixture with fakeBazel and
// gives each role's Bazel calls.
func planningCommandCalls(t *testing.T) map[string][]string {
	t.Helper()
	calls, _, _ := planningCommandRun(t, "arm")
	return calls
}

// planningCommandRun runs the plan and inventory commands of fixture with fakeBazel and gives each
// role's Bazel calls, the plan the plan Job stored and the inventory the inventory Job stored.
func planningCommandRun(t *testing.T, fixture string) (map[string][]string, buildPlan, []buildTarget) {
	t.Helper()
	return planningCommandRunWith(t, fixture, BuildSettings{Bucket: "bucket", Prefix: "out/legion/"}.WithDefaults())
}

// planningCommandRunWith is planningCommandRun with the commands that settings render.
func planningCommandRunWith(t *testing.T, fixture string, settings BuildSettings) (map[string][]string, buildPlan, []buildTarget) {
	t.Helper()
	bin, checkout, commit := fakeBazelCheckout(t)
	calls := map[string][]string{}
	var p buildPlan
	var inventory []buildTarget
	for _, role := range []string{BuildRolePlan, BuildRoleInventory} {
		runDir := t.TempDir()
		uploads, temp, log := filepath.Join(runDir, "uploads"), filepath.Join(runDir, "tmp"), filepath.Join(runDir, "bazel.log")
		for _, d := range []string{uploads, temp} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(buildJobRequest{
			Name: "mbb-1-" + role, Role: role, Arch: BuildArchNative, Parts: 2, Commit: commit, Base: strings.Repeat("b", 40),
			Platforms: settings.platforms(),
		}))
		cmd.Dir = checkout
		cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
			"FAKE_PLAN_CASE="+fixture, "FAKE_LOG="+log)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the %s command: %v\n%s", role, err, out)
		}
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		calls[role] = strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
		object, into := BuildPlanObject, any(&p)
		if role == BuildRoleInventory {
			object, into = BuildInventoryObject, any(&inventory)
		}
		if data, err = os.ReadFile(filepath.Join(uploads, object)); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatal(err)
		}
	}
	return calls, p, inventory
}

// fakeBazelCheckout gives a directory with fakeBazel as bazel on PATH, and a checkout with the base
// hook committed at commit. It skips the test where a tool the commands run is missing.
func fakeBazelCheckout(t *testing.T) (bin, checkout, commit string) {
	t.Helper()
	for _, tool := range []string{"bash", "git", "jq", "awk", "python3", "sha256sum", "stat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
	dir := t.TempDir()
	bin, checkout = filepath.Join(dir, "bin"), filepath.Join(dir, "src")
	for _, d := range []string{bin, checkout} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"bazel": fakeBazel, "curl": partcommandtest.Curl} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	partcommandtest.Write(t, checkout, "BUILD.bazel", "# root package\n")
	partcommandtest.Write(t, checkout, "bazel/stage-change-base.py", "import pathlib, sys\np = pathlib.Path(sys.argv[-1])\np.mkdir(parents=True)\n(p / 'go.mod').write_text('base\\n')\n")
	partcommandtest.Run(t, checkout, "git", "init", "-q")
	partcommandtest.Run(t, checkout, "git", "add", ".")
	partcommandtest.Run(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "original tree")
	return bin, checkout, partcommandtest.Run(t, checkout, "git", "rev-parse", "HEAD")
}

// splitBazelCall splits the arguments of one Bazel call into its startup options, its command and
// the command's arguments.
func splitBazelCall(call string) (startup []string, command string, args []string) {
	fields := strings.Fields(call)
	for len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
		startup, fields = append(startup, fields[0]), fields[1:]
	}
	if len(fields) == 0 {
		return startup, "", nil
	}
	return startup, fields[0], fields[1:]
}

func planCommandOnCheckout(t *testing.T, tc planCommandCase) {
	t.Helper()
	for _, tool := range []string{"bash", "git", "jq", "awk", "python3", "sha256sum", "stat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
	dir := t.TempDir()
	bin, checkout := filepath.Join(dir, "bin"), filepath.Join(dir, "src")
	for _, d := range []string{bin, checkout} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	partcommandtest.Write(t, checkout, "BUILD.bazel", "# root package\n")
	partcommandtest.Write(t, checkout, "bazel/stage-change-base.py", "import pathlib, sys\np = pathlib.Path(sys.argv[-1])\np.mkdir(parents=True)\n(p / 'go.mod').write_text('base\\n')\n")
	partcommandtest.Run(t, checkout, "git", "init", "-q")
	partcommandtest.Run(t, checkout, "git", "add", ".")
	partcommandtest.Run(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "original tree")
	commit := partcommandtest.Run(t, checkout, "git", "rev-parse", "HEAD")
	if tc.dirty {
		partcommandtest.Write(t, checkout, "BUILD.bazel", "# different tree; HEAD did not move\n")
	}
	files := map[string]string{"bazel": fakeBazel, "curl": partcommandtest.Curl}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const nativeParts = 2
	base := strings.Repeat("b", 40)
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--config=fast"}}.WithDefaults()
	type commandRun struct {
		uploads, temp, log string
		output             []byte
		err                error
	}
	run := func(role string) commandRun {
		t.Helper()
		runDir := t.TempDir()
		r := commandRun{uploads: filepath.Join(runDir, "uploads"), temp: filepath.Join(runDir, "tmp"), log: filepath.Join(runDir, "bazel.log")}
		for _, d := range []string{r.uploads, r.temp} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(buildJobRequest{
			Name: "mbb-1-" + role, Role: role, Arch: "amd64", Parts: nativeParts, Commit: commit, Base: base, Platforms: settings.platforms(),
		}))
		cmd.Dir = checkout
		cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+r.temp, "FAKE_UPLOADS="+r.uploads,
			"FAKE_PLAN_CASE="+tc.fixture, "FAKE_LOG="+r.log)
		if tc.missingPodUID {
			cmd.Env = append(cmd.Env, "PROOF_POD_UID=")
		}
		r.output, r.err = cmd.CombinedOutput()
		return r
	}
	roles := []string{BuildRolePlan, BuildRoleInventory}
	if tc.dirty {
		for _, role := range roles {
			r := run(role)
			if r.err == nil || !strings.Contains(string(r.output), "the checkout does not match the tree of "+commit) {
				t.Fatalf("the %s Job accepted a different tree at %s: %v\n%s", role, commit, r.err, r.output)
			}
			if files, err := os.ReadDir(r.uploads); err != nil || len(files) != 0 {
				t.Fatalf("the %s Job published evidence from a dirty tree: %v, %v", role, files, err)
			}
		}
		return
	}
	if tc.missingPodUID {
		for _, role := range roles {
			r := run(role)
			exit, ok := r.err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 || !strings.Contains(string(r.output), "pod identity") {
				t.Fatalf("the %s command without a pod UID = %v\n%s; want exit 2", role, r.err, r.output)
			}
			for _, file := range []string{filepath.Join(r.uploads, BuildManifestObject), filepath.Join(r.temp, "legion-remote-test-manifest.sha256")} {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatalf("%s exists or could not be checked: %v", file, err)
				}
			}
		}
		return
	}
	readUpload := func(r commandRun, name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(r.uploads, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	planRun, inventoryRun := run(BuildRolePlan), run(BuildRoleInventory)
	for _, r := range []commandRun{planRun, inventoryRun} {
		if r.err != nil {
			t.Fatalf("the command: %v\n%s", r.err, r.output)
		}
	}
	data := readUpload(planRun, BuildPlanObject)
	var p buildPlan
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	objects := readUpload(inventoryRun, BuildInventoryObject)
	var inventory []buildTarget
	if err := json.Unmarshal(objects, &inventory); err != nil {
		t.Fatal(err)
	}
	inventoryLabels := make([]string, len(inventory))
	for i, target := range inventory {
		inventoryLabels[i] = target.Label
	}
	for _, c := range []struct {
		run     commandRun
		targets string
		objects []buildManifestObject
	}{
		{planRun, p.TargetsSHA256, []buildManifestObject{{Name: BuildPlanObject, Size: int64(len(data)), Generation: 7, SHA256: sha256Hex(data)}}},
		{inventoryRun, targetsSHA256(inventoryLabels), []buildManifestObject{{Name: BuildInventoryObject, Size: int64(len(objects)), Generation: 7, SHA256: sha256Hex(objects)}}},
	} {
		manifest := readUpload(c.run, BuildManifestObject)
		var m buildManifest
		if err := json.Unmarshal(manifest, &m); err != nil || m.Commit != commit ||
			m.TargetsSHA256 != c.targets || !slices.Equal(m.Objects, c.objects) ||
			m.Pod != "fixture-pod" || m.PodUID != "fixture-pod-uid" || m.JobUID != "fixture-job-uid" {
			t.Fatalf("manifest %s (%v), want objects %+v and list digest %s", manifest, err, c.objects, c.targets)
		}
		checkCommandManifest(t, c.run.temp, manifest)
	}
	planLog, err := os.ReadFile(planRun.log)
	if err != nil {
		t.Fatal(err)
	}
	inventoryLog, err := os.ReadFile(inventoryRun.log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(planLog), "selected.query") || strings.Contains(string(inventoryLog), "selected.query") {
		t.Fatalf("the plan's Bazel commands:\n%s\nthe inventory's:\n%s\nwant the plan's selection in the plan Job alone", planLog, inventoryLog)
	}

	wantTargets := []buildTarget{
		{Label: "//a:a_test", Test: true},
		{Label: "//a:lib"},
		{Label: "//d:tools_test", Test: true},
		{Label: "//s:db_test", Test: true},
	}
	wantParts := []buildPlanPart{
		{Part: 1, Arch: "amd64", Targets: []string{"//a:a_test", "//d:tools_test"}},
		{Part: 2, Arch: "amd64", Targets: []string{"//a:lib", "//s:db_test"}},
	}
	if tc.wantArmPart {
		wantTargets = slices.Insert(wantTargets, 3, buildTarget{Label: "//r:arm_only_test", Test: true})
		wantParts = append(wantParts, buildPlanPart{Part: 3, Arch: "arm64", Targets: []string{"//r:arm_only_test"}})
	}
	if tc.fixture == "suite" {
		wantTargets = slices.Insert(wantTargets, 2, buildTarget{Label: "//a:manual_like_test", Test: true})
		wantTargets = append(wantTargets, buildTarget{Label: "//s:suite_member", Test: true})
		wantParts = []buildPlanPart{
			{Part: 1, Arch: "amd64", Targets: []string{"//a:a_test", "//a:manual_like_test", "//s:db_test"}},
			{Part: 2, Arch: "amd64", Targets: []string{"//a:lib", "//d:tools_test", "//s:suite_member"}},
		}
	}
	var wantInventory []buildTarget
	for _, target := range wantTargets {
		target.Platform = "amd64"
		if target.Label == "//r:arm_only_test" {
			target.Platform = "arm64"
		}
		wantInventory = append(wantInventory, target)
	}
	wantInventory = append(wantInventory,
		buildTarget{Label: "//i:incompat_lib", Platform: "none"},
		buildTarget{Label: "//m:manual_library"},
		buildTarget{Label: "//m:inner_test", Test: true, Owners: []string{"//a:a_test"}},
		buildTarget{Label: "//m:tools_inner_test", Test: true, Owners: []string{"//d:tools_test"}},
		buildTarget{Label: "//m:db_inner_test", Test: true, Owners: []string{"//s:db_test"}},
	)
	wantDropped := map[string]string{
		"//i:incompat_lib": "incompatible", "//m:manual_library": "manual", "//m:inner_test": "manual",
		"//m:tools_inner_test": "manual", "//m:db_inner_test": "manual",
	}
	if tc.fixture == "suite" {
		wantInventory = append(wantInventory, buildTarget{Label: "//s:public"})
		wantDropped["//s:public"] = "test_suite"
	}
	if d := tc.wantDroppedTest; d.Label != "" {
		platform := "none"
		if d.Reason == droppedManual {
			platform = ""
		}
		wantInventory = append(wantInventory, buildTarget{Label: d.Label, Test: true, Platform: platform})
		wantDropped[d.Label] = d.Reason
	}
	sameTarget := func(a, b buildTarget) bool {
		return a.Label == b.Label && a.Test == b.Test && slices.Equal(a.Owners, b.Owners) && a.Platform == b.Platform
	}
	byLabel := func(a, b buildTarget) int { return strings.Compare(a.Label, b.Label) }
	slices.SortFunc(wantInventory, byLabel)
	if got := slices.SortedFunc(slices.Values(inventory), byLabel); !slices.EqualFunc(got, wantInventory, sameTarget) {
		t.Fatalf("inventory = %+v, want %+v", got, wantInventory)
	}
	sameListed := func(a, b buildTarget) bool { return a.Label == b.Label && a.Test == b.Test }
	if !slices.EqualFunc(p.Targets, wantTargets, sameListed) {
		t.Fatalf("planned targets = %+v, want %+v", p.Targets, wantTargets)
	}
	dropped := make(map[string]string, len(p.Dropped))
	for _, d := range p.Dropped {
		dropped[d.Label] = d.Reason
	}
	if len(p.Dropped) != len(wantDropped) || !maps.Equal(dropped, wantDropped) {
		t.Fatalf("the plan drops %+v, want %v", p.Dropped, wantDropped)
	}
	if !slices.EqualFunc(p.Parts, wantParts, func(got, want buildPlanPart) bool {
		return got.Part == want.Part && got.Arch == want.Arch && slices.Equal(got.Targets, want.Targets)
	}) {
		t.Fatalf("planned parts = %+v, want %+v", p.Parts, wantParts)
	}
	var labels strings.Builder
	for _, target := range wantTargets {
		labels.WriteString(target.Label)
		labels.WriteByte('\n')
	}
	if p.TargetsSHA256 != sha256Hex([]byte(labels.String())) || !slices.Equal(p.BazelOptions, settings.BazelOptions) {
		t.Fatalf("plan %+v", p)
	}

	got := checkPlan(Staging{SHA: commit, BaseSHA: base}, settings, p, inventory, nativeParts, settings.platforms())
	if tc.wantDroppedTest.Reason == "manual" && got == "" {
		t.Fatalf("accepted coverage without the manual test: %q", got)
	}
	if got != tc.wantCoverageError {
		t.Fatalf("checkPlan() = %q, want %q", got, tc.wantCoverageError)
	}
}

func checkCommandManifest(t *testing.T, temp string, manifest []byte) {
	t.Helper()
	digest, err := os.ReadFile(filepath.Join(temp, "legion-remote-test-manifest.sha256"))
	if err != nil || string(digest) != sha256Hex(manifest)+"\n" {
		t.Fatalf("termination digest = %q (%v), want SHA-256 of the uploaded manifest and a newline", digest, err)
	}
}
