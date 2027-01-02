package flags

import (
	"iter"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Compile are the flags of the go command with which the compiler and the linker leave out what only a debugger reads, and the compiler takes our
// stores for counters. given is GOFLAGS, and dir the directory in which the go command runs. Of the flags for the compiler the last that names a
// package counts alone, and of those for the linker too, so those from there come again, with ours.
func (t *Tables) Compile(given, dir string) []string {
	const quiet = "-dwarf=false"
	flags := []string{"-ldflags=-w", "-gcflags=all=" + quiet}
	var compiler []string
	for name, value := range Given(given) {
		switch name {
		case "ldflags":
			flags = append(flags, "-ldflags="+value+" -w")
		case "gcflags":
			flags = append(flags, "-gcflags="+value+" "+quiet)
			compiler = append(compiler, strings.TrimSpace(value))
		}
	}
	if t.free == "" {
		return flags
	}
	free := quiet + " '-coveragecfg=" + t.free + "'"
	if len(compiler) > 0 {
		for _, p := range t.own {
			flags = append(flags, "-gcflags="+p.path+"="+strings.TrimSpace(chosen(compiler, p, dir)+" "+free))
		}
		return flags
	}
	// One flag for each package would do as well, and the go command would look at hundreds of them for each of a thousand packages.
	for _, module := range t.modules {
		flags = append(flags, "-gcflags="+module+"/...="+free)
	}
	for _, path := range t.others {
		flags = append(flags, "-gcflags="+path+"="+quiet)
	}
	return flags
}

// chosen gives the flags for the compiler that these values have for a package: those of the last that names it. One without a pattern names the
// package that the go command is asked for (cmd/go/internal/load, PerPackageFlag).
func chosen(values []string, p ownPackage, dir string) string {
	for _, value := range slices.Backward(values) {
		if value == "" || value[0] == '-' {
			if p.tested {
				return value
			}
			continue
		}
		if pattern, flags, _ := strings.Cut(value, "="); named(strings.TrimSpace(pattern), p, dir) {
			return flags
		}
	}
	return ""
}

func named(pattern string, p ownPackage, dir string) bool {
	switch {
	case pattern == "all" || pattern == "work":
		return true
	case pattern == "." || pattern == ".." || strings.HasPrefix(pattern, "./") || strings.HasPrefix(pattern, "../"):
		return like(filepath.ToSlash(filepath.Join(dir, pattern)), filepath.ToSlash(p.dir))
	}
	return like(pattern, p.path)
}

// like says whether a path is one of those that a pattern names: three dots stand for any text, and x/... names x too.
func like(pattern, path string) bool {
	text := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\.\.\.`, `.*`)
	if rest, ok := strings.CutSuffix(text, `/.*`); ok {
		text = rest + `(/.*)?`
	}
	return regexp.MustCompile(`^` + text + `$`).MatchString(path)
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
