package runtimeinputs

import (
	"fmt"
	"slices"
	"strings"
)

// ValidRequirement reports whether name is a runner --require subject.
func ValidRequirement(name string) bool {
	return slices.Contains(runnerTools[:], name) || name == "omp" || name == "python" || name == "libpq" || name == "docker_daemon" || name == "browser_runtime"
}

// Require refuses unavailable inputs without treating a client executable as its daemon
// or as the libpq actually loaded by the selected interpreter.
func Require(value map[string]any, names []string) error {
	tools, _ := value["tools"].(map[string]any)
	missing := map[string]bool{}
	for _, name := range names {
		if !ValidRequirement(name) {
			return fmt.Errorf("unknown required runner input: %s", name)
		}
		available := tools[name]
		switch name {
		case "omp", "python", "docker_daemon", "browser_runtime":
			available = value[name]
		case "libpq":
			python, _ := value["python"].(map[string]any)
			available = python["libpq"]
		}
		if available == nil {
			missing[name] = true
		}
	}
	if len(missing) == 0 {
		return nil
	}
	names = make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, name)
	}
	slices.Sort(names)
	return fmt.Errorf("missing required runner inputs: %s", strings.Join(names, ", "))
}
