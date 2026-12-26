// Package provenance projects the carry's ordered pure-kind import origins for list comparators.
package provenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// Document binds ordered origin substitutions to the base lists and registry inputs.
type Document struct {
	Version int               `json:"version"`
	Lists   map[string][]byte `json:"lists"`
	Maps    []Map             `json:"maps"`
	Mode    string            `json:"mode"`
	Tail    *Continuity       `json:"tail,omitempty"`
}

// Map contains the carry output before patches, plus identities its patches remove.
type Map struct {
	ID           string            `json:"id"`
	Inputs       map[string]string `json:"inputs"`
	NonGoTargets []string          `json:"non_go_targets"`
	Retired      bool              `json:"retired,omitempty"`
	transform.Origins
	Gap            *Continuity       `json:"gap,omitempty"`
	LayerEnd       *bool             `json:"layer_end,omitempty"`
	CompletedLists map[string][]byte `json:"completed_lists,omitempty"`
}

// Continuity contains only removals across ordinary first-parent commits.
type Continuity struct {
	Imports  []transform.Import `json:"imports"`
	Packages []string           `json:"packages"`
	Lists    []ListEdit         `json:"lists"`
}

// ListEdit keeps each commit's raw line differences separate from later commits.
type ListEdit struct {
	Path    string   `json:"path"`
	Removed []string `json:"removed"`
	Added   []string `json:"added"`
}

// Options selects the comparison history and importer scan root.
type Options struct {
	Mode     string
	Head     string
	ScanRoot string
}

func newContinuity() *Continuity {
	return &Continuity{Imports: []transform.Import{}, Packages: []string{}, Lists: []ListEdit{}}
}

// Read projects newly added maps in carry history order for the selected comparison.
func Read(ctx context.Context, checkout, base string, lists []string, options Options) (Document, error) {
	mode := options.Mode
	if mode == "" {
		mode = "head"
	}
	if mode != "head" && mode != "merged-range" {
		return Document{}, fmt.Errorf("unknown registry mode %q; want head or merged-range", mode)
	}
	if options.ScanRoot != "" && (!fs.ValidPath(options.ScanRoot) || strings.ContainsAny(options.ScanRoot, "\\\r\n")) {
		return Document{}, fmt.Errorf("invalid scan root %q; want a clean repository-relative directory", options.ScanRoot)
	}
	eligible := transform.ImporterEligibility(options.ScanRoot)
	r, err := gitx.Open(ctx, checkout)
	if err != nil {
		return Document{}, err
	}
	base, err = r.Commit(ctx, base)
	if err != nil {
		return Document{}, err
	}
	head, err := r.Commit(ctx, "HEAD")
	if err != nil {
		return Document{}, err
	}
	if options.Head != "" && options.Head != head {
		return Document{}, fmt.Errorf("the checkout's head is %s, not REGISTRY_HEAD_SHA %s", head, options.Head)
	}
	if mode == "merged-range" {
		if err := firstParentBase(ctx, r, base, head); err != nil {
			return Document{}, err
		}
	}
	entries, err := r.LsTree(ctx, base)
	if err != nil {
		return Document{}, err
	}
	out := Document{Version: 2, Mode: mode, Lists: map[string][]byte{}, Maps: []Map{}}
	baseIDs := map[string]bool{}
	for _, entry := range entries {
		if slices.Contains(lists, entry.Path) {
			data, err := r.Blob(ctx, entry.OID)
			if err != nil {
				return Document{}, err
			}
			out.Lists[entry.Path] = data
		}
		if strings.HasPrefix(entry.Path, manifest.RegistryDir+"/") && path.Base(entry.Path) == "manifest.json" {
			baseIDs[path.Base(path.Dir(entry.Path))] = true
		}
	}
	if len(out.Lists) == 0 {
		return out, nil
	}
	if len(out.Lists) != len(lists) {
		return Document{}, fmt.Errorf("comparison base must hold all selected lists or none")
	}
	files, err := filepath.Glob(filepath.Join(checkout, filepath.FromSlash(manifest.RegistryDir), "*", "manifest.json"))
	if err != nil {
		return Document{}, err
	}
	var added []string
	inputs := map[string]map[string]string{}
	var edits []gitx.Edit
	for _, file := range files {
		id := filepath.Base(filepath.Dir(file))
		if baseIDs[id] {
			continue
		}
		added = append(added, id)
		inputs[id] = map[string]string{}
		err := filepath.WalkDir(filepath.Dir(file), func(full string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("map %s input %s is a symbolic link", id, full)
			}
			data, err := os.ReadFile(full)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(checkout, full)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			sum := sha256.Sum256(data)
			inputs[id][strings.TrimPrefix(rel, manifest.RegistryDir+"/"+id+"/")] = hex.EncodeToString(sum[:])
			if mode == "head" {
				oid, err := r.HashBlob(ctx, data)
				if err != nil {
					return err
				}
				fileMode := "100644"
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if info.Mode()&0o111 != 0 {
					fileMode = "100755"
				}
				edits = append(edits, gitx.Edit{Path: rel, Mode: fileMode, OID: oid})
			}
			return nil
		})
		if err != nil {
			return Document{}, err
		}
	}
	if mode == "merged-range" {
		return readMergedRange(ctx, r, base, head, baseIDs, added, inputs, lists, out, eligible)
	}
	if len(added) == 0 {
		return out, nil
	}
	headIDs, err := manifest.RegistryIDs(ctx, r, head)
	if err != nil {
		return Document{}, err
	}
	var committed, dirty []string
	for _, id := range added {
		if slices.Contains(headIDs, id) {
			committed = append(committed, id)
		} else {
			dirty = append(dirty, id)
		}
	}
	if len(dirty) > 1 {
		return Document{}, fmt.Errorf("unordered-move-map: commit newly added maps one at a time; no history orders %s", strings.Join(dirty, ", "))
	}
	registryTree, err := r.EditTree(ctx, base, edits)
	if err != nil {
		return Document{}, err
	}
	ordered, err := manifest.ReadOrdered(ctx, r, registryTree, head, base, committed, func(tip, stop string) ([]byte, error) {
		return r.Run(ctx, nil, "log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames", "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", tip, "^"+stop, "--", manifest.RegistryDir+"/")
	})
	if err != nil {
		return Document{}, err
	}
	if len(dirty) == 1 {
		loaded, err := manifest.Read(ctx, r, registryTree, dirty[0])
		if err != nil {
			return Document{}, err
		}
		ordered = append(ordered, loaded)
	}
	tree, err := r.Tree(ctx, base)
	if err != nil {
		return Document{}, err
	}
	for i, loaded := range ordered {
		source := transform.SourceInput{Origin: tree, OriginAnchor: base}
		if i == 0 {
			source.OriginCommit = base
		}
		next, origins, err := transform.ApplyWithOrigins(ctx, r, tree, loaded.Manifest, eligible, source)
		if err != nil {
			return Document{}, fmt.Errorf("map %s provenance: %w", loaded.ID, err)
		}
		if err := bindModuleSourceInputs(inputs[loaded.ID], origins.Source); err != nil {
			return Document{}, err
		}
		out.Maps = append(out.Maps, Map{
			ID: loaded.ID, Inputs: inputs[loaded.ID],
			NonGoTargets: append([]string{}, loaded.NonGoTargets...), Origins: origins,
		})
		tree = next
	}
	return out, nil
}

