package flags

import (
	"iter"
	"strings"
)

// Compile are the flags of the go command with which the compiler and the linker leave out what only a debugger reads. given is GOFLAGS. Of the
// flags for the compiler the last that names a package counts alone, and of those for the linker too, so those from there come again, with ours.
func Compile(given string) []string {
	const quiet = "-dwarf=false"
	flags := []string{"-ldflags=-w", "-gcflags=all=" + quiet}
	for name, value := range Given(given) {
		switch name {
		case "ldflags":
			flags = append(flags, "-ldflags="+value+" -w")
		case "gcflags":
			flags = append(flags, "-gcflags="+value+" "+quiet)
		}
	}
	return flags
}

// Given goes through the flags in GOFLAGS, which the go command splits at each space outside of quotes that begin a flag.
func Given(text string) iter.Seq2[string, string] {
	return func(yield func(name, value string) bool) {
		for {
			if text = strings.TrimLeft(text, " \t\n\r"); text == "" {
				return
			}
			ends := " \t\n\r"
			if text[0] == '"' || text[0] == '\'' {
				ends, text = text[:1], text[1:]
			}
			flag := text
			if i := strings.IndexAny(text, ends); i >= 0 {
				flag, text = text[:i], text[i+1:]
			} else {
				text = ""
			}
			name, value, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(flag, "-"), "-"), "=")
			if !yield(name, value) {
				return
			}
		}
	}
}
