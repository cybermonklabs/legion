package groups

import (
	"debug/elf"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Started gives the packages whose start-up code a built program runs before the first test, in the order in which it runs them. The linker
// wrote it into the program: a list of tasks, one for each package with an init function or with a first value that is computed while the
// program starts (cmd/link/internal/ld/inittask.go). It is the one source for that order. The linker sorts by what each package imports and
// by which of them have such code, and of a package from outside the source that we read does not say that.
func Started(program string) (paths []string, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s does not say which packages start: %w", program, err)
		}
	}()
	f, err := elf.Open(program)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	symbols, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	var list elf.Symbol
	tasks := map[uint64]string{}
	for _, s := range symbols {
		if s.Name == "go:main.inittasks" {
			list = s
		} else if name, is := strings.CutSuffix(s.Name, "..inittask"); is {
			tasks[s.Value] = name
		}
	}
	if list.Name == "" || int(list.Section) >= len(f.Sections) {
		return nil, errors.New("it has no list of them, as where it was linked without its names")
	}
	in := f.Sections[list.Section]
	data := make([]byte, list.Size)
	if _, err := in.ReadAt(data, int64(list.Value-in.Addr)); err != nil {
		return nil, err
	}
	word := 8
	if f.Class == elf.ELFCLASS32 {
		word = 4
	}
	for ; len(data) >= word; data = data[word:] {
		at := uint64(f.ByteOrder.Uint32(data))
		if word == 8 {
			at = f.ByteOrder.Uint64(data)
		}
		name, known := tasks[at]
		if !known {
			return nil, fmt.Errorf("the task at %#x has no name", at)
		}
		// The dots behind the last slash of a path are written as %2e (cmd/internal/objabi.PathToPrefix).
		if name, err = url.PathUnescape(name); err != nil {
			return nil, err
		}
		paths = append(paths, name)
	}
	return paths, nil
}
