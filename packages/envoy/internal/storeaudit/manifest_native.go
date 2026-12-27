package storeaudit

import (
	"fmt"
	"path"
	"strings"
)

const nativePackage = "github.com/nats-io/nats.go"

// BuildArchive binds a final native reverse importer's selected source and compiled archive.
type BuildArchive struct {
	ImportPath    string       `json:"importpath"`
	ImportMap     string       `json:"importmap"`
	ArchiveSHA256 string       `json:"archive_sha256"`
	CompileSHA256 string       `json:"compile_sha256"`
	Sources       []BuildInput `json:"sources"`
}

func checkNativeArchives(inputs BuildInputs, build Build, archives []BuildArchive) error {
	native := make(map[string]string, len(inputs.Native))
	for _, input := range inputs.Native {
		native[input.Path] = input.SHA256
	}
	original := make(map[string]string, len(inputs.Tools))
	for _, input := range inputs.Tools {
		original[input.Path] = input.SHA256
	}
	previous, roots := "", 0
	for _, archive := range archives {
		if archive.ImportPath <= previous || archive.ImportMap == "" || !validSHA256(archive.ArchiveSHA256) || !validSHA256(archive.CompileSHA256) {
			return fmt.Errorf("the %s native archive selection is incomplete or repeated: %s", build, archive.ImportPath)
		}
		previous = archive.ImportPath
		if err := checkInputs(string(build)+" archive "+archive.ImportPath, archive.Sources); err != nil {
			return err
		}
		if archive.ImportPath == nativePackage {
			roots++
			prefix := "original/"
			if build == Tagged {
				prefix = "observed/"
			}
			seen := map[string]bool{}
			for _, source := range archive.Sources {
				name := prefix + path.Base(source.Path)
				if seen[name] || native[name] != source.SHA256 {
					return fmt.Errorf("the %s NATS archive selects an unbound source %s", build, source.Path)
				}
				seen[name] = true
			}
			for name := range native {
				if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".go") && !seen[name] {
					return fmt.Errorf("the %s NATS archive omits native source %s", build, name)
				}
			}
			continue
		}
		if strings.HasPrefix(archive.ImportPath, "github.com/sjawhar/envoy/") {
			return fmt.Errorf("the native external-importer receipt contains module package %s", archive.ImportPath)
		}
		for _, source := range archive.Sources {
			if original[source.Path] != source.SHA256 {
				return fmt.Errorf("the %s external importer %s selects non-original source %s", build, archive.ImportPath, source.Path)
			}
		}
	}
	if roots != 1 {
		return fmt.Errorf("the %s build selects %d NATS root archives, need one", build, roots)
	}
	return nil
}
