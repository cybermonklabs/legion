//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
	id        string
	dependsOn map[string]string
	paths     []string
}

type noteSet struct {
	side     string
	notes    map[string]*note
	ids      []string
	problems []string
}

func loadNotes(side, file string) *noteSet {
	set := &noteSet{side: side, notes: map[string]*note{}}
	var model struct {
		Problems   []string `json:"problems"`
		Components []struct {
			ID        string   `json:"id"`
			Paths     []string `json:"paths"`
			DependsOn []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} `json:"depends_on"`
		} `json:"components"`
	}
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &model)
	}
	if err != nil {
		set.problems = append(set.problems, fmt.Sprintf("the %s's notes cannot be read: %v", side, err))
		return set
	}
	for _, problem := range model.Problems {
		set.problems = append(set.problems, fmt.Sprintf("the %s's .dispatch/architecture is refused by the notes reader of architecture-check: %s", side, problem))
	}
	for _, c := range model.Components {
		n := &note{id: c.ID, dependsOn: map[string]string{}, paths: c.Paths}
		for _, d := range c.DependsOn {
			n.dependsOn[d.ID] = d.Kind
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

func (s *noteSet) kind(from, to string) string {
	if n, ok := s.notes[from]; ok {
		return n.dependsOn[to]
	}
	return ""
}
