package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/module"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

const RegistryDir = "tools/moves/registry"

type Kind string

const (
	FileRename    Kind = "file_rename"
	FileSplit     Kind = "file_split"
	GoDeclExtract Kind = "go_decl_extract"
	ModuleMerge   Kind = "module_merge"
)

type SymbolsScope string

const ScopeModule SymbolsScope = "module"

type Manifest struct {
	ID            string            `json:"id"`
	Kind          Kind              `json:"kind"`
	Sources       []string          `json:"sources"`
	Destinations  []string          `json:"destinations,omitempty"`
	Module        string            `json:"module,omitempty"`
	Replace       []string          `json:"replace,omitempty"`
	Ignore        []string          `json:"ignore,omitempty"`
	Moves         map[string]string `json:"moves,omitempty"`
	NonGoTargets  []string          `json:"non_go_targets,omitempty"`
	Symbols       map[string]string `json:"symbols,omitempty"`
	SymbolsScope  SymbolsScope      `json:"symbols_scope,omitempty"`
	Splitter      []string          `json:"splitter,omitempty"`
	Joiner        []string          `json:"joiner,omitempty"`
	Settle        []string          `json:"settle,omitempty"`
	SourcePackage string            `json:"source_package,omitempty"`
	DestPackage   string            `json:"dest_package,omitempty"`
	Types         []string          `json:"types,omitempty"`
	Funcs         []string          `json:"funcs,omitempty"`
	Consts        []string          `json:"consts,omitempty"`
	Aliases       bool              `json:"aliases,omitempty"`
	Reads         []string          `json:"reads,omitempty"`
	Writes        []string          `json:"writes"`
	Patches       []string          `json:"patches,omitempty"`
	PatchesBase   string            `json:"patches_base,omitempty"`
	BazelFormat   bool              `json:"bazel_format,omitempty"`
	BazelRenames  map[string]string `json:"bazel_renames,omitempty"`
	BiomeFormat   bool              `json:"biome_format,omitempty"`
	Registry      string            `json:"-"`
}

var idPattern = regexp.MustCompile(`^([0-9]{14})-[a-z0-9]+(?:-[a-z0-9]+)*$`)

var schemaKeys = func() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeFor[Manifest]()
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if !f.IsExported() || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		keys[name] = true
	}
	return keys
}()

