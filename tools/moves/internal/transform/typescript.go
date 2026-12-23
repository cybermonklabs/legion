package transform

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type specBridge interface {
	Parse(context.Context, []tsbridge.File) ([]tsbridge.Parsed, error)
	Resolve(context.Context, []tsbridge.Query) ([]tsbridge.Resolution, error)
	WriteTree([]tsbridge.TreeFile) (*tsbridge.Tree, error)
}

type specBridgeKey struct{}

func acquireSpecBridge(ctx context.Context) (specBridge, func() error, error) {
	if b, ok := ctx.Value(specBridgeKey{}).(specBridge); ok {
		return b, func() error { return nil }, nil
	}
	b, release, err := tsbridge.Acquire(ctx)
	return b, release, err
}

// The specifier pass of a file_rename. TypeScript's own parser, run in Bun (tsbridge), reads each
// relative TypeScript or JavaScript specifier of a file the map's reads select, or of a file the
// move moves. Each one resolves by the standard APIs alone, against a skeleton of the tree: a
// module specifier to the union of what ts.resolveModuleName, with the options of the importer's
// own tsconfig.json, and Bun.resolveSync give it, and a new URL one as WHATWG URLs resolve. It is
// written again from the file's new directory to its targets' new paths in its own form, and the
// text written resolves again in the moved tree, which must give exactly those new paths.

// specSuffixes are the suffixes of the files the pass reads.
var specSuffixes = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// specifierFile reports whether e is a file the specifier pass reads: a blob that is no symbolic
// link, and whose path has one of the eight specifier suffixes (hasSpecifierSuffix).
func specifierFile(e gitx.Entry) bool {
	return e.Type == "blob" && e.Mode != "120000" && hasSpecifierSuffix(e.Path)
}

// hasSpecifierSuffix reports whether p ends in one of the eight specifier suffixes: .ts, .tsx,
// .mts, .cts, .js, .jsx, .mjs or .cjs.
func hasSpecifierSuffix(p string) bool {
	return slices.ContainsFunc(specSuffixes, func(x string) bool { return strings.HasSuffix(p, x) })
}

// specNamedEndings are the endings a specifier's last part splits on into a stem S and an ending
// E: E is the first of them that it ends in, or else the text from its last dot on.
var specNamedEndings = []string{".d.ts", ".d.mts", ".d.cts", ".mjs", ".mts", ".cjs", ".cts", ".ts", ".js", ".tsx", ".jsx", ".json"}

// specStemLines are the endings a rewrite writes as one another: for each line, the endings E it
// holds, and the endings of a file that a specifier with E names by its stem S, which the rewrite
// writes with E again. Any other E stands for S, then ".d", then E, then ".ts".
var specStemLines = []struct{ endings, stem []string }{
	{[]string{".ts", ".d.ts", ".js"}, []string{".ts", ".tsx", ".d.ts", ".js", ".jsx"}},
	{[]string{".tsx", ".jsx"}, []string{".tsx", ".ts", ".d.ts", ".jsx", ".js"}},
	{[]string{".mts", ".d.mts", ".mjs"}, []string{".mts", ".d.mts", ".mjs"}},
	{[]string{".cts", ".d.cts", ".cjs"}, []string{".cts", ".d.cts", ".cjs"}},
	{[]string{".json"}, []string{".d.json.ts", ".json"}},
}

// specAddedEndings are the ten endings a rewrite takes off a file it names without one, and
// after which index names the directory that holds it.
var specAddedEndings = []string{".tsx", ".jsx", ".ts", ".mts", ".cts", ".mjs", ".js", ".cjs", ".json", ".d.ts"}

// specJSEndings is the ending a specifier that writes JavaScript endings gives a TypeScript file,
// where the ending it wrote before cannot name the file's new name: .mjs for .mts.
var specJSEndings = map[string]string{".ts": ".js", ".tsx": ".jsx", ".d.ts": ".js", ".mts": ".mjs", ".d.mts": ".mjs", ".cts": ".cjs", ".d.cts": ".cjs"}

// specKind is how a specifier's value names a target: the form its rewrite keeps.
type specKind uint8

const (
	specSelf  specKind = iota // the file P itself, or a file named as itself
	specStem                  // P with its ending E given way to another (./a.js for a.ts)
	specAdded                 // P with an ending added (./foo for foo.ts)
	specIndex                 // index with an ending, directly under the directory P
	specDir                   // a directory: a new URL's, or the directory P whose package.json names the file
)

// specTarget is a file or a directory a specifier names, how its value names it, and the ending
// that form puts on. dir is the directory a specDir names: path itself where the target is a
// directory, and the directory P that holds it where the target is a file.
type specTarget struct {
	path   string
	kind   specKind
	ending string
	dir    string
}

