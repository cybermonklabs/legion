package cijobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ProjectionOptions names only the input files and a fresh private output. Fetch
// is normally DispatchFetcher; tests use a version store at that boundary alone.
type ProjectionOptions struct {
	Dir           string
	Inventory     string
	Private       string
	CompactInputs string
	Out           string
	Command       []string
	Fetch         ArtifactFetcher
	Go            string
	Env           []string
	Claim         *Projection
	// Budget is the time after which the stream pass and each encoder gate pause; zero keeps
	// ProjectionStreamBudget for the stream pass and DefaultEncoderBudget for the gate.
	Budget time.Duration
}

// ProjectionStreamBudget bounds a projection's stream pass when ProjectionOptions.Budget is zero,
// leaving part of the command's default 165-second bound to the work after the pass.
const ProjectionStreamBudget = 100 * time.Second

func projectionBoundPath(base string, b ProjectionBinding) (string, error) {
	if !localMember(b.Path) {
		return "", fmt.Errorf("input path %q must stay inside its manifest directory", b.Path)
	}
	if err := b.Identity.validate(); err != nil {
		return "", err
	}
	path := filepath.Join(base, filepath.FromSlash(b.Path))
	if sum, err := fileSHA256(path); err != nil || sum != b.Identity.FileSHA256 {
		return "", fmt.Errorf("input %s does not match its immutable version's file sha256: %v", b.Path, err)
	}
	return path, nil
}

func readProjectionInputs(path string) (ProjectionInputs, []byte, error) {
	var in ProjectionInputs
	raw, err := os.ReadFile(path)
	if err != nil {
		return in, nil, err
	}
	if err = strictDataRow(raw, &in); err != nil {
		return in, raw, err
	}
	if in.Schema != ProjectionInputsSchema {
		return in, raw, fmt.Errorf("compact inputs must be %s", ProjectionInputsSchema)
	}
	for _, a := range []ArtifactRevision{in.Inventory, in.Private, in.Evidence.Identity} {
		if err = a.validate(); err != nil {
			return in, raw, err
		}
	}
	if in.Deployed != nil {
		if err = in.Deployed.Validate(); err != nil {
			return in, raw, err
		}
	}
	if in.Predecessor != nil {
		if err = in.Predecessor.Identity.validate(); err != nil {
			return in, raw, err
		}
		if in.Predecessor.Post == "" {
			return in, raw, errors.New("a predecessor needs its immutable projection and actual post link")
		}
	}
	byID := map[string]ProjectionCandidate{}
	for i := range in.Candidates {
		c := &in.Candidates[i]
		if err = c.validate(); err != nil {
			return in, raw, fmt.Errorf("candidate %s: %w", c.ID, err)
		}
		if _, ok := byID[c.ID]; ok {
			return in, raw, fmt.Errorf("repeated compact candidate %s", c.ID)
		}
		if c.Source.Kind == CompactFieldList {
			if c.fields, err = fieldListKinds(filepath.Dir(path), *c); err != nil {
				return in, raw, err
			}
		}
		byID[c.ID] = *c
	}
	if len(in.Kinds) != 3 {
		return in, raw, errors.New("compact inputs require exactly three distinct kinds")
	}
	seen := map[string]bool{}
	for _, k := range in.Kinds {
		if !slices.Contains(projectionKinds, k.Kind) || seen[k.Kind] || k.Cause == "" || k.WaitingIssue == "" || k.Candidates == nil {
			return in, raw, fmt.Errorf("invalid compact kind inventory for %s", k.Kind)
		}
		seen[k.Kind] = true
		list := false
		used := map[string]bool{}
		for _, id := range k.Candidates {
			c, ok := byID[id]
			if !ok || used[id] {
				return in, raw, fmt.Errorf("%s names a missing or repeated candidate %s", k.Kind, id)
			}
			used[id] = true
			if c.Source.Kind == CompactFieldList {
				list = true
			} else if list {
				return in, raw, errors.New("compact precedence requires encoders before field lists")
			}
		}
	}
	return in, raw, nil
}

