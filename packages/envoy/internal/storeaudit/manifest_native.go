package storeaudit

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

const nativePackage = "github.com/nats-io/nats.go"

// ArchiveDependency is a finished native archive that an importer was compiled against: the export
// data the compiler read, and the archive of the same compile, which the linker takes.
type ArchiveDependency struct {
	ImportPath    string `json:"importpath"`
	ArchiveSHA256 string `json:"archive_sha256"`
	ExportSHA256  string `json:"export_sha256"`
}

// BuildArchive binds the finished archive of the pinned NATS package, or of an external package that
// imports it, to its selected sources, its compile receipt and the native archives among its direct
// dependencies, in the receipt's order.
type BuildArchive struct {
	ImportPath    string              `json:"importpath"`
	ImportMap     string              `json:"importmap"`
	ArchiveSHA256 string              `json:"archive_sha256"`
	ExportSHA256  string              `json:"export_sha256"`
	CompileSHA256 string              `json:"compile_sha256"`
	Dependencies  []ArchiveDependency `json:"dependencies"`
	Sources       []BuildInput        `json:"sources"`
}

type nativeCompile struct {
	ImportPath string   `json:"importpath"`
	ImportMap  string   `json:"importmap"`
	Sources    []string `json:"srcs"`
	Embedded   []string `json:"embedsrcs"`
	Deps       []struct {
		ImportPath string `json:"importpath"`
	} `json:"deps"`
	Mode struct {
		Pure   bool     `json:"pure"`
		Race   bool     `json:"race"`
		GOOS   string   `json:"goos"`
		GOARCH string   `json:"goarch"`
		Tags   []string `json:"tags"`
	} `json:"mode"`

	native []string
}

func nativeCompiles(build Build, options LinkOptions, receipts []string) ([]nativeCompile, error) {
	compiles := make([]nativeCompile, len(receipts))
	native := make(map[string]bool, len(receipts))
	previous := ""
	for i, receipt := range receipts {
		compile := &compiles[i]
		if err := json.Unmarshal([]byte(receipt), compile); err != nil {
			return nil, fmt.Errorf("decode a native compile receipt of the %s build: %w", build, err)
		}
		mode := compile.Mode
		switch {
		case compile.ImportPath <= previous:
			return nil, fmt.Errorf("the %s build's native compile receipts are not sorted, or name %q twice", build, compile.ImportPath)
		case compile.ImportMap == "" || len(compile.Sources) == 0:
			return nil, fmt.Errorf("the %s build's compile receipt of %s is incomplete", build, compile.ImportPath)
		case strings.HasPrefix(compile.ImportPath, "github.com/sjawhar/envoy/"):
			return nil, fmt.Errorf("the %s build's native compile receipts hold the module package %s", build, compile.ImportPath)
		case mode.Pure != (options.Pure == "on") || mode.Race != options.Race || mode.GOOS != options.GOOS || mode.GOARCH != options.GOARCH || !slices.Equal(mode.Tags, options.GoTags):
			return nil, fmt.Errorf("the %s build's compile receipt of %s has another mode than its binary", build, compile.ImportPath)
		}
		previous = compile.ImportPath
		native[compile.ImportPath] = true
	}
	if !native[nativePackage] {
		return nil, fmt.Errorf("the %s build has no compile receipt of %s", build, nativePackage)
	}
	for i := range compiles {
		compile := &compiles[i]
		for _, dependency := range compile.Deps {
			if native[dependency.ImportPath] {
				compile.native = append(compile.native, dependency.ImportPath)
			}
		}
		if (len(compile.native) == 0) != (compile.ImportPath == nativePackage) {
			return nil, fmt.Errorf("the %s build's compile receipt of %s has the native dependencies %q", build, compile.ImportPath, compile.native)
		}
	}
	return compiles, nil
}

