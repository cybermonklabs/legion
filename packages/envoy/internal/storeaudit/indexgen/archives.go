package main

import (
	"fmt"
	"slices"
	"strings"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
)

type declaredArchive struct {
	ImportPath string `json:"importpath"`
	File       string `json:"file"`
	Export     string `json:"export"`
}

type manifestArchive struct {
	declaredArchive
	ImportMap    string            `json:"importmap"`
	Compile      string            `json:"compile"`
	Dependencies []declaredArchive `json:"dependencies"`
	Sources      []declaredFile    `json:"sources"`
}

func finishArchive(execroot string, declared declaredArchive) (audit.ArchiveDependency, error) {
	archive, err := audit.SHA256File(fromExecroot(execroot, declared.File))
	if err != nil {
		return audit.ArchiveDependency{}, err
	}
	export, err := audit.SHA256File(fromExecroot(execroot, declared.Export))
	if err != nil {
		return audit.ArchiveDependency{}, err
	}
	return audit.ArchiveDependency{ImportPath: declared.ImportPath, ArchiveSHA256: archive, ExportSHA256: export}, nil
}

func finishArchives(execroot string, declared []manifestArchive) ([]audit.BuildArchive, error) {
	archives := make([]audit.BuildArchive, 0, len(declared))
	for _, archive := range declared {
		if archive.Compile == "" {
			return nil, fmt.Errorf("archive %s has no final compile receipt", archive.ImportPath)
		}
		finished, err := finishArchive(execroot, archive.declaredArchive)
		if err != nil {
			return nil, err
		}
		dependencies := make([]audit.ArchiveDependency, len(archive.Dependencies))
		for i, dependency := range archive.Dependencies {
			if dependencies[i], err = finishArchive(execroot, dependency); err != nil {
				return nil, err
			}
		}
		sources, err := declaredInputs(execroot, archive.Sources)
		if err != nil {
			return nil, err
		}
		archives = append(archives, audit.BuildArchive{ImportPath: archive.ImportPath, ImportMap: archive.ImportMap,
			ArchiveSHA256: finished.ArchiveSHA256, ExportSHA256: finished.ExportSHA256, CompileSHA256: shaBytes([]byte(archive.Compile)),
			Dependencies: dependencies, Sources: sources})
	}
	slices.SortFunc(archives, func(a, b audit.BuildArchive) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	return archives, nil
}
