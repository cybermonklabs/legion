package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

func init() {
	subcommands["--crossing"] = crossingMain
}

type crossingState struct {
	Version int    `json:"version"`
	State   string `json:"state"`
}

type crossingComparison struct {
	crossingState
	Mode               string            `json:"mode"`
	Lists              map[string]string `json:"lists"`
	Named              []string          `json:"named"`
	Added              []string          `json:"added"`
	HeadGoSymlinks     []string          `json:"head_go_symlinks"`
	AddedMapNonregular []string          `json:"added_map_nonregular"`
	HasMaps            bool              `json:"has_maps"`
	Base               string            `json:"base,omitempty"`
	Head               string            `json:"head,omitempty"`
	ObjectFormat       string            `json:"object_format,omitempty"`
}

type treeEntry struct{ mode, kind string }

type crossingLayer struct {
	before, after string
	added         map[string]bool
}

func crossingMain(args []string) int {
	flags := flag.NewFlagSet("registryinputs --crossing", flag.ContinueOnError)
	var lists []string
	flags.Func("list", "a comparison list the base may hold, as a repository path; repeat it for each list", func(value string) error {
		lists = append(lists, value)
		return nil
	})
	scanRoot := flags.String("scan-root", "", "the importer scan root, a repository directory")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "usage: registryinputs --crossing --list PATH [--list PATH]... [--scan-root PATH] CHECKOUT OUTPUT_DIRECTORY")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 2 || len(lists) == 0 {
		flags.Usage()
		return 2
	}
	if err := runCrossing(flags.Arg(0), flags.Arg(1), lists, *scanRoot, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func checkCrossingPaths(lists []string, scanRoot string) error {
	for i, list := range lists {
		if !fs.ValidPath(list) || list == "." {
			return fmt.Errorf("crossing list %q is not a clean repository-relative path", list)
		}
		if slices.Contains(lists[:i], list) {
			return fmt.Errorf("crossing list %q is named twice", list)
		}
	}
	if scanRoot != "" && (!fs.ValidPath(scanRoot) || strings.ContainsAny(scanRoot, "\\\r\n")) {
		return fmt.Errorf("invalid scan root %q; want a clean repository-relative directory", scanRoot)
	}
	return nil
}

func runCrossing(checkout, out string, lists []string, scanRoot string, paths io.Writer) error {
	if err := checkCrossingPaths(lists, scanRoot); err != nil {
		return err
	}
	selected, err := readSelection()
	if err != nil {
		return err
	}
	pack, err := os.Create(filepath.Join(out, "trees.pack"))
	if err != nil {
		return err
	}
	data := any(crossingState{Version: 1, State: selected.state})
	var sums map[string][]byte
	if selected.state == "base" {
		var comparison crossingComparison
		comparison, sums, err = projectCrossing(checkout, selected, lists, pack, paths)
		data = comparison
	}
	if err := errors.Join(err, pack.Close()); err != nil {
		return err
	}
	if err := writeModules(out, sums); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "comparison.json"), append(raw, '\n'), 0o644)
}

func projectCrossing(checkout string, selected selection, lists []string, pack, paths io.Writer) (crossingComparison, map[string][]byte, error) {
	var none crossingComparison
	r, err := openRepo(checkout, true, paths, "the crossing check")
	if err != nil {
		return none, nil, err
	}
	head, err := r.commit("HEAD")
	if err != nil {
		return none, nil, err
	}
	if selected.head != "" && selected.head != head {
		return none, nil, fmt.Errorf("the checkout's head is %s, not REGISTRY_HEAD_SHA %s", head, selected.head)
	}
	base, err := r.commit(selected.base)
	if err != nil {
		return none, nil, err
	}
	raw, err := r.line("merge-base", "--all", head, base)
	if err != nil {
		return none, nil, err
	}
	if bases := strings.Fields(raw); len(bases) != 1 || bases[0] != base {
		return none, nil, fmt.Errorf("LEGION_BASE_SHA %s is not the single merge base of %s and itself: %v", base, head, bases)
	}
	atBase, err := r.tree(base)
	if err != nil {
		return none, nil, err
	}
	atHead, err := r.tree(head)
	if err != nil {
		return none, nil, err
	}
	facts := crossingComparison{
		crossingState:      crossingState{Version: 1, State: "base"},
		Mode:               selected.mode,
		Lists:              map[string]string{},
		Named:              []string{},
		Added:              []string{},
		HeadGoSymlinks:     []string{},
		AddedMapNonregular: []string{},
	}
	baseIDs := map[string]bool{}
	for name := range atBase {
		if path.Base(name) == "manifest.json" {
			facts.Named = append(facts.Named, name)
			if strings.HasPrefix(name, registry) {
				baseIDs[path.Base(path.Dir(name))] = true
			}
		}
	}
	added := map[string]bool{}
	headLayer := crossingLayer{before: base, after: head, added: map[string]bool{}}
	for name := range atHead {
		rest, inRegistry := strings.CutPrefix(name, registry)
		if id, file, _ := strings.Cut(rest, "/"); inRegistry && file == "manifest.json" {
			if _, held := atBase[name]; !held {
				added[id] = true
			}
			if !baseIDs[id] {
				headLayer.added[id] = true
			}
		}
	}
	for name, entry := range atHead {
		if entry.mode == "120000" && strings.HasSuffix(name, ".go") {
			facts.HeadGoSymlinks = append(facts.HeadGoSymlinks, name)
		}
		if strings.HasPrefix(name, registry) && added[directoryID(name)] && (entry.kind != "blob" || entry.mode == "120000") {
			facts.AddedMapNonregular = append(facts.AddedMapNonregular, name)
		}
	}
	facts.Added = append(facts.Added, slices.Sorted(maps.Keys(added))...)
	slices.Sort(facts.Named)
	slices.Sort(facts.HeadGoSymlinks)
	slices.Sort(facts.AddedMapNonregular)
	layers := []crossingLayer{headLayer}
	if selected.mode == "merged-range" {
		if layers, err = r.rangeLayers(base, head); err != nil {
			return none, nil, err
		}
	}
	for _, layer := range layers {
		facts.HasMaps = facts.HasMaps || len(layer.added) > 0
	}
	for _, list := range lists {
		content, present, err := r.file(base, list)
		if err != nil {
			return none, nil, err
		}
		if present {
			facts.Lists[list] = string(content)
		}
	}
	if len(facts.Lists) != len(lists) || (selected.mode != "merged-range" && len(facts.Added) == 0) {
		facts.HasMaps = false
		return facts, nil, nil
	}
	facts.Base, facts.Head = base, head
	if facts.ObjectFormat, err = r.line("rev-parse", "--show-object-format"); err != nil {
		return none, nil, err
	}
	sums, err := r.crossingPack(selected.mode, base, head, layers, pack)
	if err != nil {
		return none, nil, err
	}
	return facts, sums, nil
}