func Parse(data []byte) (Manifest, error) {
	var m Manifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("the map is not the manifest schema: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("the map holds more than one JSON value")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Manifest{}, err
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if !schemaKeys[key] {
			return Manifest{}, fmt.Errorf("the map is not the manifest schema: unknown field %q: keys are case-sensitive", key)
		}
	}
	stamp := idPattern.FindStringSubmatch(m.ID)
	if stamp == nil {
		return Manifest{}, fmt.Errorf("id %q is not <YYYYMMDDHHMMSS>-<slug>: 14 UTC digits, a dash and a lower-case slug", m.ID)
	}
	if _, err := time.Parse("20060102150405", stamp[1]); err != nil {
		return Manifest{}, fmt.Errorf("id %q: %s is no UTC second: %w", m.ID, stamp[1], err)
	}
	switch m.Kind {
	case FileRename, FileSplit, GoDeclExtract, ModuleMerge:
	default:
		return Manifest{}, fmt.Errorf("kind %q is none of %s, %s, %s and %s", m.Kind, FileRename, FileSplit, GoDeclExtract, ModuleMerge)
	}
	if m.Kind == ModuleMerge {
		if len(m.Destinations) != 0 {
			return Manifest{}, errors.New("a module_merge has no destinations: its module is at the repository root")
		}
		if m.Module == "" {
			return Manifest{}, errors.New("a module_merge requires module")
		}
		if err := module.CheckImportPath(m.Module); err != nil {
			return Manifest{}, fmt.Errorf("module: %w", err)
		}
	} else {
		for _, field := range []string{"module", "replace", "ignore", "moves"} {
			if _, present := fields[field]; present {
				return Manifest{}, fmt.Errorf("%s is only accepted by module_merge", field)
			}
		}
	}
	if len(m.Writes) == 0 {
		return Manifest{}, errors.New("writes is empty: a move names every path it writes")
	}
	from, to := m.Folders()
	for field, paths := range map[string][]string{"sources": m.Sources, "destinations": m.Destinations} {
		if len(paths) == 0 && !(field == "destinations" && m.Kind == ModuleMerge) {
			return Manifest{}, fmt.Errorf("%s is empty", field)
		}
		for _, p := range paths {
			if err := CheckPath(p); err != nil {
				return Manifest{}, fmt.Errorf("%s: %w", field, err)
			}
		}
	}
	for field, patterns := range map[string][]string{"writes": m.Writes, "reads": m.Reads, "non_go_targets": m.NonGoTargets} {
		for _, p := range patterns {
			if err := CheckPath(p); err != nil {
				return Manifest{}, fmt.Errorf("%s: %w", field, err)
			}
		}
	}
	for old, new := range m.Symbols {
		if old == "" || new == "" || old == new {
			return Manifest{}, fmt.Errorf("symbols: %q to %q is no rename: each name and its new name are non-empty and differ", old, new)
		}
	}
	switch m.SymbolsScope {
	case "", ScopeModule:
	default:
		return Manifest{}, fmt.Errorf("symbols_scope %q is not %q, the one scope a map may name", m.SymbolsScope, ScopeModule)
	}
	if m.SymbolsScope != "" && len(m.Symbols) == 0 {
		return Manifest{}, fmt.Errorf("symbols_scope %q is set on a map with no symbols: it scopes the symbols keys, so drop it or add the symbols", m.SymbolsScope)
	}
	if m.Kind == FileRename {
		if len(m.Sources) != len(m.Destinations) {
			return Manifest{}, fmt.Errorf("a file_rename pairs sources with destinations, and it has %d sources and %d destinations", len(m.Sources), len(m.Destinations))
		}
		if err := checkPairs("sources", from, "destinations", to); err != nil {
			return Manifest{}, err
		}
	}
	if m.Kind == ModuleMerge {
		for _, p := range slices.Concat(from, to) {
			if err := CheckPath(p); err != nil {
				return Manifest{}, fmt.Errorf("moves: %w", err)
			}
		}
		if err := checkPairs("moves", from, "moves", to); err != nil {
			return Manifest{}, err
		}
	}
	if err := validatePatchFields(m, fields); err != nil {
		return Manifest{}, err
	}
	if err := validateBazelFields(m, fields); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func checkPairs(fromField string, from []string, toField string, to []string) error {
	for i, source := range from {
		if Under(to[i], source) {
			return fmt.Errorf("%s: %s is %s or under it, so the move would not be the same on a tree it already moved", toField, refuse.Path(to[i]), refuse.Path(source))
		}
	}
	for _, side := range []struct {
		field string
		paths []string
	}{{fromField, from}, {toField, to}} {
		for i, a := range side.paths {
			for _, b := range side.paths[i+1:] {
				if Under(a, b) || Under(b, a) {
					return fmt.Errorf("%s: %s and %s overlap, so one path would move twice", side.field, refuse.Path(a), refuse.Path(b))
				}
			}
		}
	}
	return nil
}

// Folders are the paths that the map moves whole, each destination at its source's index.
func (m Manifest) Folders() (sources, destinations []string) {
	switch m.Kind {
	case FileRename:
		return m.Sources, m.Destinations
	case ModuleMerge:
		for _, source := range slices.Sorted(maps.Keys(m.Moves)) {
			sources, destinations = append(sources, source), append(destinations, m.Moves[source])
		}
	}
	return sources, destinations
}

func Under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func CheckPath(p string) error {
	if p == "" || p == "." || strings.Contains(p, "\x00") || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("%s is not a clean repository-relative path", refuse.Path(p))
	}
	return nil
}

