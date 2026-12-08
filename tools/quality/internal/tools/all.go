package tools

import (
	"fmt"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
)

// All returns the report's tools in the summary's order, census.ToolNames: each adapter is found
// by its own Name, so neither the order nor a name is written twice. A census tool with no
// adapter, or an adapter of no census tool, is a defect of this package, and All panics naming it.
func All() []run.Tool {
	adapters := map[string]run.Tool{}
	for _, t := range []run.Tool{NewGolangci(), NewTsc(), NewDepcruise(), NewKnip(), NewShellCheck(), NewSqruff(), NewRyl(), NewMarkdownlint()} {
		adapters[t.Name()] = t
	}
	all := make([]run.Tool, 0, len(census.ToolNames))
	for _, name := range census.ToolNames {
		t, ok := adapters[name]
		if !ok {
			panic(fmt.Sprintf("tools: no adapter for the census tool %s", name))
		}
		all = append(all, t)
		delete(adapters, name)
	}
	if len(adapters) > 0 {
		panic(fmt.Sprintf("tools: the adapters %v are no tools of census.ToolNames", slices.Sorted(maps.Keys(adapters))))
	}
	return all
}

// wholeTree names the tools that read a whole tree.
var wholeTree = []string{census.Golangci, census.Tsc, census.Depcruise, census.Knip}

// WholeTree reports whether the tool named name reads a whole tree: it needs the base worktree,
// and the report's busy limit sheds it.
func WholeTree(name string) bool { return slices.Contains(wholeTree, name) }

// pinFiles are the files that hold a tool's pin. go.work's go line is the Go the lint job's
// setup-bazel puts on PATH, which builds golangci-lint and which golangci-lint reads the code with.
var pinFiles = []string{
	"tools/quality/internal/tools/golangci.go",
	"tools/quality/internal/tools/sqruff.go",
	"tools/quality/internal/tools/shellcheck.go",
	"tools/quality/npm/package.json",
	"tools/quality/npm/bun.lock",
	".github/ci-images.yaml",
	"bun.lock",
	"go.work",
}

// PinFile reports whether the repository path p holds a tool's pin: a change to it changes what
// the counts mean, so the summary names it.
func PinFile(p string) bool { return slices.Contains(pinFiles, p) }
