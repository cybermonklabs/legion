package flags

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Decision is what the compiler decided in a line of the project's own source. What it puts on the heap, and which functions it builds into
// another one, can change with the code of a function that never runs, and a test can see it: it counts what a call allocates, or finds that two
// slices share their memory. So this is a part of the code of the function in which it stands.
type Decision struct {
	// File is the whole name of the source, and Named the name in the message: the go command names the source and not its copy, and shortens the
	// name where it lies below the directory in which it runs. With -trimpath a file has the path of its package.
	File, Named string
	Line        int
	// Text is what the compiler said, without the place.
	Text string
	// Inlines says that it is about a function that is built into another one, or that is called without its interface. The others are about the
	// heap.
	Inlines bool
}

// Compile are the flags of the go command with which the compiler leaves out what only a debugger reads, and says of the project's own packages
// what it decides. The go command repeats that where it takes a compiled package from its cache.
func Compile(b *analysis.Binary) []string {
	const quiet = "-dwarf=false"
	flags := []string{"-gcflags=all=" + quiet}
	var own []string
	for _, p := range b.Packages {
		// The go command builds the tests from outside with the flags of the package that they test.
		if path := strings.TrimSuffix(p.Path, "_test"); p.Own && !slices.Contains(own, path) {
			own = append(own, path)
			flags = append(flags, "-gcflags="+path+"="+quiet+" -m")
		}
	}
	return flags
}

// ownFile is how the names of the files begin that stand beside the copies.
const ownFile = "zz_legion_"

// Decided reads what the go command printed while it built the program in the directory dir.
func Decided(said, dir string) []Decision {
	// A part is what the compiler said of one package. The go command prints them in any order.
	// A large program has some hundred thousand lines.
	var parts []string
	for said != "" {
		end := strings.Index(said, "\n# ") + 1
		if end == 0 {
			end = len(said)
		}
		parts = append(parts, said[:end])
		said = said[end:]
	}
	slices.Sort(parts)
	var all []Decision
	for _, part := range parts {
		all = decidedIn(all, part, dir)
	}
	return all
}

// decidedIn adds what stands in one part.
func decidedIn(all []Decision, part, dir string) []Decision {
	var last Decision
	for line := range strings.Lines(part) {
		// file.go:line:column: text
		name, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ".go:")
		at, text, ok := strings.Cut(rest, ": ")
		inlines := strings.HasPrefix(text, "inlining call to ") || strings.Contains(text, "devirtualizing ")
		if !ok || !inlines && !strings.HasPrefix(text, "moved to heap: ") && !strings.HasPrefix(text, "zero-copy ") &&
			!strings.HasSuffix(text, " escapes to heap") && !strings.HasSuffix(text, " does not escape") {
			continue
		}
		at, _, _ = strings.Cut(at, ":")
		one := Decision{File: last.File, Named: name + ".go", Text: text, Inlines: inlines}
		if one.Named != last.Named {
			if one.File = one.Named; !filepath.IsAbs(one.File) {
				one.File = filepath.Join(dir, one.File)
			}
		}
		last = one
		if strings.HasPrefix(filepath.Base(name), ownFile) {
			continue
		}
		// What has no line is in no declaration.
		one.Line, _ = strconv.Atoi(at)
		all = append(all, one)
	}
	return all
}
