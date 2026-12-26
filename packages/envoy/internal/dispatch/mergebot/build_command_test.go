package mergebot

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fakeBazel = `#!/usr/bin/env bash
case $1 in
query)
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
	expr=${*: -1}
	printf '%s\n' 'sh_test rule //a:a_test' 'go_library rule //a:lib' 'sh_test rule //d:tools_test' 'go_library rule //i:incompat_lib' 'timed_service_test rule //s:db_test'
	case $FAKE_PLAN_CASE in
	arm|arm_unavailable|incompatible_test|manual_test) printf '%s\n' 'go_test rule //r:arm_only_test' ;;
	esac
	[[ $FAKE_PLAN_CASE != incompatible_test ]] || printf '%s\n' 'go_test rule //i:incompat_test'
	if [[ $expr != *'except attr(tags, "\bmanual\b"'* ]]; then
		printf '%s\n' 'go_library rule //m:manual_library' 'go_test rule //m:inner_test' 'go_test rule //m:tools_inner_test' 'go_test rule //m:db_inner_test'
		[[ $FAKE_PLAN_CASE != manual_test ]] || printf '%s\n' 'go_test rule //m:manual_test'
	fi
	;;
cquery)
	file="" expr="" platform=""
	for arg; do
		case $arg in --query_file=*) file=${arg#*=} ;; --starlark:expr=*) expr=${arg#*=} ;; --platforms=*) platform=${arg#*=} ;; esac
	done
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		incompatible=0
		[[ $label == //i:incompat_lib || $label == //i:incompat_test ]] && incompatible=1
		[[ $label == //r:arm_only_test && ($platform != *linux_arm64 || $FAKE_PLAN_CASE == arm_unavailable) ]] && incompatible=1
		if ((incompatible)) && [[ $expr == *IncompatiblePlatformProvider* ]]; then echo; else echo "@@$label"; fi
	done
	;;
*) echo "fake bazel: $*" >&2; exit 2 ;;
esac
`

const fakeCurl = `#!/usr/bin/env bash
url=${*: -1} body=""
for ((i = 1; i <= $#; i++)); do [[ ${!i} == --data-binary ]] && { j=$((i + 1)); body=${!j#@}; }; done
case $url in
*metadata*) echo '{"access_token":"t"}' ;;
*upload*)
	name=$(printf '%s' "${url##*name=}" | sed 's/%2F/\//g')
	cp "$body" "$FAKE_UPLOADS/$(basename "$name")"
	printf '{"name":"%s","generation":"7"}\n' "$name"
	;;
esac
`

type planCommandCase struct {
	name              string
	fixture           string
	dirty             bool
	wantArmPart       bool
	wantDroppedTest   buildDropped
	wantCoverageError string
}

func TestBuildPlanSelectsTheTargetsFullSuiteRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []planCommandCase{
		{name: "an Arm part", fixture: "arm", wantArmPart: true},
		{name: "no Arm part", fixture: "native"},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planCommandOnCheckout(t, tc)
		})
	}
}

func planCommandOnCheckout(t *testing.T, tc planCommandCase) {
	t.Helper()
	for _, tool := range []string{"bash", "git", "jq", "awk", "sha256sum", "stat"} {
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
	writePartFixture(t, checkout, "BUILD.bazel", "# root package\n")
	runPartFixture(t, checkout, "git", "init", "-q")
	runPartFixture(t, checkout, "git", "add", ".")
	runPartFixture(t, checkout, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "original tree")
	commit := runPartFixture(t, checkout, "git", "rev-parse", "HEAD")
	if tc.dirty {
		writePartFixture(t, checkout, "BUILD.bazel", "# different tree; HEAD did not move\n")
	}
	files := map[string]string{
		"bazel":   fakeBazel,
		"curl":    fakeCurl,
		"python3": "#!/bin/sh\nmkdir -p \"$4\" && echo base > \"$4/go.mod\"\n",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const nativeParts = 2
	base := strings.Repeat("b", 40)
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--config=fast"}}.WithDefaults()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", settings.command(buildJobRequest{
		Name: "mbb-1-plan", Role: BuildRolePlan, Arch: "amd64", Parts: nativeParts, Commit: commit, Base: base,
	}))
	cmd.Dir = checkout
	cmd.Env = append(partFixtureGitEnv(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
		"FAKE_PLAN_CASE="+tc.fixture, "PROOF_POD_NAME=pod", "PROOF_POD_UID=uid-pod", "PROOF_JOB_UID=uid-job")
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
	if err := json.Unmarshal(manifest, &m); err != nil || m.Pod != "pod" || m.PodUID != "uid-pod" || m.JobUID != "uid-job" ||
		m.Commit != commit || m.TargetsSHA256 != p.TargetsSHA256 || !slices.Equal(m.Objects, expected) {
		t.Fatalf("manifest %s (%v)", manifest, err)
	}
	digest, err := os.ReadFile(filepath.Join(temp, "legion-remote-test-manifest.sha256"))
	if err != nil || strings.TrimSpace(string(digest)) != sha256Hex(manifest) {
		t.Fatalf("the digest left for finish is %q (%v), want the manifest's", digest, err)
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
	wantInventory := append([]buildTarget{
		{Label: "//i:incompat_lib"},
		{Label: "//m:manual_library"},
		{Label: "//m:inner_test", Test: true, Owners: []string{"//a:a_test"}},
		{Label: "//m:tools_inner_test", Test: true, Owners: []string{"//d:tools_test"}},
		{Label: "//m:db_inner_test", Test: true, Owners: []string{"//s:db_test"}},
	}, wantTargets...)
	wantDropped := map[string]string{
		"//i:incompat_lib": "incompatible", "//m:manual_library": "manual", "//m:inner_test": "manual",
		"//m:tools_inner_test": "manual", "//m:db_inner_test": "manual",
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

	got := checkPlan(Staging{SHA: commit, BaseSHA: base}, settings, p, inventory, nativeParts)
	if tc.wantDroppedTest.Reason == "manual" && got == "" {
		t.Fatalf("accepted coverage without the manual test: %q", got)
	}
	if got != tc.wantCoverageError {
		t.Fatalf("checkPlan() = %q, want %q", got, tc.wantCoverageError)
	}
}
