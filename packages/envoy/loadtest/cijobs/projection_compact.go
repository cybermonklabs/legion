package cijobs

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type projectionExecution func(context.Context, ProjectionCandidate) (*EncoderRun, error)

// walkProjectionOutputs joins two bounded, hash-checked streams without retaining
// original records or expanding any represented weight into repeated messages.
func walkProjectionOutputs(ctx context.Context, dir string, m EncoderStreamManifest, run *EncoderRun, visit func(EncoderInputLine, EncoderOutputLine) error) error {
	sequence := func(yield func(EncoderInputLine, error) bool) {
		stopped := errors.New("projection stopped reading the input stream")
		err := WalkEncoderInputs(dir, m, func(l EncoderInputLine) error {
			if !yield(l, nil) {
				return stopped
			}
			return nil
		})
		if err != nil && !errors.Is(err, stopped) {
			yield(EncoderInputLine{}, err)
		}
	}
	next, stop := iter.Pull2(sequence)
	defer stop()
	err := run.WalkOutputs(func(o EncoderOutputLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		l, err, ok := next()
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("encoder output has a line without input")
		}
		if l.Line != o.Line || l.Kind != o.Kind || l.Action != o.Action {
			return errors.New("encoder output identity differs from its original input line")
		}
		return visit(l, o)
	})
	if err != nil {
		return err
	}
	if _, err, ok := next(); err != nil {
		return err
	} else if ok {
		return errors.New("encoder output omitted an input line")
	}
	return nil
}

type compactRepresentative struct {
	source InputSource
	size   int
}

