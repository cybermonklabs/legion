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
	printf '%s\n' 'sh_test rule //a:a_test' 'go_library rule //a:lib' 'sh_test rule //d:tools_test' 'go_test rule //i:incompat_test' 'go_test rule //r:arm_only_test' 'timed_service_test rule //s:db_test'
	if [[ $expr != *'except attr(tags, "\bmanual\b"'* ]]; then
		printf '%s\n' 'go_library rule //m:manual_library' 'go_test rule //m:inner_test' 'go_test rule //m:tools_inner_test' 'go_test rule //m:db_inner_test'
		[[ -z ${FAKE_MANUAL_TEST:-} ]] || printf '%s\n' 'go_test rule //m:manual_test'
	fi
	;;
cquery)
	file="" expr="" platform=""
	for arg; do
		case $arg in --query_file=*) file=${arg#*=} ;; --starlark:expr=*) expr=${arg#*=} ;; --platforms=*) platform=${arg#*=} ;; esac
	done
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		incompatible=0
		[[ $label == //i:incompat_test ]] && incompatible=1
	[[ $label == //r:arm_only_test && ($platform != *linux_arm64 || -n ${FAKE_NO_ARM:-}) ]] && incompatible=1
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

func TestBuildPlanSelectsTheTargetsFullSuiteRuns(t *testing.T) {
	t.Parallel()
	t.Run("an Arm part", func(t *testing.T) { t.Parallel(); planCommandRun(t, false) })
	t.Run("no Arm part", func(t *testing.T) { t.Parallel(); planCommandRun(t, true) })
	t.Run("dirty checkout", func(t *testing.T) { t.Parallel(); planCommandOnCheckout(t, false, true, false) })
	t.Run("manual test makes coverage incomplete", func(t *testing.T) {
		t.Parallel()
		planCommandOnCheckout(t, false, false, true)
	})
}

func planCommandRun(t *testing.T, noArm bool) {
	planCommandOnCheckout(t, noArm, false, false)
}

func planCommandOnCheckout(t *testing.T, noArm, dirty, manualTest bool) {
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
	if dirty {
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
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--config=fast"}}.WithDefaults()
	cmd := exec.Command("bash", "-c", settings.command(buildJobRequest{Name: "mbb-1-plan", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)}))
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
		"PROOF_POD_NAME=pod", "PROOF_POD_UID=uid-pod", "PROOF_JOB_UID=uid-job")
	if noArm {
		cmd.Env = append(cmd.Env, "FAKE_NO_ARM=1")
	}
	if manualTest {
		cmd.Env = append(cmd.Env, "FAKE_MANUAL_TEST=1")
	}
	output, err := cmd.CombinedOutput()
	if dirty {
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
	if manualTest {
		if got := checkPlan(Staging{SHA: commit, BaseSHA: strings.Repeat("b", 40)}, settings, p, inventory, 2); !strings.Contains(got, "//m:manual_test") {
			t.Fatalf("accepted coverage without the manual test: %q", got)
		}
		return
	}
	if got := checkPlan(Staging{SHA: commit, BaseSHA: strings.Repeat("b", 40)}, settings, p, inventory, 2); got != "" {
		t.Fatalf("the plan and its unfiltered checkout inventory do not reconcile: %s", got)
	}
	var labels []string
	for _, target := range p.Targets {
		labels = append(labels, target.Label)
	}
	want := []string{"//a:a_test", "//a:lib", "//d:tools_test", "//r:arm_only_test", "//s:db_test"}
	parts := 3
	if noArm {
		want, parts = []string{"//a:a_test", "//a:lib", "//d:tools_test", "//s:db_test"}, 2
	}
	if !slices.Equal(labels, want) {
		t.Fatalf("the plan lists %v, want %v: no manual target and no target that no platform can run", labels, want)
	}
	if targetsSHA256(labels) != p.TargetsSHA256 || len(p.Parts) != parts || !slices.Equal(p.BazelOptions, settings.BazelOptions) {
		t.Fatalf("plan %+v", p)
	}
	dropped := map[string]string{}
	for _, d := range p.Dropped {
		dropped[d.Label] = d.Reason
	}
	wantDropped := map[string]string{"//m:manual_library": "manual", "//m:inner_test": "manual", "//m:tools_inner_test": "manual",
		"//m:db_inner_test": "manual", "//i:incompat_test": "incompatible"}
	if noArm {
		wantDropped["//r:arm_only_test"] = "incompatible"
	}
	if !maps.Equal(dropped, wantDropped) {
		t.Fatalf("the plan drops %v, want %v", dropped, wantDropped)
	}
	if !noArm {
		if arm := p.Parts[2]; arm.Arch != "arm64" || !slices.Equal(arm.Targets, []string{"//r:arm_only_test"}) {
			t.Fatalf("the plan's third part is %+v, want the arm64 part of the test that only arm64 runs", arm)
		}
	}
	for _, part := range p.Parts[:2] {
		if part.Arch != "amd64" || slices.Contains(part.Targets, "//r:arm_only_test") {
			t.Fatalf("native part %+v", part)
		}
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
	if err := json.Unmarshal(manifest, &m); err != nil || m.Pod != "pod" || m.JobUID != "uid-job" || !slices.Equal(m.Objects, expected) {
		t.Fatalf("manifest %s (%v)", manifest, err)
	}
	digest, err := os.ReadFile(filepath.Join(temp, "legion-remote-test-manifest.sha256"))
	if err != nil || strings.TrimSpace(string(digest)) != sha256Hex(manifest) {
		t.Fatalf("the digest left for finish is %q (%v), want the manifest's", digest, err)
	}
}
