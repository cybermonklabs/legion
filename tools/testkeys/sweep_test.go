package main

// Scratch, never merged: the reader over every public Go test that one cquery of tools and packages/envoy
// holds, against what the go command lists, and where each file that a test gets goes.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

// readsGo says how a file of the checkout can read Go source: a Go file that imports a reader of it or holds a
// pattern, or a script that has a word ending in .go.
var goReads sync.Map

func readsGo(root, name string) (kind string) {
	if k, ok := goReads.Load(name); ok {
		return k.(string)
	}
	defer func() { goReads.Store(name, kind) }()
	if strings.HasPrefix(name, "external/") {
		return ""
	}
	info, err := os.Stat(filepath.Join(root, name))
	if err != nil || info.Size() > 1<<20 {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		return ""
	}
	if strings.HasSuffix(name, ".go") {
		if !strings.HasSuffix(name, "_test.go") && regexp.MustCompile(`"(go/build|go/parser|go/scanner|golang\.org/x/tools/go/packages)"|"([^"\n]*/)?[*_]?[*]?\.go"`).Match(raw) {
			return "a program or library"
		}
		return ""
	}
	script := bytes.HasPrefix(raw, []byte("#!")) || slices.Contains([]string{".sh", ".py", ".mjs", ".js", ".ts"}, filepath.Ext(name))
	if script && regexp.MustCompile(`\.go\b`).Match(raw) {
		return "a script"
	}
	return ""
}
func TestSweep(t *testing.T) {
	root, bazel := os.Getenv("SWEEP_ROOT"), os.Getenv("SWEEP_BAZEL")
	g, err := readBazelCquery(os.Getenv("SWEEP"))
	if err != nil {
		t.Fatal(err)
	}
	if g.repos, err = readRepositories(os.Getenv("SWEEP_REPOS")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(os.Getenv("SWEEP_TARGETS"))
	if err != nil {
		t.Fatal(err)
	}
	// One file for each target, since the reader takes the whole list for each.
	lists := t.TempDir()
	listed, err := os.ReadFile(os.Getenv("SWEEP_RUNFILES"))
	if err != nil {
		t.Fatal(err)
	}
	at := func(target string) string {
		return filepath.Join(lists, strings.NewReplacer("/", "_", ":", "_").Replace(target))
	}
	for i, part := range strings.Split("\n"+string(listed), "\ntarget\t@@") {
		if i > 0 {
			target, _, _ := strings.Cut(part, "\n")
			if err := os.WriteFile(at(target), []byte("target\t@@"+part+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	var mu sync.Mutex
	reasons, places := map[string][]string{}, map[string]int{}
	note := func(reason, target string) {
		mu.Lock()
		defer mu.Unlock()
		reasons[reason] = append(reasons[reason], target)
	}
	quoted := regexp.MustCompile(`(//|@)\S+|\S+/\S+|"[^"]*"|github\.com\S+`)
	type listing struct {
		once sync.Once
		bin  *golist.Binary
		err  error
	}
	type spent struct {
		target       string
		files        int
		list, digest time.Duration
		keyed        bool
	}
	listings := map[string]*listing{}
	var took []spent
	var plain, data []string
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	extra := map[string]int{}
	others := map[string]map[string]bool{}
	targets := strings.Fields(string(raw))
	for _, target := range targets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			start := time.Now()
			gets, err := readRunfiles(at(target), target)
			if err != nil {
				note("no list of files", target+": "+err.Error())
				return
			}
			view, err := g.viewOf(target, "")
			if err != nil {
				note("the reader refuses: "+quoted.ReplaceAllString(err.Error(), "X"), target+": "+err.Error())
				return
			}
			g.account(view, gets)
			list := time.Since(start)
			pkg, _ := labelPackage(target)
			key := fmt.Sprint(pkg, view.tags, view.race)
			mu.Lock()
			l := listings[key]
			if l == nil {
				l = &listing{}
				listings[key] = l
			}
			mu.Unlock()
			l.once.Do(func() {
				l.bin, l.err = golist.Load(context.Background(), root, pkg, golist.Options{Tags: view.tags, Race: view.race, Env: []string{"CGO_ENABLED=1"}})
			})
			if l.err != nil {
				note("go list fails", target+": "+l.err.Error())
				return
			}
			differ := view.mismatches(root, l.bin)
			var readers []string
			for _, f := range slices.Compact(slices.Sorted(slices.Values(view.named))) {
				if kind := readsGo(root, f); kind != "" {
					readers = append(readers, kind+" "+f)
				}
			}
			for _, p := range l.bin.Packages {
				if !p.Own || slices.Contains(l.bin.Tests, p) {
					continue
				}
				for _, f := range p.GoFiles {
					if rel, err := filepath.Rel(root, f); err == nil && readsGo(root, rel) != "" {
						readers = append(readers, "a library in the binary: "+rel)
					}
				}
			}
			texts := view.readAsText(l.bin)
			view.named = append(view.named, texts...)
			start = time.Now()
			lines, unread := view.contents(root, bazel)
			tags, unparsed := constraints(root, l.bin)
			lines = append(lines, tags...)
			if unparsed != "" {
				unread = cmp.Or(unread, unparsed)
			}
			digest := time.Since(start)
			if unread != "" {
				differ[ownPackage] = cmp.Or(differ[ownPackage], unread)
			}
			// Where each file goes, read again from the outcome and not from account's own words.
			held := map[string]bool{}
			for _, line := range lines {
				held[strings.TrimPrefix(line[:strings.LastIndex(line, " ")], "file ")] = true
			}
			built := map[string]bool{}
			for _, line := range view.settings {
				if f := strings.Fields(line); f[0] == "built" || f[0] == "rule" {
					built[f[1]] = true
				}
			}
			compiled := map[string]bool{}
			for _, p := range l.bin.Packages {
				for _, f := range append(slices.Clone(p.GoFiles), p.Others...) {
					if rel, err := filepath.Rel(root, f); err == nil && p.Own {
						compiled[filepath.ToSlash(rel)] = true
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			took = append(took, spent{target, len(lines), list, digest, len(differ) == 0})
			if len(differ) == 0 {
				content := false
				if len(texts) > 0 {
					extra["get a compiled source in every key by its text"]++
				}
				if len(texts) > 0 && len(slices.Compact(slices.Sorted(slices.Values(texts)))) == len(slices.Compact(slices.Sorted(slices.Values(view.compiled)))) {
					extra["  of these, every compiled source that they get"]++
				}
				if view.modules {
					extra["hold the go.mod files"]++
				}
				for _, f := range gets.files {
					from, _ := g.repos.origin(f.owner)
					switch label := strings.TrimPrefix(f.owner, "@@"); {
					case !f.made && held[f.path] && compiled[f.path]:
						places["a source of the binary, by its declarations and its content"]++
					case !f.made && held[f.path]:
						places["by content"]++
						content = content || !strings.HasPrefix(f.path, "bazel/") && !strings.HasPrefix(f.path, "external/")
					case !f.made && compiled[f.path]:
						places["a source of the binary, by its declarations"]++
					case from == bazelPin || from == goPin:
						places["by the version that MODULE.bazel or go.work gives"]++
					case f.made && label == view.run.test.label():
						places["the binary, by its declarations"]++
					case f.made && (built[label] || built["@"+label[strings.LastIndex(strings.Split(label, "//")[0], "+")+1:]]):
						places["by what its rule is built from"]++
					default:
						places["LEFT OUT"]++
						reasons["LEFT OUT"] = append(reasons["LEFT OUT"], target+": "+f.owner+" "+f.path)
					}
				}
				if content {
					data = append(data, target)
				}
			}
			if len(differ) == 0 && len(slices.Compact(slices.Sorted(slices.Values(texts)))) < len(slices.Compact(slices.Sorted(slices.Values(view.compiled)))) {
				family := regexp.MustCompile(`_shard_\d+$`).ReplaceAllString(target, "")
				for _, reader := range readers {
					if others[reader] == nil {
						others[reader] = map[string]bool{}
					}
					others[reader][family] = true
				}
			}
			if len(differ) == 0 {
				plain = append(plain, target)
				return
			}
			first := differ[slices.Sorted(maps.Keys(differ))[0]]
			if own := differ[ownPackage]; own != "" {
				first = own
			}
			// The lock is held here, so no call of note.
			named := "named: " + quoted.ReplaceAllString(first, "X")
			reasons[named] = append(reasons[named], target+": "+first)
		})
	}
	wg.Wait()
	slices.Sort(plain)
	reasons["keyed"] = plain
	if out := os.Getenv("SWEEP_OUT"); out != "" {
		raw, _ := json.Marshal(reasons)
		_ = os.WriteFile(out, raw, 0o600)
	}
	fmt.Printf("SWEEP %d public Go tests: %d have keys, %d do not; %d go list runs\n", len(targets), len(plain), len(targets)-len(plain), len(listings))
	fmt.Printf("SWEEP %d of those with keys have a file outside bazel/, and no source of the binary, in every key by its content\n", len(data))
	for _, what := range slices.Sorted(maps.Keys(extra)) {
		fmt.Printf("SWEEP %d %s\n", extra[what], what)
	}
	total := 0
	for _, place := range slices.Sorted(maps.Keys(places)) {
		total += places[place]
		fmt.Printf("SWEEP    %d files: %s\n", places[place], place)
	}
	fmt.Printf("SWEEP %d files in all, %d left out\n", total, places["LEFT OUT"])
	for _, reader := range slices.SortedFunc(maps.Keys(others), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(others[b]), len(others[a])), cmp.Compare(a, b))
	}) {
		fmt.Printf("OTHER %d families: %s, such as %s\n", len(others[reader]), reader, slices.Sorted(maps.Keys(others[reader]))[0])
	}
	slices.SortFunc(took, func(a, b spent) int { return cmp.Compare(b.files, a.files) })
	shown := 0
	for _, s := range took {
		if s.keyed && shown < 5 {
			shown++
			fmt.Printf("SWEEP    %s: %d files by content, %v for the list and the rules, %v to hash\n", s.target, s.files, s.list.Round(time.Millisecond), s.digest.Round(time.Millisecond))
		}
	}
	for _, reason := range slices.SortedFunc(maps.Keys(reasons), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(reasons[b]), len(reasons[a])), cmp.Compare(a, b))
	}) {
		if reason == "keyed" {
			continue
		}
		slices.Sort(reasons[reason])
		fmt.Printf("SWEEP    %d: %.260s\n", len(reasons[reason]), reason)
		for i, target := range reasons[reason] {
			if i < 2 {
				fmt.Printf("SWEEP         %.420s\n", target)
			}
		}
	}
}
