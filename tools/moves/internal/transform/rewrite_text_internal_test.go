package transform

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

func rewriteTextReference(content []byte, needles []textNeedle, treeHas func(string) bool, keep []span, inScope func(int) bool) []byte {
	var out bytes.Buffer
	for i := 0; i < len(content); {
		if len(keep) > 0 && i == keep[0].start {
			out.Write(content[i:keep[0].end])
			i, keep = keep[0].end, keep[1:]
			continue
		}
		limit := len(content)
		if len(keep) > 0 {
			limit = keep[0].start
		}
		if i > 0 && (nameByte(content[i-1]) || content[i-1] == '.') {
			out.WriteByte(content[i])
			i++
			continue
		}
		matched := false
		for _, n := range needles {
			if !bytes.HasPrefix(content[i:limit], []byte(n.old)) {
				continue
			}
			end := i + len(n.old)
			if end < len(content) && nameByte(content[end]) {
				continue
			}
			if n.importPath && dotless(n.old) && !importpathValue(content, i, end) {
				continue
			}
			if end < len(content) && content[end] == '.' && n.treePath {
				suffix := end + 1
				for suffix < len(content) && (nameByte(content[suffix]) || content[suffix] == '.') {
					suffix++
				}
				if suffix > end+1 && treeHas(n.old+string(content[end:suffix])) {
					continue
				}
			}
			if k := strings.Index(n.new, n.old); k >= 0 && i >= k && bytes.HasPrefix(content[i-k:], []byte(n.new)) {
				continue
			}
			if n.symbol && inScope != nil && !inScope(i) {
				continue
			}
			out.WriteString(n.new)
			i = end
			matched = true
			break
		}
		if !matched {
			out.WriteByte(content[i])
			i++
		}
	}
	return out.Bytes()
}

type mapRewrite struct {
	id, base string
	needles  []textNeedle
	scope    *symbolScope
	files    []rewriteFile
}

type rewriteFile struct {
	rev, path string
	content   []byte
	treeHas   func(string) bool
}

func registryRewrites(ctx context.Context) ([]mapRewrite, error) {
	r, err := gitx.Open(ctx, ".")
	if err != nil {
		return nil, err
	}
	ids, err := manifest.RegistryIDs(ctx, r, "HEAD")
	if err != nil {
		return nil, err
	}
	var rewrites []mapRewrite
	for _, id := range ids {
		loaded, err := manifest.Read(ctx, r, "HEAD", id)
		if err != nil {
			return nil, err
		}
		if loaded.Kind != manifest.FileRename {
			continue
		}
		rewrite, err := registryRewrite(ctx, r, loaded.Manifest)
		if err != nil {
			return nil, fmt.Errorf("map %s: %w", id, err)
		}
		rewrites = append(rewrites, rewrite)
	}
	if len(rewrites) == 0 {
		return nil, fmt.Errorf("HEAD's %s holds no %s map, so no map's needles reach rewriteText", manifest.RegistryDir, manifest.FileRename)
	}
	return rewrites, nil
}

