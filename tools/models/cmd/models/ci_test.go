package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
	args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image, "--label", "owner=alice", "--label", "project=acme"}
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
		container["image"] != buildjob.Image ||
		!slices.Equal(container["args"].([]any), []any{sha, "lock", "ci"}) || container["env"].([]any)[0].(object)["value"] != "1" {
		t.Fatal(stdout.String())
	}
	wantLabels := object{"app.kubernetes.io/name": "formal-model", "owner": "alice", "project": "acme", "purpose": "verify"}
	for _, metadata := range []object{job["metadata"].(object), template["metadata"].(object)} {
		if !maps.Equal(metadata["labels"].(object), wantLabels) {
			t.Fatal(stdout.String())
		}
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

func TestJobRequiresOwnerAndProjectLabels(t *testing.T) {
	args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image}
	for _, tc := range []struct {
		name, projectEnv, input string
		labels                  []string
	}{
		{"missing owner", "acme", "--label owner", nil},
		{"empty owner", "acme", "--label owner", []string{"owner="}},
		{"missing project", "", "LEGION_PROJECT (or --label project)", []string{"owner=alice"}},
		{"empty explicit project", "acme", "--label project", []string{"owner=alice", "project="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LEGION_PROJECT", tc.projectEnv)
			flags := slices.Clone(args)
			for _, label := range tc.labels {
				flags = append(flags, "--label", label)
			}
			command(t, t.TempDir(), flags, 2, "", "job: "+tc.input+"=\"\" is required and must match ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$\n")
		})
	}
}

func TestJobRefusesInvalidOwnerAndProjectLabels(t *testing.T) {
	for _, input := range []string{"owner", "project", "LEGION_PROJECT"} {
		for _, value := range []string{"Alice.B", "bob-", "alice_", "0alice", "alice/acme", " alice", "alice\n", strings.Repeat("a", 64)} {
			t.Run(input+"/"+value, func(t *testing.T) {
				t.Setenv("LEGION_PROJECT", "acme")
				args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image, "--label", "owner=alice"}
				inputName := "--label " + input
				if input == "LEGION_PROJECT" {
					t.Setenv("LEGION_PROJECT", value)
					inputName = "LEGION_PROJECT (or --label project)"
				} else {
					args = append(args, "--label", input+"="+value)
				}
				wantErr := fmt.Sprintf("job: %s=%q is required and must match ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$\n", inputName, value)
				command(t, t.TempDir(), args, 2, "", wantErr)
			})
		}
	}
}

func TestJobProjectLabelPrecedence(t *testing.T) {
	root := ciRepo(t, ciCatalog())
	for _, tc := range []struct {
		name, owner, projectEnv, wantProject string
		projects                             []string
	}{
		{"environment fallback", "alice", "other", "other", nil},
		{"explicit overrides environment", "alice", "other", "acme", []string{"acme"}},
		{"explicit overrides invalid environment", "alice", "Alice.B", "acme", []string{"acme"}},
		{"last explicit value wins", "alice", "other", "acme", []string{"first", "acme"}},
		{"single character", "a", "", "b", []string{"b"}},
		{"internal separators", "alice_team-1", "", "acme_project-2", []string{"acme_project-2"}},
		{"maximum length", strings.Repeat("a", 63), "", strings.Repeat("b", 63), []string{strings.Repeat("b", 63)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LEGION_PROJECT", tc.projectEnv)
			args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image, "--commit", strings.Repeat("a", 40),
				"--label", "owner=" + tc.owner}
			for _, project := range tc.projects {
				args = append(args, "--label", "project="+project)
			}
			var stdout, stderr bytes.Buffer
			if code := execute(root, args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			type object = map[string]any
			var job object
			if err := json.Unmarshal(stdout.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			template := job["spec"].(object)["template"].(object)
			wantLabels := object{"app.kubernetes.io/name": "formal-model", "owner": tc.owner, "project": tc.wantProject}
			for _, metadata := range []object{job["metadata"].(object), template["metadata"].(object)} {
				if !maps.Equal(metadata["labels"].(object), wantLabels) {
					t.Fatal(stdout.String())
				}
			}
		})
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
			args := []string{"job", "lock", "--stage", "exhaustive", "--image", buildjob.Image, "--commit", sha, "--label", "owner=alice", "--label", "project=acme", "--depth"}
			command(t, root, append(slices.Clone(args), "deep"), 2, "", "job: families run in ci-results.yaml's formal-models job at the depth deep (its daily schedule on main, for each model a check of .dispatch/spec names)\n")
			var stdout, stderr bytes.Buffer
			if code := execute(root, append(args, "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
				t.Fatalf("ci = (%d, %q, %q)", code, &stdout, &stderr)
			}
		})
	}
}
