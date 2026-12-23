package testsleep

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Prune rewrites each list of the tree at root, each go_sleeps.txt beside a BUILD file, to the
// tree's census by lowering and deleting lines alone: the lines of a file that holds no real-clock
// sleep, or that the tree no longer holds, go; a file that holds fewer sleeps than its lines allow
// has them lowered, its Pending line first, then its Convertible, TimingSubject and OutsideProcess
// lines; and a list left with no line is deleted.
// It adds no line, raises no count and keeps each line's category and reason, so a sleep past its
// file's allowance stays a finding of Check, and it follows no map: a file a map moves keeps its
// line only as its author moves it. It answers what it changed, one line each, and says of each file
// of several lines that it lowered which lines it took the sleeps from, so that its author moves the
// decrement where the sleep that went was another line's. A list it cannot parse is an error, and
// it then changes no list.
func Prune(root string) ([]string, error) {
	tree, err := ReadScope(root)
	if err != nil {
		return nil, fmt.Errorf("cannot read the tree %s: %w", root, err)
	}
	census, err := tree.Census(tree.ReadFiles())
	if err != nil {
		return nil, fmt.Errorf("cannot read the tree %s: %w", root, err)
	}
	rewrites := map[string][]string{}
	var changes []string
	lists, _ := tree.packageLists()
	for _, list := range lists {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(list)))
		if err != nil {
			return nil, err
		}
		lines, err := ParseList(path.Dir(list), list, string(content))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", list, err)
		}
		raw := strings.Split(string(content), "\n")
		gone := map[int]bool{}
		changed := false
		var files []string
		byFile := map[string][]Line{}
		for _, line := range lines {
			if byFile[line.Path] == nil {
				files = append(files, line.Path)
			}
			byFile[line.Path] = append(byFile[line.Path], line)
		}
		for _, file := range files {
			own := byFile[file]
			allowed, held := 0, len(census[file])
			for _, line := range own {
				allowed += line.Count
			}
			if held >= allowed {
				continue
			}
			changed = true
			excess := allowed - held
			slices.SortStableFunc(own, func(a, b Line) int {
				return slices.Index(categories, a.Category) - slices.Index(categories, b.Category)
			})
			var took []string
			for _, line := range own {
				if excess == 0 {
					break
				}
				taken := min(line.Count, excess)
				excess -= taken
				took = append(took, line.at())
				if left := line.Count - taken; left == 0 {
					gone[line.Number] = true
					changes = append(changes, fmt.Sprintf("%s: deleted %s %d %s", line.at(), file, line.Count, line.Category))
				} else {
					fields := strings.SplitN(raw[line.Number-1], " ", 4)
					fields[1] = strconv.Itoa(left)
					raw[line.Number-1] = strings.Join(fields, " ")
					changes = append(changes, fmt.Sprintf("%s: lowered %s %s from %d to %d", line.at(), file, line.Category, line.Count, left))
				}
			}
			if len(own) > 1 && held > 0 {
				changes = append(changes, fmt.Sprintf("%s: %s holds %d real-clock sleeps on %d lines, and the sleeps came off %s: where a sleep that went was another line's, move the decrement to that line", list, file, held, len(own), strings.Join(took, ", ")))
			}
		}
		if !changed {
			continue
		}
		var text []string
		for index, each := range raw {
			if !gone[index+1] {
				text = append(text, each)
			}
		}
		rewrites[list] = text
	}
	for _, list := range slices.Sorted(maps.Keys(rewrites)) {
		text := rewrites[list]
		name := filepath.Join(root, filepath.FromSlash(list))
		if !slices.ContainsFunc(text, func(line string) bool { return line != "" && !strings.HasPrefix(line, "#") }) {
			if err := os.Remove(name); err != nil {
				return changes, err
			}
			changes = append(changes, fmt.Sprintf("%s: deleted the list, which holds no line", list))
			continue
		}
		if err := os.WriteFile(name, []byte(strings.Join(text, "\n")), 0o644); err != nil {
			return changes, err
		}
	}
	return changes, nil
}
