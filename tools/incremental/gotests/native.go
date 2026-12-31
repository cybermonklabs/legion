package main

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// systemLibraries are those of the C library. What they do as the program starts is known: they read nothing of it.
var systemLibraries = []string{"ld-linux-aarch64.so.1", "ld-linux-x86-64.so.2", "libc.so.6", "libdl.so.2", "libm.so.6", "libpthread.so.0", "libresolv.so.2", "librt.so.1"}

// beforeGo names what may run in this program before its first Go package, besides the C library and Go's own runtime, and is
// empty where nothing does. Those two read neither the program's file nor more of a container's settings than the number of
// processors. A constructor of C code can read anything there, and the engine leaves out what is read so early (Start).
func beforeGo(program string) (string, error) {
	f, err := elf.Open(program)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	libraries, err := f.ImportedLibraries()
	if err != nil {
		return "", fmt.Errorf("%s: %w", program, err)
	}
	for _, name := range libraries {
		if !slices.Contains(systemLibraries, name) {
			return "the library " + name, nil
		}
	}
	var starts []uint64
	for _, s := range f.Sections {
		if s.Type != elf.SHT_INIT_ARRAY && s.Type != elf.SHT_PREINIT_ARRAY && s.Name != ".ctors" {
			continue
		}
		data, err := io.ReadAll(s.Open())
		if err != nil {
			return "", fmt.Errorf("%s: %w", program, err)
		}
		for ; len(data) >= 8; data = data[8:] {
			starts = append(starts, f.ByteOrder.Uint64(data))
		}
	}
	if len(starts) == 0 {
		return "", nil
	}
	symbols, err := f.Symbols()
	if err != nil && !errors.Is(err, elf.ErrNoSymbols) {
		return "", fmt.Errorf("%s: %w", program, err)
	}
	for _, at := range starts {
		// The C compiler puts this one into every program.
		if !slices.ContainsFunc(symbols, func(s elf.Symbol) bool { return s.Value == at && s.Name == "frame_dummy" }) {
			return "a constructor of C code", nil
		}
	}
	return "", nil
}

// holdsC says whether C code that is not Go's own is in the binary, the race detector's included. No recorder sees it ask how
// many processors the machine has. The C of Go's own packages asks nothing of the kind (README.md).
func holdsC(b *analysis.Binary, race bool) bool {
	return race || foreignC(b)
}

// foreignC says whether C code of the project or of a module is in the binary.
func foreignC(b *analysis.Binary) bool {
	return slices.ContainsFunc(b.Packages, func(p *analysis.Package) bool { return !p.Std && len(p.CgoFiles) > 0 })
}
