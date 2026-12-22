package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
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

func TestAnExhaustiveJobReservesTheFitPeak(t *testing.T) {
	for _, tc := range []struct {
		heap, memory string
	}{
		// 1 GiB of TLC heap, the 2 GiB transpile server, 256 MiB of TLC overhead and 1 GiB of headroom.
		{"1G", "4352Mi"},
		{"4097K", "3333Mi"}, // The fractional MiB must round up.
	} {
		t.Run(tc.heap, func(t *testing.T) {
			catalog := strings.Replace(ciCatalog(), `"heap":"1G"`, `"heap":"`+tc.heap+`"`, 1)
			root := ciRepo(t, catalog)
			args := []string{"job", "lock", "--depth", "ci", "--stage", "exhaustive", "--image", buildjob.Image, "--commit", strings.Repeat("a", 40)}
			var stdout, stderr bytes.Buffer
			if code := execute(root, args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			type object = map[string]any
			var job object
			if err := json.Unmarshal(stdout.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			container := job["spec"].(object)["template"].(object)["spec"].(object)["containers"].([]any)[0].(object)
			resources, _ := container["resources"].(object)
			for _, key := range []string{"requests", "limits"} {
				resource, _ := resources[key].(object)
				if got := resource["memory"]; got != tc.memory {
					t.Errorf("%s memory = %v, want %s", key, got, tc.memory)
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
		{"with exhaustive profile", strings.Replace(catalog, `"deep":{"simulate":{"samples":1,"steps":1,"timeout":"1m"}}`, `"deep":{"exhaustive":{"workers":1,"heap":"1G"}}`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciRepo(t, tc.catalog)
			args := []string{"job", "lock", "--stage", "exhaustive", "--image", buildjob.Image, "--commit", sha, "--depth"}
			command(t, root, append(slices.Clone(args), "deep"), 2, "", "job: families run in ci.yaml's formal-models-deep job (daily on main, and gh workflow run ci.yaml -f job=formal-models-deep), at the depth deep\n")
			var stdout, stderr bytes.Buffer
			if code := execute(root, append(args, "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
				t.Fatalf("ci = (%d, %q, %q)", code, &stdout, &stderr)
			}
		})
	}
}

// The runner flags describe the machine a deep leg landed on, so they come together, and only
// with --lists at deep, where they route each leg; each refusal comes before the catalog loads.
func TestSelectRouteFlagsTogether(t *testing.T) {
	runner := []string{"--runner-memory-gib", "15", "--runner-cpus", "4", "--runner-minutes", "360"}
	deep := []string{"select", "--depth", "deep", "--lists"}
	together := "select: give --runner-memory-gib, --runner-cpus and --runner-minutes together, or none\n"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{append(slices.Clone(deep), runner[:2]...), together},
		{append(slices.Clone(deep), runner[2:]...), together},
		{[]string{"select", "--depth", "ci", "--lists"}, "select: --lists needs --depth deep\n"},
		{append([]string{"select", "--depth", "ci"}, runner...), "select: the runner flags need --lists, at --depth deep\n"},
		{append([]string{"select", "--depth", "deep"}, runner...), "select: the runner flags need --lists, at --depth deep\n"},
		{append(slices.Clone(deep), "--runner-memory-gib", "0", "--runner-cpus", "4", "--runner-minutes", "360"), "select: --runner-memory-gib, --runner-cpus and --runner-minutes must be positive\n"},
	} {
		command(t, t.TempDir(), tc.args, 2, "", tc.want)
	}
	root := ciRepo(t, ciCatalog())
	reason := "needs PostgreSQL, which this job does not install, and no workflow holds a build-namespace credential; " +
		"models job runs no stage of it, since it runs only the exhaustive stage of a Quint model whose deep depth runs no family"
	leg := `[{"id":"lean","model":"lean","leg":"","route":"job","jobs":0,"java":false,"lean":true,` +
		`"properties":[{"name":"verified","check":"lean-deep-verified"},{"name":"agrees","check":"lean-deep-agrees"}],"reason":"` + reason + `"}]` + "\n"
	command(t, root, append(slices.Clone(deep), "--model", "lean"), 0, leg, "")
	command(t, root, append(append(slices.Clone(deep), runner...), "--model", "lean"), 0, leg, "")
}

// repositoryFile reads a file of the checkout from this package's directory, where go test starts
// the test, and where Bazel does in the runfiles that the test's data holds.
func repositoryFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// specNode is one document of a Dispatch spec file, as far as this test reads it.
type specNode struct {
	Type           string   `yaml:"type"`
	ID             string   `yaml:"id"`
	Kind           string   `yaml:"kind"`
	Text           []string `yaml:"text"`
	Serves         string   `yaml:"serves"`
	Subject        string   `yaml:"subject"`
	Procedure      string   `yaml:"procedure"`
	TimeLimit      string   `yaml:"time_limit"`
	Claim          string   `yaml:"claim"`
	ProcedureText  []string `yaml:"procedure_text"`
	FailingExample []string `yaml:"failing_example"`
	Test           *struct {
		Runner   string `yaml:"runner"`
		Selector string `yaml:"selector"`
		Job      string `yaml:"job"`
	} `yaml:"test"`
}

// Each property a model's deep stage decides has one check in .dispatch/spec/models.yaml, which
// the deep job's legs report to; a check the manifest does not back is named too, and so is a
// failing example that does not name a planted fault of its property.
func TestDeepSpecChecksMatchManifest(t *testing.T) {
	const requirement = "formal-models-deep-checks-pass"
	var raw struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(repositoryFile(t, manifest.Path), &raw); err != nil {
		t.Fatal(err)
	}
	type wanted struct{ selector, model, property string }
	want := map[string]wanted{}
	planted := map[string][]string{}
	for _, entry := range raw.Models {
		m, err := manifest.ModelOf(entry)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range selection.DeepChecks([]manifest.Model{m}) {
			want[c.Check] = wanted{m.ID + " " + c.Name, m.ID, c.Name}
			for _, f := range m.Faults {
				if f.Violates == c.Name {
					planted[c.Check] = append(planted[c.Check], f.Name)
				}
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("the manifest gives no deep property: the test would compare nothing")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(repositoryFile(t, ".dispatch/spec/models.yaml")))
	var requirements []string
	seen := map[string]bool{}
	for {
		var node specNode
		if err := decoder.Decode(&node); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
		switch node.Type {
		case "requirement":
			requirements = append(requirements, node.ID)
		case "check":
			w, ok := want[node.ID]
			if !ok || seen[node.ID] {
				t.Errorf("check %s: no deep property of the manifest, or a second check of one", node.ID)
				continue
			}
			seen[node.ID] = true
			if node.Serves != requirement || node.Subject != "code" || node.Procedure != "program" || node.TimeLimit != "48h0m0s" ||
				node.Test == nil || node.Test.Runner != "models" || node.Test.Selector != w.selector || node.Test.Job != "formal-models-deep / formal-models-deep" {
				t.Errorf("check %s: %+v, want it to serve %s, a program over code, models selector %q, job %q and a 48h0m0s limit",
					node.ID, node, requirement, w.selector, "formal-models-deep / formal-models-deep")
			}
			if node.Claim == "" || len(node.ProcedureText) == 0 || len(node.FailingExample) == 0 {
				t.Errorf("check %s: no claim, procedure or failing example", node.ID)
			}
			for _, fault := range planted[node.ID] {
				if !strings.Contains(strings.Join(node.FailingExample, "\n"), fault) {
					t.Errorf("check %s: the failing example does not name the planted fault %s", node.ID, fault)
				}
			}
		default:
			t.Errorf("a %s node %s: the file holds the deep requirement and its checks", node.Type, node.ID)
		}
	}
	if !slices.Equal(requirements, []string{requirement}) {
		t.Errorf("requirements %v, want %s alone", requirements, requirement)
	}
	for id, w := range want {
		if !seen[id] {
			t.Errorf("no check %s for %s's deep property %s", id, w.model, w.property)
		}
	}
}

// The route a deep family's refusal names is a job of ci.yaml that calls the deep workflow, which a
// dispatch naming it starts.
func TestFamilyRouteNamesTheJob(t *testing.T) {
	var ci struct {
		On struct {
			Dispatch struct {
				Inputs map[string]struct {
					Description string `yaml:"description"`
				} `yaml:"inputs"`
			} `yaml:"workflow_dispatch"`
		} `yaml:"on"`
		Jobs map[string]struct {
			Uses string            `yaml:"uses"`
			With map[string]string `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(repositoryFile(t, ".github/workflows/ci.yaml"), &ci); err != nil {
		t.Fatal(err)
	}
	const name = "formal-models-deep"
	job, ok := ci.Jobs[name]
	if !ok || job.Uses != "./.github/workflows/ci-job-models.yaml" || job.With["job"] != name {
		t.Fatalf("ci.yaml's job %s = %+v (present %t), want a call of ci-job-models.yaml with job %s", name, job, ok, name)
	}
	if !strings.Contains(ci.On.Dispatch.Inputs["job"].Description, name) {
		t.Errorf("the job input's description %q does not name %s", ci.On.Dispatch.Inputs["job"].Description, name)
	}
	if _, ok := ci.On.Dispatch.Inputs["formal-models-models"]; !ok {
		t.Error("ci.yaml's dispatch has no formal-models-models input")
	}
	for _, part := range []string{"ci.yaml's " + name + " job", "gh workflow run ci.yaml -f job=" + name, "at the depth deep"} {
		if !strings.Contains(selection.FamilyCIRoute, part) {
			t.Errorf("FamilyCIRoute %q does not name %q", selection.FamilyCIRoute, part)
		}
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