func inputDigest(inputs []BuildInput, name string) string {
	at, found := slices.BinarySearchFunc(inputs, name, func(input BuildInput, name string) int { return strings.Compare(input.Path, name) })
	if !found {
		return ""
	}
	return inputs[at].SHA256
}

func checkNativeArchives(inputs BuildInputs, root BuildRootInput, build Build, archives []BuildArchive) error {
	options, receipts := root.Original, root.OriginalImporters
	if build == Tagged {
		options, receipts = root.Tagged, root.TaggedImporters
	}
	compiles, err := nativeCompiles(build, options, receipts)
	if err != nil {
		return err
	}
	if len(archives) != len(compiles) {
		return fmt.Errorf("the %s build finishes %d native archives of its %d", build, len(archives), len(compiles))
	}
	finished := make(map[string]ArchiveDependency, len(archives))
	for i, archive := range archives {
		compile := compiles[i]
		switch {
		case archive.ImportPath != compile.ImportPath || archive.ImportMap != compile.ImportMap:
			return fmt.Errorf("the %s build finishes the native archive %q as %q where its inputs name %s as %s", build, archive.ImportPath, archive.ImportMap, compile.ImportPath, compile.ImportMap)
		case !validSHA256(archive.ArchiveSHA256) || !validSHA256(archive.ExportSHA256):
			return fmt.Errorf("the %s build's archive of %s lacks the digest of a finished artifact", build, archive.ImportPath)
		case archive.CompileSHA256 != sha256Bytes([]byte(receipts[i])):
			return fmt.Errorf("the %s build compiled %s otherwise than its inputs' receipt", build, archive.ImportPath)
		}
		finished[archive.ImportPath] = ArchiveDependency{ImportPath: archive.ImportPath, ArchiveSHA256: archive.ArchiveSHA256, ExportSHA256: archive.ExportSHA256}
	}
	for i, archive := range archives {
		if len(archive.Dependencies) != len(compiles[i].native) {
			return fmt.Errorf("the %s build's archive of %s names %d native dependencies of its %d", build, archive.ImportPath, len(archive.Dependencies), len(compiles[i].native))
		}
		for j, dependency := range compiles[i].native {
			if archive.Dependencies[j] != finished[dependency] {
				return fmt.Errorf("the %s build compiled %s against another archive of %s than it selects", build, archive.ImportPath, dependency)
			}
		}
		if err := checkNativeSources(inputs, build, compiles[i], archive.Sources); err != nil {
			return err
		}
	}
	return nil
}

func checkNativeSources(inputs BuildInputs, build Build, compile nativeCompile, sources []BuildInput) error {
	if err := checkInputs(string(build)+" archive "+compile.ImportPath, sources); err != nil {
		return err
	}
	declared, name := inputs.Tools, func(source string) string { return source }
	prefix := "original/"
	if build == Tagged {
		prefix = "observed/"
	}
	if compile.ImportPath == nativePackage {
		declared, name = inputs.Native, func(source string) string { return prefix + path.Base(source) }
	}
	wanted := make(map[string]string, len(sources))
	for _, names := range [][]string{compile.Sources, compile.Embedded} {
		for _, source := range names {
			wanted[name(source)] = inputDigest(declared, name(source))
		}
	}
	if compile.ImportPath == nativePackage {
		for _, input := range inputs.Native {
			if _, compiled := wanted[input.Path]; !compiled && strings.HasPrefix(input.Path, prefix) && strings.HasSuffix(input.Path, ".go") {
				return fmt.Errorf("the %s NATS archive omits native source %s", build, input.Path)
			}
		}
	}
	for _, source := range sources {
		if wanted[name(source.Path)] != source.SHA256 {
			return fmt.Errorf("the %s archive of %s selects an unbound source %s", build, compile.ImportPath, source.Path)
		}
		delete(wanted, name(source.Path))
	}
	if len(wanted) != 0 {
		return fmt.Errorf("the %s archive of %s omits %d sources of its compile receipt", build, compile.ImportPath, len(wanted))
	}
	return nil
}
