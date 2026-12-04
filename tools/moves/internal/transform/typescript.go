package transform

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// The specifier pass of a file_rename: each relative TypeScript or JavaScript specifier that
// ScanSpecifiers finds in a file the map's reads select, or in a file the move moves, is resolved
// as Bun and TypeScript 5.9.3 resolve it, written again from the file's new directory to its
// targets' new paths in its own form, and resolved again in the moved tree, which must give
// exactly those new paths.

// specSuffixes are the suffixes of the files the pass reads.
var specSuffixes = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// SpecifierFile reports whether e is a file the specifier pass reads: a blob that is no symbolic
// link, and whose path has one of the eight specifier suffixes (HasSpecifierSuffix).
func SpecifierFile(e gitx.Entry) bool {
	return e.Type == "blob" && e.Mode != "120000" && HasSpecifierSuffix(e.Path)
}

// HasSpecifierSuffix reports whether p ends in one of the eight specifier suffixes: .ts, .tsx,
// .mts, .cts, .js, .jsx, .mjs or .cjs.
func HasSpecifierSuffix(p string) bool {
	return slices.ContainsFunc(specSuffixes, func(x string) bool { return strings.HasSuffix(p, x) })
}

// specNamedEndings are the endings a specifier's last part splits on into a stem S and an ending
// E: E is the first of them that it ends in, or else the text from its last dot on.
var specNamedEndings = []string{".d.ts", ".d.mts", ".d.cts", ".mjs", ".mts", ".cjs", ".cts", ".ts", ".js", ".tsx", ".jsx", ".json"}

// specStemLines is the candidate table: for each line, the endings E it holds and the endings the
// stem S takes for them. Any other E takes S, then ".d", then E, then ".ts".
var specStemLines = []struct{ endings, stem []string }{
	{[]string{".ts", ".d.ts", ".js"}, []string{".ts", ".tsx", ".d.ts", ".js", ".jsx"}},
	{[]string{".tsx", ".jsx"}, []string{".tsx", ".ts", ".d.ts", ".jsx", ".js"}},
	{[]string{".mts", ".d.mts", ".mjs"}, []string{".mts", ".d.mts", ".mjs"}},
	{[]string{".cts", ".d.cts", ".cjs"}, []string{".cts", ".d.cts", ".cjs"}},
	{[]string{".json"}, []string{".d.json.ts", ".json"}},
}

// specAddedEndings are the ten endings resolution adds to the path P, and puts after index under
// the directory P.
var specAddedEndings = []string{".tsx", ".jsx", ".ts", ".mts", ".cts", ".mjs", ".js", ".cjs", ".json", ".d.ts"}

// specJSEndings is the ending a specifier that writes JavaScript endings gives a TypeScript file,
// where the ending it wrote before cannot name the file's new name: .mjs for .mts.
var specJSEndings = map[string]string{".ts": ".js", ".tsx": ".jsx", ".d.ts": ".js", ".mts": ".mjs", ".d.mts": ".mjs", ".cts": ".cjs", ".d.cts": ".cjs"}

// specKind is the candidate rule of resolution that named a target.
type specKind uint8

const (
	specSelf  specKind = iota // the file P itself
	specStem                  // S with an ending of E's line
	specAdded                 // P with an ending added
	specIndex                 // index with an ending, under the directory P
	specDir                   // the directory P: one that holds a package.json, or, for new URL, a file
)

// specTarget is a file or a directory a specifier names, with the rule that named it and the
// ending that rule put on.
type specTarget struct {
	path   string
	kind   specKind
	ending string
}

// specValue is a specifier's value as resolution reads it: rel is the value without its ?… or #…
// suffix; dir is set where it names a directory (it ends in "/", or its last part is "." or
// ".."), slash where it ends in "/"; ending is E, where its last part holds a dot.
type specValue struct {
	rel, suffix string
	dir, slash  bool
	ending      string
}

func parseSpecValue(value string) specValue {
	v := specValue{rel: value}
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		v.rel, v.suffix = value[:i], value[i:]
	}
	last := v.rel[strings.LastIndexByte(v.rel, '/')+1:]
	v.slash = strings.HasSuffix(v.rel, "/")
	v.dir = v.slash || last == "." || last == ".."
	if dot := strings.LastIndexByte(last, '.'); !v.dir && dot >= 0 {
		v.ending = last[dot:]
		if e, ok := namedEnding(last); ok {
			v.ending = e
		}
	}
	return v
}

// namedEnding is the first of specNamedEndings that s ends in.
func namedEnding(s string) (string, bool) {
	for _, e := range specNamedEndings {
		if strings.HasSuffix(s, e) {
			return e, true
		}
	}
	return "", false
}

