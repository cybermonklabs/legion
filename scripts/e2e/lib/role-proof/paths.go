//go:build ignore

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type change struct {
	status, path, old string
}

func readDiff(file string) ([]change, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read the diff: %w", err)
	}
	tokens := strings.Split(string(data), "\x00")
	if len(tokens) > 0 && tokens[len(tokens)-1] == "" {
		tokens = tokens[:len(tokens)-1]
	}
	var changes []change
	for i := 0; i < len(tokens); {
		status := tokens[i]
		switch {
		case status == "":
			return nil, fmt.Errorf("%s: an empty status at token %d", file, i)
		case status[0] == 'R' || status[0] == 'C':
			if i+2 >= len(tokens) {
				return nil, fmt.Errorf("%s: %s at token %d lacks its two paths", file, status, i)
			}
			changes = append(changes, change{status: status, old: tokens[i+1], path: tokens[i+2]})
			i += 3
		case strings.ContainsRune("AMDT", rune(status[0])):
			if i+1 >= len(tokens) {
				return nil, fmt.Errorf("%s: %s at token %d lacks its path", file, status, i)
			}
			changes = append(changes, change{status: status, path: tokens[i+1]})
			i += 2
		default:
			return nil, fmt.Errorf("%s: status %q at token %d is none git diff --name-status -M writes for a committed range", file, status, i)
		}
	}
	return changes, nil
}

func presentPaths(changes []change) []string {
	var present []string
	for _, c := range changes {
		if c.status[0] != 'D' {
			present = append(present, c.path)
		}
	}
	slices.Sort(present)
	return slices.Compact(present)
}

type pathEntry struct {
	Path     string  `json:"path"`
	Change   string  `json:"change"`
	Notes    string  `json:"notes"`
	Owner    *string `json:"owner"`
	Match    string  `json:"match,omitempty"`
	OtherEnd string  `json:"other_end,omitempty"`
	Score    string  `json:"score,omitempty"`
}

func (r *runner) pathInventory(changes []change) []pathEntry {
	var entries []pathEntry
	add := func(p, kind string, set *noteSet, other, score string) {
		entry := pathEntry{Path: p, Change: kind, Notes: set.side, OtherEnd: other, Score: score}
		owner, match, ties := set.owner(p)
		switch {
		case owner == "":
			r.finding("path", "%s (%s): no note of the %s's .dispatch/architecture names it or a directory above it in paths", p, kind, set.side)
		case len(ties) > 1:
			r.finding("path", "%s (%s): the %s notes %s each name %s, so it has no one owner", p, kind, set.side, strings.Join(ties, ", "), match)
		}
		if owner != "" {
			entry.Owner = &owner
			entry.Match = match
		}
		entries = append(entries, entry)
	}
	for _, c := range changes {
		score := ""
		if len(c.status) > 1 {
			score = c.status
		}
		switch c.status[0] {
		case 'A':
			add(c.path, "added", r.head, "", "")
		case 'M':
			add(c.path, "modified", r.head, "", "")
		case 'T':
			add(c.path, "type_changed", r.head, "", "")
		case 'D':
			add(c.path, "deleted", r.base, "", "")
		case 'R':
			add(c.old, "renamed_from", r.base, c.path, score)
			add(c.path, "renamed_to", r.head, c.old, score)
		case 'C':
			add(c.path, "copied_to", r.head, c.old, score)
		}
	}
	slices.SortFunc(entries, func(a, b pathEntry) int {
		if n := strings.Compare(a.Path, b.Path); n != 0 {
			return n
		}
		return strings.Compare(a.Change, b.Change)
	})
	return entries
}

type note struct {
	id               string
	dependsOn, paths []string
}

type noteSet struct {
	side     string
	notes    map[string]*note
	ids      []string
	problems []string
}

