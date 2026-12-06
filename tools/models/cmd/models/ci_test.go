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
			command(t, root, append(slices.Clone(args), "deep"), 2, "", "job: families run in the CI deep leg (dispatch ci.yaml with formal-models-deep)\n")
			var stdout, stderr bytes.Buffer
			if code := execute(root, append(args, "ci"), &stdout, &stderr); code != 0 || stderr.Len() != 0 || !json.Valid(stdout.Bytes()) {
				t.Fatalf("ci = (%d, %q, %q)", code, &stdout, &stderr)
			}
		})
	}
}

const rowsLock = "module lock {\n  var x: int\n  action init = x' = 0\n  action step = x' = x\n  invariant mutex = true\n  invariant guard = true\n" +
	"  temporal live = always(mutex)\n  val bounded = true\n}\n"

// rowsLockRepo is a repository whose lock model has three deep rows: a group of two holds whose
// fault observes one of them in simulate, a temporal property at a heap of its own whose bound
// passes a Job's, and an Apalache hold.
func rowsLockRepo(t *testing.T) string {
	t.Helper()
	exhaustive := `{"workers":2,"heap":"1G","timeouts":{"hold":"2m","fault":"30s","transpile":"10s","temporal":"30h"}}`
	catalog := `{"schema":1,"models":[{"id":"lock","kind":"quint","protocol":"A lock.","owner":"DEMO-1","dir":"model","code":[],
		"quint":{"main":"lock.qnt","module":"lock","tests":[]},
		"properties":[{"name":"mutex","kind":"hold"},{"name":"guard","kind":"hold"},{"name":"live","kind":"hold","temporal":true,"stage":"exhaustive","heap":"6G"},
			{"name":"bounded","kind":"hold","stage":"exhaustive","timeout":"7m","quint":{"backend":"apalache","steps":2}}],
		"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex","checks":[{"property":"guard","stage":"simulate"}]}],
		"depths":{"ci":{"limit":"1m","simulate":{"seed":"0","samples":1,"steps":1},"exhaustive":{"workers":1,"heap":"1G"}},
			"deep":{"simulate":{"samples":1,"steps":1,"timeout":"1m"},"exhaustive":` + exhaustive + `}},"inputs":[]}]}`
	root := runRepo(t, catalog)
	for name, data := range map[string]string{
		"model/lock.qnt":    rowsLock,
		"model/fault.patch": "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -4,3 +4,3 @@\n   action step = x' = x\n-  invariant mutex = true\n+  invariant mutex = false\n   invariant guard = true\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// At deep, job prints a v1 List of one Job for each row: each runs that row alone, in the row's
// stages, within the setup allowance and the row's own bound, at the row's heap, and names the row.
// With a bucket, every row mounts its own directory for its outcome and checkpoints. A row whose
// bound passes a Job's runs to the Job limit and continues from TLC's checkpoints; without a
// bucket, that row is refused.
func TestJobPrintsAListOfOneJobPerDeepRow(t *testing.T) {
	root := rowsLockRepo(t)
	sha := strings.Repeat("c", 40)
	args := []string{"job", "lock", "--depth", "deep", "--image", buildjob.Image, "--commit", sha}
	command(t, root, args, 2, "", "job: row live needs 109810s, past a Job's 86400s, so it continues from TLC's checkpoints in the build bucket: name the bucket with --checkpoint-bucket\n")
	args = append(args, "--checkpoint-bucket", "example-bucket", "--checkpoint-prefix", "in/models", "--checkpoint-mount-option", "implicit-dirs")
	var stdout, stderr bytes.Buffer
	if code := execute(root, args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	type object = map[string]any
	var list object
	if err := json.Unmarshal(stdout.Bytes(), &list); err != nil || list["apiVersion"] != "v1" || list["kind"] != "List" {
		t.Fatalf("%v: %s", err, stdout.String())
	}
	type job struct {
		row      string
		deadline float64
		memory   string
		args     []any
		volume   string
	}
	var got []job
	for _, item := range list["items"].([]any) {
		j := item.(object)
		template := j["spec"].(object)["template"].(object)
		pod, container := template["spec"].(object), template["spec"].(object)["containers"].([]any)[0].(object)
		row := j["metadata"].(object)["annotations"].(object)["formal-model/row"].(string)
		if j["kind"] != "Job" || template["metadata"].(object)["annotations"].(object)["formal-model/row"] != row ||
			template["metadata"].(object)["labels"].(object)["formal-model/row"] != buildjob.Slug(row) || pod["activeDeadlineSeconds"] != j["spec"].(object)["activeDeadlineSeconds"] ||
			container["resources"].(object)["requests"].(object)["cpu"] != "2" {
			t.Fatalf("Job of %s: %v", row, j)
		}
		volumes, mounts := pod["volumes"].([]any), container["volumeMounts"].([]any)
		if len(volumes) != 2 || len(mounts) != 2 || mounts[1].(object)["mountPath"] != buildjob.CheckpointDir ||
			volumes[1].(object)["csi"].(object)["driver"] != "gcsfuse.csi.storage.gke.io" ||
			template["metadata"].(object)["annotations"].(object)["gke-gcsfuse/volumes"] != "true" {
			t.Fatalf("the row's bucket mount or annotations: %v", j)
		}
		attributes := volumes[1].(object)["csi"].(object)["volumeAttributes"].(object)
		volume := attributes["bucketName"].(string) + " " + attributes["mountOptions"].(string)
		script := container["command"].([]any)[2].(string)
		if row == "live" {
			if !strings.HasPrefix(script, "started=$(date +%s)\n") || !strings.HasSuffix(script, `exec /scratch/models run "$@" --deadline "$((started + 85800))"`) {
				t.Fatalf("the continuing Job's script: %s", script)
			}
		} else if !strings.HasSuffix(script, "\nshift\nexec /scratch/models run \"$@\"") || strings.Contains(script, "--deadline") || strings.HasPrefix(script, "started=") {
			t.Fatalf("the row's script: %s", script)
		}
		got = append(got, job{row, j["spec"].(object)["activeDeadlineSeconds"].(float64), container["resources"].(object)["limits"].(object)["memory"].(string), container["args"].([]any), volume})
	}
	rowArgs := func(row string, more ...any) []any {
		return append([]any{sha, "lock", "--depth", "deep", "--row", row}, more...)
	}
	want := []job{
		// The group's run 2m, its fault's 30s, two transpiles of 10s, and two simulations of 1m: the
		// baseline of guard and the fault's observation of it.
		{"holds:lock.qnt:lock", 1800 + 290, "3073Mi", rowArgs("holds:lock.qnt:lock", "--stage", "simulate", "--stage", "exhaustive", "--jobs", "1", "--checkpoint-dir", "/checkpoints"),
			"example-bucket only-dir=in/models/lock/" + sha + "/" + buildjob.Slug("holds:lock.qnt:lock") + ",implicit-dirs"},
		{"live", 86400, "8193Mi", rowArgs("live", "--stage", "exhaustive", "--jobs", "1", "--checkpoint-dir", "/checkpoints"),
			"example-bucket only-dir=in/models/lock/" + sha + "/" + buildjob.Slug("live") + ",implicit-dirs"},
		{"bounded", 1800 + 420, "3073Mi", rowArgs("bounded", "--stage", "exhaustive", "--jobs", "1", "--checkpoint-dir", "/checkpoints"),
			"example-bucket only-dir=in/models/lock/" + sha + "/" + buildjob.Slug("bounded") + ",implicit-dirs"},
	}
	if len(got) != len(want) {
		t.Fatalf("Jobs %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].row != want[i].row || got[i].deadline != want[i].deadline || got[i].memory != want[i].memory || !slices.Equal(got[i].args, want[i].args) || got[i].volume != want[i].volume {
			t.Errorf("Job %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	stdout.Reset()
	if code := execute(root, append(slices.Clone(args), "--row", "bounded"), &stdout, &stderr); code != 0 || strings.Count(stdout.String(), `"kind": "Job"`) != 1 || !strings.Contains(stdout.String(), `"formal-model/row": "bounded"`) {
		t.Fatalf("--row bounded: exit %d: %s%s", code, &stdout, &stderr)
	}
	command(t, root, append(slices.Clone(args), "--row", "mutex"), 2, "", "job: lock has no row mutex at deep; its rows: holds:lock.qnt:lock, live, bounded\n")
	command(t, root, append(slices.Clone(args), "--stage", "simulate"), 2, "", "job: --stage must be exhaustive\n")
	ci := []string{"job", "lock", "--depth", "ci", "--image", buildjob.Image, "--commit", sha}
	command(t, root, ci, 2, "", "job: --stage must be exhaustive\n")
	command(t, root, append(ci, "--stage", "exhaustive", "--row", "live"), 2, "", "job: --row needs --depth deep, whose exhaustive stage runs one Job for each row\n")
}

// A short row needs no bucket. Supplying one adds only the row's own mount and checkpoint flag,
// not the continuing script or deadline of a long row.
func TestJobShortRowsMountOnlyWithABucket(t *testing.T) {
	root := rowsLockRepo(t)
	sha := strings.Repeat("e", 40)
	for _, row := range []string{"holds:lock.qnt:lock", "bounded"} {
		t.Run(row, func(t *testing.T) {
			var originalScript string
			var originalDeadline float64
			for _, bucket := range []string{"", "example-bucket"} {
				args := []string{"job", "lock", "--depth", "deep", "--row", row, "--image", buildjob.Image, "--commit", sha}
				if bucket != "" {
					args = append(args, "--checkpoint-bucket", bucket, "--checkpoint-prefix", "proofs")
				}
				var stdout, stderr bytes.Buffer
				if code := execute(root, args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
					t.Fatalf("bucket %q: exit %d: %s", bucket, code, &stderr)
				}
				type object = map[string]any
				var list object
				if err := json.Unmarshal(stdout.Bytes(), &list); err != nil || list["kind"] != "List" {
					t.Fatalf("bucket %q: %v: %s", bucket, err, &stdout)
				}
				items := list["items"].([]any)
				if len(items) != 1 {
					t.Fatalf("bucket %q: want one row, got %s", bucket, &stdout)
				}
				spec := items[0].(object)["spec"].(object)
				template := spec["template"].(object)
				pod := template["spec"].(object)
				container := pod["containers"].([]any)[0].(object)
				script := container["command"].([]any)[2].(string)
				volumes, mounts := pod["volumes"].([]any), container["volumeMounts"].([]any)
				annotations := template["metadata"].(object)["annotations"].(object)
				runArgs := container["args"].([]any)
				if bucket == "" {
					originalScript, originalDeadline = script, spec["activeDeadlineSeconds"].(float64)
					if len(volumes) != 1 || len(mounts) != 1 || annotations["gke-gcsfuse/volumes"] != nil || slices.Contains(runArgs, any("--checkpoint-dir")) || strings.Contains(script, "--deadline") {
						t.Fatalf("short row without a bucket changed: %s", &stdout)
					}
					continue
				}
				if script != originalScript || spec["activeDeadlineSeconds"] != originalDeadline || pod["activeDeadlineSeconds"] != originalDeadline ||
					len(volumes) != 2 || len(mounts) != 2 || mounts[1].(object)["mountPath"] != buildjob.CheckpointDir ||
					annotations["gke-gcsfuse/volumes"] != "true" || !slices.Equal(runArgs[len(runArgs)-2:], []any{"--checkpoint-dir", buildjob.CheckpointDir}) {
					t.Fatalf("short row with a bucket changed its script or deadline, or lacks its mount: %s", &stdout)
				}
				csi := volumes[1].(object)["csi"].(object)
				attributes := csi["volumeAttributes"].(object)
				if csi["driver"] != "gcsfuse.csi.storage.gke.io" || attributes["bucketName"] != bucket ||
					attributes["mountOptions"] != "only-dir=proofs/lock/"+sha+"/"+buildjob.Slug(row) {
					t.Fatalf("short row mounted another row's directory: %s", &stdout)
				}
			}
		})
	}
}

// --checkpoint-dir keeps one row's checkpoints at one commit: it needs --row, --deadline and
// --checkpoint-minutes need it, and a store of another row or commit is refused before any check.
func TestRunCheckpointDirNeedsARowAndItsOwnStore(t *testing.T) {
	root, store := rowsLockRepo(t), t.TempDir()
	run := []string{"run", "lock", "--depth", "deep"}
	command(t, root, append(slices.Clone(run), "--checkpoint-dir", store), 2, "", "run: --checkpoint-dir holds one row's checkpoints; name the row with --row\n")
	command(t, root, append(slices.Clone(run), "--deadline", "5"), 2, "", "run: --checkpoint-minutes and --deadline need --checkpoint-dir\n")
	command(t, root, append(slices.Clone(run), "--row", "live", "--checkpoint-dir", store, "--checkpoint-minutes", "0"), 2, "", "run: --checkpoint-minutes must be a positive integer\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("d", 40)
	stubGit(t, "if [ \"$*\" = 'rev-parse HEAD' ]; then echo "+sha+"; else exec \""+git+"\" \"$@\"; fi\n")
	if err := os.WriteFile(filepath.Join(store, "row.json"), []byte(`{"Model":"lock","Depth":"deep","Row":"bounded","Commit":"`+sha+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command(t, root, append(slices.Clone(run), "--row", "live", "--checkpoint-dir", store), 1, "",
		"models: "+store+" holds the checkpoints of row bounded of lock at deep at commit "+sha+", not of row live of lock at deep at commit "+sha+"\n")
}