func (r gitRepo) tree(rev string) (map[string]treeEntry, error) {
	raw, err := r.read("ls-tree", "-r", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	entries := map[string]treeEntry{}
	for record := range strings.SplitSeq(raw, "\x00") {
		if record == "" {
			continue
		}
		metadata, name, _ := strings.Cut(record, "\t")
		fields := strings.Fields(metadata)
		if len(fields) != 3 || name == "" {
			return nil, fmt.Errorf("git ls-tree %s printed %q, not a mode, type, object and path", rev, record)
		}
		entries[name] = treeEntry{mode: fields[0], kind: fields[1]}
	}
	return entries, nil
}

func (r gitRepo) rangeLayers(base, head string) ([]crossingLayer, error) {
	spans, err := r.comparisons("merged-range", base, head)
	if err != nil {
		return nil, err
	}
	var layers []crossingLayer
	for _, span := range spans {
		before, err := r.directoryIDs(span.before)
		if err != nil {
			return nil, err
		}
		after, err := r.directoryIDs(span.after)
		if err != nil {
			return nil, err
		}
		layer := crossingLayer{before: span.before, after: span.after, added: map[string]bool{}}
		for _, id := range after {
			if !slices.Contains(before, id) {
				layer.added[id] = true
			}
		}
		layers = append(layers, layer)
	}
	return layers, nil
}

func (r gitRepo) crossingPack(mode, base, head string, layers []crossingLayer, pack io.Writer) (map[string][]byte, error) {
	programs := map[string]bool{base: true}
	trees := map[string]bool{head: true}
	if mode == "merged-range" {
		raw, err := r.read("rev-list", "--first-parent", base+".."+head)
		if err != nil {
			return nil, err
		}
		for commit := range strings.FieldsSeq(raw) {
			programs[commit] = true
		}
	}
	sums := map[string][]byte{}
	for _, layer := range layers {
		if err := r.mapInputs(layer.before, layer.after, layer.added, programs, sums); err != nil {
			return nil, err
		}
	}
	history := []string{"rev-list", head}
	for _, commit := range slices.Sorted(maps.Keys(programs)) {
		if commit != base {
			history = append(history, commit)
		}
	}
	raw, err := r.read(history...)
	if err != nil {
		return nil, err
	}
	objects := map[string]bool{}
	for commit := range strings.FieldsSeq(raw) {
		objects[commit] = true
	}
	for _, layer := range layers {
		if len(layer.added) == 0 {
			continue
		}
		err := r.orderingWalks(layer.after, layer.before, layer.added, func(tip, stop, _ string) error {
			return r.walkTrees(tip, stop, trees)
		})
		if err != nil {
			return nil, err
		}
	}
	if err := r.objects(objects, trees, true); err != nil {
		return nil, err
	}
	if err := r.objects(objects, programs, false); err != nil {
		return nil, err
	}
	return sums, r.packObjects(pack, slices.Sorted(maps.Keys(objects)))
}

func (r gitRepo) walkTrees(tip, stop string, trees map[string]bool) error {
	raw, err := r.read("rev-list", "--first-parent", "--parents", tip, "^"+stop)
	if err != nil {
		return err
	}
	boundary := tip
	for line := range strings.Lines(raw) {
		commits := strings.Fields(line)
		for _, commit := range commits[:min(len(commits), 2)] {
			trees[commit] = true
		}
		boundary = ""
		if len(commits) > 1 {
			boundary = commits[1]
		}
	}
	if boundary == "" || boundary == stop {
		return nil
	}
	raw, err = r.read("rev-list", "--first-parent", boundary)
	if err != nil {
		return err
	}
	for commit := range strings.FieldsSeq(raw) {
		trees[commit] = true
	}
	return nil
}

func (r gitRepo) objects(objects, revisions map[string]bool, withoutBlobs bool) error {
	args := []string{"rev-list", "--objects", "--no-walk", "--no-object-names", "--missing=print"}
	if withoutBlobs {
		args = append(args, "--filter=blob:none")
	}
	raw, err := r.read(append(args, slices.Sorted(maps.Keys(revisions))...)...)
	if err != nil {
		return err
	}
	for object := range strings.FieldsSeq(raw) {
		objects[strings.TrimPrefix(object, "?")] = true
	}
	return nil
}