func readNotes(side, root string) *noteSet {
	set := &noteSet{side: side, notes: map[string]*note{}}
	dir := filepath.Join(root, ".dispatch", "architecture")
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return set
	case err != nil:
		set.problems = append(set.problems, fmt.Sprintf("the %s's .dispatch/architecture cannot be read: %v", side, err))
		return set
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			set.problems = append(set.problems, fmt.Sprintf("the %s's note %s cannot be read: %v", side, name, err))
			continue
		}
		n := &note{id: strings.ToLower(strings.TrimSuffix(name, ".md"))}
		for _, problem := range readFrontMatter(n, string(data)) {
			set.problems = append(set.problems, fmt.Sprintf("the %s's note %s: %s", side, name, problem))
		}
		set.notes[n.id] = n
		set.ids = append(set.ids, n.id)
	}
	slices.Sort(set.ids)
	return set
}

func (s *noteSet) owner(p string) (string, string, []string) {
	best, match := "", ""
	var ties []string
	for _, id := range s.ids {
		for _, entry := range s.notes[id].paths {
			entry = strings.TrimSuffix(entry, "/")
			if p != entry && !strings.HasPrefix(p, entry+"/") {
				continue
			}
			switch {
			case len(entry) > len(match):
				best, match, ties = id, entry, []string{id}
			case len(entry) == len(match) && id != best && !slices.Contains(ties, id):
				ties = append(ties, id)
			}
		}
	}
	return best, match, ties
}

func (s *noteSet) declares(from, to string) bool {
	n, ok := s.notes[from]
	return ok && slices.Contains(n.dependsOn, to)
}

func readFrontMatter(n *note, text string) []string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) == 0 || lines[0] != "---" {
		return nil
	}
	closer := slices.Index(lines[1:], "---")
	if closer < 0 {
		return []string{"its front matter has no closing ---"}
	}
	block := lines[1 : closer+1]
	var problems []string
	var list *[]string
	ignoring := false
	var flow strings.Builder
	var flowTarget *[]string
	flowStart := 0
	for i, raw := range block {
		number := i + 2
		line := strings.TrimRight(raw, " \t")
		if flowTarget != nil {
			flow.WriteString(" ")
			flow.WriteString(strings.TrimSpace(stripComment(line)))
			if strings.HasSuffix(flow.String(), "]") {
				*flowTarget = append(*flowTarget, flowItems(flow.String())...)
				flowTarget = nil
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
			switch {
			case ignoring:
			case list == nil:
				problems = append(problems, fmt.Sprintf("line %d: a list item under no key this reader takes", number))
			default:
				*list = append(*list, scalar(stripComment(strings.TrimSpace(trimmed[1:]))))
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if !ignoring {
				problems = append(problems, fmt.Sprintf("line %d: an indented line this reader cannot read", number))
			}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			problems = append(problems, fmt.Sprintf("line %d: no key", number))
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(stripComment(value))
		list, ignoring = nil, false
		var target *[]string
		switch key {
		case "parent":
			continue
		case "depends_on":
			target = &n.dependsOn
		case "paths":
			target = &n.paths
		default:
			ignoring = value == ""
			continue
		}
		switch {
		case value == "":
			list = target
		case strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]"):
			*target = append(*target, flowItems(value)...)
		case strings.HasPrefix(value, "["):
			flow.Reset()
			flow.WriteString(value)
			flowTarget, flowStart = target, number
		default:
			problems = append(problems, fmt.Sprintf("line %d: %s is a single value, not a list", number, key))
		}
	}
	if flowTarget != nil {
		problems = append(problems, fmt.Sprintf("line %d: a list with no closing ]", flowStart))
	}
	return problems
}

func flowItems(value string) []string {
	inner := strings.TrimSpace(value)
	inner = strings.TrimSuffix(strings.TrimPrefix(inner, "["), "]")
	var items []string
	for _, item := range strings.Split(inner, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, scalar(item))
		}
	}
	return items
}

func scalar(value string) string {
	value = strings.TrimSpace(value)
	switch {
	case len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'':
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	case len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"':
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
		return value[1 : len(value)-1]
	}
	return value
}

func stripComment(value string) string {
	quote := byte(0)
	for i := range len(value) {
		switch c := value[i]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '#' && (i == 0 || value[i-1] == ' ' || value[i-1] == '\t'):
			return strings.TrimRight(value[:i], " \t")
		}
	}
	return value
}
