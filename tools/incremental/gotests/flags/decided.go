package flags

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Decision is what the compiler decided in a line of the project's own source. What it puts on the heap, and which functions it builds into
// another one, can change with the code of a function that never runs, and a test can see it: it counts what a call allocates, or finds that two
// slices share their memory. So this is a part of the code of the function in which it stands.
type Decision struct {
	// File is the whole name of the source, or empty where the message names a file that is not known.
	File string
	Line int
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

var (
	message = regexp.MustCompile(`^(\S.*\.go):(\d+):(?:\d+:)? (.+)$`)
	onHeap  = regexp.MustCompile(`^moved to heap: | escapes to heap$| does not escape$|^zero-copy `)
	inlined = regexp.MustCompile(`^inlining call to |devirtualizing `)
)

// Decided reads what the go command printed while it built the program.
func (t *Tables) Decided(said string) []Decision {
	// A part is what the compiler said of one package. The go command prints them in any order.
	var parts []string
	for line := range strings.Lines(said) {
		if strings.HasPrefix(line, "# ") || len(parts) == 0 {
			parts = append(parts, "")
		}
		parts[len(parts)-1] += line
	}
	slices.Sort(parts)
	var all []Decision
	for line := range strings.Lines(strings.Join(parts, "")) {
		found := message.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if found == nil || strings.HasPrefix(filepath.Base(found[1]), ownFile) {
			continue
		}
		inlines := inlined.MatchString(found[3])
		if !inlines && !onHeap.MatchString(found[3]) {
			continue
		}
		one := Decision{File: t.sourceOf(found[1]), Text: found[3], Inlines: inlines}
		if n, err := strconv.Atoi(found[2]); err == nil && one.File != "" {
			one.Line = n
		}
		all = append(all, one)
	}
	return all
}

// sourceOf finds the source to a name in a message. The message of a package from the cache can name the copy in the directory of another
// run, but the last two parts of the name go by what the copy holds.
func (t *Tables) sourceOf(name string) string {
	if source, ok := t.sources[lastTwo(name)]; ok {
		return source
	}
	// A file without a function has no copy, and the go command shortens its name.
	for strings.HasPrefix(name, "../") || strings.HasPrefix(name, "./") {
		_, name, _ = strings.Cut(name, "/")
	}
	var found string
	for _, file := range t.uncopied {
		if file == name || strings.HasSuffix(file, "/"+name) {
			if found != "" {
				return ""
			}
			found = file
		}
	}
	return found
}

func lastTwo(name string) string {
	return filepath.Join(filepath.Base(filepath.Dir(name)), filepath.Base(name))
}
