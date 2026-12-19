package ciruns

import (
	"path"
	"regexp"
	"strings"
)

// inlineCode is code that a shell file gives an interpreter on its command line or in a heredoc,
// with the working directory and environment it runs in.
type inlineCode struct {
	lang, src, cwd string
	env            map[string]string
}

// interpreterName is in the text of every shell file that gives code to one of these
// interpreters in a form the walk reads.
var interpreterName = regexp.MustCompile(`python|\bbun\b|\bnode\b`)

// InlineImports reads the code that a tracked shell file gives python3, Bun or Node with -c, -e or
// a heredoc, found as the walk finds it but following no file: its imports as files of the tree,
// each search path it cannot read and each form it cannot follow.
func (w *Walk) InlineImports(file string) (imports, unread, computed []string) {
	text := w.g.Text(file)
	if !interpreterName.MatchString(text) {
		return nil, nil, nil
	}
	if w.scanner == nil {
		w.scanner = NewWalk(w.g, nil)
	}
	sw := w.scanner
	var codes []inlineCode
	sw.collect, sw.seen = &codes, map[string]bool{}
	d := dirOf(file)
	pd, _ := sw.packageDir(d)
	sw.Text(text, frame{ctx: []string{d, pd}, why: "run by " + file, self: file, chain: []string{path.Base(file)}})
	sw.collect = nil
	for _, c := range codes {
		if c.lang == "js" {
			jf := w.g.jsCodeRead(c.src, c.cwd)
			imports = append(imports, jf.imports...)
			for _, p := range jf.problems {
				computed = append(computed, p.form)
			}
			continue
		}
		search, bad := pySearch([]string{c.cwd}, frame{cwd: c.cwd, env: c.env})
		if bad != "" {
			unread = append(unread, bad)
		}
		i, u, cm := w.pyImports(c.src, "", c.cwd, search)
		imports, unread, computed = append(imports, i...), append(unread, u...), append(computed, cm...)
	}
	return imports, unread, computed
}

// scanArgv reads one command in the importer scan for code alone: an interpreter's -c or -e code
// and a shell's -c string, its own or a wrapper's argument. A -c string that runs another is read
// a few levels deep only, since a string can run itself through its arguments.
func (w *Walk) scanArgv(argv []string, f frame) {
	if f.depth >= 4 {
		return
	}
	f.depth++
	for i, word := range argv {
		cmd := path.Base(word)
		if !pythons[cmd] && !shells[cmd] && cmd != "bun" && cmd != "node" {
			continue
		}
		for j := i + 1; j+1 < len(argv) && strings.HasPrefix(argv[j], "-"); j++ {
			if a := argv[j]; a == "-c" || a == "-e" || a == "--eval" {
				w.code(cmd, argv[j+1], f, "")
				return
			}
		}
	}
}
