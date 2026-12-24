package window

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// A Placement is what the declaration file (Declaration) says of the merge group's builds of the
// fault cases: FaultCases, its FAULT_CASE_PACKAGES, are the packages of Envoy's module whose fault
// cases the merge group runs, each as forced-order.sh names it (./<dir>/), and SecondBuild, its
// SECOND_BUILD_PACKAGES, those it also runs on build (2) inside the window. A list the file does
// not give is empty.
type Placement struct {
	FaultCases, SecondBuild []string
}

// ReadPlacement reads the declaration file of the head whose checkout is at root, as text, so the
// judge reads what Bazel reads. Each list is a Starlark assignment at a line's start whose value
// is a list of strings alone; any other value of either name, and a name given twice, is refused.
func ReadPlacement(root string) (Placement, error) {
	path := filepath.Join(root, filepath.FromSlash(Declaration))
	data, err := os.ReadFile(path)
	if err != nil {
		return Placement{}, err
	}
	var p Placement
	lists := map[string]*[]string{"FAULT_CASE_PACKAGES": &p.FaultCases, "SECOND_BUILD_PACKAGES": &p.SecondBuild}
	given := map[string]bool{}
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		name, value, ok := strings.Cut(lines[i], " = ")
		list, known := lists[name]
		if !ok || !known {
			continue
		}
		if given[name] {
			return Placement{}, fmt.Errorf("%s gives %s more than once", path, name)
		}
		given[name] = true
		if !strings.HasPrefix(value, "[") {
			return Placement{}, fmt.Errorf("%s's %s is not a list of strings: %s", path, name, value)
		}
		for !strings.Contains(value, "]") {
			i++
			if i == len(lines) {
				return Placement{}, fmt.Errorf("%s's %s does not end: its list has no ]", path, name)
			}
			value += "\n" + lines[i]
		}
		if *list, err = stringList(value); err != nil {
			return Placement{}, fmt.Errorf("%s's %s is not a list of strings: %w", path, name, err)
		}
	}
	return p, nil
}

var quoted = regexp.MustCompile(`^"(?:[^"\\\n]|\\.)*"`)

// stringList is the strings of the Starlark list text, which holds nothing else.
func stringList(text string) ([]string, error) {
	rest, ok := strings.CutSuffix(strings.TrimSpace(strings.TrimPrefix(text, "[")), "]")
	if !ok {
		return nil, fmt.Errorf("%s holds more than its list", text)
	}
	var items []string
	for {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return items, nil
		}
		token := quoted.FindString(rest)
		if token == "" {
			return nil, fmt.Errorf("its list holds %s, which is no string", strings.Fields(rest)[0])
		}
		item, err := strconv.Unquote(token)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		rest = strings.TrimSpace(rest[len(token):])
		if rest == "" {
			return items, nil
		}
		if rest, ok = strings.CutPrefix(rest, ","); !ok {
			return nil, errors.New("its strings are not parted by commas")
		}
	}
}
