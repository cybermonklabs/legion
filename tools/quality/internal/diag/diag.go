package diag

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
)

type Finding struct {
	Tool    string
	Rule    string
	Path    string
	Line    int
	Message string
	Anchor  string
}

type Delta struct {
	New, Fixed, Unchanged []Finding
}

func (f Finding) Key() string {
	return strings.Join([]string{f.Tool, f.Rule, f.Path, f.Message, f.Anchor}, "\x00")
}

func Compare(base, head []Finding, renames map[string]string) Delta {
	base, head = sorted(base), sorted(head)
	baseKeys := make([]string, len(base))
	unmatched := make(map[string]int, len(base))
	for i, f := range base {
		if to, ok := renames[f.Path]; ok {
			f.Path = to
		}
		baseKeys[i] = f.Key()
		unmatched[baseKeys[i]]++
	}
	var d Delta
	for _, f := range head {
		k := f.Key()
		if unmatched[k] > 0 {
			unmatched[k]--
			d.Unchanged = append(d.Unchanged, f)
		} else {
			d.New = append(d.New, f)
		}
	}
	seen := make(map[string]int, len(unmatched))
	total := make(map[string]int, len(unmatched))
	for _, k := range baseKeys {
		total[k]++
	}
	for i, f := range base {
		k := baseKeys[i]
		seen[k]++
		if seen[k] > total[k]-unmatched[k] {
			d.Fixed = append(d.Fixed, f)
		}
	}
	return d
}

func sorted(findings []Finding) []Finding {
	out := slices.Clone(findings)
	slices.SortStableFunc(out, func(a, b Finding) int {
		return cmp.Or(
			strings.Compare(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			strings.Compare(a.Rule, b.Rule),
			strings.Compare(a.Message, b.Message),
			strings.Compare(a.Anchor, b.Anchor),
		)
	})
	return out
}

func AnchorIn(content []byte, line int) string {
	if line <= 0 {
		return ""
	}
	for ; line > 1; line-- {
		i := bytes.IndexByte(content, '\n')
		if i < 0 {
			return ""
		}
		content = content[i+1:]
	}
	if i := bytes.IndexByte(content, '\n'); i >= 0 {
		content = content[:i]
	}
	return string(bytes.TrimSpace(content))
}
