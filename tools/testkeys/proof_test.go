package main

// Scratch, never merged: ci against the keys command, against the compile actions that Bazel itself
// lists, and over every public Go test of a part of the repository.

import (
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

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

func say(format string, args ...any) { fmt.Printf("PROOF "+format+"\n", args...) }

func TestProofCiAgainstKeysAndActions(t *testing.T) {
	root, dir := os.Getenv("PROOF_ROOT"), os.Getenv("PROOF_DIR")
	ctx := context.Background()
	for _, target := range strings.Fields(os.Getenv("PROOF_TARGETS")) {
		_, name, _ := strings.Cut(target, ":")
		b, err := (&common{}).builtBy(ctx, store.NewMemory(), root, target, filepath.Join(dir, name, "cquery.json"), filepath.Join(dir, name, "bep.json"))
		if err != nil {
			t.Errorf("%s: %v", target, err)
			continue
		}
		inputs, err := buildInputs(root)
		if err != nil {
			t.Fatal(err)
		}
		told := slices.DeleteFunc(slices.Concat(b.engine.Settings, inputs), func(s string) bool {
			return !regexp.MustCompile(`^(argument|runner argument|public test|test env|input bazel/casecap/check.go) `).MatchString(s)
		})
		if err := os.WriteFile(filepath.Join(dir, name, "told.txt"), []byte(strings.Join(told, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		say("%s: the lines that say how it runs, and the case checker: %q", target, told)
		b.engine.NeedGraph = true
		ci, err := runIn(ctx, b.engine, root, b.bin)
		if err != nil {
			t.Fatal(err)
		}
		pkg, _ := labelPackage(target)
		given := common{settings: b.engine.Settings, race: b.bin.Race, tags: strings.Join(b.bin.Tags, ",")}
		keysFor := func(builder string) *keys.Result {
			e, err := given.engine(store.NewMemory())
			if err != nil {
				t.Fatal(err)
			}
			e.NeedGraph, e.BazelRoot = true, builder
			opt := given.options()
			opt.Env = []string{"CGO_ENABLED=1"}
			res, err := compute(ctx, e, root, pkg, opt)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		same, plain := keysFor(root), keysFor("")
		equal, lines := 0, map[string]int{}
		for i, k := range ci.Tests {
			if k == same.Tests[i] && k.Key != "" {
				equal++
			}
			for _, d := range keys.Diff(plain.Graph.Parts(k.Name), ci.Graph.Parts(k.Name)) {
				lines[d.Kind+" "+d.What]++
			}
		}
		say("%s: ci keys %d of %d tests; the keys command gives %d of them the same key for the same builder; for its own builder they differ in %v", target, keyed(ci.Tests), len(ci.Tests), equal, lines)
		for _, k := range ci.Tests {
			if k.Key == "" {
				say("   %s has no key: %s", k.Name, k.Unknown)
			}
		}
		// The control: a source that Bazel compiles and the view lacks must show.
		wrong, compared, actions := againstActions(t, filepath.Join(dir, name, "aquery.json"), target, filepath.Join(dir, name))
		say("%s: the reader's files equal the sources of Bazel's own compile actions for %d packages in %d compile actions, and differ for %d %v", target, compared-len(wrong), actions, len(wrong), wrong)
	}
}

var (
	sourceArg = regexp.MustCompile(`^(external/[^/]+/)?(.*)$`)
)

// againstActions compares the files that the reader gives each package with the -src arguments of the
// GoCompilePkg action that makes it in the configuration of the test.
func againstActions(t *testing.T, file, target, dir string) (wrong []string, compared, actions int) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Actions []struct {
			TargetID        int      `json:"targetId"`
			ConfigurationID int      `json:"configurationId"`
			Arguments       []string `json:"arguments"`
			ParamFiles      []struct {
				Arguments []string `json:"arguments"`
			} `json:"paramFiles"`
		} `json:"actions"`
		Targets []struct {
			ID    int    `json:"id"`
			Label string `json:"label"`
		} `json:"targets"`
		Configuration []struct {
			ID       int    `json:"id"`
			Mnemonic string `json:"mnemonic"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	labels := map[int]string{}
	for _, l := range out.Targets {
		labels[l.ID] = l.Label
	}
	// aquery takes the options of bazel build and not of bazel test, so its checksums are others: the name
	// of the configuration, which its Go settings are in, joins the two.
	mnemonics := map[int]string{}
	for _, c := range out.Configuration {
		mnemonics[c.ID] = c.Mnemonic
	}
	var held struct {
		Configurations []struct {
			ID       int    `json:"id"`
			Mnemonic string `json:"mnemonic"`
		} `json:"configurations"`
	}
	rawCquery, err := os.ReadFile(filepath.Join(dir, "cquery.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawCquery, &held); err != nil {
		t.Fatal(err)
	}
	nameOf := map[int]string{}
	for _, c := range held.Configurations {
		nameOf[c.ID] = c.Mnemonic
	}
	run, err := readBEP(filepath.Join(dir, "bep.json"), target)
	if err != nil {
		t.Fatal(err)
	}
	g, err := readBazelCquery(filepath.Join(dir, "cquery.json"))
	if err != nil {
		t.Fatal(err)
	}
	view, err := g.viewOf(target, run.config)
	if err != nil {
		t.Fatal(err)
	}
	// Which configurations the reader took the binary and its libraries from.
	taken := map[string]bool{}
	for _, r := range g.rules {
		if r.label() == target {
			l, err := g.launched(r)
			if err != nil {
				t.Fatal(err)
			}
			taken[nameOf[l.test.config]] = true
			for _, lib := range g.closure(l.test, "embed", "deps") {
				taken[nameOf[lib.config]] = true
			}
		}
	}
	compiled := map[string]map[string]bool{}
	for _, a := range out.Actions {
		if !taken[mnemonics[a.ConfigurationID]] {
			continue
		}
		actions++
		args := slices.Clone(a.Arguments)
		for _, p := range a.ParamFiles {
			args = append(args, p.Arguments...)
		}
		label := labels[a.TargetID]
		pkg := ""
		var files []string
		for i, arg := range args {
			switch {
			case arg == "-src" && i+1 < len(args):
				f := args[i+1]
				if m := sourceArg.FindStringSubmatch(f); m[1] != "" {
					f = filepath.Base(m[2])
				}
				files = append(files, f)
			case arg == "-importpath" && i+1 < len(args):
				pkg = args[i+1]
			}
		}
		key := pkg
		if label == target+"_inner" {
			key = ownPackage
		}
		if slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, "_inner_/testmain.go") }) {
			continue // the main package that rules_go writes
		}
		if compiled[key] == nil {
			compiled[key] = map[string]bool{}
		}
		for _, f := range files {
			compiled[key][f] = true
		}
	}
	if len(compiled) == 0 {
		say("%s: UNKNOWN, no compile action of the test's configurations was read", target)
	}
	for _, key := range slices.Sorted(maps.Keys(view.files)) {
		if compiled[key] == nil {
			// The library that the test embeds is compiled as a part of the test alone.
			files := slices.Sorted(maps.Keys(view.files[key]))
			if !view.files[ownPackage][files[0]] {
				wrong = append(wrong, key+" (no action)")
				compared++
			}
			continue
		}
		compared++
		read := map[string]bool{}
		for f := range view.files[key] {
			read[f] = true
		}
		if os.Getenv("PROOF_BREAK") != "" && compared == 1 {
			delete(read, slices.Sorted(maps.Keys(read))[0])
		}
		if !maps.Equal(read, compiled[key]) {
			wrong = append(wrong, fmt.Sprintf("%s: read %v, compiled %v", key, slices.Sorted(maps.Keys(read)), slices.Sorted(maps.Keys(compiled[key]))))
		}
	}
	return wrong, compared, actions
}

func TestProofSweep(t *testing.T) {
	root := os.Getenv("PROOF_ROOT")
	g, err := readBazelCquery(os.Getenv("PROOF_SWEEP"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(os.Getenv("PROOF_SWEEP_TARGETS"))
	if err != nil {
		t.Fatal(err)
	}
	targets := strings.Fields(string(raw))
	reasons := map[string][]string{}
	var mu sync.Mutex
	note := func(reason, target string) {
		mu.Lock()
		defer mu.Unlock()
		reasons[reason] = append(reasons[reason], target)
	}
	quoted := regexp.MustCompile(`(//|@)\S+|\S+/\S+|"[^"]*"|github\.com\S+`)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, target := range targets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			view, err := g.viewOf(target, "")
			if err != nil {
				note("the reader refuses: "+quoted.ReplaceAllString(err.Error(), "X"), target+": "+err.Error())
				return
			}
			pkg, _ := labelPackage(target)
			bin, err := golist.Load(context.Background(), root, pkg, golist.Options{Tags: view.tags, Race: view.race, Env: []string{"CGO_ENABLED=1"}})
			if err != nil {
				note("go list fails", target+": "+err.Error())
				return
			}
			differ := view.mismatches(root, bin)
			if len(differ) == 0 {
				note("Bazel builds what the go command lists", target)
				return
			}
			first := differ[slices.Sorted(maps.Keys(differ))[0]]
			if own := differ[ownPackage]; own != "" {
				first = own
			}
			note("named: "+quoted.ReplaceAllString(first, "X"), target+": "+first)
		})
	}
	wg.Wait()
	say("sweep of %d public Go tests:", len(targets))
	for _, reason := range slices.SortedFunc(maps.Keys(reasons), func(a, b string) int { return cmp.Or(cmp.Compare(len(reasons[b]), len(reasons[a])), cmp.Compare(a, b)) }) {
		slices.Sort(reasons[reason])
		say("   %d: %.300s", len(reasons[reason]), reason)
		if !strings.HasPrefix(reason, "Bazel builds what") {
			for i, target := range reasons[reason] {
				if i < 2 {
					say("        %.420s", target)
				}
			}
		}
	}
}

func TestProofGroup(t *testing.T) {
	g, err := readBazelCquery(os.Getenv("PROOF_CONTROL"))
	if err != nil {
		t.Fatal(err)
	}
	const clock = "//packages/envoy/clock:clock"
	for at, r := range g.rules {
		if at.Label == clock {
			files, why := g.files(r, "srcs")
			say("%s names the sources %v, read as %v, open because %q", clock, r.attr("srcs").StringListValue, files, why)
		}
	}
	view, err := g.viewOf("//packages/envoy/clock:clock_test", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range slices.Sorted(maps.Keys(view.builds)) {
		say("   %s: %s", pkg, view.builds[pkg])
	}
}
