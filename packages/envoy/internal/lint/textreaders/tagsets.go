package textreaders

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The names a build constraint may use that are no tag a linux tag set chooses, as
// .github/scripts/go_build_tags.py reads them (NOT_TAGS, and its platform names): what a linux
// build of the toolchain makes each, and the platforms' names. Change NOT_TAGS and linuxNames
// together.
var (
	linuxNames = map[string]bool{"linux": true, "unix": true, "cgo": true, "gc": true,
		"gccgo": false, "race": false, "msan": false, "asan": false, "ignore": false, "boringcrypto": false, "odatrace": false}
	knownOS = map[string]bool{"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true, "hurd": true,
		"illumos": true, "ios": true, "js": true, "linux": true, "nacl": true, "netbsd": true, "openbsd": true, "plan9": true,
		"solaris": true, "wasip1": true, "windows": true, "zos": true}
	knownArch = map[string]bool{"386": true, "amd64": true, "amd64p32": true, "arm": true, "armbe": true, "arm64": true,
		"arm64be": true, "loong64": true, "mips": true, "mipsle": true, "mips64": true, "mips64le": true, "mips64p32": true,
		"mips64p32le": true, "ppc": true, "ppc64": true, "ppc64le": true, "riscv": true, "riscv64": true, "s390": true,
		"s390x": true, "sparc": true, "sparc64": true, "wasm": true}
)

// builtBySomeSet reports whether a linux tag set compiles the Go file at name, whose syntax is file,
// on goarch, the architecture the vet runs on (natively, so each run reads every file once), with a
// toolchain whose release tags (go1.1 to its own version) are releaseTags: whether its name's GOOS
// and GOARCH, if it has them, are linux and goarch, and its build constraint holds under some
// choice of the tags it names. go_build_tags.py's sets compile between them every file that some
// choice of tags compiles; a file another architecture alone compiles, or a later toolchain, is
// read by its syntax here.
func builtBySomeSet(name string, file *ast.File, goarch string, releaseTags []string) bool {
	parts := strings.Split(strings.TrimSuffix(strings.TrimSuffix(filepath.Base(name), ".go"), "_test"), "_")
	var goos, fileArch string
	if n := len(parts); n >= 2 && knownArch[parts[n-1]] {
		fileArch = parts[n-1]
		if n >= 3 && knownOS[parts[n-2]] {
			goos = parts[n-2]
		}
	} else if n >= 2 && knownOS[parts[n-1]] {
		goos = parts[n-1]
	}
	if goos != "" && goos != "linux" || fileArch != "" && fileArch != goarch {
		return false
	}
	var expression constraint.Expr
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			if constraint.IsGoBuild(comment.Text) {
				expression, _ = constraint.Parse(comment.Text)
			}
		}
	}
	var tags []string
	var collect func(constraint.Expr)
	collect = func(expression constraint.Expr) {
		switch expression := expression.(type) {
		case *constraint.AndExpr:
			collect(expression.X)
			collect(expression.Y)
		case *constraint.OrExpr:
			collect(expression.X)
			collect(expression.Y)
		case *constraint.NotExpr:
			collect(expression.X)
		case *constraint.TagExpr:
			name := expression.Tag
			_, fixed := linuxNames[name]
			if !fixed && !knownOS[name] && !knownArch[name] && !strings.HasPrefix(name, "go1.") && !strings.HasPrefix(name, "goexperiment.") && !slices.Contains(tags, name) {
				tags = append(tags, name)
			}
		}
	}
	if expression != nil {
		collect(expression)
	}
	for choice := range 1 << len(tags) {
		holds := expression == nil || expression.Eval(func(name string) bool {
			if value, fixed := linuxNames[name]; fixed {
				return value
			}
			if index := slices.Index(tags, name); index >= 0 {
				return choice&(1<<index) != 0
			}
			return name == goarch || slices.Contains(releaseTags, name)
		})
		if holds {
			return true
		}
	}
	return false
}

// passless is each Go file under root, the module's directory, that no pass reads, parsed into
// fset with its path within the module: those of a directory none of whose Go files a linux tag set
// compiles (builtBySomeSet), so that neither go vet nor nogo makes a pass of its package, and its
// files are read by their syntax alone. The directories go skips (testdata, vendor, a name that
// starts with . or _) and another module's (one that holds a go.mod) hold none.
func passless(fset *token.FileSet, root, goarch string, releaseTags []string) ([]heldFile, error) {
	var held []heldFile
	var walk func(directory string) error
	walk = func(directory string) error {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		var names []string
		for _, entry := range entries {
			name := entry.Name()
			switch {
			case entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"):
			case name == "go.mod" && directory != root:
				return nil
			case strings.HasSuffix(name, ".go"):
				names = append(names, filepath.Join(directory, name))
			}
		}
		files, err := unbuilt(fset, root, names, goarch, releaseTags)
		if err != nil {
			return err
		}
		held = append(held, files...)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() && name != "testdata" && name != "vendor" && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
				if err := walk(filepath.Join(directory, name)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(root)
	return held, err
}

// unbuilt is names, the Go files of one directory under root, parsed into fset, where no linux tag
// set compiles any of them, and none where one compiles some: the header alone of each decides it.
func unbuilt(fset *token.FileSet, root string, names []string, goarch string, releaseTags []string) ([]heldFile, error) {
	for _, name := range names {
		header, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if builtBySomeSet(name, header, goarch, releaseTags) {
			return nil, nil
		}
	}
	held := make([]heldFile, 0, len(names))
	for _, name := range names {
		file, err := parser.ParseFile(fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		within, err := filepath.Rel(root, name)
		if err != nil {
			return nil, err
		}
		held = append(held, heldFile{file, filepath.ToSlash(within), nil})
	}
	return held, nil
}
