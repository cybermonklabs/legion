package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestRunLegDoesNotNeedOtherModelsFiles(t *testing.T) {
	t.Setenv("MODELS_JOB_LIMIT", "1")
	split := strings.Replace(lockCatalog, `"limit":"1m"`, `"limit":"1m","legs":[{"name":"types","stages":["typecheck"]},{"name":"search","stages":["simulate"]}]`, 1)
	unrelated := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(lockCatalog, `{"schema":1,"models":[`), `]}`), `"lock"`, `"other"`)
	unrelated = strings.Replace(unrelated, `"dir":"model"`, `"dir":"other-model"`, 1)
	root := runRepo(t, strings.TrimSuffix(split, `]}`)+","+unrelated+`]}`)
	fakeQuint(t, `#!/bin/sh
[ "$1" = typecheck ] && [ "$3" = --out ] || exit 99
printf '%s\n' '{"stage":"typechecking","modules":[{}],"types":{}}' > "$4"
`)
	var stdout, stderr bytes.Buffer
	if code := execute(root, []string{"run-leg", "lock/types"}, &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "PASS lock typecheck:") || unstamped(&stderr) != "" {
		t.Fatalf("run-leg = (%d, %s, %s), want the selected typecheck to pass", code, &stdout, &stderr)
	}
	const unrelatedError = "manifest: models[1] (other).dir: directory does not exist: other-model\n"
	command(t, root, []string{"validate"}, 2, "", unrelatedError)
	command(t, root, []string{"select", "--depth", "ci", "--model", "lock"}, 2, "", unrelatedError)
	command(t, root, []string{"run", "lock", "--depth", "ci", "--leg", "types"}, 2, "", unrelatedError)
	command(t, root, []string{"run-leg", "other"}, 2, "", unrelatedError)
	command(t, root, []string{"run-leg", "missing"}, 2, "", "manifest: unknown model missing\n")
	command(t, root, []string{"run-leg", "lock"}, 2, "", "run-leg: no leg lock at ci; available: lock/types, lock/search\n")
	command(t, root, []string{"run-leg", "lock/missing"}, 2, "", "run-leg: no leg lock/missing at ci; available: lock/types, lock/search\n")

	if err := os.Remove(filepath.Join(root, "model/lock.qnt")); err != nil {
		t.Fatal(err)
	}
	command(t, root, []string{"run-leg", "lock/types"}, 2, "", "manifest: models[0] (lock).quint.main: file does not exist: lock.qnt\n")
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
