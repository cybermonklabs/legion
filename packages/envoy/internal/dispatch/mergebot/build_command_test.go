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
	expr=${*: -1}
	if [[ $2 == --output=streamed_jsonproto ]]; then
		printf '%s\n' \
			'{"rule":{"name":"//m:manual_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:manual_suite","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:manual_suite_member","attribute":[{"name":"tags","stringListValue":["manual"]}]}}' \
			'{"rule":{"name":"//m:manual_only_tag","attribute":[{"name":"tags","stringListValue":["manual-only"]}]}}' \
			'{"rule":{"name":"//m:manual_delimiter_tag","attribute":[{"name":"tags","stringListValue":["note, manual"]}]}}'
		exit 0
	fi
	if [[ $expr == --query_file=* ]]; then
		expr=$(cat "${expr#*=}")
	fi
	printf '%s\n' 'go_test rule //a:a_test' 'go_library rule //a:lib' 'go_test rule //i:incompat_test' \
		'go_test rule //r:arm_only_test' 'test_suite rule //m:suite'
	for kind in 'go_test rule //m:manual_test' 'test_suite rule //m:manual_suite' 'go_test rule //m:manual_only_tag' 'go_test rule //m:manual_delimiter_tag'; do
		label=${kind##* }
		if [[ $expr != *\""$label"\"* ]]; then
			printf '%s\n' "$kind"
		fi
	done
	if [[ $expr != *'"//m:manual_suite_member"'* || $expr == *'union tests('* ]]; then
		printf '%s\n' 'go_test rule //m:manual_suite_member'
	fi
	;;
cquery)
	file="" expr="" platform=""
	for arg; do
		case $arg in --query_file=*) file=${arg#*=} ;; --starlark:expr=*) expr=${arg#*=} ;; --platforms=*) platform=${arg#*=} ;; esac
	done
	if [[ -z $platform && ${FAKE_ARM_HOST:-} == 1 ]]; then
		platform=linux_arm64
	fi
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		incompatible=0
		[[ $label == //i:incompat_test ]] && incompatible=1
	[[ $label == //r:arm_only_test && ($platform != *linux_arm64 || -n ${FAKE_NO_ARM:-}) ]] && incompatible=1
		if ((incompatible)) && [[ $expr == *IncompatiblePlatformProvider* ]]; then echo; else echo "@@$label"; fi
	done
	;;
test)
	[[ " $* " == *' --platforms=@rules_go//go/platform:linux_arm64 '* && ${*: -1} == //r:arm_only_test ]]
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
}

func planCommandRun(t *testing.T, noArm bool) {
	for _, tool := range []string{"bash", "jq", "awk", "sha256sum", "stat"} {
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
	commit := strings.Repeat("c", 40)
	files := map[string]string{
		"bazel":   fakeBazel,
		"curl":    fakeCurl,
		"git":     "#!/bin/sh\necho " + commit + "\n",
		"python3": "#!/bin/sh\nmkdir -p \"$4\" && echo base > \"$4/go.mod\"\n",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--config=fast"}}.WithDefaults()
	run := func(t *testing.T, command string, extra ...string) {
		t.Helper()
		cmd := exec.Command("bash", "-c", command)
		cmd.Dir = checkout
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
			"PROOF_POD_NAME=pod", "PROOF_POD_UID=uid-pod", "PROOF_JOB_UID=uid-job")
		cmd.Env = append(cmd.Env, extra...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the Job command: %v\n%s", err, out)
		}
	}
	var planEnv []string
	if noArm {
		planEnv = append(planEnv, "FAKE_NO_ARM=1")
	}
	run(t, settings.command(buildJobRequest{Name: "mbb-1-plan", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)}), planEnv...)
	data, err := os.ReadFile(filepath.Join(uploads, BuildPlanObject))
	if err != nil {
		t.Fatal(err)
	}
	var p buildPlan
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, target := range p.Targets {
		labels = append(labels, target.Label)
	}
	want := []string{"//a:a_test", "//a:lib", "//m:manual_delimiter_tag", "//m:manual_only_tag", "//m:manual_suite_member"}
	parts := 2
	if !noArm {
		want = append(want, "//r:arm_only_test")
		parts++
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
	wantDropped := map[string]string{"//m:manual_test": "manual", "//m:manual_suite": "manual", "//m:suite": "test_suite", "//i:incompat_test": "incompatible"}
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
	if err := json.Unmarshal(manifest, &m); err != nil || m.Pod != "pod" || m.JobUID != "uid-job" || len(m.Objects) != 1 || m.Objects[0].Size != int64(len(data)) || m.Objects[0].Generation != 7 {
		t.Fatalf("manifest %s (%v)", manifest, err)
	}
	digest, err := os.ReadFile(filepath.Join(temp, "legion-remote-test-manifest.sha256"))
	if err != nil || strings.TrimSpace(string(digest)) != sha256Hex(manifest) {
		t.Fatalf("the digest left for finish is %q (%v), want the manifest's", digest, err)
	}
	if noArm {
		return
	}
	r := newBuildRig(t)
	r.targets = p.Targets
	r.armTargets = []string{"//r:arm_only_test"}
	r.tester.Settings.BazelOptions = settings.BazelOptions
	runs := r.toParts(jobRun{objects: map[string][]byte{BuildPlanObject: data}})
	var job map[string]any
	r.mgr.edit(r.jobName(runs[2]), func(j *fakeBuildJob) {
		if err := json.Unmarshal(j.raw, &job); err != nil {
			t.Fatal(err)
		}
	})
	container, err := testContainer(job)
	if err != nil {
		t.Fatal(err)
	}
	var command string
	for _, entry := range container["env"].([]any) {
		e := entry.(map[string]any)
		if e["name"] == "RT_CMD" {
			command = strings.ReplaceAll(e["value"].(string), "$$", "$")
		}
	}
	if command == "" {
		t.Fatal("the launched Arm Job has no test command")
	}
	for _, host := range []string{"native", "Arm"} {
		t.Run("run the Arm Job on "+host, func(t *testing.T) {
			extra := []string{}
			if host == "Arm" {
				extra = append(extra, "FAKE_ARM_HOST=1")
			}
			run(t, command, extra...)
			data, err := os.ReadFile(filepath.Join(uploads, BuildPartObject))
			if err != nil {
				t.Fatal(err)
			}
			var receipt buildPart
			if err := json.Unmarshal(data, &receipt); err != nil {
				t.Fatal(err)
			}
			exit, err := os.ReadFile(filepath.Join(uploads, BuildExitObject))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(receipt.Share, []string{"//r:arm_only_test"}) || strings.TrimSpace(string(exit)) != "0" {
				t.Fatalf("the launched Arm Job tested %v and got exit %q, want the Arm-only target and exit 0", receipt.Share, exit)
			}
		})
	}
}
