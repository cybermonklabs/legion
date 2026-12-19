package gosplit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const (
	moveID     = "20261219120000-model"
	modelFile  = "pkg/model/model.go"
	modelTable = "model_asks.go Ask\nmodel_tasks.go Task\n"
	baseModel  = "package model\n\nimport (\n\t\"fmt\"\n)\n\n" +
		"// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n\n" +
		"// Describe names an ask.\nfunc Describe(a Ask) string {\n\treturn \"ask \" + a.Title\n}\n\n" +
		"// Task is one task.\ntype Task struct {\n\tName string\n}\n\n" +
		"// Label names a task.\nfunc Label(t Task) string {\n\treturn fmt.Sprint(\"task \", t.Name)\n}\n"
	otherFile = "package model\n\n// Other is the package's other file's.\nfunc Other() string { return \"other\" }\n"
)

// modelMap splits pkg/model/model.go into part files beside the package's other files, which
// pkg/model/model_*.go selects, with split.go and join.go.
func modelMap() manifest.Manifest {
	program := func(name string) []string {
		return []string{"go", "run", name, "-local", "example.com/m", "table", modelFile}
	}
	return manifest.Manifest{
		ID: moveID, Kind: manifest.FileSplit,
		Sources: []string{modelFile}, Destinations: []string{"pkg/model/model_*.go"},
		Splitter: program("split.go"), Joiner: program("join.go"),
		Reads:  []string{modelFile},
		Writes: []string{modelFile, "pkg/model/model_*.go"},
	}
}

// A carry across a move made with split.go and join.go, which a map author copied into the map's
// registry directory beside its table, takes the branch's edit inside one run of the shared
// file to that run's part file, with the import the branch added for it, and keeps main's edit
// of another part made after the move. The carried package compiles.
func TestCarryAcrossAGoSplit(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{
		"go.mod":             "module example.com/m\n\ngo 1.27\n",
		modelFile:            baseModel,
		"pkg/model/other.go": otherFile,
	})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")

	m := modelMap()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	registry := manifest.RegistryDir + "/" + moveID
	mapped := testrepo.Commit(t, dir, map[string]string{
		registry + "/manifest.json": string(data) + "\n",
		registry + "/split.go":      string(splitSource),
		registry + "/join.go":       string(joinSource),
		registry + "/table":         modelTable,
	}, nil, "the map")
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := manifest.Read(ctx, r, mapped, moveID)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := transform.Apply(ctx, r, mapped+"^{tree}", loaded.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	move, err := r.CommitTree(ctx, nil, moved, []string{mapped}, "move "+moveID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "reset", "-q", "--hard", move)
	tasks := testrepo.Read(t, dir, "pkg/model/model_tasks.go")
	upstream := testrepo.Commit(t, dir, map[string]string{
		"pkg/model/model_tasks.go": strings.Replace(tasks, `"task "`, `"task: "`, 1),
	}, nil, "main edits a part")

	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	branchModel := strings.Replace(strings.Replace(baseModel, "\t\"fmt\"\n", "\t\"fmt\"\n\t\"strings\"\n", 1),
		`"ask " + a.Title`, `"ask " + strings.TrimSpace(a.Title)`, 1)
	head := testrepo.Commit(t, dir, map[string]string{modelFile: branchModel}, nil, "branch work")

	var stdout, printed bytes.Buffer
	result, err := carry.Run(ctx, carry.Options{Dir: dir, Target: "main"}, &stdout)
	if code := refuse.Print(&printed, err); err != nil || result.Exit != 0 {
		t.Fatalf("the carry did not carry clean: exit %d (%d)\nstdout:\n%s\nerror:\n%s", result.Exit, code, stdout.String(), printed.String())
	}
	if strings.Contains(stdout.String(), "MERGED WHOLE") {
		t.Fatalf("the carry says it merged the map whole, or why it did not, where the entry boundaries agree:\n%s", stdout.String())
	}
	if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != head || p2 != upstream {
		t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, head, upstream)
	}
	want := map[string]string{
		modelFile: "package model\n\n//carry:part model_asks.go\n\n//carry:part model_tasks.go\n",
		"pkg/model/model_asks.go": "package model\n\nimport (\n\t\"strings\"\n)\n\n" +
			"// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n\n" +
			"// Describe names an ask.\nfunc Describe(a Ask) string {\n\treturn \"ask \" + strings.TrimSpace(a.Title)\n}\n",
		"pkg/model/model_tasks.go": "package model\n\nimport (\n\t\"fmt\"\n)\n\n" +
			"// Task is one task.\ntype Task struct {\n\tName string\n}\n\n" +
			"// Label names a task.\nfunc Label(t Task) string {\n\treturn fmt.Sprint(\"task: \", t.Name)\n}\n",
		"pkg/model/other.go": otherFile,
	}
	var paths []string
	for _, p := range testrepo.Paths(t, dir, "HEAD") {
		if strings.HasPrefix(p, "pkg/") {
			paths = append(paths, p)
		}
	}
	if strings.Join(paths, " ") != "pkg/model/model.go pkg/model/model_asks.go pkg/model/model_tasks.go pkg/model/other.go" {
		t.Fatalf("the carried tree holds %v under pkg", paths)
	}
	for p, content := range want {
		if got := testrepo.Read(t, dir, p); got != content {
			t.Fatalf("%s is\n%s\nwant\n%s", p, got, content)
		}
	}

	vet := exec.Command("go", "vet", "./pkg/...")
	vet.Dir = dir
	vet.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local")
	if out, err := vet.CombinedOutput(); err != nil {
		t.Fatalf("go vet of the carried package: %v\n%s", err, out)
	}
}
