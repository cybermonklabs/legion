package flags

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		return nil, fmt.Errorf("nobody hears what the program is told and asks for: %s", t.Deaf)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	h, err := hear(dir)
	if err != nil {
		return nil, err
	}
	if h.silent != "" {
		return nil, errors.New(h.silent)
	}
	said := &Said{Generic: t.Generic, Told: h.places, Anything: h.anything, Started: h.started}
	ran := slices.Clone(t.Unmarked)
	for _, e := range entries {
		if e.Name() == toldFile {
			continue
		}
		if !strings.HasPrefix(e.Name(), ranFile) {
			return nil, fmt.Errorf("%s is no file of a process", filepath.Join(dir, e.Name()))
		}
		one, err := t.ranIn(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		ran = append(ran, one...)
	}
	slices.Sort(ran)
	said.Ran = slices.Compact(ran)
	return said, nil
}