func projectionEvidence(o ProjectionOptions, in ProjectionInputs, inv Inventory, private PrivateInventory) (ProjectionEvidenceIndex, error) {
	var index ProjectionEvidenceIndex
	path, err := projectionBoundPath(filepath.Dir(o.CompactInputs), in.Evidence)
	if err != nil {
		return index, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return index, err
	}
	if err = strictDataRow(raw, &index); err != nil {
		return index, err
	}
	if index.Schema != ProjectionEvidenceSchema || index.Inventory != in.Inventory || index.Private != in.Private {
		return index, errors.New("the private evidence index names another inventory/private-map version")
	}
	files := map[string]ArtifactRevision{}
	collectionHashes := map[string]bool{}
	for _, f := range index.Files {
		base := ""
		switch f.Root {
		case "inventory":
			base = filepath.Dir(o.Inventory)
		case "collection":
			base = o.Dir
		default:
			return index, fmt.Errorf("evidence root %q is neither inventory nor collection", f.Root)
		}
		key := f.Root + "/" + f.Path
		if _, ok := files[key]; ok {
			return index, fmt.Errorf("repeated evidence file %s", key)
		}
		if _, err = projectionBoundPath(base, ProjectionBinding{Path: f.Path, Identity: f.Identity}); err != nil {
			return index, err
		}
		files[key] = f.Identity
		if f.Root == "collection" {
			collectionHashes[f.Identity.FileSHA256] = true
		}
	}
	for _, part := range inv.ReferencedFiles() {
		a, ok := files["inventory/"+part.Path]
		if !ok || a.FileSHA256 != part.SHA256 {
			return index, fmt.Errorf("evidence index does not pin inventory file %s", part.Path)
		}
	}
	if a, ok := files["collection/population.json"]; !ok || a.FileSHA256 != inv.Evidence.PopulationSHA256 {
		return index, errors.New("evidence index does not pin collection/population.json")
	}
	names := map[string]string{}
	for _, n := range private.Names {
		if n.Kind == "installation" {
			names[n.ID] = n.Name
		}
	}
	for _, state := range inv.Evidence.States {
		name, ok := names[state.Installation]
		if !ok {
			return index, fmt.Errorf("private map has no installation %s", state.Installation)
		}
		if a, ok := files["collection/"+StateName(name)]; !ok || a.FileSHA256 != state.SHA256 {
			return index, fmt.Errorf("evidence index does not pin state %s", state.Installation)
		}
		for _, part := range state.Parts {
			if !collectionHashes[part.SHA256] {
				return index, fmt.Errorf("evidence index does not pin collection part sha256 %s", part.SHA256)
			}
		}
	}
	return index, nil
}

func copyProjectionFile(src, dest string) error {
	if filepath.Clean(src) == filepath.Clean(dest) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	if err := copyNewFile(src, dest); err != nil {
		return err
	}
	return os.Chmod(dest, 0600)
}

func projectionOutputIdentity(inventory ArtifactRevision, slug, sum string) ArtifactRevision {
	m := artifactReference.FindStringSubmatch(inventory.Reference)
	return ArtifactRevision{Reference: "dispatch://" + m[1] + "/artifact/" + slug + "-" + sum, Version: 1, FileSHA256: sum}
}

// projectionEvidenceIndexCopy is the output's copy of the input evidence index.
const projectionEvidenceIndexCopy = "input-evidence-index.json"

// projectionInputCopies binds the output's copies of the inputs that the projection
// already names by artifact identity. They are checked against those identities rather
// than listed again: a second, content-addressed artifact for them is redundant, and
// impossible for an inventory above MaxPartBytes.
func projectionInputCopies(p *Projection) [3]ProjectionBinding {
	return [3]ProjectionBinding{{Path: InventoryFile, Identity: p.Inventory}, {Path: PrivateInventoryFile, Identity: p.Private}, {Path: projectionEvidenceIndexCopy, Identity: p.EvidenceInput}}
}