func treeEntries(ctx context.Context, r *gitx.Repo, rev string) (string, map[string]gitx.Entry, []gitx.Entry, error) {
	tree, err := r.Tree(ctx, rev)
	if err != nil {
		return "", nil, nil, fmt.Errorf("this checkout holds no tree for %s (git fetch origin %s): %w", rev, rev, err)
	}
	entries, err := r.LsTree(ctx, tree)
	if err != nil {
		return "", nil, nil, err
	}
	byPath := make(map[string]gitx.Entry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	return tree, byPath, entries, nil
}

func registryRewrite(ctx context.Context, r *gitx.Repo, m manifest.Manifest) (mapRewrite, error) {
	base := m.PatchesBase
	if base == "" {
		base = "HEAD"
	}
	_, byPath, entries, err := treeEntries(ctx, r, base)
	if err != nil {
		return mapRewrite{}, err
	}
	var needles []textNeedle
	for i, source := range m.Sources {
		needles = append(needles, textNeedle{old: source, new: m.Destinations[i], treePath: true})
		if _, file := byPath[source]; file {
			continue
		}
		oldImport, newImport, err := importPaths(ctx, r, byPath, source, m.Destinations[i])
		if err != nil {
			return mapRewrite{}, err
		}
		if oldImport != "" {
			needles = append(needles, textNeedle{old: oldImport, new: newImport})
		}
	}
	for _, old := range slices.Sorted(maps.Keys(m.Symbols)) {
		needles = append(needles, textNeedle{old: old, new: m.Symbols[old], symbol: true})
	}
	slices.SortStableFunc(needles, func(a, b textNeedle) int { return len(b.old) - len(a.old) })
	rewrite := mapRewrite{id: m.ID, base: base, needles: needles}
	if m.SymbolsScope == manifest.ScopeModule {
		if rewrite.scope, err = newSymbolScope(ctx, r, m, entries, byPath); err != nil {
			return mapRewrite{}, err
		}
	}
	olds := make([]string, len(needles))
	for i, n := range needles {
		olds[i] = n.old
	}
	seen := map[string]bool{}
	for _, rev := range []string{base, "HEAD"} {
		files, err := hitFiles(ctx, r, rev, olds, seen)
		if err != nil {
			return mapRewrite{}, err
		}
		rewrite.files = append(rewrite.files, files...)
	}
	return rewrite, nil
}

func hitFiles(ctx context.Context, r *gitx.Repo, rev string, olds []string, seen map[string]bool) ([]rewriteFile, error) {
	tree, byPath, _, err := treeEntries(ctx, r, rev)
	if err != nil {
		return nil, err
	}
	hits, err := r.Grep(ctx, tree, olds, nil)
	if err != nil {
		return nil, err
	}
	hits = slices.DeleteFunc(hits, func(hit string) bool {
		e := byPath[hit]
		return e.Mode == "120000" || e.Type != "blob" || seen[e.OID]
	})
	slices.Sort(hits)
	oids := make([]string, len(hits))
	for i, hit := range hits {
		oids[i] = byPath[hit].OID
		seen[oids[i]] = true
	}
	blobs, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	treeHas := func(p string) bool { _, ok := byPath[p]; return ok }
	files := make([]rewriteFile, len(hits))
	for i, hit := range hits {
		files[i] = rewriteFile{rev: rev, path: hit, content: blobs[oids[i]], treeHas: treeHas}
	}
	return files, nil
}

type rewriteCall struct {
	path   string
	at     int
	answer bool
}

func rewriteDifference(content []byte, needles []textNeedle, treeHas func(string) bool, keep []span, inScope func(int) bool) string {
	run := func(rewrite func([]byte, []textNeedle, func(string) bool, []span, func(int) bool) []byte) ([]byte, []rewriteCall) {
		var calls []rewriteCall
		has := func(p string) bool {
			answer := treeHas(p)
			calls = append(calls, rewriteCall{path: p, at: -1, answer: answer})
			return answer
		}
		var scope func(int) bool
		if inScope != nil {
			scope = func(i int) bool {
				answer := inScope(i)
				calls = append(calls, rewriteCall{at: i, answer: answer})
				return answer
			}
		}
		out := rewrite(content, slices.Clone(needles), has, slices.Clone(keep), scope)
		return out, calls
	}
	want, wantCalls := run(rewriteTextReference)
	got, gotCalls := run(rewriteText)
	if !bytes.Equal(got, want) {
		at := 0
		for at < len(got) && at < len(want) && got[at] == want[at] {
			at++
		}
		return fmt.Sprintf("the outputs first differ at byte %d of %d (reference %d): rewriteText wrote %q, the reference %q", at, len(got), len(want), window(got, at), window(want, at))
	}
	if !slices.Equal(gotCalls, wantCalls) {
		at := 0
		for at < len(gotCalls) && at < len(wantCalls) && gotCalls[at] == wantCalls[at] {
			at++
		}
		return fmt.Sprintf("the calls of treeHas and inScope first differ at call %d of %d (reference %d)", at, len(gotCalls), len(wantCalls))
	}
	return ""
}

func window(b []byte, at int) []byte {
	return b[max(at-40, 0):min(at+40, len(b))]
}

func layoutSpans(content []byte, layout uint64) []span {
	if layout&1 == 0 {
		return nil
	}
	rng := rand.New(rand.NewPCG(layout, uint64(len(content))))
	var keep []span
	for at := 0; at < len(content); {
		start := at + rng.IntN(96)
		if start > len(content) {
			break
		}
		end := min(start+rng.IntN(48), len(content))
		keep = append(keep, span{start, end})
		at = end
	}
	return keep
}

func layoutScope(layout uint64) func(int) bool {
	if layout&2 == 0 {
		return nil
	}
	return func(i int) bool { return (uint64(i)*0x9e3779b97f4a7c15+layout)>>63 == 0 }
}

func layoutTree(layout uint64) func(string) bool {
	return func(p string) bool {
		h := fnv.New64a()
		h.Write([]byte(p))
		return (h.Sum64()^layout)&4 == 0
	}
}

func pathLayout(p string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(p))
	return h.Sum64() | 3
}

