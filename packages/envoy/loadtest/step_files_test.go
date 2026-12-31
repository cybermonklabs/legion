package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var sourcesOfNoStep = []string{"campaign", "codepaths", "copy_", "curve", "failover", "loopseed", "mix_credentials", "mix_fetch", "neighbour_", "opendocs",
	"recall", "replay_", "restartreport", "restore", "routecensus", "server_log", "server_step", "shapes_", "tables"}

func lastName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return lastName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.Ident:
		return e.Name
	}
	return ""
}

func (p goPackage) fileName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		s, _ := strconv.Unquote(e.Value)
		return s
	case *ast.Ident:
		if s, ok := p.consts[e.Name]; ok {
			return s
		}
	case *ast.BinaryExpr:
		return p.fileName(e.X) + p.fileName(e.Y)
	case *ast.CallExpr:
		if lastName(e.Fun) == "shapeStepFile" {
			return p.fileName(e.Args[0])
		}
	}
	return "*"
}

func joinsPath(e ast.Expr) bool {
	join, ok := e.(*ast.SelectorExpr)
	return ok && join.Sel.Name == "Join" && slices.Contains([]string{"filepath", "path"}, lastName(join.X))
}

func (p goPackage) stepFiles() map[string]string {
	named := map[string]string{}
	for _, file := range p.files {
		source := filepath.Base(p.fset.Position(file.Package).Filename)
		if slices.ContainsFunc(sourcesOfNoStep, func(prefix string) bool { return strings.HasPrefix(source, prefix) }) {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 || !joinsPath(call.Fun) || !slices.Contains([]string{"step", "out", "dir", "outDir"}, lastName(call.Args[0])) {
				return true
			}
			if name := p.fileName(call.Args[1]); strings.Trim(name, "*") != "" {
				named[name] = source
			}
			return true
		})
	}
	return named
}

var (
	shellFunction = regexp.MustCompile(`(?m)^[a-z_0-9]+\(\) [({]`)
	shellComment  = regexp.MustCompile(`(?m)^\s*#.*$`)
	shellConstant = regexp.MustCompile(`\b([A-Z][A-Z0-9_]*)=['"]?([A-Za-z0-9_.-]+)['"]?(?:\s|$)`)
	shellVariable = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)[^}]*\}|\$([A-Za-z_][A-Za-z0-9_]*|[0-9])`)
	shellStepRoot = regexp.MustCompile(`\b(step|dir)=(?:/work|"?\$RUN_DIR)/steps/`)
	shellStepFile = regexp.MustCompile(`(?:(?:/work|\$RUN_DIR)/steps/(?:\$\{[^}]*\}|[^/\s"'\\;)]+)|\$(step|dir))"?/((?:\$\{[^}]*\}|[A-Za-z0-9_.$*/-])+)`)
)

func stepFilesOfScripts(scripts map[string]string) map[string]string {
	constants, named := map[string]string{}, map[string]string{}
	for _, text := range scripts {
		for _, m := range shellConstant.FindAllStringSubmatch(text, -1) {
			if _, ok := constants[m[1]]; !ok {
				constants[m[1]] = m[2]
			}
		}
	}
	for source, text := range scripts {
		text = shellComment.ReplaceAllString(text, "")
		starts := shellFunction.FindAllStringIndex(text, -1)
		for i, start := range starts {
			end := len(text)
			if i+1 < len(starts) {
				end = starts[i+1][0]
			}
			body, roots := text[start[0]:end], map[string]bool{"": true}
			for _, m := range shellStepRoot.FindAllStringSubmatch(body, -1) {
				roots[m[1]] = true
			}
			for _, m := range shellStepFile.FindAllStringSubmatch(body, -1) {
				name := shellVariable.ReplaceAllStringFunc(m[2], func(v string) string {
					of := shellVariable.FindStringSubmatch(v)
					if s, ok := constants[of[1]+of[2]]; ok {
						return s
					}
					return "*"
				})
				if roots[m[1]] && strings.Trim(name, "*$") != "" {
					named[name] = source
				}
			}
		}
	}
	return named
}

func stepFileDecided(name string) bool {
	if stepFileKeptBack("steps/prewarm-*/"+name) != stepFileNotListed {
		return true
	}
	known := slices.Clone(stepFilesForLog)
	for _, kept := range stepFilesKeptBack {
		known = append(known, kept.names...)
	}
	return strings.Contains(name, "*") && slices.ContainsFunc(known, func(k string) bool {
		matched, err := path.Match(name, k)
		return err == nil && matched
	})
}

// TestEveryStepFileIsListedOrKeptBack: each file that the package or the scripts name in a step's directory
// is on the list of files that may go to the Job's log or is kept back by name, so a new one needs that
// decision. A name that only a variable holds is not seen.
func TestEveryStepFileIsListedOrKeptBack(t *testing.T) {
	t.Parallel()
	scripts := map[string]string{}
	for _, name := range []string{"cilane", "cluster", "prewindow", "scratch", "shapes", "standins"} {
		b, err := os.ReadFile(filepath.Join("cluster", name+".sh"))
		if err != nil {
			t.Fatal(err)
		}
		scripts[name+".sh"] = string(b)
	}
	inGo, inScripts := readGoPackage(t, ".").stepFiles(), stepFilesOfScripts(scripts)
	for _, seen := range []struct {
		named map[string]string
		want  []string
	}{
		{inGo, []string{"meta.json", "effects.json", "merges.json", "final-metrics-*.log", "prewarm-*.json"}},
		{inScripts, []string{"pods-watch.events", "roster-sessions.json", "graphs-warm-*.json", "phase-rooms/open-docs.log", "after-hour.json"}},
	} {
		for _, name := range seen.want {
			if seen.named[name] == "" {
				t.Errorf("the sources no longer show the step file %s to this test, which would then miss a new one: it saw %v", name, seen.named)
			}
		}
		for name, source := range seen.named {
			if !stepFileDecided(name) {
				t.Errorf("%s names the step file %s, which is neither in stepFilesForLog nor in stepFilesKeptBack (step_files.go): "+
					"the first where it holds numbers and names of the run's own alone, else the second with what it holds", source, name)
			}
		}
	}
}

// TestANewStepFileIsSeenUndecided: a writer in the package and one in a script whose file has no decision
// yet are both seen.
func TestANewStepFileIsSeenUndecided(t *testing.T) {
	t.Parallel()
	pkg := goPackage{fset: token.NewFileSet(), consts: map[string]string{"poolFile": "search-pool.json"}}
	file, err := parser.ParseFile(pkg.fset, "searches.go", `package main
func write(cfg config) { writeJSONFile(filepath.Join(cfg.out, poolFile), nil, 0o644, nil) }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg.files = []*ast.File{file}
	inGo := pkg.stepFiles()
	inScripts := stepFilesOfScripts(map[string]string{"searches.sh": `POOL_FILE=search-words.txt
pool() {
  local dir=$RUN_DIR/steps/$1
  psql >"$dir/$POOL_FILE"
  runner_put "$dir/$POOL_FILE" "/work/steps/$1/pool-$2.tsv"
}
`})
	for name, named := range map[string]map[string]string{"search-pool.json": inGo, "search-words.txt": inScripts, "pool-*.tsv": inScripts} {
		if named[name] == "" || stepFileDecided(name) {
			t.Errorf("the new step file %s is seen: %v, and decided: %v; want it seen and not decided", name, named, stepFileDecided(name))
		}
	}
}