func projectionListFiles(root string, p *Projection) ([]ProjectionLocalFile, error) {
	copies := projectionInputCopies(p)
	out := []ProjectionLocalFile{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("projection evidence %s is not a regular private file", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == ProjectionFile || rel == ProjectionDocument || slices.ContainsFunc(copies[:], func(c ProjectionBinding) bool { return c.Path == rel }) {
			return nil
		}
		// The gate retains its own work tree for inspection. Publish the exact
		// inputs, stage log and outcomes, not scratch toolchains or build copies.
		if strings.HasPrefix(filepath.ToSlash(rel), "gates/") && filepath.Base(rel) != "stages.jsonl" && !strings.Contains(filepath.ToSlash(rel), "/artifact/") {
			return nil
		}
		n, sum, err := partDigest(path)
		if err != nil {
			return err
		}
		if n > MaxPartBytes {
			return fmt.Errorf("projection evidence %s exceeds the 25 MiB artifact limit", rel)
		}
		out = append(out, ProjectionLocalFile{Path: filepath.ToSlash(rel), Bytes: n, SHA256: sum, Identity: projectionOutputIdentity(p.Inventory, "ci-projection-evidence", sum)})
		return nil
	})
	slices.SortFunc(out, func(a, b ProjectionLocalFile) int { return strings.Compare(a.Path, b.Path) })
	return out, err
}

