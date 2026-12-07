package transform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// The specifier pass of a file_rename. TypeScript's own parser, run in Bun (tsbridge), reads each
// relative TypeScript or JavaScript specifier of a file the map's reads select, or of a file the
// move moves. Each one resolves by the standard APIs alone, against a skeleton of the tree: a
// module specifier to the union of what ts.resolveModuleName, with the options of the importer's
// own tsconfig.json, and Bun.resolveSync give it, and a new URL one as WHATWG URLs resolve. It is
// written again from the file's new directory to its targets' new paths in its own form, and the
// text written resolves again in the moved tree, which must give exactly those new paths.

// Specifier is one relative TypeScript or JavaScript module specifier, as TypeScript's parser
// reads it.
type Specifier struct {
	Start int           // byte offset of the literal token, opening quote included, in src
	End   int           // byte offset just past the closing quote in src
	Quote byte          // '\'', '"', or '`'
	Value string        // decoded string value of the literal
	Text  string        // raw source bytes of the literal token, quotes included
	Form  SpecifierForm // the construct that holds the literal
}

// SpecifierForm is the construct that holds a specifier, named as the bridge names it.
type SpecifierForm string

// The forms of a specifier.
const (
	FormImport       SpecifierForm = "import"        // import … from "s", import "s"
	FormExport       SpecifierForm = "export"        // export … from "s"
	FormImportCall   SpecifierForm = "import-call"   // import("s")
	FormImportType   SpecifierForm = "import-type"   // import("s") in a type
	FormImportEquals SpecifierForm = "import-equals" // import n = require("s")
	FormRequire      SpecifierForm = "require"       // require("s")
	FormNewURL       SpecifierForm = "new-url"       // new URL("s", import.meta.url)
	FormMockModule   SpecifierForm = "mock-module"   // mock.module("s", …)
)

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

