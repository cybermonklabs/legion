package gosplit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"go/format"
	"maps"
	"os"
	"os/exec"
	"slices"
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

// commitMove commits, on the branch checked out in dir, modelMap with split.go, join.go and the
// table tab in its registry directory, as a map author copies them there, then the move that
// applies it, and checks the move out.
func commitMove(t *testing.T, dir, tab string) {
	t.Helper()
	ctx := context.Background()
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
		registry + "/table":         tab,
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
}

// carryClean carries the branch checked out in dir across main, and fails t unless the carry is
// clean. It returns what the carry printed.
func carryClean(t *testing.T, dir string) string {
	t.Helper()
	var stdout, printed bytes.Buffer
	result, err := carry.Run(context.Background(), carry.Options{Dir: dir, Target: "main"}, &stdout)
	if code := refuse.Print(&printed, err); err != nil || result.Exit != 0 {
		t.Fatalf("the carry did not carry clean: exit %d (%d)\nstdout:\n%s\nerror:\n%s", result.Exit, code, stdout.String(), printed.String())
	}
	return stdout.String()
}

// carried checks that HEAD of dir holds under pkg/ the files of want alone, each with its content.
func carried(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	var paths []string
	for _, p := range testrepo.Paths(t, dir, "HEAD") {
		if strings.HasPrefix(p, "pkg/") {
			paths = append(paths, p)
		}
	}
	if !slices.Equal(paths, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("the carried tree holds %v under pkg, want %v", paths, slices.Sorted(maps.Keys(want)))
	}
	for p, content := range want {
		if got := testrepo.Read(t, dir, p); got != content {
			t.Fatalf("%s is\n%s\nwant\n%s", p, got, content)
		}
	}
}

// vetCarried runs go vet on the carried packages of dir, so they compile.
func vetCarried(t *testing.T, dir string) {
	t.Helper()
	vet := exec.Command("go", "vet", "./pkg/...")
	vet.Dir = dir
	vet.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local")
	if out, err := vet.CombinedOutput(); err != nil {
		t.Fatalf("go vet of the carried package: %v\n%s", err, out)
	}
}

// A carry across a move made with split.go and join.go, which a map author copied into the map's
// registry directory beside its table, takes the branch's edit inside one run of the shared
// file to that run's part file, with the import the branch added for it, and keeps main's edit
// of another part made after the move. The carried package compiles.
func TestCarryAcrossAGoSplit(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{
		"go.mod":             "module example.com/m\n\ngo 1.27\n",
		modelFile:            baseModel,
		"pkg/model/other.go": otherFile,
	})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	commitMove(t, dir, modelTable)
	tasks := testrepo.Read(t, dir, "pkg/model/model_tasks.go")
	upstream := testrepo.Commit(t, dir, map[string]string{
		"pkg/model/model_tasks.go": strings.Replace(tasks, `"task "`, `"task: "`, 1),
	}, nil, "main edits a part")

	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	branchModel := strings.Replace(strings.Replace(baseModel, "\t\"fmt\"\n", "\t\"fmt\"\n\t\"strings\"\n", 1),
		`"ask " + a.Title`, `"ask " + strings.TrimSpace(a.Title)`, 1)
	head := testrepo.Commit(t, dir, map[string]string{modelFile: branchModel}, nil, "branch work")

	if stdout := carryClean(t, dir); strings.Contains(stdout, "MERGED WHOLE") {
		t.Fatalf("the carry says it merged the map whole, or why it did not, where the entry boundaries agree:\n%s", stdout)
	}
	if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != head || p2 != upstream {
		t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, head, upstream)
	}
	carried(t, dir, map[string]string{
		modelFile: "package model\n\n//carry:part model_asks.go\n\n//carry:part model_tasks.go\n",
		"pkg/model/model_asks.go": "package model\n\nimport (\n\t\"strings\"\n)\n\n" +
			"// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n\n" +
			"// Describe names an ask.\nfunc Describe(a Ask) string {\n\treturn \"ask \" + strings.TrimSpace(a.Title)\n}\n",
		"pkg/model/model_tasks.go": "package model\n\nimport (\n\t\"fmt\"\n)\n\n" +
			"// Task is one task.\ntype Task struct {\n\tName string\n}\n\n" +
			"// Label names a task.\nfunc Label(t Task) string {\n\treturn fmt.Sprint(\"task: \", t.Name)\n}\n",
		"pkg/model/other.go": otherFile,
	})
	vetCarried(t, dir)
}