func compactDistribution(ctx context.Context, inv Inventory, dir string, m EncoderStreamManifest, run *EncoderRun, kind string) (StoredSizeDistribution, []UsedInput, error) {
	merged := &weightedSample{}
	components := map[[3]string]float64{}
	reps := map[string]map[InputSource]compactRepresentative{}
	all := map[InputSource]compactRepresentative{}
	used := map[string]UsedInput{}
	definitions := map[string]UsedInput{}
	for _, u := range inv.Evidence.UsedInputs {
		definitions[u.ID] = u
	}
	for _, u := range m.UsedInputs {
		definitions[u.ID] = u
	}
	addUses := func(ids []string) error {
		for _, id := range ids {
			u, ok := definitions[id]
			if !ok {
				return fmt.Errorf("compact provenance references unknown used input %s", id)
			}
			// The raw body builder is not run by the compact encoder. Its logical
			// size-population dependency is replaced below by the stream's actual
			// population/representation rule; count, timing and H/S inputs remain.
			if u.Purpose == "raw size population" || u.Purpose == "payload-template" || u.Purpose == "stored-framing" {
				continue
			}
			used[u.ID] = u
		}
		return nil
	}
	err := walkProjectionOutputs(ctx, dir, m, run, func(l EncoderInputLine, o EncoderOutputLine) error {
		if l.Kind != kind {
			return nil
		}
		if o.Status != "encoded" || !o.validEncoded() {
			return fmt.Errorf("%s has an unencoded source record; no partial compact distribution is permitted", kind)
		}
		if err := addUses(l.Inputs); err != nil {
			return err
		}
		if reps[l.Action] == nil {
			reps[l.Action] = map[InputSource]compactRepresentative{}
		}
		rep := compactRepresentative{l.Source, o.StoredBytes()}
		if _, ok := reps[l.Action][l.Source]; !ok {
			reps[l.Action][l.Source] = rep
		}
		if _, ok := all[l.Source]; !ok {
			all[l.Source] = rep
		}
		for _, w := range l.Weights {
			if !strings.HasPrefix(w.Axis, kind+".") {
				return errors.New("an encoder line represents another kind")
			}
			if err := addUses(w.Inputs); err != nil {
				return err
			}
			merged.add(o.StoredBytes(), w.Messages, l.Source)
			components[[3]string{w.Repository, w.Axis, w.Component}] += w.Messages
			if w.Mark == Model {
				id := "projection#weight#" + w.Repository + "#" + w.Axis + "#" + w.Component
				if _, ok := used[id]; !ok {
					used[id] = UsedInput{ID: id, Purpose: "compact population weight", Mark: Model, SizeOrWeightUse: true, Reason: "The pinned stream's represented component weight is MODEL.", Inputs: w.Inputs}
				}
			}
		}
		return nil
	})
	if err != nil {
		return StoredSizeDistribution{}, nil, err
	}
	for _, c := range m.Components {
		if strings.HasPrefix(c.Axis, kind+".") {
			if err := addUses(c.Inputs); err != nil {
				return StoredSizeDistribution{}, nil, err
			}
		}
	}
	for _, r := range m.Represented {
		if !strings.HasPrefix(r.Axis, kind+".") {
			continue
		}
		if err := addUses(r.Inputs); err != nil {
			return StoredSizeDistribution{}, nil, err
		}
		_, action, _ := strings.Cut(r.Axis, ".")
		sample := reps[action]
		if len(sample) == 0 {
			sample = all
		}
		if len(sample) == 0 {
			return StoredSizeDistribution{}, nil, fmt.Errorf("%s has no actual collected record", kind)
		}
		ordered := make([]compactRepresentative, 0, len(sample))
		for _, rep := range sample {
			ordered = append(ordered, rep)
		}
		slices.SortFunc(ordered, func(a, b compactRepresentative) int { return compareInputSource(a.source, b.source) })
		for _, rep := range ordered {
			merged.add(rep.size, r.Messages/float64(len(ordered)), rep.source)
		}
		components[[3]string{r.Repository, r.Axis, r.Component}] += r.Messages
		id := "projection#representation#" + r.Repository + "#" + r.Axis + "#" + r.Component
		used[id] = UsedInput{ID: id, Purpose: "compact represented population", SizeOrWeightUse: true, Mark: Model, Reason: fmt.Sprintf("%s Actual sampled records: %d; represented messages: %.17g. The sampled byte distribution stands for this counted component, not a measured webhook capture.", RepresentationRule, len(ordered), r.Messages), Inputs: r.Inputs}
	}
	var counted float64
	for _, c := range m.Components {
		if !strings.HasPrefix(c.Axis, kind+".") {
			continue
		}
		key := [3]string{c.Repository, c.Axis, c.Component}
		if !massAgrees(components[key], c.Counted) {
			return StoredSizeDistribution{}, nil, fmt.Errorf("compact reconcile %s %s %s: weight %g, count %g", c.Repository, c.Axis, c.Component, components[key], c.Counted)
		}
		counted += c.Counted
		delete(components, key)
	}
	if len(components) != 0 {
		return StoredSizeDistribution{}, nil, errors.New("compact weights name an uncounted component")
	}
	d, err := distributionFromBins(merged.rows())
	if err != nil {
		return d, nil, err
	}
	if !massAgrees(counted, d.Messages) || !massAgrees(inv.StoredSizeDistributions[kind].Messages, d.Messages) {
		return d, nil, fmt.Errorf("compact reconcile %s: represented mass %g differs from inventory %g", kind, d.Messages, inv.StoredSizeDistributions[kind].Messages)
	}
	d.Kind, d.SourceRecords = kind, len(all)
	uses := make([]UsedInput, 0, len(used))
	for _, u := range used {
		uses = append(uses, u)
	}
	slices.SortFunc(uses, func(a, b UsedInput) int { return strings.Compare(a.ID, b.ID) })
	return d, uses, nil
}

