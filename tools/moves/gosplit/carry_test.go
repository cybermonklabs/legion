package gosplit_test

import (
	"bytes"
	"encoding/json"
	"go/format"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/carry"
	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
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

func modelMap() manifest.Manifest {
	program := func(name string) []string {
		return []string{"go", "run", name, "common.go", "-local", "example.com/m", "table", modelFile}
	}
	return manifest.Manifest{
		ID: moveID, Kind: manifest.FileSplit,
		Sources: []string{modelFile}, Destinations: []string{"pkg/model/model_*.go"},
		Splitter: program("split.go"), Joiner: program("join.go"),
		Reads:  []string{modelFile},
		Writes: []string{modelFile, "pkg/model/model_*.go"},
	}
}

func commitMove(t *testing.T, dir, tab string) {
	t.Helper()
	ctx := testrepo.Context(t.Context())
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
		registry + "/common.go":     string(commonSource),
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

func carryClean(t *testing.T, dir string) string {
	t.Helper()
	var stdout, printed bytes.Buffer
	result, err := carry.Run(testrepo.Context(t.Context()), carry.Options{Dir: dir, Target: "main"}, &stdout)
	if code := refuse.Print(&printed, err); err != nil || result.Exit != 0 {
		t.Fatalf("the carry did not carry clean: exit %d (%d)\nstdout:\n%s\nerror:\n%s", result.Exit, code, stdout.String(), printed.String())
	}
	return stdout.String()
}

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

func TestCarryAcrossAGoSplit(t *testing.T) {
	t.Parallel()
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
	testrepo.GoBuildVet(t, dir)
}

func TestCarryMergesWholeAtALaterRunOfAPart(t *testing.T) {
	t.Parallel()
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

func TestCarryAcrossACutBlock(t *testing.T) {
	t.Parallel()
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
	testrepo.GoBuildVet(t, dir)
}

func TestCarryAcrossDoclessWholeBlocks(t *testing.T) {
	t.Parallel()
	const (
		src = "package model\n\nvar (\n\tA = 1\n\tB = 2\n)\n\n" +
			"var (\n\tC = 3\n\tD = 4\n)\n\nvar (\n\tE = 5\n\tF = 6\n)\n"
		tab = "model_asks.go A\nmodel_tasks.go B\nmodel_asks.go C\nmodel_asks.go D\nmodel_tasks.go E\nmodel_tasks.go F\n"
	)
	dir := testrepo.Init(t, map[string]string{modelFile: src})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	documented := strings.NewReplacer("var (\n\tC", "// The ask codes.\nvar (\n\tC", "var (\n\tE", "// The task codes.\nvar (\n\tE").Replace(src)
	testrepo.Commit(t, dir, map[string]string{modelFile: documented}, nil, "main documents the whole blocks")
	commitMove(t, dir, tab)

	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	testrepo.Commit(t, dir, map[string]string{modelFile: strings.Replace(src, "C = 3", "C = 30", 1)}, nil, "the branch edits an undocumented block")
	carryClean(t, dir)
	carried(t, dir, map[string]string{
		modelFile: "package model\n\nvar (\n//carry:part model_asks.go\n//carry:part model_tasks.go\n)\n\n" +
			"//carry:part model_asks.go\n\n//carry:part model_tasks.go\n",
		"pkg/model/model_asks.go":  "package model\n\nvar (\n\tA = 1\n)\n\n// The ask codes.\nvar (\n\tC = 30\n\tD = 4\n)\n",
		"pkg/model/model_tasks.go": "package model\n\nvar (\n\tB = 2\n)\n\n// The task codes.\nvar (\n\tE = 5\n\tF = 6\n)\n",
	})
}

const (
	askDecl  = "// Ask is one ask.\ntype Ask struct {\n\tTitle string\n}\n"
	taskDecl = "// Task is one task.\ntype Task struct {\n\tName string\n}\n"
	roomDecl = "// Room is one room.\ntype Room struct {\n\tName string\n}\n"
)

func constraintBranch(t *testing.T, afterMove map[string]string) string {
	t.Helper()
	const src = "//go:build !plan9\n\npackage model\n\n" + askDecl + "\n" + taskDecl
	dir := testrepo.Init(t, map[string]string{modelFile: src})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	testrepo.Commit(t, dir, map[string]string{modelFile: src + "\n" + roomDecl}, nil, "main adds a declaration")
	commitMove(t, dir, "model_asks.go Ask\nmodel_tasks.go Task\nmodel_rooms.go Room\n")
	if len(afterMove) > 0 {
		testrepo.Commit(t, dir, afterMove, nil, "main changes a part")
	}
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	testrepo.Commit(t, dir, map[string]string{
		modelFile: strings.Replace(src, "//go:build !plan9\n", "//go:build !plan9 && !js\n", 1),
	}, nil, "the branch changes the build constraint")
	return dir
}

func TestCarryGivesEachPartTheBuildConstraintOfTheBranch(t *testing.T) {
	t.Parallel()
	dir := constraintBranch(t, nil)
	stdout := carryClean(t, dir)
	testrepo.Contains(t, "the carry's report", stdout, "legion-carry: PARTS APART: map "+moveID+": the joiner of map "+moveID)
	testrepo.Contains(t, "the carry's report", stdout, "part pkg/model/model_rooms.go: line 1 is not")
	testrepo.Contains(t, "the carry's report", stdout, "legion-carry: MERGED WHOLE [clean]: map "+moveID+": "+modelFile+": base lines 1-13\n")
	const header = "//go:build !plan9 && !js\n\npackage model\n\n"
	carried(t, dir, map[string]string{
		modelFile:                  header + "//carry:part model_asks.go\n\n//carry:part model_tasks.go\n\n//carry:part model_rooms.go\n",
		"pkg/model/model_asks.go":  header + askDecl,
		"pkg/model/model_tasks.go": header + taskDecl,
		"pkg/model/model_rooms.go": header + roomDecl,
	})
}

func TestCarryRefusesPartsThatDoNotJoinWhereTheWholeFileCannotBeMerged(t *testing.T) {
	t.Parallel()
	dir := constraintBranch(t, map[string]string{
		"pkg/model/model_tasks.go": "//go:build !plan9\n\npackage model\n\nimport (\n\t_ \"time/tzdata\"\n)\n\n" + taskDecl,
	})
	head := testrepo.Git(t, dir, "rev-parse", "HEAD")
	var stdout, printed bytes.Buffer
	_, err := carry.Run(testrepo.Context(t.Context()), carry.Options{Dir: dir, Target: "main"}, &stdout)
	if code := refuse.Print(&printed, err); code != 1 {
		t.Fatalf("the carry ended with %d, want the refusal's 1\nstdout:\n%s\nerror:\n%s", code, stdout.String(), printed.String())
	}
	for _, reason := range []string{"REFUSED [parts-apart]", "part pkg/model/model_rooms.go: line 1 is not", "does not give the target back"} {
		testrepo.Contains(t, "the refusal", printed.String(), reason)
	}
	if now := testrepo.Git(t, dir, "rev-parse", "HEAD"); now != head {
		t.Fatalf("the refused carry moved the branch from %s to %s", head, now)
	}
	if status := testrepo.Git(t, dir, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the refused carry changed the tree:\n%s", status)
	}
}