// targetPaths is the sorted set of the paths of targets.
func targetPaths(targets []specTarget) []string {
	paths := make([]string, len(targets))
	for i, t := range targets {
		paths[i] = t.path
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// resolvedPaths is the sorted set of the paths of the targets an API resolved a specifier to.
func resolvedPaths(targets []tsbridge.Target) []string {
	paths := make([]string, len(targets))
	for i, t := range targets {
		paths[i] = t.Path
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

// specPass is the specifier pass of the map m on one tree, whose entries are entries and whose
// moved paths are moved.
type specPass struct {
	m       manifest.Manifest
	moved   map[string]string
	entries []gitx.Entry
	files   []specFile
}

// specCase is a specifier sp of file and what resolution gives it. targets are what its value
// names in the tree, places their new paths, want the sorted set of those, and moves whether a
// target or the file moves; found is what the value read from the file's new path names in the
// moved tree. Where the move rewrites it, values are the texts its targets give, and refound is
// what the one text names in the moved tree.
type specCase struct {
	file    string
	sp      Specifier
	v       specValue
	targets []specTarget
	places  []string
	want    []string
	moves   bool
	found   []string
	values  []string
	refound []string
}

// rewritten reports whether the move rewrites c: it names a target, the target or its file moves,
// and its old value read from the file's new path does not name exactly the targets' new paths.
func (c *specCase) rewritten() bool {
	return len(c.targets) > 0 && c.moves && !slices.Equal(c.found, c.want)
}

// query asks for the resolution of value, in c's form, from the file importer of tree: a module
// specifier's value without its ?… or #… suffix, and a new URL one's whole, which WHATWG URL
// resolution reads itself.
func (c *specCase) query(tree *tsbridge.Tree, importer, value string) tsbridge.Query {
	if c.sp.Form != FormNewURL {
		value = parseSpecValue(value).rel
	}
	return tsbridge.Query{Root: tree.Root(), Importer: importer, Specifier: value, Form: string(c.sp.Form)}
}

// newSpecPass selects the files of the pass: each file the pass reads (SpecifierFile) that reads
// selects at its old path or the move moves; and each such file that non_go_targets selects at
// its new path. They are in sorted path order, so one tree always gives the same first refusal.
func newSpecPass(m manifest.Manifest, entries []gitx.Entry, moved map[string]string) *specPass {
	s := &specPass{m: m, moved: moved, entries: entries}
	for _, e := range entries {
		if !SpecifierFile(e) {
			continue
		}
		_, isMoved := moved[e.Path]
		rewrite := isMoved || manifest.MatchAny(m.Reads, e.Path)
		if rewrite || manifest.MatchAny(m.NonGoTargets, newPath(moved, e.Path)) {
			s.files = append(s.files, specFile{e, rewrite})
		}
	}
	slices.SortFunc(s.files, func(a, b specFile) int { return strings.Compare(a.Path, b.Path) })
	return s
}

// run passes each file of the pass, whose content contents holds by blob id, with the bridge b,
// and returns each with its content and the ranges of its relative specifiers in that content.
// The files go in order, each specifier of a file in order, and a file TypeScript cannot parse
// is refused before its specifiers, so the first refusal is the one a pass of one specifier at a
// time gives.
func (s *specPass) run(ctx context.Context, r *gitx.Repo, b *tsbridge.Bridge, contents map[string][]byte) (map[string]specified, error) {
	files := make([]tsbridge.File, len(s.files))
	for i, f := range s.files {
		files[i] = tsbridge.File{Path: f.Path, Source: contents[f.OID]}
	}
	parsed, err := b.Parse(files)
	if err != nil {
		return nil, err
	}
	// Each file's specifiers, up to the first file TypeScript cannot parse: the pass refuses that
	// one, and no file after it is passed.
	cases := make([][]specCase, len(s.files))
	read := len(s.files)
	for i, p := range parsed {
		if len(p.Diagnostics) > 0 {
			read = i
			break
		}
		if cases[i], err = specCases(s.files[i].Path, files[i].Source, p.Specifiers); err != nil {
			return nil, err
		}
	}
	if err := s.resolve(ctx, r, b, cases[:read]); err != nil {
		return nil, err
	}
	out := make(map[string]specified, read)
	for i, f := range s.files {
		if i == read {
			return nil, unscanned(f.Path, parsed[i].Diagnostics[0])
		}
		src := files[i].Source
		if !f.rewrite {
			keep := make([]span, len(cases[i]))
			for j, c := range cases[i] {
				keep[j] = span{c.sp.Start, c.sp.End}
			}
			out[f.Path] = specified{src, keep}
			continue
		}
		content, keep, err := s.rewrite(src, cases[i])
		if err != nil {
			return nil, err
		}
		out[f.Path] = specified{content, keep}
	}
	return out, nil
}

// specCases are the specifiers the bridge read in file, whose content is src, each held to src:
// its range holds its text, and it starts where the one before it has ended.
func specCases(file string, src []byte, specs []tsbridge.Specifier) ([]specCase, error) {
	cases := make([]specCase, len(specs))
	end := 0
	for i, sp := range specs {
		if sp.Start < end || sp.End < sp.Start || sp.End > len(src) || string(src[sp.Start:sp.End]) != sp.Text || len(sp.Quote) != 1 {
			return nil, fmt.Errorf("the TypeScript bridge gave %s a specifier %q at bytes %d to %d, which is not the file's text there or overlaps the one before", refuse.Path(file), sp.Text, sp.Start, sp.End)
		}
		end = sp.End
		cases[i] = specCase{
			file: file,
			sp:   Specifier{Start: sp.Start, End: sp.End, Quote: sp.Quote[0], Value: sp.Value, Text: sp.Text, Form: SpecifierForm(sp.Form)},
			v:    parseSpecValue(sp.Value),
		}
	}
	return cases, nil
}

// resolve resolves each specifier of the rewrite files of cases with b, in three batches: its
// value from its file in a skeleton of the tree, which gives its targets; the same value from the
// file's new path in the moved skeleton; and, for each specifier the move rewrites to one text,
// that text from the file's new path in the moved skeleton. It writes no skeleton where no rewrite
// file holds a specifier, and removes the one it wrote.
func (s *specPass) resolve(ctx context.Context, r *gitx.Repo, b *tsbridge.Bridge, cases [][]specCase) (err error) {
	var pending []*specCase
	for i, list := range cases {
		if s.files[i].rewrite {
			for j := range list {
				pending = append(pending, &list[j])
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	tree, err := s.skeleton(ctx, r, b)
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := tree.Remove(); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()

	queries := make([]tsbridge.Query, len(pending))
	for k, c := range pending {
		queries[k] = c.query(tree, c.file, c.sp.Value)
	}
	answers, err := b.Resolve(queries)
	if err != nil {
		return err
	}
	for k, c := range pending {
		s.name(c, answers[k].Targets)
	}

	moved, err := tree.Move(s.moved)
	if err != nil {
		return err
	}
	tree = moved
	for k, c := range pending {
		queries[k] = c.query(tree, newPath(s.moved, c.file), c.sp.Value)
	}
	if answers, err = b.Resolve(queries); err != nil {
		return err
	}
	var again []*specCase
	queries = queries[:0]
	for k, c := range pending {
		c.found = resolvedPaths(answers[k].Targets)
		if !c.rewritten() {
			continue
		}
		c.values = s.values(c)
		if len(c.values) == 1 {
			queries = append(queries, c.query(tree, newPath(s.moved, c.file), c.values[0]))
			again = append(again, c)
		}
	}
	if len(again) == 0 {
		return nil
	}
	if answers, err = b.Resolve(queries); err != nil {
		return err
	}
	for k, c := range again {
		c.refound = resolvedPaths(answers[k].Targets)
	}
	return nil
}

// skeleton writes the tree's skeleton with b: every path of the tree as an empty file, but each
// file whose content resolution reads (tsbridge.ReadsContent) with that content. A symbolic link
// and a gitlink are empty files.
func (s *specPass) skeleton(ctx context.Context, r *gitx.Repo, b *tsbridge.Bridge) (*tsbridge.Tree, error) {
	reads := func(e gitx.Entry) bool {
		return e.Type == "blob" && e.Mode != "120000" && tsbridge.ReadsContent(e.Path)
	}
	var oids []string
	seen := map[string]bool{}
	for _, e := range s.entries {
		if reads(e) && !seen[e.OID] {
			seen[e.OID] = true
			oids = append(oids, e.OID)
		}
	}
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	files := make([]tsbridge.TreeFile, len(s.entries))
	for i, e := range s.entries {
		files[i].Path = e.Path
		if reads(e) {
			files[i].Content = contents[e.OID]
		}
	}
	return b.WriteTree(files)
}

// FileSpecifiers is a file the specifier pass reads, as ResolveSpecifiers gives it: its path, and
// either TypeScript's parse diagnostics, for a file TypeScript cannot parse, or its relative
// specifiers in source order, where Resolutions[i] is where Specifiers[i] resolves.
type FileSpecifiers struct {
	Path        string
	Diagnostics []tsbridge.Diagnostic
	Specifiers  []Specifier
	Resolutions []tsbridge.Resolution
}

// ResolveSpecifiers reads, with the bridge tsbridge.Acquire gives ctx, each file of tree that the
// pass reads (SpecifierFile) and selected selects, in path order, and resolves each of its
// relative specifiers as the pass resolves it in that tree: the pass's own query of it from its
// file, against the pass's own skeleton of every path of the tree. A resolution's URL names the
// skeleton's temporary root, so it is given relative to the tree's root instead (treeURL). With
// no such file it starts no bridge.
func ResolveSpecifiers(ctx context.Context, r *gitx.Repo, tree string, selected func(path string) bool) (_ []FileSpecifiers, err error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return nil, err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return nil, err
	}
	var read []gitx.Entry
	var oids []string
	seen := map[string]bool{}
	for _, e := range entries {
		if SpecifierFile(e) && selected(e.Path) {
			read = append(read, e)
			if !seen[e.OID] {
				seen[e.OID] = true
				oids = append(oids, e.OID)
			}
		}
	}
	if len(read) == 0 {
		return nil, nil
	}
	slices.SortFunc(read, func(a, b gitx.Entry) int { return strings.Compare(a.Path, b.Path) })
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	b, release, err := tsbridge.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	files := make([]tsbridge.File, len(read))
	for i, e := range read {
		files[i] = tsbridge.File{Path: e.Path, Source: contents[e.OID]}
	}
	parsed, err := b.Parse(files)
	if err != nil {
		return nil, err
	}
	out := make([]FileSpecifiers, len(read))
	var pending []*specCase
	for i, p := range parsed {
		out[i].Path = read[i].Path
		if len(p.Diagnostics) > 0 {
			out[i].Diagnostics = p.Diagnostics
			continue
		}
		cases, err := specCases(read[i].Path, files[i].Source, p.Specifiers)
		if err != nil {
			return nil, err
		}
		out[i].Specifiers = make([]Specifier, len(cases))
		for j := range cases {
			out[i].Specifiers[j] = cases[j].sp
			pending = append(pending, &cases[j])
		}
	}
	if len(pending) == 0 {
		return out, nil
	}
	skel, err := (&specPass{entries: entries}).skeleton(ctx, r, b)
	if err != nil {
		return nil, err
	}
	root := skel.Root()
	defer func() {
		if removeErr := skel.Remove(); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	queries := make([]tsbridge.Query, len(pending))
	for k, c := range pending {
		queries[k] = c.query(skel, c.file, c.sp.Value)
	}
	answers, err := b.Resolve(queries)
	if err != nil {
		return nil, err
	}
	k := 0
	for i := range out {
		out[i].Resolutions = answers[k : k+len(out[i].Specifiers)]
		for j := range out[i].Resolutions {
			out[i].Resolutions[j].URL = treeURL(root, out[i].Resolutions[j].URL)
		}
		k += len(out[i].Specifiers)
	}
	return out, nil
}

// treeURL is the file URL u of a path under or beside the skeleton at root, written relative to
// root as the tree's paths are, its "/" at the end, query and fragment kept:
// "src/shell/roving.ts#top", "src/shell/" for a directory, "./" for the root itself, and
// "../x" above it. "" (no URL) stays "", as does any URL that is no file URL.
func treeURL(root, u string) string {
	parsed, err := url.Parse(u)
	if u == "" || err != nil || parsed.Scheme != "file" {
		return u
	}
	rel, err := filepath.Rel(root, filepath.FromSlash(parsed.Path))
	if err != nil {
		return u
	}
	p := filepath.ToSlash(rel)
	if strings.HasSuffix(parsed.Path, "/") {
		p += "/"
	}
	return (&url.URL{Path: p, RawQuery: parsed.RawQuery, Fragment: parsed.Fragment}).String()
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
func (s *specPass) rewrite(src []byte, cases []specCase) ([]byte, []span, error) {
	var out []byte
	keep := make([]span, 0, len(cases))
	at, shift := 0, 0
	for i := range cases {
		sp := cases[i].sp
		text, err := s.specifier(src, &cases[i])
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
func (s *specPass) specifier(src []byte, c *specCase) (string, error) {
	sp := c.sp
	text, value, found := sp.Text, sp.Value, c.found
	if c.rewritten() {
		if len(c.values) > 1 {
			return "", s.refuse(c.file, src, sp, fmt.Sprintf("it names %s, which the move takes to %s, and one specifier cannot name them all: it would be each of %s",
				refuse.Paths(targetPaths(c.targets)), refuse.Paths(c.want), refuse.Paths(c.values)))
		}
		value = c.values[0]
		text, found = specLiteral(sp.Quote, value), c.refound
	}
	if !slices.Equal(found, c.want) {
		named := "it names no file"
		if len(c.targets) > 0 {
			named = fmt.Sprintf("it names %s, which the move takes to %s", refuse.Paths(targetPaths(c.targets)), refuse.Paths(c.want))
		}
		return "", s.refuse(c.file, src, sp, fmt.Sprintf("%s, and in the moved tree %s names %s", named, refuse.Path(value), pathsOrNone(found)))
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

// unscanned is the unscanned-module refusal of file, which TypeScript's parser reads with the
// diagnostic d first.
func unscanned(file string, d tsbridge.Diagnostic) error {
	return &refuse.Refusal{
		Kind:    "unscanned-module",
		Subject: refuse.Path(file),
		Reason:  fmt.Sprintf("at line %d, TypeScript's parser reports: %s", d.Line, d.Message),
		Next:    fmt.Sprintf("fix the syntax error in %s and run the command again", refuse.Path(file)),
	}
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
