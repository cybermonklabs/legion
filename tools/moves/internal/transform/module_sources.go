package transform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

type SourceRole uint8

const (
	PrimarySource SourceRole = iota
	DeclaredPreimageSource
)

type SourceInput struct {
	Origin       string
	OriginCommit string
	OriginAnchor string
	Role         SourceRole
	Carry        *ModuleSourceCarry
}

type SourceSequence struct {
	Origins      map[string]SourceInput
	OriginCommit string
	Capture      bool
	Carry        *ModuleSourceCarry
}

type SourceBlob struct {
	Path    string `json:"path"`
	OID     string `json:"oid,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Present bool   `json:"present"`
}

type SourceDeclaration struct {
	Old manifest.ModuleVersion `json:"old"`
	New manifest.ModuleVersion `json:"new"`
}

type SourceDeclarations struct {
	Source      string              `json:"source"`
	LogicalPath string              `json:"logical_path"`
	Input       []SourceDeclaration `json:"input"`
	Origin      []SourceDeclaration `json:"origin"`
}

type SourceEvidence struct {
	MapID        string               `json:"map"`
	MapDigest    string               `json:"map_digest"`
	InputTree    string               `json:"input_tree"`
	OriginTree   string               `json:"origin_tree"`
	OriginCommit string               `json:"origin_commit,omitempty"`
	OriginAnchor string               `json:"origin_anchor,omitempty"`
	Role         SourceRole           `json:"role"`
	Input        []SourceBlob         `json:"input"`
	Origin       []SourceBlob         `json:"origin"`
	Declarations []SourceDeclarations `json:"declarations"`
}

type ModuleSourceConflict struct {
	Evidence SourceEvidence `json:"evidence"`
	Owner    string         `json:"owner"`
	Source   string         `json:"source"`
	Base     SourceBlob     `json:"base"`
	OwnerNow SourceBlob     `json:"owner_now"`
	CopyNow  SourceBlob     `json:"source_now"`
}

type ModuleSourceCarry struct {
	Conflicts []ModuleSourceConflict
}

type sourceInputKey struct{}
type sourceEvidenceKey struct{}

func sourceContext(ctx context.Context, input []SourceInput) (context.Context, error) {
	if len(input) > 1 {
		return nil, fmt.Errorf("a transformation accepts one source origin")
	}
	request := SourceInput{}
	if len(input) == 1 {
		request = input[0]
	}
	return context.WithValue(ctx, sourceInputKey{}, request), nil
}

func resolveSourceInput(ctx context.Context, r *gitx.Repo, input SourceInput, m manifest.Manifest) (SourceInput, error) {
	if len(m.ReplacementSources) == 0 {
		return input, nil
	}
	if input.Origin == "" {
		return input, &refuse.Refusal{Kind: "source-origin-required", Subject: m.ID,
			Reason: "this map resolves replacements against an explicit source origin",
			Next:   "supply --source-origin <immutable-commit-or-tree> for this input"}
	}
	if input.Role != PrimarySource && input.Role != DeclaredPreimageSource {
		return input, fmt.Errorf("unknown module source role %d", input.Role)
	}
	ctx = gitx.WithoutLazyFetch(ctx)
	if input.OriginCommit == "" {
		kind, err := r.Line(ctx, "cat-file", "-t", input.Origin)
		if err != nil {
			return input, fmt.Errorf("source origin %s: %w", input.Origin, err)
		}
		if kind == "commit" {
			input.OriginCommit, err = r.Commit(ctx, input.Origin)
			if err != nil {
				return input, err
			}
		}
	}
	origin, err := r.Tree(ctx, input.Origin)
	if err != nil {
		return input, fmt.Errorf("source origin %s: %w", input.Origin, err)
	}
	input.Origin = origin
	if input.OriginCommit != "" {
		commitTree, err := r.Tree(ctx, input.OriginCommit)
		if err != nil || commitTree != origin {
			return input, fmt.Errorf("origin commit %s does not bind source tree %s: %v", input.OriginCommit, origin, err)
		}
	}
	if input.OriginAnchor == "" {
		input.OriginAnchor = input.OriginCommit
	}
	if input.OriginCommit != "" {
		input.OriginCommit, err = r.Commit(ctx, input.OriginCommit)
		if err != nil {
			return input, err
		}
	}
	if input.OriginAnchor != "" {
		input.OriginAnchor, err = r.Commit(ctx, input.OriginAnchor)
		if err != nil {
			return input, err
		}
	}
	return input, nil
}

func ResolveSourceInput(ctx context.Context, r *gitx.Repo, input SourceInput, m manifest.Manifest) (SourceInput, error) {
	return resolveSourceInput(ctx, r, input, m)
}

type sourceState struct {
	blob SourceBlob
	decl []SourceDeclaration
}

func sameSourceDeclaration(a, b sourceState) bool {
	return a.blob.Present == b.blob.Present && a.blob.Mode == b.blob.Mode && slices.Equal(a.decl, b.decl)
}

func sourceStates(evidence *SourceEvidence, origin bool) map[string]sourceState {
	blobs := evidence.Input
	if origin {
		blobs = evidence.Origin
	}
	byPath := make(map[string]SourceBlob, len(blobs))
	for _, blob := range blobs {
		byPath[blob.Path] = blob
	}
	states := make(map[string]sourceState, len(evidence.Declarations))
	for _, entry := range evidence.Declarations {
		declarations := entry.Input
		if origin {
			declarations = entry.Origin
		}
		states[entry.Source+"\x00"+entry.LogicalPath] = sourceState{blob: byPath[entry.Source], decl: declarations}
	}
	return states
}

func readSourceState(ctx context.Context, r *gitx.Repo, entries map[string]gitx.Entry, source, logical string) (sourceState, error) {
	state := sourceState{blob: SourceBlob{Path: source}}
	entry, present := entries[source]
	if !present {
		return state, nil
	}
	state.blob = SourceBlob{Path: source, OID: entry.OID, Mode: entry.Mode, Present: true}
	if entry.Mode != "100644" && entry.Mode != "100755" {
		return state, nil
	}
	data, err := r.Blob(gitx.WithoutLazyFetch(ctx), entry.OID)
	if err != nil {
		return state, err
	}
	parsed, err := modfile.Parse(source, data, nil)
	if err != nil {
		return state, err
	}
	for _, rep := range parsed.Replace {
		if rep.Old.Path == logical {
			state.decl = append(state.decl, SourceDeclaration{
				Old: manifest.ModuleVersion{Path: rep.Old.Path, Version: rep.Old.Version},
				New: manifest.ModuleVersion{Path: rep.New.Path, Version: rep.New.Version},
			})
		}
	}
	slices.SortFunc(state.decl, func(a, b SourceDeclaration) int {
		for _, pair := range [3][2]string{{a.Old.Version, b.Old.Version}, {a.New.Path, b.New.Path}, {a.New.Version, b.New.Version}} {
			if order := strings.Compare(pair[0], pair[1]); order != 0 {
				return order
			}
		}
		return 0
	})
	return state, nil
}

func moduleSourcePaths(m manifest.Manifest) []string {
	var paths []string
	for _, policy := range m.ReplacementSources {
		paths = append(paths, policy.Owner)
		paths = append(paths, policy.Replicas...)
		for _, stale := range policy.Stale {
			paths = append(paths, stale.Source)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func BindSourceEvidence(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest, input SourceInput) (*SourceEvidence, error) {
	input, err := resolveSourceInput(ctx, r, input, m)
	if err != nil {
		return nil, err
	}
	return bindSourceEvidence(ctx, r, tree, m, input)
}

func bindSourceEvidence(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest, input SourceInput) (*SourceEvidence, error) {
	if len(m.ReplacementSources) == 0 {
		return nil, nil
	}
	tree, err := r.Tree(ctx, tree)
	if err != nil {
		return nil, err
	}
	mapDigest := m.Digest
	if mapDigest == "" {
		data, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		mapDigest = hex.EncodeToString(sum[:])
	}
	evidence := &SourceEvidence{MapID: m.ID, MapDigest: mapDigest, InputTree: tree, OriginTree: input.Origin, OriginCommit: input.OriginCommit, OriginAnchor: input.OriginAnchor, Role: input.Role}
	paths := moduleSourcePaths(m)
	for i, at := range []string{tree, input.Origin} {
		entries, err := r.LsTree(gitx.WithoutLazyFetch(ctx), at)
		if err != nil {
			return nil, err
		}
		byPath := make(map[string]gitx.Entry, len(entries))
		for _, entry := range entries {
			byPath[entry.Path] = entry
		}
		for _, source := range paths {
			entry, present := byPath[source]
			blob := SourceBlob{Path: source, Present: present, OID: entry.OID, Mode: entry.Mode}
			if i == 0 {
				evidence.Input = append(evidence.Input, blob)
			} else {
				evidence.Origin = append(evidence.Origin, blob)
			}
		}
		j := 0
		for _, policy := range m.ReplacementSources {
			sources := append([]string{policy.Owner}, policy.Replicas...)
			for _, stale := range policy.Stale {
				sources = append(sources, stale.Source)
			}
			for _, source := range sources {
				state, err := readSourceState(ctx, r, byPath, source, policy.Old.Path)
				if err != nil {
					return nil, err
				}
				if i == 0 {
					evidence.Declarations = append(evidence.Declarations, SourceDeclarations{Source: source, LogicalPath: policy.Old.Path, Input: state.decl})
				} else {
					evidence.Declarations[j].Origin = state.decl
				}
				j++
			}
		}
	}
	return evidence, nil
}

func reconcileModuleSources(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest, folded []*modfile.File) error {
	if len(m.ReplacementSources) == 0 {
		return nil
	}
	input, _ := ctx.Value(sourceInputKey{}).(SourceInput)
	evidence, err := bindSourceEvidence(ctx, r, tree, m, input)
	if err != nil {
		return err
	}
	if sink, _ := ctx.Value(sourceEvidenceKey{}).(**SourceEvidence); sink != nil {
		*sink = evidence
	}
	current, origin := sourceStates(evidence, false), sourceStates(evidence, true)
	var conflicts []ModuleSourceConflict
	for _, policy := range m.ReplacementSources {
		conflictStart := len(conflicts)
		key := func(source string) string { return source + "\x00" + policy.Old.Path }
		owner, oldOwner := current[key(policy.Owner)], origin[key(policy.Owner)]
		ownerModeChanged := oldOwner.blob.Present && owner.blob.Present && oldOwner.blob.Mode != owner.blob.Mode
		check := func(source string, stale *manifest.ModuleVersion) {
			now, before := current[key(source)], origin[key(source)]
			if !now.blob.Present && !before.blob.Present {
				return
			}
			compatible := sameSourceDeclaration(now, owner) && (now.blob.Mode == "100644" || now.blob.Mode == "100755")
			if before.blob.Present && !now.blob.Present {
				compatible = false
			}
			if !compatible && !ownerModeChanged && sameSourceDeclaration(now, before) && len(owner.decl) > 0 {
				if stale == nil {
					compatible = sameSourceDeclaration(before, oldOwner)
				} else {
					compatible = len(before.decl) == 1 && before.decl[0] == (SourceDeclaration{Old: policy.Old, New: *stale})
				}
			}
			if !compatible {
				conflicts = append(conflicts, ModuleSourceConflict{Evidence: *evidence, Owner: policy.Owner, Source: source, Base: before.blob, OwnerNow: owner.blob, CopyNow: now.blob})
			}
		}
		for _, source := range policy.Replicas {
			check(source, nil)
		}
		for _, stale := range policy.Stale {
			check(stale.Source, &stale.Target)
		}
		shapeChanged := len(owner.decl) > 0 && (len(owner.decl) != 1 || owner.decl[0].Old != policy.Old)
		ownerRemoved := oldOwner.blob.Present && !owner.blob.Present
		ownerNonregular := owner.blob.Present && owner.blob.Mode != "100644" && owner.blob.Mode != "100755"
		if shapeChanged || ownerRemoved || ownerNonregular || ownerModeChanged {
			conflicts = append(conflicts, ModuleSourceConflict{Evidence: *evidence, Owner: policy.Owner, Source: policy.Owner, Base: oldOwner.blob, OwnerNow: oldOwner.blob, CopyNow: owner.blob})
		}
		selected := owner.decl
		if (len(selected) == 0 || shapeChanged) && len(conflicts) > conflictStart {
			selected = oldOwner.decl
		}
		for _, file := range folded {
			source := file.Syntax.Name
			declared := source == policy.Owner || slices.Contains(policy.Replicas, source) || slices.ContainsFunc(policy.Stale, func(stale manifest.StaleReplacement) bool { return stale.Source == source })
			if declared {
				file.Replace = slices.DeleteFunc(file.Replace, func(rep *modfile.Replace) bool { return rep.Old.Path == policy.Old.Path })
			}
		}
		if len(folded) > 0 {
			for _, declaration := range selected {
				folded[0].Replace = append(folded[0].Replace, &modfile.Replace{
					Old: module.Version{Path: declaration.Old.Path, Version: declaration.Old.Version},
					New: module.Version{Path: declaration.New.Path, Version: declaration.New.Version},
				})
			}
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	if input.Carry == nil || input.Role != PrimarySource {
		return &refuse.Refusal{Kind: "module-source-conflict", Subject: m.ID,
			Reason: "folded module sources contain competing replacement declarations",
			Next:   "carry the branch to preserve and resolve each source alternative"}
	}
	input.Carry.Conflicts = append(input.Carry.Conflicts, conflicts...)
	return nil
}
