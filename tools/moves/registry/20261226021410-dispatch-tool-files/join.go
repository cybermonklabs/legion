//go:build ignore

package main

import (
	"fmt"
	"strings"
)

func main() { run("join", join) }

func join(input string, registry table) (string, error) {
	order, files, err := readSplit(input)
	if err != nil {
		return "", err
	}
	skeleton := files[sharedPath]
	catalogue := registry.path(frameName)
	helpers, ok := files[helpersPath]
	if !ok {
		return "", fmt.Errorf("split has no %s", helpersPath)
	}
	prefix, suffix, hasSuffix := strings.Cut(helpers, marker+catalogue+"\n")
	content, ok := files[catalogue]
	if !ok {
		return "", fmt.Errorf("split has no %s", catalogue)
	}
	t, err := scan(content)
	if err != nil {
		return "", fmt.Errorf("%s: %w", catalogue, err)
	}
	f, ok := findFrame(content, t)
	if !ok || f.end != len(content) {
		return "", fmt.Errorf("%s: expected the %s array declaration after its imports", catalogue, frameName)
	}
	entries, err := arrayEntries(content, t, f, registry, false)
	if err != nil {
		return "", err
	}
	var bodies []string
	for _, e := range entries {
		part, ok := files[e.path]
		if !ok {
			return "", fmt.Errorf("catalogue refers to %s, which the split does not hold", e.path)
		}
		_, body, ok := strings.Cut(part, "\n\n"+toolPrefix(e.name))
		if !ok {
			return "", fmt.Errorf("%s: generated import header differs or tool declaration is missing", e.path)
		}
		body, ok = strings.CutSuffix(body, toolSuffix)
		if !ok || !strings.HasPrefix(body, "{") || !strings.HasSuffix(body, "}") {
			return "", fmt.Errorf("%s: expected the tool object and generated suffix", e.path)
		}
		original, err := reindent(body, toolIndent, e.indent)
		if err != nil {
			return "", fmt.Errorf("%s: %w", e.path, err)
		}
		bodies = append(bodies, original)
	}
	helperMarker := marker + helpersPath
	pieces := []runPiece{{helpersPath, helperMarker, prefix}}
	pieces = append(pieces, framePieces(content, f, entries, bodies, catalogue)...)
	if hasSuffix {
		pieces = append(pieces, runPiece{helpersPath, helperMarker, suffix})
	}
	joined, starts, err := restore(skeleton, pieces)
	if err != nil {
		return "", err
	}
	expected, err := splitFiles(joined, registry)
	if err != nil {
		return "", fmt.Errorf("joined source: %w", err)
	}
	if len(expected) != len(files) {
		return "", fmt.Errorf("split holds %d files, but the skeleton and catalogue name %d", len(files), len(expected))
	}
	for _, file := range expected {
		if files[file.path] != file.content {
			return "", fmt.Errorf("%s: generated import header differs or file is not in split form", file.path)
		}
	}
	var out strings.Builder
	out.WriteString(joined)
	out.WriteByte(0)
	for _, p := range order {
		for _, line := range starts[p] {
			fmt.Fprintf(&out, "%s\x00%d\x00", p, line)
		}
	}
	return out.String(), nil
}

func readSplit(input string) ([]string, map[string]string, error) {
	input, ok := strings.CutSuffix(input, "\x00")
	if !ok {
		return nil, nil, fmt.Errorf("input does not end with a NUL byte after the skeleton")
	}
	fields := strings.Split(input, "\x00")
	if len(fields)%2 != 0 || fields[len(fields)-2] != sharedPath {
		return nil, nil, fmt.Errorf("expected path and content pairs followed by the skeleton at %s", sharedPath)
	}
	files := map[string]string{}
	var order []string
	for i := 0; i < len(fields); i += 2 {
		p := fields[i]
		if _, exists := files[p]; exists {
			return nil, nil, fmt.Errorf("split holds %s twice", p)
		}
		if i < len(fields)-2 {
			order = append(order, p)
		}
		files[p] = fields[i+1]
	}
	return order, files, nil
}

func restore(skeleton string, pieces []runPiece) (string, map[string][]int, error) {
	var out strings.Builder
	starts := map[string][]int{}
	line := 1
	for raw := range strings.SplitAfterSeq(skeleton, "\n") {
		text := raw
		if strings.HasPrefix(strings.TrimLeft(raw, " \t"), marker) {
			place := strings.TrimSuffix(raw, "\n")
			if len(pieces) == 0 || place != pieces[0].marker {
				return "", nil, fmt.Errorf("unexpected skeleton marker %q", place)
			}
			piece := pieces[0]
			pieces = pieces[1:]
			starts[piece.path] = append(starts[piece.path], line)
			text = piece.text
		}
		out.WriteString(text)
		line += strings.Count(text, "\n")
	}
	if len(pieces) > 0 {
		return "", nil, fmt.Errorf("skeleton is missing marker %q", pieces[0].marker)
	}
	return out.String(), starts, nil
}
