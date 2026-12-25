package keys

import (
	"slices"
	"sort"
)

// Change is one difference between the parts of two keys of a test. Kind is "setting", "init",
// "added", "removed", "changed" (a declaration's syntax), "methods" (the method set of a type
// whose values reach an interface), "interface" (a type that reaches an interface in one of the
// two only), "reflect" or "unknown"; What names the setting, line or declaration.
type Change struct {
	Kind string
	What string
}

// Diff lists what differs from before to after.
func Diff(before, after *Parts) []Change {
	var out []Change
	if before.Unknown != after.Unknown {
		for _, u := range []string{before.Unknown, after.Unknown} {
			if u != "" {
				out = append(out, Change{"unknown", u})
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
	for _, id := range union(before.Types, after.Types) {
		b, inBefore := before.Types[id]
		a, inAfter := after.Types[id]
		switch {
		case inBefore != inAfter:
			out = append(out, Change{"interface", id})
		case a != b:
			out = append(out, Change{"methods", id})
		}
	}
	if before.Reflect != after.Reflect {
		out = append(out, Change{"reflect", "a call of a method chosen by reflection"})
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
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
