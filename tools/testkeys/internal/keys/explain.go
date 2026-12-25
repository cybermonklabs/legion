package keys

import (
	"maps"
	"slices"
)

// Change is one difference between the parts of two keys of a test. Kind is "setting", "init",
// "added", "removed" or "changed" (a declaration's source), "whole" or "unknown"; What names the
// setting, line or declaration, or gives the reason.
type Change struct {
	Kind string
	What string
}

// Diff lists what differs from before to after.
func Diff(before, after *Parts) []Change {
	var out []Change
	for _, reasons := range [][3]string{{"unknown", before.Unknown, after.Unknown}, {"whole", before.Whole, after.Whole}} {
		for _, reason := range reasons[1:] {
			if reasons[1] != reasons[2] && reason != "" {
				out = append(out, Change{reasons[0], reason})
			}
		}
	}
	out = append(out, lineChanges("setting", before.Settings, after.Settings)...)
	if !slices.Equal(before.Init, after.Init) {
		out = append(out, lineChanges("init", before.Init, after.Init)...)
	}
	for _, id := range union(before.Decls, after.Decls) {
		b, inBefore := before.Decls[id]
		a, inAfter := after.Decls[id]
		switch {
		case !inBefore:
			out = append(out, Change{"added", id})
		case !inAfter:
			out = append(out, Change{"removed", id})
		case a != b:
			out = append(out, Change{"changed", id})
		}
	}
	return out
}

func lineChanges(kind string, before, after []string) []Change {
	in := func(list []string, s string) bool { return slices.Contains(list, s) }
	var out []Change
	for _, s := range before {
		if !in(after, s) {
			out = append(out, Change{kind, "- " + s})
		}
	}
	for _, s := range after {
		if !in(before, s) {
			out = append(out, Change{kind, "+ " + s})
		}
	}
	if len(out) == 0 && !slices.Equal(before, after) {
		out = append(out, Change{kind, "order"})
	}
	return out
}

func union(a, b map[string]string) []string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}
