// Package provenance projects the carry's ordered pure-kind import origins for list comparators.
package provenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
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
}

// Map contains the carry output before patches, plus identities its patches remove.
type Map struct {
	ID     string            `json:"id"`
	Inputs map[string]string `json:"inputs"`
	transform.Origins
}

// Read transports origins from base using the working checkout's newly added maps.
// Committed maps use carry history order; a single uncommitted map follows them.
func Read(ctx context.Context, checkout, base string, lists []string) (Document, error) {
	r, err := gitx.Open(ctx, checkout)
	if err != nil {
		return Document{}, err
	}
	base, err = r.Commit(ctx, base)
	if err != nil {
		return Document{}, err
	}
	entries, err := r.LsTree(ctx, base)
	if err != nil {
		return Document{}, err
	}
	out := Document{Version: 1, Lists: map[string][]byte{}, Maps: []Map{}}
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
			oid, err := r.HashBlob(ctx, data)
			if err != nil {
				return err
			}
			mode := "100644"
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&0o111 != 0 {
				mode = "100755"
			}
			edits = append(edits, gitx.Edit{Path: rel, Mode: mode, OID: oid})
			return nil
		})
		if err != nil {
			return Document{}, err
		}
	}
	if len(added) == 0 {
		return out, nil
	}
	head, err := r.Commit(ctx, "HEAD")
	if err != nil {
		return Document{}, err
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
	tree, err := r.EditTree(ctx, base, edits)
	if err != nil {
		return Document{}, err
	}
	ordered, err := manifest.ReadOrdered(ctx, r, tree, head, base, committed, func(tip, stop string) ([]byte, error) {
		return r.Run(ctx, nil, "log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames", "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", tip, "^"+stop, "--", manifest.RegistryDir+"/")
	})
	if err != nil {
		return Document{}, err
	}
	if len(dirty) == 1 {
		loaded, err := manifest.Read(ctx, r, tree, dirty[0])
		if err != nil {
			return Document{}, err
		}
		ordered = append(ordered, loaded)
	}
	for _, loaded := range ordered {
		next, origins, err := transform.ApplyWithOrigins(ctx, r, tree, loaded.Manifest)
		if err != nil {
			return Document{}, fmt.Errorf("map %s provenance: %w", loaded.ID, err)
		}
		out.Maps = append(out.Maps, Map{ID: loaded.ID, Inputs: inputs[loaded.ID], Origins: origins})
		tree = next
	}
	return out, nil
}
