package contractsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// toolchainKeys are the go env values that decide what a build compiles.
var toolchainKeys = []string{"GOVERSION", "GOROOT", "GOTOOLDIR", "GOOS", "GOARCH", "CGO_ENABLED",
	"GOAMD64", "GOARM64", "GOEXPERIMENT", "GOFLAGS", "GOWORK", "GOTOOLCHAIN", "CC", "CXX"}

// buildEnv is the environment of the earlier build. A go.work above the root would resolve the
// tree's dependencies by the checkout's versions, and a newer toolchain would compile another build.
func buildEnv(build BuildSelection) []string {
	cgo := "0"
	if build.CGO {
		cgo = "1"
	}
	return append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOTOOLCHAIN=local",
		"GOOS="+build.GOOS, "GOARCH="+build.GOARCH, "CGO_ENABLED="+cgo)
}

// readToolchain reports the go env of the build and the digest of the tools and headers that
// compile it.
func readToolchain(ctx context.Context, root string, build BuildSelection) (map[string]string, string, error) {
	command := exec.CommandContext(ctx, "go", append([]string{"env", "-json"}, toolchainKeys...)...)
	command.Dir = ModuleRoot(root)
	command.Env = buildEnv(build)
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, "", fmt.Errorf("go env: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, "", fmt.Errorf("go env: %w", err)
	}
	env := map[string]string{}
	if err := json.Unmarshal(output, &env); err != nil {
		return nil, "", fmt.Errorf("decode go env: %w", err)
	}
	tools := []string{
		filepath.Join(env["GOROOT"], "bin", "go"),
		filepath.Join(env["GOTOOLDIR"], "compile"),
		filepath.Join(env["GOTOOLDIR"], "asm"),
	}
	headers, err := filepath.Glob(filepath.Join(env["GOROOT"], "pkg", "include", "*.h"))
	if err != nil {
		return nil, "", err
	}
	digest := sha256.New()
	encoded, err := json.Marshal(env)
	if err != nil {
		return nil, "", err
	}
	digest.Write(encoded)
	for _, file := range append(tools, headers...) {
		sum, err := fileDigest(file)
		if err != nil {
			return nil, "", fmt.Errorf("read toolchain: %w", err)
		}
		fmt.Fprintf(digest, "\n%q %s", filepath.Base(file), sum)
	}
	return env, hex.EncodeToString(digest.Sum(nil)), nil
}

func fileDigest(name string) (string, error) {
	file, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func loadPackages(ctx context.Context, root string, build BuildSelection, mode packages.LoadMode, parse parseFile) ([]*packages.Package, error) {
	loaded, err := packages.Load(&packages.Config{
		Context:    ctx,
		Dir:        ModuleRoot(root),
		BuildFlags: []string{"-mod=readonly", "-tags=" + strings.Join(build.Tags, ",")},
		Env:        buildEnv(build),
		Mode:       mode,
		ParseFile:  parse,
	}, build.Patterns...)
	if err != nil {
		return nil, err
	}
	var failures []error
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		for _, failure := range pkg.Errors {
			failures = append(failures, fmt.Errorf("%s: %w", pkg.PkgPath, failure))
		}
	})
	if len(loaded) == 0 {
		failures = append(failures, fmt.Errorf("%q name no package", build.Patterns))
	}
	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	return loaded, nil
}

// closureMode is what closure reads of each package.
const closureMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedEmbedFiles | packages.NeedImports | packages.NeedDeps | packages.NeedModule

// closure reads every file the selected packages and their dependencies build from, keyed by an
// identity that does not depend on where the trees are checked out.
func closure(root, goroot string, loaded []*packages.Package) (map[string]string, string, error) {
	files := map[string]string{}
	var metadata []string
	var failures []error
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		line := []string{pkg.PkgPath}
		if pkg.Module != nil {
			module := pkg.Module
			if module.Replace != nil {
				module = module.Replace
			}
			line = append(line, pkg.Module.Path, pkg.Module.Version, module.Version, module.GoVersion)
		}
		imports := make([]string, 0, len(pkg.Imports))
		for path := range pkg.Imports {
			imports = append(imports, path)
		}
		slices.Sort(imports)
		metadata = append(metadata, strings.Join(append(line, imports...), " "))
		generated := 0
		for _, file := range sortedUnique(slices.Concat(pkg.GoFiles, pkg.CompiledGoFiles, pkg.OtherFiles, pkg.EmbedFiles)) {
			identity, ok := sourceIdentity(root, goroot, pkg, file)
			if !ok {
				identity = fmt.Sprintf("generated/%s/%d", pkg.PkgPath, generated)
				generated++
			}
			sum, err := fileDigest(file)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", pkg.PkgPath, err))
				continue
			}
			files[identity] = sum
		}
	})
	if err := errors.Join(failures...); err != nil {
		return nil, "", err
	}
	slices.Sort(metadata)
	identities := make([]string, 0, len(files))
	for identity := range files {
		identities = append(identities, identity)
	}
	slices.Sort(identities)
	digest := sha256.New()
	for _, line := range metadata {
		fmt.Fprintf(digest, "%q\n", line)
	}
	for _, identity := range identities {
		fmt.Fprintf(digest, "%q %s\n", identity, files[identity])
	}
	return files, hex.EncodeToString(digest.Sum(nil)), nil
}

// sourceIdentity names a file under the toolchain, the tree, or the module that supplies it. A
// local replacement outside the tree has no version, so its module path names it.
func sourceIdentity(root, goroot string, pkg *packages.Package, file string) (string, bool) {
	within := func(dir, prefix string) (string, bool) {
		relative, err := filepath.Rel(dir, file)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", false
		}
		return prefix + filepath.ToSlash(relative), true
	}
	if pkg.Module == nil {
		return within(goroot, "goroot/")
	}
	module := pkg.Module
	if module.Replace != nil {
		module = module.Replace
	}
	if pkg.Module.Main {
		return within(root, "root/")
	}
	return within(module.Dir, "module/"+pkg.Module.Path+"@"+module.Version+"/")
}