// specValue is a specifier's value as the rewrite reads it: rel is the value without its ?… or
// #… suffix; slash is set where it ends in "/"; ending is E, where its last part holds a dot and
// names no directory (it does not end in "/", and its last part is no "." or "..").
type specValue struct {
	rel, suffix string
	slash       bool
	ending      string
}

func parseSpecValue(value string) specValue {
	v := specValue{rel: value}
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		v.rel, v.suffix = value[:i], value[i:]
	}
	last := v.rel[strings.LastIndexByte(v.rel, '/')+1:]
	v.slash = strings.HasSuffix(v.rel, "/")
	dir := v.slash || last == "." || last == ".."
	if dot := strings.LastIndexByte(last, '.'); !dir && dot >= 0 {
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

// stemEndings are the endings of E's line: those of a file a specifier with E names by its stem.
func stemEndings(e string) []string {
	for _, line := range specStemLines {
		if slices.Contains(line.endings, e) {
			return line.stem
		}
	}
	return []string{".d" + e + ".ts"}
}

// nameTarget is how the value v, read from the directory dir, names t, a target an API resolved
// it to: the form the rewrite keeps. It compares v with the path the API answered, and resolves
// nothing. With P the path v names from dir: a directory target is a directory v names; P itself
// is the file; P with an ending added (./foo for foo.ts) is that ending; P with v's ending E given
// way to another (./a.js for a.ts) is a stem; index with an ending directly under P is the
// directory's index; any other file under P is one the directory's package.json names, so v names
// the directory P; and any other file is named as itself.
func nameTarget(dir string, v specValue, t tsbridge.Target) specTarget {
	if t.Directory {
		return specTarget{path: t.Path, kind: specDir, dir: t.Path}
	}
	p := path.Join(dir, v.rel)
	if t.Path == p {
		return specTarget{path: t.Path, kind: specSelf}
	}
	if e, ok := endingAfter(t.Path, p); ok {
		return specTarget{path: t.Path, kind: specAdded, ending: e}
	}
	if v.ending != "" {
		if e, ok := endingAfter(t.Path, strings.TrimSuffix(p, v.ending)); ok {
			return specTarget{path: t.Path, kind: specStem, ending: e}
		}
	}
	// p is clean, so a path under it is p, "/" and the rest, or the rest alone where p is the root.
	under := p + "/"
	if p == "." {
		under = ""
	}
	if rest, ok := strings.CutPrefix(t.Path, under); ok {
		if e, ok := endingAfter(rest, "index"); ok {
			return specTarget{path: t.Path, kind: specIndex, ending: e}
		}
		return specTarget{path: t.Path, kind: specDir, dir: p}
	}
	return specTarget{path: t.Path, kind: specSelf}
}

// endingAfter is the ending n holds after p, where n is p and an ending: a text that starts with
// a dot and holds no "/".
func endingAfter(n, p string) (string, bool) {
	e, ok := strings.CutPrefix(n, p)
	return e, ok && strings.HasPrefix(e, ".") && !strings.Contains(e, "/")
}

// sortedPaths is the sorted set of the paths of the elements of list, each read by pathOf.
func sortedPaths[T any](list []T, pathOf func(T) string) []string {
	paths := make([]string, len(list))
	for i, x := range list {
		paths[i] = pathOf(x)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// writeSpecifier is the value that names n, the new path of the target t (for a specDir, the new
// place of the directory it names), from the directory dir, in the form of the old value v: its
// suffix; no ending where it had none; the ending it wrote, such as .js for a .ts file; a
// directory where it named one, with its "/" at the end. Where that form cannot name n, it is the
// nearest form that does: an index file that is no longer one is named by its stem, and a
// JavaScript ending the new name's line does not hold gives way to the one that names it (.mjs
// for .mts).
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
// otherwise only non_go_targets selects it, and the pass parses it for the ranges of its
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

// specRead is a file of the pass after its read step: its content, and either its specifiers or
// the refusal the pass gives it. diagnostics are TypeScript's parse diagnostics, for a file
// TypeScript cannot parse, whose refusal names the first of them.
type specRead struct {
	src         []byte
	cases       []specCase
	diagnostics []tsbridge.Diagnostic
	refusal     *refuse.Refusal
}

// specPass is the specifier pass of the map m on one tree, whose entries are entries and whose
// moved paths are moved.
type specPass struct {
	m       manifest.Manifest
	moved   map[string]string
	entries []gitx.Entry
	files   []specFile
}

// specCase is a specifier sp of file, and what resolution gives it. at are the places its file
// was parsed again with (parseAgain), sp.Modes[k] its mode at at[k]: inTree and inMoved for a
// file the pass resolves, inTree alone in ResolveSpecifiers, and none for any other. targets are
// what its value names in the tree, places their new paths, want the sorted set of those, and
// moves whether a target or the file moves; found is what the value read from the file's new
// path names in the moved tree. Where the move rewrites it, values are the texts its targets
// give, and refound is what the one text names in the moved tree.
type specCase struct {
	file    string
	sp      tsbridge.Specifier
	at      []tsbridge.Place
	v       specValue
	targets []specTarget
	places  []string
	want    []string
	moves   bool
	found   []string
	values  []string
	refound []string
}

// The places a file the pass resolves is parsed again with, each time at its old path
// (parseAgain), as indexes of its cases' at and of their specifiers' Modes.
const (
	inTree  = 0 // its path in the skeleton of the tree
	inMoved = 1 // its new path in the skeleton of the moved tree
)

// rewritten reports whether the move rewrites c: it names a target, the target or its file moves,
// and its old value read from the file's new path does not name exactly the targets' new paths.
func (c *specCase) rewritten() bool {
	return len(c.targets) > 0 && c.moves && !slices.Equal(c.found, c.want)
}

// query asks for the resolution of value, in c's form, from the place at (inTree or inMoved) of
// the places c's file was parsed again with: a module specifier's value without its ?… or #…
// suffix, in c's mode at that place, and a new URL one's whole, which WHATWG URL resolution reads
// itself, in no mode. A text the rewrite gives c resolves in that mode too: the text changes, and
// the syntax of the literal, which gives the mode, does not.
func (c *specCase) query(at int, value string) tsbridge.Query {
	q := tsbridge.Query{Place: c.at[at], Specifier: value, Form: c.sp.Form}
	if c.sp.Form != tsbridge.FormNewURL {
		q.Specifier, q.Mode = parseSpecValue(value).rel, c.sp.Modes[at]
	}
	return q
}

// newSpecPass selects the files of the pass: each file the pass reads (specifierFile) that reads
// selects at its old path or the move moves; and each such file that non_go_targets selects at
// its new path. They are in sorted path order, so one tree always gives the same first refusal.
func newSpecPass(ctx context.Context, r *gitx.Repo, m manifest.Manifest, entries []gitx.Entry, moved map[string]string) (*specPass, error) {
	s := &specPass{m: m, moved: moved, entries: entries}
	var paths, movedPaths []string
	for _, e := range entries {
		if specifierFile(e) {
			paths = append(paths, e.Path)
			movedPaths = append(movedPaths, newPath(moved, e.Path))
		}
	}
	reads, err := manifest.Select(ctx, r, m.Reads, paths)
	if err != nil {
		return nil, err
	}
	targets, err := manifest.Select(ctx, r, m.NonGoTargets, movedPaths)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !specifierFile(e) {
			continue
		}
		_, isMoved := moved[e.Path]
		rewrite := isMoved || reads[e.Path]
		if rewrite || targets[newPath(moved, e.Path)] {
			s.files = append(s.files, specFile{e, rewrite})
		}
	}
	slices.SortFunc(s.files, func(a, b specFile) int { return strings.Compare(a.Path, b.Path) })
	return s, nil
}

// run passes each file of the pass, whose content contents holds by blob id, with the bridge b,
// and returns each with its content and the ranges of its relative specifiers in that content.
// The read step parses every file once, at no place. Where a file the pass rewrites that the read
// step does not refuse holds a relative specifier, run resolves the specifiers (resolve) in one
// skeleton, written as the tree and then moved in place to the tree the move gives, whose .json
// files hold the content written gives their old paths where it gives one (the files outside the
// pass that the move rewrites): writing a skeleton of a large tree costs seconds, and moving it in
// place costs only the moved paths. Where none does, it writes no skeleton and resolves nothing.
// The files go in order, each specifier of a file in order, and the first file the pass refuses,
// in the read step or at a later parse (parseAgain), is refused before its specifiers, so the
// first refusal is the one a pass of one specifier at a time gives.
func (s *specPass) run(ctx context.Context, r *gitx.Repo, b specBridge, contents, written map[string][]byte) (map[string]specified, error) {
	files := make([]gitx.Entry, len(s.files))
	for i, f := range s.files {
		files[i] = f.Entry
	}
	read := readFiles(files, contents)
	if err := parseFiles(ctx, b, files, read); err != nil {
		return nil, err
	}
	// The pass resolves the files up to the first one the read step refuses, and refuses that one
	// after them, where no later parse refuses one of them.
	first := slices.IndexFunc(read, func(f specRead) bool { return f.refusal != nil })
	if first < 0 {
		first = len(read)
	}
	// The files the pass resolves: each file before first that it rewrites and that holds a
	// relative specifier. A file it reads only for non_go_targets is resolved nowhere.
	var resolved []int
	for i, f := range s.files[:first] {
		if f.rewrite && len(read[i].cases) > 0 {
			resolved = append(resolved, i)
		}
	}
	if len(resolved) > 0 {
		if err := s.resolve(ctx, r, b, files, read, resolved, written); err != nil {
			return nil, err
		}
	}
	out := make(map[string]specified, first)
	for i, f := range s.files {
		// The first file with a refusal is the first one the read step refuses, or a file before
		// it that a later parse refused: resolve parses again only files before that one.
		if read[i].refusal != nil {
			return nil, read[i].refusal
		}
		src, cases := read[i].src, read[i].cases
		if !f.rewrite {
			keep := make([]span, len(cases))
			for j, c := range cases {
				keep[j] = span{c.sp.Start, c.sp.End}
			}
			out[f.Path] = specified{src, keep}
			continue
		}
		content, keep, err := s.rewrite(ctx, src, cases)
		if err != nil {
			return nil, err
		}
		out[f.Path] = specified{content, keep}
	}
	return out, nil
}

// readFiles is the first part of the read step of the pass: each file of files, whose content
// contents holds by blob id, in order, with its content and, for a file that goes to no bridge
// call (unreadable), its unscanned-module refusal.
func readFiles(files []gitx.Entry, contents map[string][]byte) []specRead {
	read := make([]specRead, len(files))
	for i, f := range files {
		read[i].src = contents[f.OID]
		read[i].refusal = unreadable(f.Path, read[i].src)
	}
	return read
}

// parseFiles is the rest of the read step: the bridge b parses, in one call and at no place, each
// file of files that readFiles did not refuse, and read takes each one's specifiers, as cases, or
// its unscanned-module refusal: that of a file nested too deep for TypeScript's parser (tooDeep),
// that of a file with TypeScript's parse diagnostics, which names the first of them, and that of a
// file that holds a specifier whose literal is not valid UTF-8.
func parseFiles(ctx context.Context, b specBridge, files []gitx.Entry, read []specRead) error {
	var parse []tsbridge.File
	var at []int // at[k] is the index in files of parse[k].
	for i, f := range files {
		if read[i].refusal == nil {
			parse = append(parse, tsbridge.File{Path: f.Path, Source: read[i].src})
			at = append(at, i)
		}
	}
	if len(parse) == 0 {
		return nil
	}
	parsed, err := b.Parse(ctx, parse)
	if err != nil {
		return err
	}
	for k, p := range parsed {
		f, file := &read[at[k]], parse[k].Path
		switch {
		case p.TooDeep:
			f.refusal = tooDeep(file)
		case len(p.Diagnostics) > 0:
			d := p.Diagnostics[0]
			f.diagnostics = p.Diagnostics
			f.refusal = unscanned(file, fmt.Sprintf("at line %d, TypeScript's parser reports: %s", d.Line, d.Message),
				fmt.Sprintf("fix the syntax error in %s and run the command again", refuse.Path(file)))
		default:
			if f.cases, f.refusal, err = specCases(file, f.src, p.Specifiers); err != nil {
				return err
			}
		}
	}
	return nil
}

// parseAgain parses again with parse (the bridge's Parse), in one call, the file files[i] of each
// i of again, whose cases read[i] holds, at its old path, from whose suffix TypeScript takes its
// script kind, with the places places gives it, and adds to each of its cases those places, after
// the ones it had, and its specifier's modes at them. A later parse of one path and one text
// finds the same literals where it reads the file to its end, so one that reads the file to its
// end and gives it other specifiers than the read step read in it is an error. A later parse need
// not read the file to its end: TypeScript's parser can run out of stack at a depth that goes
// down within one Bun process, so it can find too deep (tsbridge.Parsed.TooDeep) a file the read
// step read whole. Such a file gets, in read, the refusal the read step gives a file it finds too
// deep (tooDeep), in place of its cases. parseAgain returns again, filtered in place, without the
// files it refuses, which go to no later batch.
func parseAgain(ctx context.Context, parse func(context.Context, []tsbridge.File) ([]tsbridge.Parsed, error), files []gitx.Entry, read []specRead, again []int, places func(i int) []tsbridge.Place) ([]int, error) {
	asked := make([]tsbridge.File, len(again))
	for k, i := range again {
		asked[k] = tsbridge.File{Path: files[i].Path, Source: read[i].src, At: places(i)}
	}
	parsed, err := parse(ctx, asked)
	if err != nil {
		return nil, err
	}
	kept := again[:0]
	for k, i := range again {
		if parsed[k].TooDeep {
			read[i].cases, read[i].refusal = nil, tooDeep(files[i].Path)
			continue
		}
		cases, specs := read[i].cases, parsed[k].Specifiers
		if !slices.EqualFunc(cases, specs, func(c specCase, sp tsbridge.Specifier) bool { return sameReading(c.sp, sp) }) {
			return nil, fmt.Errorf("the TypeScript bridge's parse of %s at its places in a skeleton gave other specifiers than its first", refuse.Path(files[i].Path))
		}
		kept = append(kept, i)
		if len(cases) == 0 {
			continue
		}
		// The cases of a file share its places.
		at := slices.Concat(cases[0].at, asked[k].At)
		for j := range cases {
			cases[j].at = at
			cases[j].sp.Modes = append(cases[j].sp.Modes, specs[j].Modes...)
		}
	}
	return kept, nil
}

// sameReading reports whether a and b are one reading of a specifier: the same range, form, text,
// quote and value, whatever their modes.
func sameReading(a, b tsbridge.Specifier) bool {
	return a.Start == b.Start && a.End == b.End && a.Form == b.Form && a.Text == b.Text && a.Quote == b.Quote && a.Value == b.Value
}

// unreadable is the refusal of a file of the pass that goes to no bridge call, at path file and
// with the content src: its path is not valid UTF-8, which TypeScript's and Bun's resolvers take
// as text, or it starts with a UTF-16 byte-order mark, after which TypeScript reads UTF-16. It is
// nil for every other file.
func unreadable(file string, src []byte) *refuse.Refusal {
	if !utf8.ValidString(file) {
		return unscanned(file, fmt.Sprintf("its path %s is not valid UTF-8, and TypeScript's and Bun's resolvers take a path as text", refuse.Path(file)),
			fmt.Sprintf("rename %s to a name that is valid UTF-8 and run the command again", refuse.Path(file)))
	}
	if len(src) >= 2 && (src[0] == 0xff && src[1] == 0xfe || src[0] == 0xfe && src[1] == 0xff) {
		return unscanned(file, fmt.Sprintf("it starts with the UTF-16 byte-order mark %X %X: TypeScript reads it as UTF-16, and the rewrite writes UTF-8 bytes", src[0], src[1]),
			fmt.Sprintf("save %s as UTF-8 and run the command again", refuse.Path(file)))
	}
	return nil
}

// specCases are the specifiers the bridge read in file, whose content is src, each held to src:
// it starts where the one before it has ended, its range lies in src and holds its text. A
// specifier whose literal's bytes are not valid UTF-8 is the file's refusal instead, which comes
// before the check of its text, since the bridge's text holds U+FFFD for such a byte.
func specCases(file string, src []byte, specs []tsbridge.Specifier) ([]specCase, *refuse.Refusal, error) {
	cases := make([]specCase, len(specs))
	end := 0
	for i, sp := range specs {
		inside := sp.Start >= end && sp.End >= sp.Start && sp.End <= len(src)
		if inside && !utf8.Valid(src[sp.Start:sp.End]) {
			line := lineAt(src, sp.Start)
			return nil, unscanned(file, fmt.Sprintf("at line %d, a specifier's literal holds a byte that is not valid UTF-8, which TypeScript reads as U+FFFD", line),
				fmt.Sprintf("write the specifier at line %d of %s in UTF-8 and run the command again", line, refuse.Path(file))), nil
		}
		if !inside || string(src[sp.Start:sp.End]) != sp.Text || len(sp.Quote) != 1 {
			return nil, nil, fmt.Errorf("the TypeScript bridge gave %s a specifier %q at bytes %d to %d, which is not the file's text there or overlaps the one before", refuse.Path(file), sp.Text, sp.Start, sp.End)
		}
		end = sp.End
		cases[i] = specCase{file: file, sp: sp, v: parseSpecValue(sp.Value)}
	}
	return cases, nil, nil
}

// casesOf are the cases of the files of read whose indexes are list, in their order, each where
// read holds it.
func casesOf(read []specRead, list []int) []*specCase {
	var cases []*specCase
	for _, i := range list {
		for j := range read[i].cases {
			cases = append(cases, &read[i].cases[j])
		}
	}
	return cases
}

// firstBatch is the first batch of the pass: it resolves with b the value of each specifier of
// cases from its file's path in the skeleton of the tree (inTree), in its mode there. That gives
// the specifier its targets. The answers are in cases' order.
func firstBatch(ctx context.Context, b specBridge, cases []*specCase) ([]tsbridge.Resolution, error) {
	queries := make([]tsbridge.Query, len(cases))
	for k, c := range cases {
		queries[k] = c.query(inTree, c.sp.Value)
	}
	return b.Resolve(ctx, queries)
}

// resolve resolves with b each specifier of the files of resolved, in file and then source order,
// in three batches, in one skeleton it writes and removes before it returns. Each file of
// resolved, a rewrite file of read before the first one the read step refuses, that holds a
// relative specifier, is parsed again at its path in the skeleton of the tree (inTree), from
// which the first batch resolves each specifier's value, in its mode there, which gives its
// targets (firstBatch). Then the skeleton is moved in place to the tree the move gives
// (tsbridge.Tree.Move), whose .json files hold the content written gives their old paths where it
// gives one, and each such file is parsed again at its old path, from whose suffix TypeScript
// takes its script kind, with its new path in the moved skeleton as its place (inMoved), from
// which the second batch resolves the same value, in its mode there, and the third, for each
// specifier the move rewrites to one text, that text, in that mode. A file that one of the two
// parses refuses (parseAgain) has its refusal in read, and goes to no later batch.
func (s *specPass) resolve(ctx context.Context, r *gitx.Repo, b specBridge, files []gitx.Entry, read []specRead, resolved []int, written map[string][]byte) (err error) {
	tree, err := writeSkeleton(ctx, r, b, s.entries)
	if err != nil {
		return err
	}
	// The skeleton is tree until Move, which leaves tree removed whatever it returns, and moved
	// after it.
	var moved *tsbridge.Tree
	defer func() {
		if removeErr := errors.Join(tree.Remove(), moved.Remove()); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
		return []tsbridge.Place{inTree: {Root: tree.Root(), Importer: files[i].Path}}
	})
	if err != nil {
		return err
	}
	pending := casesOf(read, resolved)
	answers, err := firstBatch(ctx, b, pending)
	if err != nil {
		return err
	}
	for k, c := range pending {
		s.name(c, answers[k].Targets)
	}

	// The moved skeleton holds the content the move writes to each file whose content a skeleton
	// holds (skeletonHolds): a .json file of written, each of which is a blob that is no symbolic
	// link.
	rewritten := map[string][]byte{}
	for p, content := range written {
		if tsbridge.ReadsContent(p) {
			rewritten[p] = content
		}
	}
	if moved, err = tree.Move(s.moved, rewritten); err != nil {
		return err
	}
	// The place it adds is at inMoved, after inTree.
	resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
		return []tsbridge.Place{{Root: moved.Root(), Importer: newPath(s.moved, files[i].Path)}}
	})
	if err != nil {
		return err
	}
	pending = casesOf(read, resolved)
	queries := make([]tsbridge.Query, len(pending))
	for k, c := range pending {
		queries[k] = c.query(inMoved, c.sp.Value)
	}
	if answers, err = b.Resolve(ctx, queries); err != nil {
		return err
	}
	var again []*specCase
	queries = queries[:0]
	for k, c := range pending {
		c.found = sortedPaths(answers[k].Targets, func(t tsbridge.Target) string { return t.Path })
		if !c.rewritten() {
			continue
		}
		c.values = s.values(c)
		if len(c.values) == 1 {
			queries = append(queries, c.query(inMoved, c.values[0]))
			again = append(again, c)
		}
	}
	if len(again) == 0 {
		return nil
	}
	if answers, err = b.Resolve(ctx, queries); err != nil {
		return err
	}
	for k, c := range again {
		c.refound = sortedPaths(answers[k].Targets, func(t tsbridge.Target) string { return t.Path })
	}
	return nil
}