// The whole-file merge anchors at the start of each run of a part, not only at its first. A
// branch renames the start declaration of a part's later run, which the split then gives to the
// run above it, while main edits that declaration's lines in the part: the carry merges the shared
// file whole, with no conflict, and the renamed declaration goes with the declaration above it.
func TestCarryMergesWholeAtALaterRunOfAPart(t *testing.T) {
	testrepo.Isolate(t)
	const (
		src = "package model\n\n" +
			"// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n\n" +
			"// Describe names an ask.\nfunc Describe(a Ask) string {\n\treturn \"ask \" + a.Title\n}\n\n" +
			"// Task is one task.\ntype Task struct {\n\tName string\n}\n\n" +
			"// Close closes an ask.\nfunc Close(a *Ask) {\n\ta.Title = \"closed\"\n\ta.Title += \".\"\n}\n\n" +
			"// Reopen reopens an ask.\nfunc Reopen(a *Ask) {\n\ta.Title = \"open\"\n}\n"
		tab = "model_asks.go Ask\nmodel_asks.go Describe\nmodel_tasks.go Task\nmodel_asks.go Close\nmodel_asks.go Reopen\n"
	)
	dir := testrepo.Init(t, map[string]string{modelFile: src})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	commitMove(t, dir, tab)
	asks := testrepo.Read(t, dir, "pkg/model/model_asks.go")
	testrepo.Commit(t, dir, map[string]string{
		"pkg/model/model_asks.go": strings.Replace(asks, `a.Title += "."`, `a.Title += "!"`, 1),
	}, nil, "main edits Close")

	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	testrepo.Commit(t, dir, map[string]string{
		modelFile: strings.Replace(src, "// Close closes an ask.\nfunc Close(", "// Shut closes an ask.\nfunc Shut(", 1),
	}, nil, "the branch renames Close")

	testrepo.Contains(t, "the carry's report", carryClean(t, dir), "legion-carry: MERGED WHOLE [clean]: map "+moveID+": "+modelFile+": base lines 13-27\n")
	carried(t, dir, map[string]string{
		modelFile: "package model\n\n//carry:part model_asks.go\n\n//carry:part model_tasks.go\n\n//carry:part model_asks.go\n",
		"pkg/model/model_asks.go": "package model\n\n" +
			"// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n\n" +
			"// Describe names an ask.\nfunc Describe(a Ask) string {\n\treturn \"ask \" + a.Title\n}\n\n" +
			"// Reopen reopens an ask.\nfunc Reopen(a *Ask) {\n\ta.Title = \"open\"\n}\n",
		"pkg/model/model_tasks.go": "package model\n\n" +
			"// Task is one task.\ntype Task struct {\n\tName string\n}\n\n" +
			"// Shut closes an ask.\nfunc Shut(a *Ask) {\n\ta.Title = \"closed\"\n\ta.Title += \"!\"\n}\n",
	})
}

// A carry across a move whose table cuts a var block between parts takes a code the branch adds
// inside the block, for which gofmt realigns the block's other codes, to the part of the code above
// it, and keeps main's edit of that part made after the move: each part is aligned on its own, so
// the realignment touches no other part and the carry merges the parts one by one. The carried
// package compiles.
func TestCarryAcrossACutBlock(t *testing.T) {
	testrepo.Isolate(t)
	const (
		src = "package model\n\nimport (\n\t\"errors\"\n)\n\n" +
			"// The refusals of the package.\nvar (\n" +
			"\tErrAskMissing = errors.New(\"ask missing\")\n" +
			"\tErrAskClosed  = errors.New(\"ask closed\")\n" +
			"\tErrTask       = errors.New(\"task\")\n" +
			"\tErrTaskLate   = errors.New(\"task late\")\n)\n\n" +
			"// Late names a late task.\nfunc Late(name string) error {\n\treturn errors.Join(ErrTaskLate, errors.New(name))\n}\n"
		tab = "model_asks.go ErrAskMissing\nmodel_tasks.go ErrTask\n"
	)
	dir := testrepo.Init(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", modelFile: src})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	commitMove(t, dir, tab)
	tasks := testrepo.Read(t, dir, "pkg/model/model_tasks.go")
	testrepo.Commit(t, dir, map[string]string{
		"pkg/model/model_tasks.go": strings.Replace(tasks, "errors.Join(ErrTaskLate, errors.New(name))", "errors.Join(errors.New(name), ErrTaskLate)", 1),
	}, nil, "main edits Late")

	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	added, err := format.Source([]byte(strings.Replace(src, "\tErrTaskLate   = errors.New(\"task late\")\n", "\tErrTaskLate   = errors.New(\"task late\")\n\tErrTaskOverdueForLong = errors.New(\"task overdue\")\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Commit(t, dir, map[string]string{modelFile: string(added)}, nil, "the branch adds a code")

	if stdout := carryClean(t, dir); strings.Contains(stdout, "MERGED WHOLE") {
		t.Fatalf("the carry says it merged the map whole, or why it did not, where the entry boundaries agree:\n%s", stdout)
	}
	carried(t, dir, map[string]string{
		modelFile: "package model\n\n// The refusals of the package.\nvar (\n//carry:part model_asks.go\n//carry:part model_tasks.go\n)\n\n//carry:part model_tasks.go\n",
		"pkg/model/model_asks.go": "package model\n\nimport (\n\t\"errors\"\n)\n\nvar (\n" +
			"\tErrAskMissing = errors.New(\"ask missing\")\n\tErrAskClosed  = errors.New(\"ask closed\")\n)\n",
		"pkg/model/model_tasks.go": "package model\n\nimport (\n\t\"errors\"\n)\n\nvar (\n" +
			"\tErrTask               = errors.New(\"task\")\n" +
			"\tErrTaskLate           = errors.New(\"task late\")\n" +
			"\tErrTaskOverdueForLong = errors.New(\"task overdue\")\n)\n\n" +
			"// Late names a late task.\nfunc Late(name string) error {\n\treturn errors.Join(errors.New(name), ErrTaskLate)\n}\n",
	})
	vetCarried(t, dir)
}