func selectProjectionSources(ctx context.Context, p *Projection, inv Inventory, inputs ProjectionInputs, streamDir string, stream EncoderStreamManifest, out string, execute projectionExecution) error {
	candidates := map[string]ProjectionCandidate{}
	for _, c := range inputs.Candidates {
		candidates[c.ID] = c
	}
	runs := map[string]*EncoderRun{}
	for i := range p.Kinds {
		k := &p.Kinds[i]
		ki := slices.IndexFunc(inputs.Kinds, func(v ProjectionKindInputs) bool { return v.Kind == k.Kind })
		if ki < 0 {
			return fmt.Errorf("compact kind inventory: missing %s", k.Kind)
		}
		actual := 0
		for _, s := range stream.Kinds {
			if s.Kind == k.Kind {
				actual = s.SourceRecords
			}
		}
		if actual == 0 {
			k.Compact.Cause = "No actual collected record of " + k.Kind + " exists in the pinned uploaded evidence; a raw template is not a record."
			k.Compact.WaitingIssue = "INFRA-8514"
			k.Compact.Probes = append(k.Compact.Probes, ProjectionProbe{Candidate: "records", Status: "no-records", Detail: k.Compact.Cause})
			continue
		}
		for _, id := range inputs.Kinds[ki].Candidates {
			c := candidates[id]
			if c.Source.Kind == CompactFieldList && len(c.fields[k.Kind]) == 0 {
				k.Compact.Probes = append(k.Compact.Probes, ProjectionProbe{Candidate: id, Status: "ineligible", Detail: "the valid versioned field list has no fields for " + k.Kind})
				continue
			}
			run, ok := runs[id]
			if !ok {
				var err error
				run, err = execute(ctx, c)
				if err != nil {
					return err
				} // Fetch/hash/conformance failures never fall back.
				if run == nil {
					return errors.New("compact runner returned no execution evidence")
				}
				if !run.Done && run.Failure == "" {
					return fmt.Errorf("compact encoding is unfinished for %s; resume its pinned stream/cache with a fresh -out", id)
				}
				runs[id] = run
			}
			probe := ProjectionProbe{Candidate: id, Status: "ineligible", Evidence: filepath.ToSlash(filepath.Join("executions", id, "run.json"))}
			if !run.Usable(k.Kind) {
				probe.Detail = run.Failure
				if probe.Detail == "" {
					o := run.Kinds[k.Kind]
					probe.Detail = fmt.Sprintf("%d input lines, %d encoded, %d unsupported, %d failed: %s", o.Lines, o.Encoded, o.Unsupported, o.Failed, o.FirstError)
				}
				k.Compact.Probes = append(k.Compact.Probes, probe)
				continue
			}
			streamSHA, err := stream.SHA256()
			if err != nil {
				return err
			}
			if run.Computation.StreamSHA256 != streamSHA || run.Computation.Framing != stream.Framing || !sameJSON(run.Computation.Candidate, c.encoder()) {
				return errors.New("compact source eligibility: execution evidence belongs to another candidate, driver, stream or framing")
			}
			d, uses, err := compactDistribution(ctx, inv, streamDir, stream, run, k.Kind)
			if err != nil {
				return err
			}
			if err = writeDistribution(out, "ci-compact-"+k.Kind, &d, DefaultPartBytes); err != nil {
				return err
			}
			countUses, err := projectionUses(inv, refsOf(k.Count.One.Inputs), true)
			if err != nil {
				return err
			}
			uses = mergeUsedInputs(uses, countUses)
			mark, basis := CompactMark(c.Source, inputs.Deployed, uses)
			if mark == Model {
				uses = mergeUsedInputs(uses, []UsedInput{{ID: "projection#source#" + id, Purpose: "compact source eligibility", SizeOrWeightUse: true, Mark: Model, Reason: basis}})
			}
			p.UsedInputs = mergeUsedInputs(p.UsedInputs, uses)
			form := projectionForm(d, k.Count, uses, inv.StoredSizeDistributions[k.Kind].Omissions, basis, mark)
			probe.Status, probe.Detail = "selected", basis
			probes := append(k.Compact.Probes, probe)
			k.Compact = ProjectionCompact{Status: "known", Candidate: id, Source: &c.Source, Form: &form, Probes: probes}
			break
		}
	}
	return nil
}

// fieldListKinds reads the versioned document, not a privacy scrubber's allow-list.
// The named transformation must emit the gate's ordinary one-outcome-per-record form.
func fieldListKinds(base string, c ProjectionCandidate) (map[string][]string, error) {
	path, err := projectionBoundPath(base, *c.Document)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Schema string              `json:"schema"`
		Kinds  map[string][]string `json:"kinds"`
	}
	if err = strictDataRow(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != "ci-compact-field-list-v1" || len(doc.Kinds) == 0 {
		return nil, errors.New("the versioned field list names its schema and per-kind field paths")
	}
	for kind, fields := range doc.Kinds {
		if !slices.Contains(projectionKinds, kind) || len(fields) == 0 {
			return nil, fmt.Errorf("invalid field list for %s", kind)
		}
	}
	return doc.Kinds, nil
}

func writeProjectionRun(out, id string, run *EncoderRun) error {
	dir := filepath.Join(out, "executions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for _, o := range run.Outputs {
		if err := copyNewFile(filepath.Join(run.Dir, o.Output.Path), filepath.Join(dir, o.Output.Path)); err != nil {
			return err
		}
	}
	if run.Conformance != nil {
		if err := copyNewFile(filepath.Join(run.Dir, run.Conformance.Path), filepath.Join(dir, run.Conformance.Path)); err != nil {
			return err
		}
	}
	raw, err := encodeIndented(run)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "run.json"), raw, 0600)
}
