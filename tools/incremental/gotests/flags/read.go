package flags

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// ErrNothing says that no process of the program began, or that nothing could be written.
var ErrNothing = errors.New("no process left a record")

// Read gives the declarations that ran in the processes of the program that wrote into dir, which are one process and those that its
// tests started from the same program, and the places that they were told of. Declarations without a flag are always among the first,
// because nothing says that they did not run.
//
// It refuses a record that may lack something. A caller has to look for what it knows to have run, such as the tests: a process that
// could not write into dir left nothing at all.
func (t *Tables) Read(dir string) (*Said, error) {
	if t.Deaf != "" {
		return nil, fmt.Errorf("nobody hears which lines the program is told: %s", t.Deaf)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	said := &Said{}
	if said.Told, said.Anything, err = told(dir); err != nil {
		return nil, err
	}
	ran := slices.Clone(t.Unmarked)
	for _, e := range entries {
		if e.Name() == toldFile {
			continue
		}
		name := filepath.Join(dir, e.Name())
		ids, ok := t.IDs[e.Name()]
		if !ok {
			return nil, fmt.Errorf("%s belongs to no package of this program", name)
		}
		bytes, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if len(bytes) == 0 {
			// The process ended before the first function of the package began.
			continue
		}
		if len(bytes) != len(ids)+1 {
			return nil, fmt.Errorf("%s holds %d bytes for %d declarations", name, len(bytes), len(ids))
		}
		if bytes[len(ids)] != 0 {
			return nil, errors.New("a process could not open the file of one of its packages, so the record may lack what ran there")
		}
		for i, id := range ids {
			if bytes[i] != 0 {
				ran = append(ran, id)
			}
		}
	}
	slices.Sort(ran)
	said.Ran = slices.Compact(ran)
	return said, nil
}
