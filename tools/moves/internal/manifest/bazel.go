package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// targetName is a target name bazel_renames takes: the letters, digits and punctuation of the
// names Gazelle gives a Go rule from an import path's elements (library, `_lib`, `_test`), with
// no `/`, so the name stays in its package.
var targetName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+~-]*$`)

// SplitLabel splits an absolute label //<package>:<name> of the main repository into its package
// ("" for the root) and its name. ok is false for any other text, a relative, external or
// implicit-name label among them.
func SplitLabel(label string) (pkg, name string, ok bool) {
	rest, absolute := strings.CutPrefix(label, "//")
	pkg, name, explicit := strings.Cut(rest, ":")
	if !absolute || !explicit || (pkg != "" && CheckPath(pkg) != nil) || !targetName.MatchString(name) {
		return "", "", false
	}
	return pkg, name, true
}

// validateBazelFields refuses bazel_renames, even an empty one, on a map that does not set
// bazel_format; on a go_decl_extract, which moves no package; a key that is no label in a package
// at or under a destination of a file_rename, the one kind that moves packages; and a new name
// that is no target name or no rename.
func validateBazelFields(m Manifest, fields map[string]json.RawMessage) error {
	if _, declared := fields["bazel_renames"]; !declared {
		return nil
	}
	if !m.BazelFormat {
		return errors.New("bazel_renames requires bazel_format: true")
	}
	if m.Kind == GoDeclExtract {
		return errors.New("a go_decl_extract moves no package, so it takes no bazel_renames")
	}
	for _, label := range slices.Sorted(maps.Keys(m.BazelRenames)) {
		pkg, name, ok := SplitLabel(label)
		if !ok {
			return fmt.Errorf("bazel_renames: %q is no label //<package>:<name>", label)
		}
		if m.Kind != FileRename || !slices.ContainsFunc(m.Destinations, func(d string) bool { return Under(pkg, d) }) {
			return fmt.Errorf("bazel_renames: %q names a target in no package a destination of this %s moves to", label, m.Kind)
		}
		if renamed := m.BazelRenames[label]; !targetName.MatchString(renamed) || renamed == name {
			return fmt.Errorf("bazel_renames: %q to %q is no rename to a target name: letters, digits and _ . + ~ -, not starting with . + ~ or -", label, renamed)
		}
	}
	return nil
}
