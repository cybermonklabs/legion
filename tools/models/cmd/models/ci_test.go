package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
)

const matrixLean = `{"id":"lean","kind":"lean","dir":"model","code":[],"owner":"DEMO-1","protocol":"A proof.",
 "lean":{"exe":"proof","proofs":"Proofs.lean","axioms_script":"model/lock.qnt","exe_env":"MODEL_EXE"},
 "properties":[{"name":"verified","kind":"hold","theorem":"Proofs.verified"},{"name":"agrees","kind":"hold","go_test":"compare"}],
 "go_tests":[{"name":"compare","module":"tools","package":".","run":"^TestCompare$","fuzz":"FuzzCompare","postgres":true}],
 "faults":[],"inputs":[],"depths":{"ci":{"limit":"1m","fuzz":"10s"},"deep":{"fuzz":"10s"}}}`

func ciCatalog() string {
	catalog := strings.Replace(lockCatalog, `"steps":1}},`, `"steps":1},"exhaustive":{"workers":1,"heap":"1G"}},`, 1)
	return strings.TrimSuffix(catalog, `]}`) + "," + matrixLean + `]}`
}

func ciRepo(t *testing.T, catalog string) string {
	t.Helper()
	root := runRepo(t, catalog)
	if err := os.WriteFile(filepath.Join(root, "model/Proofs.lean"), []byte("theorem verified : True := by trivial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSelectEmitsMatrixInManifestOrder(t *testing.T) {
	root := ciRepo(t, ciCatalog())
	for _, depth := range []string{"ci", "deep"} {
		quint := `{"id":"lock","model":"lock","leg":"","kind":"quint","java":false,"lean":false,"fuzz":false,"postgres":false,"bun":false}`
		if depth == "ci" {
			quint = strings.Replace(quint, `"java":false`, `"java":true`, 1)
		}
		const lean = `{"id":"lean","model":"lean","leg":"","kind":"lean","java":false,"lean":true,"fuzz":true,"postgres":true,"bun":false}`
		out := "[" + quint + "," + lean + "]\n"
		command(t, root, []string{"select", "--depth", depth, "--model", "lean", "--model", "lock"}, 0, out, "")
		command(t, root, []string{"select", "--depth", depth, "--all"}, 0, out, "")
	}
	command(t, root, []string{"select", "--depth", "ci", "--model", "nope"}, 2, "", "select: unknown model nope\n")
}

func TestSelectRequiresDepth(t *testing.T) {
	command(t, t.TempDir(), []string{"select"}, 2, "", "select: --depth must be ci or deep\n")
}

func TestSelectRefusesAllWithModelBeforeLoadingCatalog(t *testing.T) {
	args := []string{"select", "--depth", "ci", "--all", "--model", "lock"}
	command(t, t.TempDir(), args, 2, "", "select: use --all or --model, not both\n")
}

func stubGit(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSelectAppliesRunChangeFilter(t *testing.T) {
	root := ciRepo(t, strings.Replace(ciCatalog(), `"code":[]`, `"code":["lock.go"]`, 1))
	if err := os.WriteFile(filepath.Join(root, "lock.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stubGit(t, `case "$1" in
rev-parse) [ "$4" = 'base^{commit}' ] && printf 'hash\n';;
diff) [ "$*" = 'diff --name-only -z --no-renames hash HEAD --' ] || exit 2
      if [ "$MATCH" = yes ]; then printf 'lock.go\0'; fi;;
*) exit 3;;
esac
`)
	args := []string{"select", "--depth", "ci", "--changed-since", "base"}
	t.Setenv("MATCH", "yes")
	command(t, root, args, 0, "[{\"id\":\"lock\",\"model\":\"lock\",\"leg\":\"\",\"kind\":\"quint\",\"java\":true,\"lean\":false,\"fuzz\":false,\"postgres\":false,\"bun\":false}]\n", "")
	t.Setenv("MATCH", "no")
	command(t, root, args, 0, "[]\n", "")
}

func TestJobPrintsPackagesPlacementAndDeadline(t *testing.T) {
	// The deadline counts the entry's transpile and the fault tree's, 10s each, with the checks.
	catalog := strings.Replace(ciCatalog(), `"heap":"1G"`, `"heap":"1G","timeouts":{"hold":"2m","witness":"50s500ms","fault":"30s","transpile":"10s"}`, 1)
	catalog = strings.Replace(catalog, `{"name":"mutex","kind":"hold"}`, `{"name":"mutex","kind":"hold"},{"name":"reached","kind":"witness"}`, 1)
	catalog = strings.Replace(catalog, `"faults":[]`, `"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex"}]`, 1)
	root := ciRepo(t, catalog)
	const source = "module lock { invariant mutex = true; val reached = false }"
	for name, data := range map[string]string{
		"model/lock.qnt":    source + "\n",
		"model/fault.patch": "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -1 +1 @@\n-" + source + "\n+" + strings.Replace(source, "true", "false", 1) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	stubGit(t, "if [ \"$*\" = 'rev-parse HEAD' ]; then echo "+sha+"; else exec \""+git+"\" \"$@\"; fi\n")
	args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image}
	var stdout, stderr bytes.Buffer
	placement := []string{"--node-selector", "pool=first", "--node-selector", "pool=build", "--runtime-class", "gvisor", "--label", "purpose=verify"}
	if code := execute(root, append(slices.Clone(args), placement...), &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	type object = map[string]any
	var job object
	if err := json.Unmarshal(stdout.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	spec := job["spec"].(object)
	template := spec["template"].(object)
	pod := template["spec"].(object)
	container := pod["containers"].([]any)[0].(object)
	if job["apiVersion"] != "batch/v1" || job["kind"] != "Job" || job["metadata"].(object)["generateName"] != "model-lock-" ||
		spec["activeDeadlineSeconds"] != 2021.0 || pod["activeDeadlineSeconds"] != 2021.0 || pod["automountServiceAccountToken"] != false ||
		pod["serviceAccountName"] != nil || pod["nodeSelector"].(object)["pool"] != "build" || pod["runtimeClassName"] != "gvisor" ||
		template["metadata"].(object)["labels"].(object)["purpose"] != "verify" || container["image"] != buildjob.Image ||
		!slices.Equal(container["args"].([]any), []any{sha, "lock", "ci"}) || container["env"].([]any)[0].(object)["value"] != "1" {
		t.Fatal(stdout.String())
	}
	script := container["command"].([]any)[2].(string)
	if strings.Contains(script, "--enforce-limit") {
		t.Fatalf("Job must not enforce the model limit: %s", script)
	}
	for _, want := range []string{
		"apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq\n",
		".github/scripts/go-install-archive.sh tools/go.mod",
		"set -a; . /scratch/go.env; set +a\n",
		`export PATH="$(cat /scratch/go.path):$PATH" GOWORK=off`,
		"go -C tools build -o /scratch/models ./models/cmd/models",
		`exec /scratch/models run "$2" --depth "$3" --stage exhaustive --jobs 1`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script lacks %q: %s", want, script)
		}
	}
	for _, commit := range []string{"abc", ""} {
		command(t, t.TempDir(), append(slices.Clone(args), "--commit", commit), 2, "", "job: --commit must be a full commit SHA\n")
	}
	command(t, root, append(slices.Clone(args), "--label", "=wrong"), 2, "", "job: --label: expected KEY=VALUE, got \"=wrong\"\n")
	for _, commit := range []string{strings.Repeat("b", 40), strings.Repeat("A", 64)} {
		stdout.Reset()
		if code := execute(root, append(slices.Clone(args), "--commit", commit), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), commit) {
			t.Fatalf("exit %d: %s", code, &stderr)
		}
	}
}

func TestJobRefusesDeepFamiliesWithOrWithoutAnExhaustiveProfile(t *testing.T) {
	catalog := strings.Replace(ciCatalog(), `"inputs":[]`, `"inputs":[{"family":"approved","path":"shards/approved_{shard}.qnt","shards":16,"depth":"deep","use":"tlc-main","timeout":"75m"}]`, 1)
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, catalog string
	}{
		{"without exhaustive profile", catalog},
		{"with exhaustive profile", strings.Replace(catalog, `"deep":{"simulate":{"samples":1,"steps":1}}`, `"deep":{"exhaustive":{"workers":1,"heap":"1G"}}`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciRepo(t, tc.catalog)
			args := []string{"job", "lock", "--stage", "exhaustive", "--image", buildjob.Image, "--commit", sha, "--depth"}
			command(t, root, append(slices.Clone(args), "deep"), 2, "", "job: families run in ci-results.yaml's formal-models job at the depth deep (its daily schedule on main, for each model a check of .dispatch/spec names)\n")
			var stdout, stderr bytes.Buffer
			if code := execute(root, append(args, "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
				t.Fatalf("ci = (%d, %q, %q)", code, &stdout, &stderr)
			}
		})
	}
}

// A Job may run the inductive stage, which needs inductive bounds at the depth: it runs that stage
// with one CPU and memory for the inductive heap.
func TestJobRunsTheInductiveStage(t *testing.T) {
	catalog := strings.Replace(ciCatalog(), `{"name":"mutex","kind":"hold"}`, `{"name":"mutex","kind":"hold"},{"name":"proved","kind":"hold","stage":"inductive","depths":["ci"]}`, 1)
	catalog = strings.Replace(catalog, `"ci":{"limit":"1m",`, `"ci":{"limit":"1m","inductive":{"invariant":"strong"},`, 1)
	root := ciRepo(t, catalog)
	if err := os.WriteFile(filepath.Join(root, "model/lock.qnt"), []byte("module lock { invariant mutex = true val proved = true val strong = true }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"job", "lock", "--image", buildjob.Image, "--commit", strings.Repeat("a", 40), "--stage"}
	var stdout, stderr bytes.Buffer
	if code := execute(root, append(slices.Clone(args), "inductive", "--depth", "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	var job map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	container := job["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	script := container["command"].([]any)[2].(string)
	resources := container["resources"].(map[string]any)["limits"].(map[string]any)
	if !strings.Contains(script, `exec /scratch/models run "$2" --depth "$3" --stage inductive --jobs 1`) || resources["cpu"] != "1" || resources["memory"] != "5121Mi" {
		t.Fatalf("script %q, resources %v", script, resources)
	}
	command(t, root, append(slices.Clone(args), "inductive", "--depth", "deep"), 2, "", "job: select a Quint model with an inductive check at this depth\n")
	command(t, root, append(slices.Clone(args), "simulate", "--depth", "ci"), 2, "", "job: --stage must be exhaustive or inductive\n")
}