// writeSkeleton writes with b the skeleton of the tree whose entries are entries (skeletonFiles).
func writeSkeleton(ctx context.Context, r *gitx.Repo, b specBridge, entries []gitx.Entry) (*tsbridge.Tree, error) {
	blobs, err := skeletonBlobs(ctx, r, entries)
	if err != nil {
		return nil, err
	}
	return b.WriteTree(skeletonFiles(entries, blobs))
}

// skeletonHolds reports whether a skeleton holds the content of the entry e: a blob that is no
// symbolic link, and whose content resolution reads (tsbridge.ReadsContent).
func skeletonHolds(e gitx.Entry) bool {
	return e.Type == "blob" && e.Mode != "120000" && tsbridge.ReadsContent(e.Path)
}

// skeletonBlobs are the contents, by blob id, of the entries whose content a skeleton holds.
func skeletonBlobs(ctx context.Context, r *gitx.Repo, entries []gitx.Entry) (map[string][]byte, error) {
	var oids []string
	seen := map[string]bool{}
	for _, e := range entries {
		if skeletonHolds(e) && !seen[e.OID] {
			seen[e.OID] = true
			oids = append(oids, e.OID)
		}
	}
	return r.Blobs(ctx, oids)
}

// skeletonFiles are the files of the skeleton of the tree whose entries are entries: every path as
// an empty file, but each file whose content a skeleton holds (skeletonHolds) with its content
// from blobs. A symbolic link and a gitlink are empty files.
func skeletonFiles(entries []gitx.Entry, blobs map[string][]byte) []tsbridge.TreeFile {
	files := make([]tsbridge.TreeFile, len(entries))
	for i, e := range entries {
		files[i].Path = e.Path
		if skeletonHolds(e) {
			files[i].Content = blobs[e.OID]
		}
	}
	return files
}