func Read(ctx context.Context, r *gitx.Repo, rev, id string) (Loaded, error) {
	dir := RegistryDir + "/" + id
	file := dir + "/manifest.json"
	data, err := r.Blob(ctx, rev+":"+file)
	if err != nil {
		return Loaded{}, &refuse.Refusal{Kind: "no-move-map", Subject: refuse.Path(file), Reason: fmt.Sprintf("%s holds no map at %s: %v", rev, refuse.Path(file), err),
			Next: "commit the map at " + refuse.Path(file) + " and run the command again"}
	}
	m, err := Parse(data)
	if err != nil {
		return Loaded{}, badMap(file, err)
	}
	if m.ID != id {
		return Loaded{}, &refuse.Refusal{Kind: "bad-move-map", Subject: refuse.Path(file), Reason: fmt.Sprintf("its id is %q, and its directory names %q", m.ID, id),
			Next: "make the map's id and its directory's name one value"}
	}
	if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", "--end-of-options", rev+":"+dir); err != nil {
		return Loaded{}, err
	}
	if err := readPatches(ctx, r, m); err != nil {
		return Loaded{}, badMap(file, err)
	}
	return Loaded{Manifest: m, Dir: dir}, nil
}

func badMap(file string, err error) error {
	return &refuse.Refusal{Kind: "bad-move-map", Subject: refuse.Path(file), Reason: err.Error(), Next: "fix " + refuse.Path(file) + " and run the command again"}
}

type Loaded struct {
	Manifest
	Dir string
}

