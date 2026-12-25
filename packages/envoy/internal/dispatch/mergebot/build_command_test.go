package mergebot

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The stand-ins answer as Bazel would at a commit with four targets: a test, a library, a test
// tagged manual and a test that the target platform cannot run. Its query leaves out the manual
// test only for an expression that excludes the tag, and its cquery names the incompatible test
// only where the expression asks for IncompatiblePlatformProvider.
const fakeBazel = `#!/usr/bin/env bash
case $1 in
query)
	expr=${*: -1}
	printf '%s\n' 'go_test rule //a:a_test' 'go_library rule //a:lib' 'go_test rule //i:incompat_test'
	[[ $expr == *'except attr(tags, "\bmanual\b"'* ]] || printf '%s\n' 'go_test rule //m:manual_test'
	;;
cquery)
	file="" expr=""
	for arg; do
		case $arg in --query_file=*) file=${arg#*=} ;; --starlark:expr=*) expr=${arg#*=} ;; esac
	done
	grep -o '"//[^"]*"' "$file" | tr -d '"' | while read -r label; do
		if [[ $label == //i:incompat_test && $expr == *IncompatiblePlatformProvider* ]]; then echo; else echo "@@$label"; fi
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
	settings := BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--config=fast"}}
	cmd := exec.Command("bash", "-c", settings.command(buildJobRequest{Name: "mbb-1-plan", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)}))
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+temp, "FAKE_UPLOADS="+uploads,
		"PROOF_POD_NAME=pod", "PROOF_POD_UID=uid-pod", "PROOF_JOB_UID=uid-job")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the plan command: %v\n%s", err, out)
	}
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
	if want := []string{"//a:a_test", "//a:lib"}; !slices.Equal(labels, want) {
		t.Fatalf("the plan lists %v, want %v: no manual target and no target the platform cannot run", labels, want)
	}
	if targetsSHA256(labels) != p.TargetsSHA256 || len(p.Parts) != 2 || !slices.Equal(p.BazelOptions, settings.BazelOptions) {
		t.Fatalf("plan %+v", p)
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
}