// FileSpecifiers is a file the specifier pass reads, as ResolveSpecifiers gives it: its path, and
// either TypeScript's parse diagnostics, for a file TypeScript cannot parse; or Refused, the reason
// of the refusal the pass gives a file it refuses for another cause (a path or a specifier's
// literal that is not valid UTF-8, a UTF-16 byte-order mark, or a file nested too deep for
// TypeScript's parser, which runs out of stack on it at one of its parses); or its relative
// specifiers in source order, where Resolutions[i] is where Specifiers[i] resolves.
type FileSpecifiers struct {
	Path        string
	Diagnostics []tsbridge.Diagnostic
	Refused     string
	Specifiers  []tsbridge.Specifier
	Resolutions []tsbridge.Resolution
}

// ResolveSpecifiers reads, with the bridge tsbridge.Acquire gives ctx, each file of tree that the
// pass reads (specifierFile) and selected selects, in path order, with the pass's own read step
// (readFiles, then parseFiles, which parses at no place), and resolves each relative specifier of
// each file it does not refuse as the pass resolves it in that tree. Where such a file holds one,
// it writes the pass's own skeleton of every path of the tree, parses each such file again with
// its path there as its place (parseAgain, which refuses a file that parse finds too deep), and
// runs the pass's own first batch, which resolves each specifier's value from its file's path
// there, in its mode there; where none does, it writes no skeleton. A URL answer's URL is
// relative to the tree's root. With no file to read it starts no bridge.
func ResolveSpecifiers(ctx context.Context, r *gitx.Repo, tree string, selected func(path string) bool) (_ []FileSpecifiers, err error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return nil, err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return nil, err
	}
	var files []gitx.Entry
	var oids []string
	seen := map[string]bool{}
	for _, e := range entries {
		if specifierFile(e) && selected(e.Path) {
			files = append(files, e)
			if !seen[e.OID] {
				seen[e.OID] = true
				oids = append(oids, e.OID)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	slices.SortFunc(files, func(a, b gitx.Entry) int { return strings.Compare(a.Path, b.Path) })
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	b, release, err := acquireSpecBridge(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	read := readFiles(files, contents)
	if err = parseFiles(ctx, b, files, read); err != nil {
		return nil, err
	}
	// The files it resolves: each file that holds a relative specifier, which the read step does
	// not refuse.
	var resolved []int
	for i, f := range read {
		if len(f.cases) > 0 {
			resolved = append(resolved, i)
		}
	}
	var answers []tsbridge.Resolution
	if len(resolved) > 0 {
		var skel *tsbridge.Tree
		if skel, err = writeSkeleton(ctx, r, b, entries); err != nil {
			return nil, err
		}
		resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
			return []tsbridge.Place{inTree: {Root: skel.Root(), Importer: files[i].Path}}
		})
		if err == nil {
			answers, err = firstBatch(ctx, b, casesOf(read, resolved))
		}
		if removeErr := skel.Remove(); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
		if err != nil {
			return nil, err
		}
	}
	out := make([]FileSpecifiers, len(read))
	k := 0
	for i, f := range read {
		out[i].Path = files[i].Path
		switch {
		case f.diagnostics != nil:
			out[i].Diagnostics = f.diagnostics
		case f.refusal != nil:
			out[i].Refused = f.refusal.Reason
		default:
			out[i].Specifiers = make([]tsbridge.Specifier, len(f.cases))
			for j, c := range f.cases {
				out[i].Specifiers[j] = c.sp
			}
			out[i].Resolutions = answers[k : k+len(f.cases)]
			k += len(f.cases)
		}
	}
	return out, nil
}

// name sets c's targets from the targets the APIs resolved its value to in the tree, read from its
// file's directory, with the new place of each, and whether a target or the file moves.
func (s *specPass) name(c *specCase, targets []tsbridge.Target) {
	dir := path.Dir(c.file)
	_, c.moves = s.moved[c.file]
	c.targets = make([]specTarget, len(targets))
	c.places = make([]string, len(targets))
	for i, t := range targets {
		c.targets[i] = nameTarget(dir, c.v, t)
		c.places[i] = s.place(c.targets[i])
		c.moves = c.moves || c.places[i] != t.Path
	}
	c.want = slices.Compact(slices.Sorted(slices.Values(c.places)))
}

// values are the texts c's targets give, each once: the value that names the target's new path
// (a specDir's, its directory's new place) from the file's new directory, in the old value's form.
func (s *specPass) values(c *specCase) []string {
	dir := path.Dir(newPath(s.moved, c.file))
	var values []string
	for i, t := range c.targets {
		n := c.places[i]
		if t.kind == specDir {
			n = s.placeDir(t.dir)
		}
		if w := writeSpecifier(dir, c.v, t, n); !slices.Contains(values, w) {
			values = append(values, w)
		}
	}
	return values
}

// rewrite gives file's content src with each of its specifiers at its text in the moved tree,
// every other byte kept, and the range of each specifier in the content it gives.
func (s *specPass) rewrite(ctx context.Context, src []byte, cases []specCase) ([]byte, []span, error) {
	var out []byte
	keep := make([]span, 0, len(cases))
	at, shift := 0, 0
	for i := range cases {
		sp := cases[i].sp
		text, err := s.specifier(ctx, src, &cases[i])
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

// specifier is the text of c's specifier, of a file whose content is src, in the moved tree. Its
// targets in the old tree and their new paths decide it: with no target, or where neither a target
// nor the file moves, or where the old text read from the file's new path names exactly the new
// paths, it stays; otherwise each target gives the text that names its new path, and two texts are
// refused. The text names, in the moved tree, exactly the new paths, or it is refused.
func (s *specPass) specifier(ctx context.Context, src []byte, c *specCase) (string, error) {
	sp := c.sp
	text, value, found := sp.Text, sp.Value, c.found
	if c.rewritten() {
		if len(c.values) > 1 {
			return "", s.refuse(ctx, c.file, src, sp, fmt.Sprintf("it names %s, which the move takes to %s, and one specifier cannot name them all: it would be each of %s",
				refuse.Paths(sortedPaths(c.targets, func(t specTarget) string { return t.path })), refuse.Paths(c.want), refuse.Paths(c.values)))
		}
		value = c.values[0]
		text, found = specLiteral(sp.Quote[0], value), c.refound
	}
	if !slices.Equal(found, c.want) {
		named := "it names no file"
		if len(c.targets) > 0 {
			named = fmt.Sprintf("it names %s, which the move takes to %s", refuse.Paths(sortedPaths(c.targets, func(t specTarget) string { return t.path })), refuse.Paths(c.want))
		}
		return "", s.refuse(ctx, c.file, src, sp, fmt.Sprintf("%s, and in the moved tree %s names %s", named, refuse.Path(value), pathsOrNone(found)))
	}
	return text, nil
}

// place is the new path of the target t: a file's by the move, and a directory target's by
// placeDir.
func (s *specPass) place(t specTarget) string {
	if t.kind == specDir && t.dir == t.path {
		return s.placeDir(t.path)
	}
	return newPath(s.moved, t.path)
}

// placeDir is the new place of the directory d: under the destination where a source of the map
// is d or holds it, else d. A source that is a file holds no directory, so every source that is a
// directory's prefix is a directory.
func (s *specPass) placeDir(d string) string {
	for i, source := range s.m.Sources {
		if rest, ok := strings.CutPrefix(d+"/", source+"/"); ok {
			return strings.TrimSuffix(s.m.Destinations[i]+"/"+rest, "/")
		}
	}
	return d
}

// refuse is the ambiguous-specifier refusal of the specifier sp of file, for the reason why.
func (s *specPass) refuse(ctx context.Context, file string, src []byte, sp tsbridge.Specifier, why string) error {
	line := lineAt(src, sp.Start)
	return &refuse.Refusal{
		Kind:    "ambiguous-specifier",
		Subject: refuse.Path(file),
		Reason:  fmt.Sprintf("map %s cannot carry the specifier %s at line %d: %s", s.m.ID, refuse.Path(sp.Value), line, why),
		Next: fmt.Sprintf("in %s, make the specifier %s at line %d name the one file it means, with its ending, or change map %s so that the files it can name stay together; commit, and %s",
			refuse.Path(file), refuse.Path(sp.Value), line, s.m.ID, refuse.Retry(ctx)),
	}
}

// unscanned is the unscanned-module refusal of file, which the pass refuses for the reason why;
// next says what lets the author go on.
func unscanned(file, why, next string) *refuse.Refusal {
	return &refuse.Refusal{Kind: "unscanned-module", Subject: refuse.Path(file), Reason: why, Next: next}
}

// tooDeep is the unscanned-module refusal of file, nested too deep for TypeScript's parser, which
// ran out of stack on it (tsbridge.Parsed.TooDeep): in the read step, or at a later parse of it.
func tooDeep(file string) *refuse.Refusal {
	return unscanned(file, "TypeScript's parser ran out of stack on it",
		fmt.Sprintf("make the code of %s nest less deeply and run the command again", refuse.Path(file)))
}

// lineAt is the 1-based line of the byte offset pos of src, where "\n", "\r\n" and "\r" each end a
// line.
func lineAt(src []byte, pos int) int {
	if pos > len(src) {
		pos = len(src)
	}
	line := 1
	for i := 0; i < pos; i++ {
		switch src[i] {
		case '\n':
			line++
		case '\r':
			line++
			if i+1 < pos && src[i+1] == '\n' {
				i++
			}
		}
	}
	return line
}

// pathsOrNone is paths for a diagnostic, or "no file" where there is none.
func pathsOrNone(paths []string) string {
	if len(paths) == 0 {
		return "no file"
	}
	return refuse.Paths(paths)
}
