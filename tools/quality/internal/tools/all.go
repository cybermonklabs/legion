package tools

import (
	"fmt"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
)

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

var wholeTree = []string{census.Golangci, census.Tsc, census.Depcruise, census.Knip}

func WholeTree(name string) bool { return slices.Contains(wholeTree, name) }

var pinFiles = []string{
	"tools/quality/internal/tools/golangci.go",
	"tools/quality/internal/tools/sqruff.go",
	"tools/quality/internal/tools/shellcheck.go",
	"tools/quality/npm/package.json",
	"tools/quality/npm/bun.lock",
	".github/ci-tools.yaml",
	"bun.lock",
	".github/workflows/ci.yaml",
}

func PinFile(p string) bool { return slices.Contains(pinFiles, p) }
