package flags

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Read gives the declarations that ran in each process of the program that wrote into dir, by the number of the process. Those
// without a flag are in every one of them, because nothing says that they did not run.
//
// A caller has to ask for the process that it started: one that is not in the answer left no record, and nothing is known of it.
func (t *Tables) Read(dir string) (map[int][]string, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.tables"))
	if err != nil {
		return nil, err
	}
	out := map[int][]string{}
	for _, name := range names {
		pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(name), ".tables"))
		if err != nil {
			return nil, fmt.Errorf("%s is named after no process", name)
		}
		lines, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		bytes, err := os.ReadFile(strings.TrimSuffix(name, ".tables") + ".ran")
		if err != nil {
			return nil, err
		}
		if len(lines) == 0 || lines[len(lines)-1] != '\n' {
			return nil, fmt.Errorf("%s ends in the middle of a line", name)
		}
		ran := slices.Clone(t.Unmarked)
		for line := range strings.Lines(string(lines)) {
			var path, variable string
			var base, count int
			if n, err := fmt.Sscanf(line, "%s %s %d %d\n", &path, &variable, &base, &count); n != 4 || err != nil {
				return nil, fmt.Errorf("%s holds the line %q: %w", name, line, err)
			}
			ids := t.IDs[path+" "+variable]
			if len(ids) != count || base < 0 || base+count > len(bytes) {
				return nil, fmt.Errorf("%s says that %s %s has %d declarations from %d on; the tables have %d, and the file is %d bytes long: it is another program's", name, path, variable, count, base, len(ids), len(bytes))
			}
			for i, id := range ids {
				if bytes[base+i] != 0 {
					ran = append(ran, id)
				}
			}
		}
		slices.Sort(ran)
		out[pid] = slices.Compact(ran)
	}
	return out, nil
}
