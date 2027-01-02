package window

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// A Replace is a nats-server replace of go.mod: Old is the version on its left side, "" where it
// covers every version, and New the module it links in place of nats-server, whose Version is ""
// for a directory.
type Replace struct {
	Old string
	New module.Version
}

// A Head is what a head's files say of the nats-server Envoy links. Require is the release go.mod
// requires, Replaces its replaces of nats-server, and Replace the one that links another module in
// its place, nil where none applies. Release is the release Envoy links, which every rule of the
// window reads: under a replace, VERSION in the replacement's server/const.go, the cut's base, and
// otherwise Require without its v; "" under a replace by a directory, which names no cut.
type Head struct {
	Root     string
	Require  string
	Replaces []Replace
	Replace  *Replace
	Release  string
}

// ReadHead reads the head whose checkout is at root: its go.mod and, where that replaces
// nats-server with a module version, the server/const.go that constGo gives of that module. It
// refuses a go.mod that requires no nats-server, and a const.go that declares no release as its
// VERSION.
func ReadHead(root string, constGo func(module.Version) ([]byte, error)) (Head, error) {
	data, err := os.ReadFile(filepath.Join(root, ModuleFile))
	if err != nil {
		return Head{}, err
	}
	mod, err := modfile.Parse(ModuleFile, data, nil)
	if err != nil {
		return Head{}, err
	}
	h := Head{Root: root}
	for _, r := range mod.Require {
		if r.Mod.Path == NATSServer {
			h.Require = r.Mod.Version
		}
	}
	if h.Require == "" {
		return Head{}, fmt.Errorf("%s requires no %s", ModuleFile, NATSServer)
	}
	for _, r := range mod.Replace {
		if r.Old.Path != NATSServer {
			continue
		}
		replace := Replace{Old: r.Old.Version, New: r.New}
		h.Replaces = append(h.Replaces, replace)
		if replace.Old == h.Require || replace.Old == "" && h.Replace == nil {
			h.Replace = &replace
		}
	}
	switch {
	case h.Replace == nil:
		h.Release = strings.TrimPrefix(h.Require, "v")
	case h.Replace.New.Version != "":
		data, err := constGo(h.Replace.New)
		if err != nil {
			return Head{}, fmt.Errorf("read server/const.go of %s, which %s links in place of %s: %w", h.Replace.New, ModuleFile, NATSServer, err)
		}
		if h.Release, err = releaseOf(data); err != nil {
			return Head{}, fmt.Errorf("%s's server/const.go %w", h.Replace.New, err)
		}
	}
	return h, nil
}

func releaseOf(constGo []byte) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "const.go", constGo, parser.SkipObjectResolution)
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if name.Name != "VERSION" || i >= len(value.Values) {
					continue
				}
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return "", fmt.Errorf("declares a VERSION that is no string")
				}
				release, err := strconv.Unquote(literal.Value)
				if err != nil || !semver.IsValid("v"+release) {
					return "", fmt.Errorf("declares VERSION %s, which is no release version", literal.Value)
				}
				return release, nil
			}
		}
	}
	return "", fmt.Errorf("declares no VERSION")
}

// SourcesEnv names, for a Bazel test, the runfiles of nats-server's server package that a go_srcs
// gives whose external_importpaths names it: the files of the module the build links, at the
// version the head's go.mod pins, so the test reads no module cache. A run outside Bazel, which
// does not set it, reads the Go module cache.
const SourcesEnv = "LASTSEQFAULT_NATS_SERVER_SRCS"

// LinkedConstGo reads server/const.go of m, the module go.mod links in place of
// nats-server: under Bazel the runfile of SourcesEnv, outside this repository's own, that ends in
// server/const.go, and otherwise m's copy in the Go module cache, as go env GOMODCACHE names it,
// which a go test that links m has filled.
func LinkedConstGo(m module.Version) ([]byte, error) {
	if paths, ok := os.LookupEnv(SourcesEnv); ok {
		for _, p := range strings.Fields(paths) {
			if !strings.HasPrefix(p, "_main/") && strings.HasSuffix(p, "/server/const.go") {
				return os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(p)))
			}
		}
		return nil, fmt.Errorf("%s names no server/const.go of nats-server among its runfiles", SourcesEnv)
	}
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOMODCACHE, to find %s in the Go module cache: %w", m, err)
	}
	dir, err := module.EscapePath(m.Path)
	if err != nil {
		return nil, err
	}
	version, err := module.EscapeVersion(m.Version)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), dir+"@"+version, "server", "const.go"))
}