func firstParentBase(ctx context.Context, r *gitx.Repo, base, head string) error {
	if base == head {
		return nil
	}
	history, err := r.Line(ctx, "rev-list", "--first-parent", "--parents", "--reverse", base+".."+head)
	if err != nil {
		return err
	}
	first, _, _ := strings.Cut(history, "\n")
	if words := strings.Fields(first); len(words) < 2 || words[1] != base {
		return fmt.Errorf("registry range base %s is not on the first-parent history of %s", base, head)
	}
	return nil
}

func readMergedRange(ctx context.Context, r *gitx.Repo, base, head string, baseIDs map[string]bool, added []string, inputs map[string]map[string]string, lists []string, out Document, eligible func(string) bool) (Document, error) {
	selected, err := r.Line(ctx, "rev-list", "--first-parent", "--full-history", "--reverse", base+".."+head, "--", manifest.RegistryDir)
	if err != nil {
		return Document{}, err
	}
	history, err := r.Line(ctx, "rev-list", "--first-parent", "--reverse", base+".."+head)
	if err != nil {
		return Document{}, err
	}
	headIDs, err := manifest.RegistryIDs(ctx, r, head)
	if err != nil {
		return Document{}, err
	}
	layers := strings.Fields(selected)
	seen := map[string]bool{}
	previous := base
	gap := newContinuity()
	for commit := range strings.FieldsSeq(history) {
		if !slices.Contains(layers, commit) {
			if err := appendContinuity(ctx, r, previous, commit, lists, gap, eligible); err != nil {
				return Document{}, fmt.Errorf("ordinary commit %s provenance: %w", commit, err)
			}
			previous = commit
			continue
		}
		parent, err := r.Commit(ctx, commit+"^1")
		if err != nil {
			return Document{}, err
		}
		if parent != previous {
			return Document{}, fmt.Errorf("registry layer %s does not follow preimage %s", commit, previous)
		}
		ordered, err := manifest.Enumerate(ctx, r, parent, commit)
		if err != nil {
			return Document{}, err
		}
		tree, err := r.Tree(ctx, parent)
		if err != nil {
			return Document{}, err
		}
		for i, loaded := range ordered {
			if baseIDs[loaded.ID] || seen[loaded.ID] {
				return Document{}, fmt.Errorf("registry layer %s adds unexpected or repeated map %s", commit, loaded.ID)
			}
			retired := !slices.Contains(headIDs, loaded.ID)
			if retired {
				directory := filepath.Join(r.Dir, filepath.FromSlash(manifest.RegistryDir), loaded.ID)
				if _, err := os.Lstat(directory); !os.IsNotExist(err) {
					if err != nil {
						return Document{}, err
					}
					return Document{}, fmt.Errorf("registry layer %s map %s is retired at HEAD but still has checkout inputs", commit, loaded.ID)
				}
			} else if !slices.Contains(added, loaded.ID) {
				return Document{}, fmt.Errorf("registry layer %s map %s is missing checkout inputs without a complete committed retirement", commit, loaded.ID)
			}
			bound, err := readRegistryInputs(ctx, r, commit, loaded.ID)
			if err != nil {
				return Document{}, err
			}
			if !retired && !maps.Equal(bound, inputs[loaded.ID]) {
				return Document{}, fmt.Errorf("registry layer %s map %s inputs differ from the checkout", commit, loaded.ID)
			}
			source := transform.SourceInput{Origin: tree, OriginAnchor: parent}
			if i == 0 {
				source.OriginCommit = parent
			}
			next, origins, err := transform.ApplyWithOrigins(ctx, r, tree, loaded.Manifest, eligible, source)
			if err != nil {
				return Document{}, fmt.Errorf("map %s provenance: %w", loaded.ID, err)
			}
			if err := bindModuleSourceInputs(bound, origins.Source); err != nil {
				return Document{}, err
			}
			layerEnd := i == len(ordered)-1
			out.Maps = append(out.Maps, Map{
				ID: loaded.ID, Inputs: bound, NonGoTargets: append([]string{}, loaded.NonGoTargets...),
				Retired: retired, Origins: origins, Gap: gap, LayerEnd: &layerEnd,
			})
			seen[loaded.ID] = true
			gap = newContinuity()
			tree = next
		}
		if len(ordered) == 0 {
			if err := appendContinuity(ctx, r, parent, commit, lists, gap, eligible); err != nil {
				return Document{}, err
			}
		} else {
			completed := make(map[string][]byte, len(lists))
			for _, file := range lists {
				exists, err := r.Exists(ctx, commit+":"+file)
				if err != nil {
					return Document{}, err
				}
				data := []byte{}
				if exists {
					data, err = r.Blob(ctx, commit+":"+file)
					if err != nil {
						return Document{}, err
					}
				}
				if data == nil {
					data = []byte{}
				}
				completed[file] = data
			}
			out.Maps[len(out.Maps)-1].CompletedLists = completed
		}
		previous = commit
	}
	for _, id := range added {
		if !seen[id] {
			return Document{}, fmt.Errorf("merged-range provenance requires every newly added map to be committed on the selected first-parent history")
		}
	}
	out.Tail = gap
	return out, nil
}

