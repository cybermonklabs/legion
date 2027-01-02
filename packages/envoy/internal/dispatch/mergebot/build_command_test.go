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
// set, and like Bazel it refuses a --platforms label that provides no PlatformInfo, such as one of
// rules_go's go/platform config settings. Like Bazel on the repository, its cquery runs out of
// memory (exit 33) unless a startup option gives the server a heap of 4 GiB or more: the
// workspace's .bazelrc gives 1 GiB. In the alias fixture, like Bazel on the repository, its
// cquery gives an alias's target.label as the label of the target the alias names, here in an
// external repository, and prints a file label beside a go_control_run_test target; str(target)
// names the alias itself ("<alias target //t:tool of ...>").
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
	case $expr in
	'"" if "IncompatiblePlatformProvider" in providers(target) else str(target.label)') form=label ;;
	'("incompatible" if "IncompatiblePlatformProvider" in providers(target) else "compatible") + " " + str(target)') form=verdict ;;
	*) echo "fake bazel: no answer for --starlark:expr=$expr" >&2; exit 2 ;;
	esac
	arch=amd64
	[[ $platform != *linux_arm64 ]] || arch=arm64
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		incompatible=0
		[[ $label == //i:incompat_lib || $label == //i:incompat_test ]] && incompatible=1
		[[ $label == //r:arm_only_test && ($platform != *linux_arm64 || $FAKE_PLAN_CASE == arm_unavailable) ]] && incompatible=1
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
	bep='' commit='' base='' nocache=0
	for arg; do
		case $arg in
			--nocache_test_results) nocache=1 ;;
			--build_event_json_file=*) bep=${arg#*=} ;;
			--build_metadata=COMMIT_SHA=*) commit=${arg#--build_metadata=COMMIT_SHA=} ;;
			--build_metadata=BASE_SHA=*) base=${arg#--build_metadata=BASE_SHA=} ;;
		esac
	done
	printf '%s\n' "$nocache" >>"$FAKE_NOCACHE_LOG"
	[[ ${*: -1} == //:sample_test ]]
	jq -cn --arg commit "$commit" --arg base "$base" '
		{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":$commit,"BASE_SHA":$base}}},
		{"id":{"targetCompleted":{"label":"//:sample_test","configuration":{"id":"cfg"}}},"completed":{"success":true}},
		{"id":{"testSummary":{"label":"//:sample_test","configuration":{"id":"cfg"}}},"testSummary":{"overallStatus":"PASSED"}},
		{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":0}},"lastMessage":true}
	' >"$bep"
	;;
*) echo "unexpected Bazel command: $*" >&2; exit 2 ;;
esac
`

// A build-service run gives a verdict in a repository without the base hook. A part Job of a
// second run, named or full, tests its targets with --nocache_test_results, so that a cached pass
// of the first run cannot stand for the second run; a first run keeps the cached test results.
func TestBuildServiceGivesVerdictWithoutBaseHook(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"bash", "git", "jq", "python3", "sha256sum", "stat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
	for _, row := range []struct {
		name    string
		push    StagingPush
		nocache string
	}{
		{name: "first_run", nocache: "0"},
		{name: "named_second_run", push: namedSecondRun("//:sample_test"), nocache: "1"},
		{name: "full_second_run", push: StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, NamedOf: 1}, nocache: "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkout, bin, nocacheLog := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "nocache")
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
			if row.push.N != 0 {
				r.push = row.push
			}
			run := func(job string) jobRun {
				return jobRun{upload: func() []byte {
					ref, script := BuildPlanCheckoutForTest(t, r.tester, r.jobName(job))
					if ref != r.s.SHA || script == "" {
						t.Fatalf("submitted Job %s has ref %q and a command present %t", job, ref, script != "")
					}
					uploads := t.TempDir()
					temp := t.TempDir()
					cmd := exec.CommandContext(t.Context(), "bash", "-c", strings.ReplaceAll(script, "$$", "$"))
					cmd.Dir = checkout
					cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
						"FAKE_NOCACHE_LOG="+nocacheLog)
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
			read := r.read()
			parts := r.jobsOf(BuildRolePart)
			if read.State != BuildPending || len(parts) != 1 {
				t.Fatalf("completed plan: state %v (%s) and %d part Jobs, want pending with one part", read.State, read.Reason, len(parts))
			}
			r.run(parts[0], run(parts[0]))
			if given, err := os.ReadFile(nocacheLog); err != nil || strings.TrimSpace(string(given)) != row.nocache {
				t.Fatalf("--nocache_test_results given: %q (%v), want %s", given, err, row.nocache)
			}
			if read := r.read(); read.State != BuildPassed {
				t.Fatalf("completed part: state %v (%s), want passed", read.State, read.Reason)
			}
		})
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
	named             []string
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
		{
			name:              "manual test makes coverage incomplete",
			fixture:           "manual_test",
			wantArmPart:       true,
			wantDroppedTest:   buildDropped{Label: "//m:manual_test", Reason: "manual"},
			wantCoverageError: "test //m:manual_test is tagged manual; the full run would omit it",
		},
		{name: "named tests", fixture: "arm", wantArmPart: true, named: []string{"//r:arm_only_test", "//a:a_test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planCommandOnCheckout(t, tc)
		})
	}
}

// The plan Job asks Bazel which targets a native part runs on Bazel's default platform, the one
// main's full suite tests on, and which of the rest run on DefaultBuildArmPlatform. Like Bazel,
// the fake refuses a --platforms label that provides no PlatformInfo: Bazel refused rules_go's
// go/platform config settings, the old defaults, on the repository.
func TestBuildPlanQueriesPlatformsThatBazelAccepts(t *testing.T) {
	t.Parallel()
	var platforms []string
	for _, call := range planCommandCalls(t) {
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
		t.Fatalf("the plan's cquery platforms = %q, want Bazel's default and then %q", platforms, DefaultBuildArmPlatform)
	}
}

// Each Bazel command of the plan Job starts Bazel's server with the heap that main's CI gives the
// full CI graph. On the repository, the plan's cquery ran out of memory (exit 33) with the 1 GiB
// heap of the workspace's .bazelrc, and the fake's cquery does the same.
func TestBuildPlanGivesBazelTheHeapOfMainsCI(t *testing.T) {
	t.Parallel()
	calls := planCommandCalls(t)
	if len(calls) == 0 {
		t.Fatal("control: the plan command ran no Bazel command")
	}
	for _, call := range calls {
		if startup, command, _ := splitBazelCall(call); !slices.Equal(startup, []string{"--host_jvm_args=-Xmx4g"}) {
			t.Errorf("the plan's bazel %s has the startup options %q, want only --host_jvm_args=-Xmx4g", command, startup)
		}
	}
}

// An alias runs on a part by its own label, and a part runs only targets that the plan's queries
// gave. On the repository, Bazel's cquery gave each alias's target.label as the label of the
// target it names, such as +_repo_rules+docker_compose_2_40_3_linux_amd64//file:file, which a
// part's target pattern cannot name, so the part's bazel test failed in analysis. It also printed
// the patch file labels of go_control_run_test targets beside them. The plan dropped the 110
// aliases as incompatible and gave their external labels and the patch files to the parts
// (run 20270101T014052Z-91da83b52291-8659). The fake's alias fixture does the same.
func TestBuildPlanRunsEachTargetByTheLabelItsQueryGave(t *testing.T) {
	t.Parallel()
	_, p := planCommandRun(t, "alias")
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
	for _, label := range []string{"//t:tool", "//c:control_test", "//a:a_test"} {
		if placed[label] != BuildArchNative {
			t.Errorf("%s is on a part of arch %q, want a native part", label, placed[label])
		}
	}
	for _, dropped := range p.Dropped {
		if dropped.Label == "//t:tool" {
			t.Errorf("the plan drops the alias: %+v", dropped)
		}
	}
}

// planCommandCalls runs the plan command of the arm fixture with fakeBazel and gives each Bazel
// call it logged.
func planCommandCalls(t *testing.T) []string {
	t.Helper()
	calls, _ := planCommandRun(t, "arm")
	return calls
}

// planCommandRun runs the plan command of fixture with fakeBazel and gives each Bazel call it
// logged and the plan it stored.
func planCommandRun(t *testing.T, fixture string) ([]string, buildPlan) {
	t.Helper()
	for _, tool := range []string{"bash", "git", "jq", "awk", "python3", "sha256sum", "stat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
	dir := t.TempDir()
	bin, checkout, uploads, temp := filepath.Join(dir, "bin"), filepath.Join(dir, "src"), filepath.Join(dir, "uploads"), filepath.Join(dir, "tmp")
	for _, d := range []string{bin, checkout, uploads, temp} {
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
	commit := partcommandtest.Run(t, checkout, "git", "rev-parse", "HEAD")
	log := filepath.Join(dir, "bazel.log")
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/"}.WithDefaults()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(buildJobRequest{
		Name: "mbb-1-plan", Role: BuildRolePlan, Arch: BuildArchNative, Parts: 2, Commit: commit, Base: strings.Repeat("b", 40),
	}))
	cmd.Dir = checkout
	cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
		"FAKE_PLAN_CASE="+fixture, "FAKE_LOG="+log)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the plan command: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(uploads, BuildPlanObject))
	if err != nil {
		t.Fatal(err)
	}
	var p buildPlan
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(calls), func(r rune) bool { return r == '\n' }), p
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
	bin, checkout, uploads, temp := filepath.Join(dir, "bin"), filepath.Join(dir, "src"), filepath.Join(dir, "uploads"), filepath.Join(dir, "tmp")
	for _, d := range []string{bin, checkout, uploads, temp} {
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
	cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(buildJobRequest{
		Name: "mbb-1-plan", Role: BuildRolePlan, Arch: "amd64", Parts: nativeParts, Commit: commit, Base: base, Named: tc.named,
	}))
	cmd.Dir = checkout
	cmd.Env = append(partcommandtest.GitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
		"FAKE_PLAN_CASE="+tc.fixture)
	output, err := cmd.CombinedOutput()
	if tc.dirty {
		if err == nil || !strings.Contains(string(output), "the checkout does not match the tree of "+commit) {
			t.Fatalf("plan accepted a different tree at %s: %v\n%s", commit, err, output)
		}
		if files, err := os.ReadDir(uploads); err != nil || len(files) != 0 {
			t.Fatalf("published evidence from a dirty tree: %v, %v", files, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("the plan command: %v\n%s", err, output)
	}
	data, err := os.ReadFile(filepath.Join(uploads, BuildPlanObject))
	if err != nil {
		t.Fatal(err)
	}
	var p buildPlan
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	var inventory []buildTarget
	objects, err := os.ReadFile(filepath.Join(uploads, BuildInventoryObject))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(objects, &inventory); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(uploads, BuildManifestObject))
	if err != nil {
		t.Fatal(err)
	}
	var m buildManifest
	expected := []buildManifestObject{
		{Name: "all-targets.json", Size: int64(len(objects)), Generation: 7, SHA256: sha256Hex(objects)},
		{Name: "plan.json", Size: int64(len(data)), Generation: 7, SHA256: sha256Hex(data)},
	}
	if err := json.Unmarshal(manifest, &m); err != nil || m.Commit != commit ||
		m.TargetsSHA256 != p.TargetsSHA256 || !slices.Equal(m.Objects, expected) {
		t.Fatalf("manifest %s (%v)", manifest, err)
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
	allTargets := wantTargets
	if tc.named != nil {
		wantTargets = []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//r:arm_only_test", Test: true}}
		wantParts = []buildPlanPart{
			{Part: 1, Arch: "amd64", Targets: []string{"//a:a_test"}},
			{Part: 2, Arch: "amd64", Targets: []string{}},
			{Part: 3, Arch: "arm64", Targets: []string{"//r:arm_only_test"}},
		}
	}
	wantInventory := append([]buildTarget{
		{Label: "//i:incompat_lib"},
		{Label: "//m:manual_library"},
		{Label: "//m:inner_test", Test: true, Owners: []string{"//a:a_test"}},
		{Label: "//m:tools_inner_test", Test: true, Owners: []string{"//d:tools_test"}},
		{Label: "//m:db_inner_test", Test: true, Owners: []string{"//s:db_test"}},
	}, allTargets...)
	wantDropped := map[string]string{
		"//i:incompat_lib": "incompatible", "//m:manual_library": "manual", "//m:inner_test": "manual",
		"//m:tools_inner_test": "manual", "//m:db_inner_test": "manual",
	}
	if tc.fixture == "suite" {
		wantInventory = append(wantInventory, buildTarget{Label: "//s:public"})
		wantDropped["//s:public"] = "test_suite"
	}
	if d := tc.wantDroppedTest; d.Label != "" {
		wantInventory = append(wantInventory, buildTarget{Label: d.Label, Test: true})
		wantDropped[d.Label] = d.Reason
	}
	sameTarget := func(a, b buildTarget) bool {
		return a.Label == b.Label && a.Test == b.Test && slices.Equal(a.Owners, b.Owners)
	}
	byLabel := func(a, b buildTarget) int { return strings.Compare(a.Label, b.Label) }
	slices.SortFunc(wantInventory, byLabel)
	if got := slices.SortedFunc(slices.Values(inventory), byLabel); !slices.EqualFunc(got, wantInventory, sameTarget) {
		t.Fatalf("inventory = %+v, want %+v", got, wantInventory)
	}
	if !slices.EqualFunc(p.Targets, wantTargets, sameTarget) {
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

	got := checkPlan(Staging{SHA: commit, BaseSHA: base}, settings, p, inventory, nativeParts, tc.named)
	if tc.wantDroppedTest.Reason == "manual" && got == "" {
		t.Fatalf("accepted coverage without the manual test: %q", got)
	}
	if got != tc.wantCoverageError {
		t.Fatalf("checkPlan() = %q, want %q", got, tc.wantCoverageError)
	}
}

// checkPlan of a named-test run requires the plan to list exactly the named targets. The
// inventory's other targets are neither listed nor dropped, and the full run's coverage rules do
// not apply.
func TestBuildCheckPlanHoldsExactlyTheNamedTargets(t *testing.T) {
	t.Parallel()
	settings := BuildSettings{BazelOptions: []string{"--config=ci"}}.WithDefaults()
	s := Staging{SHA: strings.Repeat("c", 40), BaseSHA: strings.Repeat("b", 40)}
	inventory := []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}, {Label: "//c:lib"},
		{Label: "//m:manual_test", Test: true}}
	planOf := func(labels ...string) buildPlan {
		p := buildPlan{Commit: s.SHA, Base: s.BaseSHA, BazelOptions: settings.BazelOptions, TargetsSHA256: targetsSHA256(labels)}
		p.Dropped = []buildDropped{{Label: "//m:manual_test", Reason: droppedManual}}
		p.Parts = []buildPlanPart{{Part: 1, Arch: BuildArchNative, Targets: []string{}}, {Part: 2, Arch: BuildArchNative, Targets: []string{}}}
		for i, label := range labels {
			p.Targets = append(p.Targets, buildTarget{Label: label, Test: true})
			p.Parts[i%2].Targets = append(p.Parts[i%2].Targets, label)
		}
		return p
	}
	for _, tc := range []struct {
		name  string
		plan  buildPlan
		named []string
		want  string
	}{
		{"named_run", planOf("//a:a_test"), []string{"//a:a_test"}, ""},
		{"full_run_omits_targets", planOf("//a:a_test"), nil, `the plan omits targets in the inventory: ["//b:b_test" "//c:lib"]`},
		{"another_target", planOf("//a:a_test", "//b:b_test"), []string{"//a:a_test"}, "the plan lists //b:b_test, which is not a named target"},
		{"named_target_left_out", planOf("//a:a_test"), []string{"//a:a_test", "//b:b_test"}, "the plan leaves out the named target //b:b_test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := checkPlan(s, settings, tc.plan, inventory, 2, tc.named); got != tc.want {
				t.Fatalf("checkPlan() = %q, want %q", got, tc.want)
			}
		})
	}
}
