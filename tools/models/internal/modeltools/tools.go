// Package modeltools resolves model checkers from Bazel runfiles.
package modeltools

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Tools requires the evaluator and Apalache in Quint's home because Quint may
// otherwise try to fetch them at runtime.
func Tools(java bool) (map[string]string, error) {
	variables := []string{"QUINT", "QUINT_HOME"}
	rows := [][2]string{{"QUINT_ROW", "QUINT_VERSION"}, {"QUINT_EVALUATOR_ROW", "QUINT_EVALUATOR_VERSION"}}
	if java {
		variables = append(variables, "JAVA_HOME")
		rows = append(rows, [2]string{"APALACHE_ROW", "APALACHE_VERSION"})
	}
	values := make(map[string]string, len(variables)+len(rows))
	for _, row := range rows {
		version, err := rowVersion(row[0])
		if err != nil {
			return nil, err
		}
		values[row[1]] = version
	}
	for _, key := range variables {
		path := os.Getenv(key)
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("declared model tools: %s must name an absolute runfiles path", key)
		}
		values[key] = path
	}
	files := []string{values["QUINT"], filepath.Join(values["QUINT_HOME"], "rust-evaluator-v"+values["QUINT_EVALUATOR_VERSION"], "quint_evaluator")}
	if java {
		files = append(files, filepath.Join(values["JAVA_HOME"], "bin", "java"),
			filepath.Join(values["QUINT_HOME"], "apalache-dist-"+values["APALACHE_VERSION"], "apalache", "lib", "apalache.jar"))
	}
	for _, file := range files {
		if !manifest.RegularFile(file) {
			return nil, fmt.Errorf("declared model tools: %s is not there", strconv.Quote(file))
		}
	}
	return values, nil
}

func rowVersion(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("declared model tools: %s is unset", variable)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("declared model tools: read %s: %w", variable, err)
	}
	fields := strings.Fields(string(text))
	if len(fields) != 3 {
		return "", fmt.Errorf("declared model tools: %s (%s) is no `<row> <version> <digest>` line", variable, strconv.Quote(path))
	}
	return fields[1], nil
}

// Lake and lean must come from the same toolchain. A host's lake may be an elan
// shim that downloads a toolchain on first use.
func Lake(path string) error {
	if !filepath.IsAbs(path) || filepath.Base(path) != "lake" {
		return fmt.Errorf("declared model tools: MODELS_LAKE must name an absolute path to lake")
	}
	for _, file := range []string{path, filepath.Join(filepath.Dir(path), "lean")} {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("declared model tools: %s is not executable", strconv.Quote(file))
		}
	}
	return nil
}
