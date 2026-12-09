package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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

func toolsCommandRepo(t *testing.T, preparation, installer string) string {
	t.Helper()
	root := runRepo(t, lockCatalog)
	t.Setenv("MODELS_TOOLS_DIR", filepath.Join(root, "tools with spaces"))
	for name, body := range map[string]string{
		"prepare-conftest.sh": preparation,
		"install.sh":          installer,
	} {
		path := filepath.Join(root, ".github/actions/install-model-tools", name)
		if err := os.WriteFile(path, []byte("set -eu\n"+body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestToolsPrintsInstallerLinesUnchanged(t *testing.T) {
	const preparation = `test "$#" -eq 1
mkdir -p "$1"
printf '#!/bin/sh\nexit 0\n' > "$1/conftest with spaces"
chmod 700 "$1/conftest with spaces"
printf 'QUINT_VERSION=1\n' > "$1/installer-settings"
printf 'preparation diagnostic\n' >&2
printf '%s\n' "$1/conftest with spaces"`
	const installer = `java=false
if [ "${1:-}" = --java ]; then
  java=true
  shift
fi
test "$#" -eq 1
test "$CI_TOOLS_CONFTEST" = "$1/.prerequisites/conftest with spaces"
"$CI_TOOLS_CONFTEST"
printf 'QUINT_HOME=%s/home with spaces\n' "$1"
cat "$1/.prerequisites/installer-settings"
printf 'installer diagnostic\n' >&2
printf 'QUINT=%s/quint binary\nQUINT_EVALUATOR_VERSION=2\n' "$1"
if "$java"; then
  printf 'APALACHE_VERSION=3\nJAVA_HOME=%s/java home\n' "$1"
fi`
	for _, java := range []bool{false, true} {
		t.Run(fmt.Sprintf("java=%t", java), func(t *testing.T) {
			root := toolsCommandRepo(t, preparation, installer)
			dir := filepath.Join(root, "tools with spaces")
			args := []string{"tools"}
			want := fmt.Sprintf("QUINT_HOME=%s/home with spaces\nQUINT_VERSION=1\nQUINT=%s/quint binary\nQUINT_EVALUATOR_VERSION=2\n", dir, dir)
			if java {
				args = append(args, "--java")
				want += fmt.Sprintf("APALACHE_VERSION=3\nJAVA_HOME=%s/java home\n", dir)
			}
			command(t, root, args, 0, want, "preparation diagnostic\ninstaller diagnostic\n")
		})
	}
}

func TestToolsRefusesInvalidPreparation(t *testing.T) {
	for _, tc := range []struct {
		name, preparation string
	}{
		{"failure", "printf '/bin/true\\n'; printf 'deliberate-preparation-failure\\n' >&2; exit 17"},
		{"missing", "printf '%s\\n' /no/such/conftest"},
		{"relative", "printf '%s\\n' bin/conftest"},
		{"empty", ":"},
		{"contaminated", "printf 'diagnostic\\n/bin/true\\n'"},
		{"extra-newline", "printf '/bin/true\\n\\n'"},
		{"not-executable", "printf '%s\\n' \"$0\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := toolsCommandRepo(t, tc.preparation, ": > installer-ran\nexit 29")
			var stdout, stderr bytes.Buffer
			if code := execute(root, []string{"tools"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, &stdout, &stderr)
			}
			if _, err := os.Stat(filepath.Join(root, "installer-ran")); !os.IsNotExist(err) {
				t.Fatalf("installer ran after preparation refusal: %v", err)
			}
			if tc.name == "failure" && !strings.Contains(stderr.String(), "deliberate-preparation-failure\n") {
				t.Fatalf("preparation diagnostic lost: %q", &stderr)
			}
		})
	}
}

func TestToolsPreservesInstallerRefusalsAfterPreparation(t *testing.T) {
	for _, tc := range []struct {
		name, installer string
	}{
		{"status", "printf 'QUINT=/partial\\n'; printf 'deliberate-installer-failure\\n' >&2; exit 29"},
		{"diagnostic", "echo diagnostic"},
		{"omitted", "printf 'QUINT_VERSION=1\\nQUINT_HOME=/home\\nQUINT_EVALUATOR_VERSION=2\\n'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := toolsCommandRepo(t, "printf '%s\\n' /bin/true", ": > installer-ran\n"+tc.installer)
			var stdout, stderr bytes.Buffer
			if code := execute(root, []string{"tools"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, &stdout, &stderr)
			}
			if _, err := os.Stat(filepath.Join(root, "installer-ran")); err != nil {
				t.Fatalf("installer did not run after preparation: %v", err)
			}
			if tc.name == "status" && !strings.Contains(stderr.String(), "deliberate-installer-failure\n") {
				t.Fatalf("installer diagnostic lost: %q", &stderr)
			}
		})
	}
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
		"apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq util-linux\n",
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
			command(t, root, append(slices.Clone(args), "deep"), 2, "", "job: families run in the CI deep leg (dispatch ci.yaml with formal-models-deep)\n")
			var stdout, stderr bytes.Buffer
			if code := execute(root, append(args, "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
				t.Fatalf("ci = (%d, %q, %q)", code, &stdout, &stderr)
			}
		})
	}
}
