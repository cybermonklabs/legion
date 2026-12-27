package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/storeaudit/instrument"
)

type nativeConfig struct {
	Sources []declaredFile `json:"sources"`
}

func generateNative(output, configPath, execroot string) error {
	var config nativeConfig
	if err := decodeFile(configPath, &config); err != nil {
		return err
	}
	files := make([]instrument.File, 0, len(config.Sources))
	seen := map[string]bool{}
	for _, source := range config.Sources {
		if !localSource(source.Path) || filepath.Base(source.Path) != source.Path || !strings.HasSuffix(source.Path, ".go") || seen[source.Path] {
			return fmt.Errorf("invalid or repeated native source %q", source.Path)
		}
		seen[source.Path] = true
		data, err := os.ReadFile(fromExecroot(execroot, source.File))
		if err != nil {
			return err
		}
		files = append(files, instrument.File{Path: source.Path, Data: data})
	}
	observed, err := instrument.ObserveNative(files)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	slices.SortFunc(observed.Files, func(a, b instrument.File) int { return strings.Compare(a.Path, b.Path) })
	written := map[string]bool{}
	for _, file := range observed.Files {
		if !localSource(file.Path) || filepath.Base(file.Path) != file.Path || written[file.Path] {
			return fmt.Errorf("invalid or repeated generated native source %q", file.Path)
		}
		written[file.Path] = true
		if err := os.WriteFile(filepath.Join(output, file.Path), file.Data, 0o444); err != nil {
			return err
		}
	}
	for path := range seen {
		if !written[path] {
			return fmt.Errorf("native transform omitted source %s", path)
		}
	}
	mapping, err := json.Marshal(observed.Map)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, "native-map.json"), append(mapping, '\n'), 0o444)
}
