package modeltools

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// DeclaredEnv names a caller that already holds the pinned tools, as a Bazel test that names
// bazel/tools/defs.bzl's quint or quint_java tool does. Set to 1, the installer does not run: the
// settings are the tools the environment names, the quint first on PATH, QUINT_HOME and, with Java,
// JAVA_HOME, at the versions the rows of .github/ci-tools.yaml pin, and each tool must be where the
// installer would put it.
const DeclaredEnv = "MODELS_DECLARED_TOOLS"

// declared returns the settings of the tools the environment names, in the order the installer
// prints them. It checks that each is where the installer lays it out: the evaluator at
// QUINT_HOME/rust-evaluator-v<version>/quint_evaluator and, with Java, Apalache under
// QUINT_HOME/apalache-dist-<version>/apalache and java at JAVA_HOME/bin/java. A missing tool is an
// error, never a download.
func declared(root string, java bool) (map[string]string, []string, error) {
	rows := []string{"quint", "quint-evaluator"}
	if java {
		rows = append(rows, "apalache")
	}
	pins, err := readPins(filepath.Join(root, manifest.ToolRows), rows)
	if err != nil {
		return nil, nil, err
	}
	quint, err := exec.LookPath("quint")
	if err != nil {
		return nil, nil, fmt.Errorf("%s=1, and PATH holds no quint: %w", DeclaredEnv, err)
	}
	if quint, err = filepath.Abs(quint); err != nil {
		return nil, nil, err
	}
	home, err := declaredDir("QUINT_HOME")
	if err != nil {
		return nil, nil, err
	}
	values := map[string]string{
		"QUINT": quint, "QUINT_VERSION": pins["quint"], "QUINT_HOME": home, "QUINT_EVALUATOR_VERSION": pins["quint-evaluator"],
	}
	order := []string{"QUINT", "QUINT_VERSION", "QUINT_HOME", "QUINT_EVALUATOR_VERSION"}
	executables := []string{filepath.Join(home, "rust-evaluator-v"+pins["quint-evaluator"], "quint_evaluator")}
	var files []string
	if java {
		javaHome, err := declaredDir("JAVA_HOME")
		if err != nil {
			return nil, nil, err
		}
		values["JAVA_HOME"], values["APALACHE_VERSION"] = javaHome, pins["apalache"]
		order = append(order, "JAVA_HOME", "APALACHE_VERSION")
		apalache := filepath.Join(home, "apalache-dist-"+pins["apalache"], "apalache")
		executables = append(executables, filepath.Join(javaHome, "bin", "java"), filepath.Join(apalache, "bin", "apalache-mc"))
		files = append(files, filepath.Join(apalache, "lib", "apalache.jar"))
	}
	for _, path := range executables {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return nil, nil, fmt.Errorf("%s=1, and the pinned tools hold no executable %s", DeclaredEnv, path)
		}
	}
	for _, path := range files {
		if !manifest.RegularFile(path) {
			return nil, nil, fmt.Errorf("%s=1, and the pinned tools hold no file %s", DeclaredEnv, path)
		}
	}
	return values, order, nil
}

// declaredDir is the absolute directory the variable names.
func declaredDir(variable string) (string, error) {
	dir := os.Getenv(variable)
	if dir == "" {
		return "", fmt.Errorf("%s=1, and %s is unset", DeclaredEnv, variable)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s=1, and %s is %q, which is not an absolute path", DeclaredEnv, variable, dir)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s=1, and %s is %q, which is no directory", DeclaredEnv, variable, dir)
	}
	return dir, nil
}

// readPins returns the version of each named row of the tool manifest at path.
func readPins(path string, names []string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	pins := map[string]string{}
	for _, tool := range rows.Tools {
		pins[tool.Name] = tool.Version
	}
	var missing []error
	for _, name := range names {
		if pins[name] == "" {
			missing = append(missing, fmt.Errorf("%s has no version for %s", path, name))
		}
	}
	if err := errors.Join(missing...); err != nil {
		return nil, err
	}
	return pins, nil
}