// WriteProjection completes and hashes every private part before the manifest and
// short post. A failure leaves diagnostic evidence but never a final projection.
func WriteProjection(ctx context.Context, o ProjectionOptions) (Projection, error) {
	var p Projection
	if o.Dir == "" || o.Inventory == "" || o.Private == "" || o.CompactInputs == "" || o.Out == "" {
		return p, errors.New("projection needs -dir, -inventory, -private, -compact-inputs and a fresh private -out")
	}
	if err := freshDirectory(o.Out); err != nil {
		return p, fmt.Errorf("projection requires a fresh private output directory: %w", err)
	}
	if err := os.Chmod(o.Out, 0700); err != nil {
		return p, err
	}
	in, inRaw, err := readProjectionInputs(o.CompactInputs)
	if err != nil {
		return p, err
	}
	inv, raw, err := ReadInventory(o.Inventory)
	if err != nil {
		return p, err
	}
	if sha256Hex(raw) != in.Inventory.FileSHA256 {
		return p, errors.New("inventory bytes differ from the manifest's immutable inventory version")
	}
	privateRaw, err := os.ReadFile(o.Private)
	if err != nil {
		return p, err
	}
	var private PrivateInventory
	if err = strictDataRow(privateRaw, &private); err != nil {
		return p, err
	}
	if private.Schema != PrivateInventorySchema || private.InventorySHA256 != sha256Hex(raw) || sha256Hex(privateRaw) != in.Private.FileSHA256 {
		return p, errors.New("private map is not bound to these exact inventory bytes and immutable private-map version")
	}
	if _, err = projectionEvidence(o, in, inv, private); err != nil {
		return p, err
	}
	p, err = projectRaw(inv, private, in)
	if err != nil {
		return p, err
	}
	p.CompactInputsSHA256 = sha256Hex(inRaw)
	if len(o.Command) > 0 {
		p.Command = slices.Clone(o.Command)
	}
	base := filepath.Dir(o.CompactInputs)
	for _, f := range []struct{ src, name string }{{o.Inventory, InventoryFile}, {o.Private, PrivateInventoryFile}, {o.CompactInputs, "compact-inputs.json"}, {filepath.Join(base, filepath.FromSlash(in.Evidence.Path)), projectionEvidenceIndexCopy}} {
		if err = copyProjectionFile(f.src, filepath.Join(o.Out, f.name)); err != nil {
			return p, err
		}
	}
	for _, part := range inv.ReferencedFiles() {
		if err = copyProjectionFile(filepath.Join(filepath.Dir(o.Inventory), part.Path), filepath.Join(o.Out, part.Path)); err != nil {
			return p, err
		}
	}
	streamDir := in.StreamDirectory
	if streamDir == "" {
		streamDir = filepath.Join(o.Out, "stream")
	} else if !filepath.IsAbs(streamDir) {
		streamDir = filepath.Join(base, streamDir)
	}
	streamBudget := o.Budget
	if streamBudget <= 0 {
		streamBudget = ProjectionStreamBudget
	}
	stream, done, err := WriteEncoderStream(EncoderStreamOptions{Dir: o.Dir, Inventory: o.Inventory, Private: o.Private, Out: streamDir, Budget: streamBudget})
	if err != nil {
		return p, err
	}
	if !done {
		return p, fmt.Errorf("source stream is unfinished; retain %s as stream_directory, then repeat with a fresh -out", streamDir)
	}
	if err = stream.reconcile(inv); err != nil {
		return p, err
	}
	streamSHA, err := stream.SHA256()
	if err != nil {
		return p, err
	}
	p.Stream = &ProjectionStream{Path: "stream/" + EncoderInputFile, SHA256: streamSHA, InventorySHA256: stream.InventorySHA256, PrivateSHA256: stream.PrivateSHA256, Framing: stream.Framing}
	for _, name := range append([]string{EncoderInputFile}, partPaths(stream.Parts)...) {
		if err = copyProjectionFile(filepath.Join(streamDir, name), filepath.Join(o.Out, "stream", name)); err != nil {
			return p, err
		}
	}
	cache := in.CacheDirectory
	if cache != "" && !filepath.IsAbs(cache) {
		cache = filepath.Join(base, cache)
	}
	if cache == "" {
		cache = filepath.Join(o.Out, "encoder-cache")
	}
	execute := func(ctx context.Context, c ProjectionCandidate) (*EncoderRun, error) {
		driver := CandidateDriver
		if c.DriverFile != "" {
			var err error
			driver, err = os.ReadFile(filepath.Join(base, filepath.FromSlash(c.DriverFile)))
			if err != nil {
				return nil, err
			}
		}
		candidate := c.encoder()
		// A judged artifact identity must pass its own fresh byte comparisons
		// before any cache or execution, even when prior output is available.
		if o.Claim != nil && c.Source.Kind == CompactEncoder {
			for _, k := range o.Claim.Kinds {
				if k.Compact.Status == "known" && k.Compact.Candidate == c.ID && k.Compact.Source != nil && k.Compact.Source.Kind == CompactEncoder && k.Compact.Source.Encoder != nil {
					candidate = *k.Compact.Source.Encoder
					break
				}
			}
		}
		if sha256Hex(driver) != candidate.Driver.FileSHA256 {
			return nil, errors.New("driver bytes differ from the pinned driver file hash")
		}
		fetch := o.Fetch
		if fetch == nil {
			fetch = DispatchFetcher("dispatch", os.Environ())
		}
		gate := &EncoderGate{Candidate: candidate, Driver: driver, Fetch: fetch, Go: o.Go, Env: o.Env, Work: filepath.Join(o.Out, "gates", c.ID), Cache: cache, Budget: o.Budget}
		run, err := gate.Encode(ctx, streamDir, *stream)
		if run != nil {
			if e := writeProjectionRun(o.Out, c.ID, run); e != nil {
				return run, errors.Join(err, e)
			}
		}
		return run, err
	}
	if err = selectProjectionSources(ctx, &p, inv, in, streamDir, *stream, o.Out, execute); err != nil {
		return p, err
	}
	p.Files, err = projectionListFiles(o.Out, &p)
	if err != nil {
		return p, err
	}
	encoded, err := encodeIndented(p)
	if err != nil {
		return p, err
	}
	if err = ValidateProjection(encoded); err != nil {
		return p, err
	}
	if err = CheckProjection(p, p); err != nil {
		return p, err
	}
	if o.Claim != nil {
		if err = CheckProjection(*o.Claim, p); err != nil {
			return p, err
		}
	}
	if err = os.WriteFile(filepath.Join(o.Out, ProjectionFile), encoded, 0600); err != nil {
		return p, err
	}
	identity := projectionOutputIdentity(in.Inventory, "ci-projection-json", sha256Hex(encoded))
	if err = os.WriteFile(filepath.Join(o.Out, ProjectionDocument), []byte(p.document(&identity)), 0600); err != nil {
		return p, err
	}
	return p, nil
}

func partPaths(parts []DataPart) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.Path)
	}
	return out
}