func readRegistryInputs(ctx context.Context, r *gitx.Repo, commit, id string) (map[string]string, error) {
	entries, err := r.LsTree(ctx, commit+":"+manifest.RegistryDir+"/"+id)
	if err != nil {
		return nil, err
	}
	inputs := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.Type != "blob" || entry.Mode == "120000" {
			return nil, fmt.Errorf("registry layer %s map %s has a non-regular input %s", commit, id, entry.Path)
		}
		data, err := r.Blob(ctx, entry.OID)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		inputs[entry.Path] = hex.EncodeToString(sum[:])
	}
	return inputs, nil
}

func appendContinuity(ctx context.Context, r *gitx.Repo, before, after string, lists []string, out *Continuity, eligible func(string) bool) error {
	removed, err := transform.RemovedBetween(ctx, r, before, after, eligible)
	if err != nil {
		return err
	}
	out.Imports = append(out.Imports, removed.Imports...)
	out.Packages = append(out.Packages, removed.Packages...)
	for _, file := range lists {
		was, err := listLines(ctx, r, before, file)
		if err != nil {
			return err
		}
		now, err := listLines(ctx, r, after, file)
		if err != nil {
			return err
		}
		edit := ListEdit{Path: file, Removed: []string{}, Added: []string{}}
		for _, line := range was {
			if !slices.Contains(now, line) {
				edit.Removed = append(edit.Removed, line)
			}
		}
		for _, line := range now {
			if !slices.Contains(was, line) {
				edit.Added = append(edit.Added, line)
			}
		}
		if len(edit.Removed) != 0 || len(edit.Added) != 0 {
			out.Lists = append(out.Lists, edit)
		}
	}
	slices.SortFunc(out.Imports, func(a, b transform.Import) int {
		return strings.Compare(a.File+"\x00"+a.Package, b.File+"\x00"+b.Package)
	})
	out.Imports = slices.Compact(out.Imports)
	slices.Sort(out.Packages)
	out.Packages = slices.Compact(out.Packages)
	return nil
}

func listLines(ctx context.Context, r *gitx.Repo, tree, file string) ([]string, error) {
	exists, err := r.Exists(ctx, tree+":"+file)
	if err != nil || !exists {
		return nil, err
	}
	data, err := r.Blob(ctx, tree+":"+file)
	if err != nil {
		return nil, err
	}
	var lines []string
	for line := range strings.Lines(string(data)) {
		lines = append(lines, strings.TrimSuffix(line, "\n"))
	}
	return lines, nil
}

func bindModuleSourceInputs(inputs map[string]string, evidence *transform.SourceEvidence) error {
	if evidence == nil {
		return nil
	}
	data, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	inputs["/source-origin-tree"] = evidence.OriginTree
	inputs["/source-request"] = hex.EncodeToString(sum[:])
	return nil
}