func RegistryIDs(ctx context.Context, r *gitx.Repo, rev string) ([]string, error) {
	out, err := r.Run(ctx, nil, "ls-tree", "-d", "-z", "--full-name", "--name-only", rev, "--", RegistryDir+"/")
	if err != nil {
		return nil, err
	}
	var ids []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if id, ok := strings.CutPrefix(name, RegistryDir+"/"); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func Enumerate(ctx context.Context, r *gitx.Repo, base, target, main string) ([]Loaded, error) {
	atTarget, err := RegistryIDs(ctx, r, target)
	if err != nil {
		return nil, err
	}
	atBase, err := RegistryIDs(ctx, r, base)
	if err != nil {
		return nil, err
	}
	loaded, err := ReadOrdered(ctx, r, target, target, base, AddedIDs(atBase, atTarget), func(tip, stop string) ([]byte, error) {
		return r.Run(ctx, nil, "log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames",
			"--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", tip, "^"+stop, "--", RegistryDir+"/")
	})
	if err != nil {
		return nil, err
	}
	for _, m := range loaded {
		if err := onMain(ctx, r, m, main); err != nil {
			return nil, err
		}
	}
	return loaded, nil
}

func AddedIDs(atBase, atTarget []string) []string {
	var added []string
	for _, id := range atTarget {
		if !slices.Contains(atBase, id) {
			added = append(added, id)
		}
	}
	return added
}

func ReadOrdered(ctx context.Context, r *gitx.Repo, tree, target, base string, added []string, log func(tip, stop string) ([]byte, error)) ([]Loaded, error) {
	if len(added) == 0 {
		return nil, nil
	}
	order, err := ordered(target, base, added, log)
	if err != nil {
		return nil, err
	}
	var loaded []Loaded
	for _, id := range order {
		m, err := Read(ctx, r, tree, id)
		if err != nil {
			return nil, err
		}
		loaded = append(loaded, m)
	}
	for _, id := range added {
		if !slices.Contains(order, id) {
			return nil, &refuse.Refusal{Kind: "unordered-move-map", Subject: refuse.Path(RegistryDir + "/" + id),
				Reason: fmt.Sprintf("%s holds this map and %s does not, but no first-parent commit of %s after %s adds it, so its order among the moves is unknown", target, base, target, base),
				Next:   "choose a target that adds this map on its first-parent history outside the base's history, then run the command again"}
		}
	}
	return loaded, nil
}

func ordered(tip, stop string, wanted []string, log func(tip, stop string) ([]byte, error)) ([]string, error) {
	out, err := log(tip, stop)
	if err != nil {
		return nil, err
	}
	type commit struct {
		id      string
		parents []string
		adds    []string
	}
	var commits []*commit
	seen := map[string]bool{}
	for _, field := range strings.Split(string(out), "\x00") {
		field = strings.TrimLeft(field, "\n")
		if field == "" {
			continue
		}
		if !strings.Contains(field, "/") {
			words := strings.Fields(field)
			commits = append(commits, &commit{id: words[0], parents: words[1:]})
			continue
		}
		rest, ok := strings.CutPrefix(field, RegistryDir+"/")
		if !ok || len(commits) == 0 {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if !seen[id] && slices.Contains(wanted, id) {
			seen[id] = true
			last := commits[len(commits)-1]
			last.adds = append(last.adds, id)
		}
	}
	var order []string
	for _, c := range commits {
		switch {
		case len(c.adds) == 1:
			order = append(order, c.adds[0])
		case len(c.adds) > 1 && len(c.parents) == 2:
			inner, err := ordered(c.parents[1], c.parents[0], c.adds, log)
			if err != nil {
				return nil, err
			}
			if len(inner) != len(c.adds) {
				return nil, unordered(c.id, c.adds, "it is a merge whose second parent's first-parent history does not add each of them in its own commit")
			}
			order = append(order, inner...)
		case len(c.adds) > 1:
			return nil, unordered(c.id, c.adds, "it adds them in one commit")
		}
	}
	return order, nil
}

func unordered(commit string, ids []string, why string) error {
	return &refuse.Refusal{Kind: "unordered-move-map", Subject: RegistryDir + "/{" + refuse.Paths(ids) + "}",
		Reason: fmt.Sprintf("commit %s adds these maps together and %s, so their order among the moves is unknown", commit, why),
		Next:   "each move lands its map in a commit of its own (tools/moves/README.md, \"Make a move\"); carry onto a target whose history adds them one by one"}
}

func Pathspecs(patterns []string) []string {
	specs := make([]string, len(patterns))
	for i, p := range patterns {
		magic := ":(literal)"
		if IsGlob(p) {
			magic = ":(glob)"
		}
		specs[i] = magic + p
	}
	return specs
}

func IsGlob(p string) bool { return strings.ContainsAny(p, "*?[") }

func Select(ctx context.Context, r *gitx.Repo, patterns, paths []string) (map[string]bool, error) {
	if len(patterns) == 0 || len(paths) == 0 {
		return nil, nil
	}
	return r.SelectPaths(ctx, Pathspecs(patterns), mayMatch(patterns, paths))
}

func literalStart(pattern string) (start string, whole bool) {
	if !IsGlob(pattern) {
		return pattern, true
	}
	return pattern[:strings.IndexAny(pattern, `*?[\`)], false
}

func mayMatch(patterns, paths []string) []string {
	prefixes := make([]string, len(patterns))
	for i, p := range patterns {
		prefixes[i], _ = literalStart(p)
	}
	var kept []string
	for _, p := range paths {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(p, prefix) }) {
			kept = append(kept, p)
		}
	}
	return kept
}

// MaySharePath answers false only where no path matches a pattern of each list.
func MaySharePath(a, b []string) bool {
	start := func(p string) string {
		literal, whole := literalStart(p)
		if whole {
			return literal + "/"
		}
		return literal
	}
	return slices.ContainsFunc(a, func(p string) bool {
		return slices.ContainsFunc(b, func(q string) bool {
			return strings.HasPrefix(start(p), start(q)) || strings.HasPrefix(start(q), start(p))
		})
	})
}
