package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

var fullObjectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var fullIndex = regexp.MustCompile(`^index ([0-9a-f]+)\.\.([0-9a-f]+)(?: [0-7]{6})?$`)

func validatePatchFields(m Manifest, fields map[string]json.RawMessage) error {
	if len(m.Patches) == 0 {
		if _, declared := fields["patches"]; declared || fields["patches_base"] != nil {
			return fmt.Errorf("a patch declaration requires nonempty patches and patches_base")
		}
		return nil
	}
	if !fullObjectID.MatchString(m.PatchesBase) {
		return fmt.Errorf("patches_base must be a full commit ID")
	}
	for _, p := range m.Patches {
		if err := CheckPath(p); err != nil {
			return fmt.Errorf("patches: %w", err)
		}
	}
	return nil
}

func readPatches(ctx context.Context, r *gitx.Repo, m Manifest) error {
	if len(m.Patches) == 0 {
		return nil
	}
	// A commit this repository lacks is no commit of main: main reaches none, and the registry
	// test's tree pack holds a patches_base only where the comparison's main reaches it.
	held, err := r.Exists(ctx, m.PatchesBase+"^{commit}")
	if err != nil {
		return fmt.Errorf("patches_base %s: %w", m.PatchesBase, err)
	}
	if !held {
		return notOnMain(m.PatchesBase)
	}
	base, err := r.Commit(ctx, m.PatchesBase)
	if err != nil {
		return fmt.Errorf("patches_base %s: %w", m.PatchesBase, err)
	}
	if base != m.PatchesBase {
		return fmt.Errorf("patches_base must be a full commit ID")
	}
	for _, p := range m.Patches {
		data, err := r.Blob(ctx, m.Registry+":"+p)
		if err != nil {
			return fmt.Errorf("patches %s: %w", refuse.Path(p), err)
		}
		// Only index headers are inspected here. Git parses and applies the diff itself.
		section, indexed := false, false
		for line := range bytes.SplitSeq(data, []byte{'\n'}) {
			if bytes.HasPrefix(line, []byte("diff --git ")) {
				if section && !indexed {
					return fmt.Errorf("patches %s: each diff requires a full index line; create it with git diff --full-index", refuse.Path(p))
				}
				section, indexed = true, false
			}
			if !bytes.HasPrefix(line, []byte("index ")) {
				continue
			}
			if !section || indexed {
				return fmt.Errorf("patches %s: each diff requires exactly one full index line, with none outside a diff section", refuse.Path(p))
			}
			ids := fullIndex.FindSubmatch(line)
			if ids == nil || len(ids[1]) != len(base) || len(ids[2]) != len(base) {
				return fmt.Errorf("patches %s: each index line must name full object IDs; create the diff with git diff --full-index", refuse.Path(p))
			}
			indexed = true
		}
		if !section || !indexed {
			return fmt.Errorf("patches %s: each diff requires a full index line; create it with git diff --full-index", refuse.Path(p))
		}
	}
	return nil
}

// onMain refuses a map whose patches_base main does not reach.
func onMain(ctx context.Context, r *gitx.Repo, m Loaded, main string) error {
	if len(m.Patches) == 0 {
		return nil
	}
	reached, err := r.IsAncestor(ctx, m.PatchesBase, main)
	if err != nil {
		return fmt.Errorf("patches_base %s: %w", m.PatchesBase, err)
	}
	if !reached {
		return badMap(m.Dir+"/manifest.json", notOnMain(m.PatchesBase))
	}
	return nil
}

// notOnMain is why a map is refused whose patches_base main does not reach: a commit of the move's
// own branch passes the branch's map test and is gone from main once a squash merge lands it.
func notOnMain(patchesBase string) error {
	return fmt.Errorf("patches_base %s is not a commit of main: a squash merge leaves a commit of the move's own branch out of main", patchesBase)
}