// longestSuffix is the longest of list that n ends in, the first of them where two are as long,
// or "" where n ends in none.
func longestSuffix(n string, list []string) string {
	best := ""
	for _, e := range list {
		if strings.HasSuffix(n, e) && len(e) > len(best) {
			best = e
		}
	}
	return best
}

// stemEndings are the endings the stem S takes for the ending E.
func stemEndings(e string) []string {
	for _, line := range specStemLines {
		if slices.Contains(line.endings, e) {
			return line.stem
		}
	}
	return []string{".d" + e + ".ts"}
}

// specTree is what resolution reads of a tree: its files, and the directories that hold a file.
type specTree struct{ files, dirs map[string]bool }

func newSpecTree(paths []string) specTree {
	t := specTree{files: make(map[string]bool, len(paths)), dirs: map[string]bool{}}
	for _, p := range paths {
		t.files[p] = true
		for d := path.Dir(p); !t.dirs[d]; d = path.Dir(d) {
			t.dirs[d] = true
			if d == "." {
				break
			}
		}
	}
	return t
}

// resolve returns the targets in t of the specifier v read from the directory dir, in the order
// resolution tries its candidates; url is set for new URL(v, import.meta.url). A path above the
// root names nothing.
func (t specTree) resolve(dir string, v specValue, url bool) []specTarget {
	p := path.Join(dir, v.rel)
	if p == ".." || strings.HasPrefix(p, "../") {
		return nil
	}
	var found []specTarget
	// Each candidate is built in buf, and becomes a string only where t holds it: try keeps the
	// first n bytes of buf, writes tail after them, and adds the candidate where found does not
	// hold it yet.
	buf := make([]byte, 0, len(p)+len("/package.json"))
	try := func(n int, tail string, kind specKind, ending string) {
		buf = append(buf[:n], tail...)
		if t.files[string(buf)] && !slices.ContainsFunc(found, func(f specTarget) bool { return f.path == string(buf) }) {
			found = append(found, specTarget{string(buf), kind, ending})
		}
	}
	if !v.dir {
		buf = append(buf, p...)
		try(len(p), "", specSelf, "")
		if v.ending != "" {
			stem := len(strings.TrimSuffix(p, v.ending))
			for _, e := range stemEndings(v.ending) {
				try(stem, e, specStem, e)
			}
			buf = append(buf[:stem], p[stem:]...) // p again, which the stem's endings wrote over
		}
		for _, e := range specAddedEndings {
			try(len(p), e, specAdded, e)
		}
	}
	// p is clean, so a name under it is p, "/" and the name, or the name alone where p is the root.
	buf = buf[:0]
	if p != "." {
		buf = append(append(buf, p...), '/')
	}
	under := len(buf)
	buf = append(buf, "index"...)
	for _, e := range specAddedEndings {
		try(under+len("index"), e, specIndex, e)
	}
	buf = append(buf[:under], "package.json"...)
	if t.files[string(buf)] || url && t.dirs[p] {
		found = append(found, specTarget{p, specDir, ""})
	}
	return found
}

