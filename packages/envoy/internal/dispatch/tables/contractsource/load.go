package contractsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// ComputeInputs binds a source tree and its selected dependency closure to the toolchain that reads it.
func ComputeInputs(root, revision string, build BuildSelection) (Inputs, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return Inputs{}, err
	}
	build.Tags = slices.Clone(build.Tags)
	build.Patterns = slices.Clone(build.Patterns)
	if len(build.Patterns) == 0 {
		build.Patterns = []string{"./..."}
	}
	inputs := Inputs{Revision: revision, Analyzer: AnalyzerVersion, Build: build}
	if !fullRevision.MatchString(revision) {
		return Inputs{}, fmt.Errorf("revision %q is not a full lower-case commit id", revision)
	}
	if build.GOOS == "" || build.GOARCH == "" {
		return Inputs{}, errors.New("build selection names no GOOS or no GOARCH")
	}
	source, dependencies := sha256.New(), sha256.New()
	err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file, so its content is not bound to the revision", name)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		digest := source
		if moduleFiles[name] {
			digest = dependencies
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(digest, "%q %x\n", name, sum)
		return nil
	})
	if err != nil {
		return Inputs{}, fmt.Errorf("read the tree of %s: %w", revision, err)
	}
	toolchainEnv, toolchainDigest, err := readToolchain(context.Background(), root, build)
	if err != nil {
		return Inputs{}, err
	}
	inputs.GoVersion = toolchainEnv["GOVERSION"]
	inputs.ToolchainEnv = toolchainEnv
	inputs.ToolchainDigest = toolchainDigest
	selected, err := loadPackages(context.Background(), root, build, closureMode)
	if err != nil {
		return Inputs{}, fmt.Errorf("read dependency inputs: %w", err)
	}
	_, inputs.ClosureDigest, err = closure(root, toolchainEnv["GOROOT"], selected)
	if err != nil {
		return Inputs{}, fmt.Errorf("read dependency inputs: %w", err)
	}
	encoded, err := json.Marshal(struct {
		Build BuildSelection
		Go    string
	}{build, inputs.GoVersion})
	if err != nil {
		return Inputs{}, err
	}
	selection := sha256.Sum256(encoded)
	inputs.SourceDigest = hex.EncodeToString(source.Sum(nil))
	inputs.DependencyDigest = hex.EncodeToString(dependencies.Sum(nil))
	inputs.BuildDigest = hex.EncodeToString(selection[:])
	return inputs, nil
}

func (declared Inputs) verify(root string) error {
	if declared.Analyzer != AnalyzerVersion {
		return fmt.Errorf("analyzer %q made these inputs; this one is %q", declared.Analyzer, AnalyzerVersion)
	}
	actual, err := ComputeInputs(root, declared.Revision, declared.Build)
	if err != nil {
		return err
	}
	for _, field := range []struct{ name, declared, actual string }{
		{"source_digest", declared.SourceDigest, actual.SourceDigest},
		{"dependency_digest", declared.DependencyDigest, actual.DependencyDigest},
		{"build_digest", declared.BuildDigest, actual.BuildDigest},
		{"closure_digest", declared.ClosureDigest, actual.ClosureDigest},
		{"toolchain_digest", declared.ToolchainDigest, actual.ToolchainDigest},
		{"go_version", declared.GoVersion, actual.GoVersion},
	} {
		if field.declared != field.actual {
			return fmt.Errorf("%s of %s is %s; the tree read has %s", field.name, declared.Revision, field.declared, field.actual)
		}
	}
	if !maps.Equal(declared.ToolchainEnv, actual.ToolchainEnv) {
		return fmt.Errorf("toolchain_env differs from the declared build")
	}
	return nil
}

// Load type-checks the packages that patterns name in the tree at root, with that tree's own module
// files, and builds their SSA. It refuses a tree that is not the one inputs names, and a package
// that does not type-check, whose sites a summary would leave out.
func Load(ctx context.Context, root string, inputs Inputs, patterns ...string) (*Program, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := inputs.verify(root); err != nil {
		return nil, err
	}
	if !slices.Equal(patterns, inputs.Build.Patterns) {
		return nil, fmt.Errorf("package selection %q differs from declared selection %q", patterns, inputs.Build.Patterns)
	}
	loaded, err := loadPackages(ctx, root, inputs.Build, closureMode|packages.NeedTypes|packages.NeedTypesSizes|packages.NeedSyntax|packages.NeedTypesInfo)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", inputs.Revision, err)
	}
	sourceFiles, closureDigest, err := closure(root, inputs.ToolchainEnv["GOROOT"], loaded)
	if err != nil {
		return nil, err
	}
	if closureDigest != inputs.ClosureDigest {
		return nil, fmt.Errorf("closure_digest changed while loading %s", inputs.Revision)
	}
	program, built := ssautil.AllPackages(loaded, ssa.InstantiateGenerics|ssa.GlobalDebug)
	for i, pkg := range built {
		if pkg == nil {
			return nil, fmt.Errorf("load %s: no SSA for %s", inputs.Revision, loaded[i].PkgPath)
		}
	}
	program.Build()
	return &Program{
		SSA: program, Packages: built, SourcePackages: loaded, Inputs: inputs, Root: root,
		SourceFiles: sourceFiles, ToolchainRoot: inputs.ToolchainEnv["GOROOT"],
	}, nil
}
