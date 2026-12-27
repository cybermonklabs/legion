package main

import (
	"fmt"
	"slices"
	"strings"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
)

type manifestArchive struct {
	ImportPath string         `json:"importpath"`
	ImportMap  string         `json:"importmap"`
	File       string         `json:"file"`
	Compile    string         `json:"compile"`
	Sources    []declaredFile `json:"sources"`
}

func finishArchives(execroot string, declared []manifestArchive) ([]audit.BuildArchive, error) {
	archives := make([]audit.BuildArchive, 0, len(declared))
	for _, archive := range declared {
		if archive.Compile == "" {
			return nil, fmt.Errorf("archive %s has no final compile receipt", archive.ImportPath)
		}
		digest, err := audit.SHA256File(fromExecroot(execroot, archive.File))
		if err != nil {
			return nil, err
		}
		sources, err := declaredInputs(execroot, archive.Sources)
		if err != nil {
			return nil, err
		}
		archives = append(archives, audit.BuildArchive{ImportPath: archive.ImportPath, ImportMap: archive.ImportMap,
			ArchiveSHA256: digest, CompileSHA256: shaBytes([]byte(archive.Compile)), Sources: sources})
	}
	slices.SortFunc(archives, func(a, b audit.BuildArchive) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	return archives, nil
}