// targetPaths is the sorted set of the paths of targets.
func targetPaths(targets []specTarget) []string {
	paths := make([]string, len(targets))
	for i, t := range targets {
		paths[i] = t.path
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// writeSpecifier is the value that names n, the new path of the target t, from the directory dir,
// in the form of the old value v: its suffix; no ending where it had none; the ending it wrote,
// such as .js for a .ts file; a directory where it named one, with its "/" at the end. Where that
// form cannot name n, it is the nearest form that does: an index file that is no longer one is
// named by its stem, and a JavaScript ending the new name's line does not hold gives way to the
// one that names it (.mjs for .mts).
func writeSpecifier(dir string, v specValue, t specTarget, n string) string {
	var p string
	switch t.kind {
	case specDir:
		p = relativeDir(dir, n, v.slash)
	case specIndex:
		if isIndex(path.Base(n)) {
			p = relativeDir(dir, path.Dir(n), v.slash)
		} else {
			p = relativePath(dir, withoutAddedEnding(n, t.ending))
		}
	case specAdded:
		p = relativePath(dir, withoutAddedEnding(n, t.ending))
	case specStem:
		p = relativePath(dir, withEnding(n, v.ending))
	default:
		p = relativePath(dir, n)
	}
	return p + v.suffix
}

// isIndex reports whether base is index with one of the ten added endings.
func isIndex(base string) bool {
	rest, ok := strings.CutPrefix(base, "index")
	return ok && slices.Contains(specAddedEndings, rest)
}

// withoutAddedEnding is n without the added ending it ends in: ending where it does, else the
// longest, else n whole.
func withoutAddedEnding(n, ending string) string {
	if stem, ok := strings.CutSuffix(n, ending); ok {
		return stem
	}
	return strings.TrimSuffix(n, longestSuffix(n, specAddedEndings))
}

// withEnding is n written with the ending e of a specifier that named its file by a stem: the
// longest ending of e's line that n ends in gives way to e; else, where e is a JavaScript ending,
// n's TypeScript ending gives way to its JavaScript one; else n is written whole.
func withEnding(n, e string) string {
	if best := longestSuffix(n, stemEndings(e)); best != "" {
		return strings.TrimSuffix(n, best) + e
	}
	if slices.Contains([]string{".js", ".jsx", ".mjs", ".cjs"}, e) {
		if named, ok := namedEnding(n); ok {
			if js, ok := specJSEndings[named]; ok {
				return strings.TrimSuffix(n, named) + js
			}
		}
	}
	return n
}

// relativePath is the relative specifier of the repository path to from the directory from: it
// starts with "./" or "../", or is "." or "..".
func relativePath(from, to string) string {
	var f, t []string
	if from != "." {
		f = strings.Split(from, "/")
	}
	if to != "." {
		t = strings.Split(to, "/")
	}
	i := 0
	for i < len(f) && i < len(t) && f[i] == t[i] {
		i++
	}
	parts := slices.Repeat([]string{".."}, len(f)-i)
	parts = append(parts, t[i:]...)
	switch {
	case len(parts) == 0:
		return "."
	case parts[0] == "..":
		return strings.Join(parts, "/")
	default:
		return "./" + strings.Join(parts, "/")
	}
}

// relativeDir is the relative specifier of the directory to from from, with a "/" at the end
// where slash is set: its own directory is "./" and its parent "../".
func relativeDir(from, to string, slash bool) string {
	p := relativePath(from, to)
	if slash || p == "." || p == ".." {
		return p + "/"
	}
	return p
}

// specLiteral is value in quote, with no escape but those its quote needs.
func specLiteral(quote byte, value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte(quote)
	for i := range len(value) {
		switch c := value[i]; {
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\\' || c == quote || quote == '`' && c == '$' && strings.HasPrefix(value[i+1:], "{"):
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// specFile is a file of the pass. rewrite is set where reads selects it or the move moves it;
// otherwise only non_go_targets selects it, and the pass scans it for the ranges of its
// specifiers, which rewriteText leaves alone.
type specFile struct {
	gitx.Entry
	rewrite bool
}

// span is the byte range [start, end) of a file's content.
type span struct{ start, end int }

// specified is a file after the pass: its content, and the ranges of its relative specifiers.
type specified struct {
	content []byte
	keep    []span
}

// specPass is the specifier pass of the map m on one tree, whose moved paths are moved.
type specPass struct {
	m        manifest.Manifest
	moved    map[string]string
	files    []specFile
	old, new specTree
}

// newSpecPass selects the files of the pass: each file the pass reads (SpecifierFile) that reads
// selects at its old path or the move moves; and each such file that non_go_targets selects at
// its new path. They are in sorted path order, so one tree always gives the same first refusal.
func newSpecPass(m manifest.Manifest, entries []gitx.Entry, moved map[string]string) *specPass {
	s := &specPass{m: m, moved: moved}
	rewrites := false
	for _, e := range entries {
		if !SpecifierFile(e) {
			continue
		}
		_, isMoved := moved[e.Path]
		rewrite := isMoved || manifest.MatchAny(m.Reads, e.Path)
		if rewrite || manifest.MatchAny(m.NonGoTargets, newPath(moved, e.Path)) {
			s.files = append(s.files, specFile{e, rewrite})
			rewrites = rewrites || rewrite
		}
	}
	slices.SortFunc(s.files, func(a, b specFile) int { return strings.Compare(a.Path, b.Path) })
	if rewrites {
		olds, news := make([]string, len(entries)), make([]string, len(entries))
		for i, e := range entries {
			olds[i], news[i] = e.Path, newPath(moved, e.Path)
		}
		s.old, s.new = newSpecTree(olds), newSpecTree(news)
	}
	return s
}

// run passes each file of the pass, whose content contents holds by blob id, and returns each
// with its content and the ranges of its relative specifiers in that content.
func (s *specPass) run(contents map[string][]byte) (map[string]specified, error) {
	out := make(map[string]specified, len(s.files))
	for _, f := range s.files {
		src := contents[f.OID]
		specs, err := ScanSpecifiers(f.Path, src)
		if err != nil {
			return nil, err
		}
		if !f.rewrite {
			keep := make([]span, len(specs))
			for i, sp := range specs {
				keep[i] = span{sp.Start, sp.End}
			}
			out[f.Path] = specified{src, keep}
			continue
		}
		content, keep, err := s.rewrite(f.Path, src, specs)
		if err != nil {
			return nil, err
		}
		out[f.Path] = specified{content, keep}
	}
	return out, nil
}

// rewrite gives file's content src with each of its specifiers specs at its text in the moved
// tree, every other byte kept, and the range of each specifier in the content it gives.
func (s *specPass) rewrite(file string, src []byte, specs []Specifier) ([]byte, []span, error) {
	var out []byte
	keep := make([]span, 0, len(specs))
	at, shift := 0, 0
	for _, sp := range specs {
		text, err := s.specifier(file, src, sp)
		if err != nil {
			return nil, nil, err
		}
		keep = append(keep, span{sp.Start + shift, sp.Start + shift + len(text)})
		if text == sp.Text {
			continue
		}
		out = append(append(out, src[at:sp.Start]...), text...)
		at, shift = sp.End, shift+len(text)-len(sp.Text)
	}
	if out == nil {
		return src, keep, nil
	}
	return append(out, src[at:]...), keep, nil
}

// specifier is the text of sp, a specifier of file, in the moved tree. Its targets in the old tree
// and their new paths decide it: with no target, or where neither a target nor the file moves,
// or where the old text read from the file's new directory names exactly the new paths, it stays;
// otherwise each target gives the text that names its new path, and two texts are refused. The
// text is then resolved again from the file's new directory in the moved tree, and a text that
// names other targets than the new paths is refused.
func (s *specPass) specifier(file string, src []byte, sp Specifier) (string, error) {
	v := parseSpecValue(sp.Value)
	url := sp.Form == FormNewURL
	_, fileMoves := s.moved[file]
	dir := path.Dir(newPath(s.moved, file))
	targets := s.old.resolve(path.Dir(file), v, url)
	places := make([]string, len(targets))
	moves := fileMoves
	for i, t := range targets {
		places[i] = s.place(t)
		moves = moves || places[i] != t.path
	}
	want := slices.Compact(slices.Sorted(slices.Values(places)))
	text, value := sp.Text, sp.Value
	found := targetPaths(s.new.resolve(dir, v, url))
	if len(targets) > 0 && moves && !slices.Equal(found, want) {
		var values []string
		for i, t := range targets {
			if w := writeSpecifier(dir, v, t, places[i]); !slices.Contains(values, w) {
				values = append(values, w)
			}
		}
		if len(values) > 1 {
			return "", s.refuse(file, src, sp, fmt.Sprintf("it names %s, which the move takes to %s, and one specifier cannot name them all: it would be each of %s",
				refuse.Paths(targetPaths(targets)), refuse.Paths(want), refuse.Paths(values)))
		}
		value = values[0]
		text, found = specLiteral(sp.Quote, value), targetPaths(s.new.resolve(dir, parseSpecValue(value), url))
	}
	if !slices.Equal(found, want) {
		named := "it names no file"
		if len(targets) > 0 {
			named = fmt.Sprintf("it names %s, which the move takes to %s", refuse.Paths(targetPaths(targets)), refuse.Paths(want))
		}
		return "", s.refuse(file, src, sp, fmt.Sprintf("%s, and in the moved tree %s names %s", named, refuse.Path(value), pathsOrNone(found)))
	}
	return text, nil
}

// place is the new path of the target t: a file's by the move, and a directory's where a source
// of the map is that directory or holds it. A source that is a file holds no directory, so every
// source that is a directory's prefix is a directory.
func (s *specPass) place(t specTarget) string {
	if t.kind != specDir {
		return newPath(s.moved, t.path)
	}
	for i, source := range s.m.Sources {
		if rest, ok := strings.CutPrefix(t.path+"/", source+"/"); ok {
			return strings.TrimSuffix(s.m.Destinations[i]+"/"+rest, "/")
		}
	}
	return t.path
}

// refuse is the ambiguous-specifier refusal of the specifier sp of file, for the reason why.
func (s *specPass) refuse(file string, src []byte, sp Specifier, why string) error {
	line := lineAt(src, sp.Start)
	return &refuse.Refusal{
		Kind:    "ambiguous-specifier",
		Subject: refuse.Path(file),
		Reason:  fmt.Sprintf("map %s cannot carry the specifier %s at line %d: %s", s.m.ID, refuse.Path(sp.Value), line, why),
		Next: fmt.Sprintf("in %s, make the specifier %s at line %d name the one file it means, with its ending, or change map %s so that the files it can name stay together; commit, and run legion-carry again",
			refuse.Path(file), refuse.Path(sp.Value), line, s.m.ID),
	}
}

// pathsOrNone is paths for a diagnostic, or "no file" where there is none.
func pathsOrNone(paths []string) string {
	if len(paths) == 0 {
		return "no file"
	}
	return refuse.Paths(paths)
}
