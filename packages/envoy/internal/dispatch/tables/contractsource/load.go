package contractsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

var fullRevision = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

var moduleFiles = map[string]bool{"go.mod": true, "go.sum": true, "go.work": true, "go.work.sum": true}

func computeInputs(ctx context.Context, root, revision string, build BuildSelection) (Inputs, []*packages.Package, error) {
	inputs := Inputs{Revision: revision, Analyzer: AnalyzerVersion, Build: build}
	if !fullRevision.MatchString(revision) {
		return Inputs{}, nil, fmt.Errorf("revision %q is not a full lower-case commit id", revision)
	}
	if build.GOOS == "" || build.GOARCH == "" {
		return Inputs{}, nil, errors.New("build selection names no GOOS or no GOARCH")
	}
	files, err := RepositoryFiles(os.DirFS(root))
	if err != nil {
		return Inputs{}, nil, fmt.Errorf("read the tree of %s: %w", revision, err)
	}
	inputs.SourceDigest, inputs.DependencyDigest = sourceDigests(files)
	inputs.ToolchainEnv, inputs.ToolchainDigest, err = readToolchain(ctx, root, build)
	if err != nil {
		return Inputs{}, nil, err
	}
	inputs.GoVersion = inputs.ToolchainEnv["GOVERSION"]
	selected, err := loadPackages(ctx, root, build, closureMode, nil)
	if err != nil {
		return Inputs{}, nil, fmt.Errorf("read dependency inputs: %w", err)
	}
	_, inputs.ClosureDigest, err = closure(root, inputs.ToolchainEnv["GOROOT"], selected)
	if err != nil {
		return Inputs{}, nil, fmt.Errorf("read dependency inputs: %w", err)
	}
	inputs.BuildDigest, err = buildDigest(build, inputs.GoVersion)
	return inputs, selected, err
}

func buildDigest(build BuildSelection, goVersion string) (string, error) {
	encoded, err := json.Marshal(struct {
		Build BuildSelection
		Go    string
	}{build, goVersion})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// Load type-checks the packages that a build of one revision selects, with that tree's own module files,
// and builds their SSA. It binds them to the tree, the dependencies and the toolchain that it read, and
// refuses a package that does not type-check, whose sites a summary would leave out.
func Load(ctx context.Context, root, revision string, build BuildSelection) (*Program, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	build.Tags, build.Patterns = slices.Clone(build.Tags), slices.Clone(build.Patterns)
	if len(build.Patterns) == 0 {
		build.Patterns = []string{"./..."}
	}
	inputs, selected, err := computeInputs(ctx, root, revision, build)
	if err != nil {
		return nil, err
	}
	loaded, err := loadPackages(ctx, root, build, closureMode|packages.NeedTypes|packages.NeedTypesSizes|packages.NeedSyntax|packages.NeedTypesInfo, withoutBodies(selected))
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", revision, err)
	}
	sourceFiles, closureDigest, err := closure(root, inputs.ToolchainEnv["GOROOT"], loaded)
	if err != nil {
		return nil, err
	}
	if closureDigest != inputs.ClosureDigest {
		return nil, fmt.Errorf("closure_digest changed while loading %s", revision)
	}
	program, built := ssautil.AllPackages(loaded, ssa.InstantiateGenerics|ssa.GlobalDebug)
	for i, pkg := range built {
		if pkg == nil {
			return nil, fmt.Errorf("load %s: no SSA for %s", revision, loaded[i].PkgPath)
		}
	}
	program.Build()
	return &Program{
		SSA: program, Packages: built, SourcePackages: loaded, Inputs: inputs, Root: root,
		SourceFiles: sourceFiles, ToolchainRoot: inputs.ToolchainEnv["GOROOT"],
	}, nil
}