func TestRewriteTextMatchesTheReferenceOnTheRegistryMaps(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") != "" {
		t.Skip("this test reads each registry map and the trees it rewrites from a git checkout, and a Bazel test runs in none: " +
			"run it in a checkout with go -C tools test ./moves/internal/transform -run TestRewriteTextMatchesTheReferenceOnTheRegistryMaps")
	}
	rewrites, err := registryRewrites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	files, size := 0, 0
	for _, m := range rewrites {
		t.Logf("map %s, needles made at %s: %d needles, %d files hit at %s or HEAD", m.id, m.base, len(m.needles), len(m.files), m.base)
		reversed := slices.Clone(m.needles)
		slices.Reverse(reversed)
		for i, n := range reversed {
			reversed[i].importPath = !n.treePath && !n.symbol
		}
		for _, f := range m.files {
			var inScope func(int) bool
			if m.scope != nil {
				inScope = m.scope.at(f.path, f.content)
			}
			if diff := rewriteDifference(f.content, m.needles, f.treeHas, nil, inScope); diff != "" {
				t.Errorf("map %s, %s:%s, needles as renameTree passes them: %s", m.id, f.rev, f.path, diff)
			}
			layout := pathLayout(f.path)
			if diff := rewriteDifference(f.content, reversed, f.treeHas, layoutSpans(f.content, layout), layoutScope(layout)); diff != "" {
				t.Errorf("map %s, %s:%s, needles reversed, with kept spans and a symbol scope: %s", m.id, f.rev, f.path, diff)
			}
			files++
			size += len(f.content)
		}
	}
	if files == 0 {
		t.Fatalf("the %d %s maps of HEAD's %s hit no file at their bases or at HEAD, so nothing was compared", len(rewrites), manifest.FileRename, manifest.RegistryDir)
	}
	t.Logf("compared %d files, %d bytes, twice each", files, size)
}

func encodeNeedles(needles []textNeedle) string {
	lines := make([]string, len(needles))
	for i, n := range needles {
		flags := ""
		if n.treePath {
			flags += "t"
		}
		if n.importPath {
			flags += "i"
		}
		if n.symbol {
			flags += "s"
		}
		lines[i] = flags + "\t" + n.old + "\t" + n.new
	}
	return strings.Join(lines, "\n")
}

func decodeNeedles(text string) []textNeedle {
	var needles []textNeedle
	for line := range strings.SplitSeq(text, "\n") {
		flags, rest, _ := strings.Cut(line, "\t")
		old, new, _ := strings.Cut(rest, "\t")
		if old == "" {
			new = ""
		}
		needles = append(needles, textNeedle{
			old: old, new: new,
			treePath:   strings.Contains(flags, "t"),
			importPath: strings.Contains(flags, "i"),
			symbol:     strings.Contains(flags, "s"),
		})
	}
	return needles
}

type rewriteSeed struct {
	needles string
	content []byte
	layout  uint64
}

func rewriteSeeds(f *testing.F) []rewriteSeed {
	f.Helper()
	fixed := encodeNeedles([]textNeedle{
		{old: "packages/envoy/cmd/dispatch", new: "packages/envoy/cmd/dispatchd", treePath: true},
		{old: "github.com/sjawhar/envoy/cmd/dispatch", new: "github.com/sjawhar/envoy/cmd/dispatchd"},
		{old: "cmd/dispatch", new: "cmd/dispatchd", symbol: true},
		{old: "example.com/old/pkg", new: "example.com/new/pkg", importPath: true},
		{old: "old/pkg", new: "new/pkg", importPath: true},
		{old: "tools/a", new: "tools/a/b", treePath: true},
		{old: "docs/x/z", new: "docs/w"},
		{old: "docs/x", new: "docs/y", treePath: true},
		{old: "", new: ""},
	})
	content := []byte("//packages/envoy/cmd/dispatch:dispatch_lib\n\"packages/envoy/cmd/dispatch/main.go\"\n" +
		"go_library(importpath = \"old/pkg\")\nimportpath = 'old/pkg/sub'\nimportpath= \"example.com/old/pkg\"\n" +
		"packages/envoy/cmd/dispatchd already\npackages/envoy/cmd/dispatch.go packages/envoy/cmd/dispatch.tsv\n" +
		"xcmd/dispatch .cmd/dispatch cmd/dispatch_test cmd/dispatch\ntools/a/b tools/a tools/a.\n" +
		"docs/x/z docs/x/y docs/x.md docs/x\n")
	seeds := []rewriteSeed{{"", nil, 0}, {"", content, 0}}
	for _, layout := range []uint64{0, 1, 2, 3, 6, 7} {
		seeds = append(seeds, rewriteSeed{fixed, content, layout})
	}
	if os.Getenv("TEST_SRCDIR") != "" {
		return seeds
	}
	rewrites, err := registryRewrites(context.Background())
	if err != nil {
		f.Fatal(err)
	}
	for _, m := range rewrites {
		encoded := encodeNeedles(m.needles)
		for i, f := range m.files {
			content := f.content
			at := len(content)
			for _, n := range m.needles {
				if k := bytes.Index(content, []byte(n.old)); k >= 0 && k < at {
					at = k
				}
			}
			start := max(min(at, len(content))-512, 0)
			seeds = append(seeds, rewriteSeed{encoded, content[start:min(start+4096, len(content))], uint64(i)})
		}
	}
	return seeds
}

func FuzzRewriteTextMatchesTheReference(f *testing.F) {
	for _, seed := range rewriteSeeds(f) {
		f.Add(seed.needles, seed.content, seed.layout)
	}
	f.Fuzz(func(t *testing.T, needles string, content []byte, layout uint64) {
		if diff := rewriteDifference(content, decodeNeedles(needles), layoutTree(layout), layoutSpans(content, layout), layoutScope(layout)); diff != "" {
			t.Fatal(diff)
		}
	})
}
