package cijobs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const CommonFraming = "ci-full-topic-forward-msg-id-v1"

type FramingBasis struct {
	Version          string      `json:"version"`
	Mark             string      `json:"mark"`
	GUIDCharacters   int         `json:"guid_characters"`
	HeaderFixedBytes int         `json:"header_fixed_bytes"`
	Basis            string      `json:"basis"`
	UsedInputs       []UsedInput `json:"used_inputs"`
}

// InputEvidenceRow stores each exact source identity once, with its logical-use
// edges. Derived uses reference other uses, never repeat their source vectors.
type InputEvidenceRow struct {
	Source InputSource `json:"source"`
	Inputs []string    `json:"inputs"`
}

func inputIDs(uses []UsedInput) []string {
	out := make([]string, 0, len(uses))
	for _, u := range uses {
		out = append(out, u.ID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// visitMetricInputs visits references, never the authoritative definition table.
func (inv *Inventory) visitMetricInputs(visit func(*[]UsedInput)) {
	for key, a := range inv.Axes {
		visit(&a.UsedInputs)
		for i := range a.Components {
			visit(&a.Components[i].UsedInputs)
		}
		inv.Axes[key] = a
	}
	for i := range inv.Repositories {
		for key, a := range inv.Repositories[i].Axes {
			visit(&a.UsedInputs)
			for name, p := range a.Components {
				visit(&p.UsedInputs)
				a.Components[name] = p
			}
			inv.Repositories[i].Axes[key] = a
		}
	}
	for i := range inv.Sizes {
		visit(&inv.Sizes[i].UsedInputs)
	}
	visit(&inv.DistinctSubjects.UsedInputs)
	for i := range inv.Retained {
		visit(&inv.Retained[i].Messages.UsedInputs)
		visit(&inv.Retained[i].Bytes.UsedInputs)
	}
	for key, d := range inv.StoredSizeDistributions {
		visit(&d.UsedInputs)
		for i := range d.Populations {
			visit(&d.Populations[i].UsedInputs)
		}
		inv.StoredSizeDistributions[key] = d
	}
	if inv.Framing != nil {
		visit(&inv.Framing.UsedInputs)
	}
}

func (s *Summary) normalizeInputEvidence() {
	byID := map[string]UsedInput{}
	sources := map[InputSource][]string{}
	s.Inventory.visitMetricInputs(func(uses *[]UsedInput) {
		refs := make([]UsedInput, 0, len(*uses))
		for _, u := range *uses {
			if _, exists := byID[u.ID]; !exists {
				for _, source := range u.Sources {
					sources[source] = append(sources[source], u.ID)
				}
				u.SourceCount = len(u.Sources)
				u.Sources = nil
				if len(u.Inputs) == 0 {
					u.Inputs = nil
				}
				byID[u.ID] = u
			}
			refs = append(refs, UsedInput{ID: u.ID})
		}
		*uses = refs
	})
	s.Inventory.Evidence.UsedInputs = make([]UsedInput, 0, len(byID))
	for _, u := range byID {
		s.Inventory.Evidence.UsedInputs = append(s.Inventory.Evidence.UsedInputs, u)
	}
	slices.SortFunc(s.Inventory.Evidence.UsedInputs, func(a, b UsedInput) int { return cmp.Compare(a.ID, b.ID) })
	s.inputEvidence = make([]InputEvidenceRow, 0, len(sources))
	for source, ids := range sources {
		slices.Sort(ids)
		s.inputEvidence = append(s.inputEvidence, InputEvidenceRow{source, slices.Compact(ids)})
	}
	slices.SortFunc(s.inputEvidence, func(a, b InputEvidenceRow) int { return compareInputSource(a.Source, b.Source) })
	if s.ids != nil {
		s.ids.sourceIDs = nil
	}
	// The canonical rows now own source identities. Replay tallies retain counts,
	// not a second copy of the per-record provenance vectors.
	for _, ev := range s.evidence {
		for _, c := range ev.repos {
			c.releaseProvenance()
		}
	}
}

// releaseProvenance drops the per-record provenance sets once their published uses and
// distributions are built, keeping the counts and tallies.
func (c *repoCounts) releaseProvenance() {
	c.uses, c.sizeUses, c.subjectUses = nil, nil, nil
	c.weighted, c.representatives = nil, nil
	c.sources, c.frameSources = nil, nil
	c.table = sourceTable{}
}

// ResolveInputs resolves metric references against the one authoritative table.
// Source identities are streamed separately with WalkInputEvidence.
func (inv Inventory) ResolveInputs(refs []UsedInput) []UsedInput {
	out := make([]UsedInput, 0, len(refs))
	for _, ref := range refs {
		i, ok := slices.BinarySearchFunc(inv.Evidence.UsedInputs, ref.ID, func(u UsedInput, id string) int { return cmp.Compare(u.ID, id) })
		if ok {
			out = append(out, inv.Evidence.UsedInputs[i])
		}
	}
	return out
}

func (s *Summary) writeInputEvidence(dir string, target int64) error {
	writer := newDataParts(dir, "ci-input-evidence", target)
	for _, row := range s.inputEvidence {
		if err := writer.add(row); err != nil {
			writer.abort()
			return err
		}
	}
	parts, err := writer.finish()
	if err == nil {
		s.Inventory.Evidence.InputSources = parts
	}
	return err
}

// WalkInputEvidence verifies all source identities and logical-use edges, including
// cross-part ordering and per-use source counts, without loading source vectors.
func WalkInputEvidence(dir string, inv Inventory, visit func(InputEvidenceRow) error) error {
	counts := map[string]int{}
	for _, u := range inv.Evidence.UsedInputs {
		counts[u.ID] = 0
	}
	previous := InputSource{}
	first := true
	err := walkDataParts(dir, inv.Evidence.InputSources, func(raw json.RawMessage) error {
		var row InputEvidenceRow
		if err := strictDataRow(raw, &row); err != nil {
			return err
		}
		s := row.Source
		if !opaqueSource(s) || len(row.Inputs) == 0 || !slices.IsSorted(row.Inputs) || len(slices.Compact(slices.Clone(row.Inputs))) != len(row.Inputs) {
			return errors.New("invalid source identity or input edges")
		}
		if !first && compareInputSource(previous, s) >= 0 {
			return errors.New("source evidence is duplicated or out of order across parts")
		}
		first = false
		previous = s
		for _, id := range row.Inputs {
			if _, ok := counts[id]; !ok {
				return fmt.Errorf("source references unknown input %s", id)
			}
			counts[id]++
		}
		if visit != nil {
			return visit(row)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, u := range inv.Evidence.UsedInputs {
		if counts[u.ID] != u.SourceCount {
			return fmt.Errorf("input %s source count %d differs from %d", u.ID, counts[u.ID], u.SourceCount)
		}
	}
	return nil
}

func opaqueSource(s InputSource) bool {
	return len(s.Part) == 17 && len(s.Record) == 19 && len(s.SHA256) == 64 && s.Seq > 0 && validHexID(s.Part, "part-") && validHexID(s.Record, "record-") && validHexID(s.SHA256, "")
}
func validHexID(s, prefix string) bool {
	if len(s) < len(prefix) || s[:len(prefix)] != prefix {
		return false
	}
	for _, c := range s[len(prefix):] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (inv *Inventory) validateInputReferences() error {
	definitions := map[string]UsedInput{}
	previous := ""
	for _, u := range inv.Evidence.UsedInputs {
		if u.ID <= previous {
			return errors.New("logical input definitions must be sorted and unique")
		}
		previous = u.ID
		definitions[u.ID] = u
	}
	state := map[string]uint8{}
	var follow func(string) error
	follow = func(id string) error {
		u, ok := definitions[id]
		if !ok {
			return fmt.Errorf("unknown logical input %s", id)
		}
		if state[id] == 1 {
			return errors.New("logical input dependencies contain a cycle")
		}
		if state[id] == 2 {
			return nil
		}
		state[id] = 1
		for _, child := range u.Inputs {
			if err := follow(child); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for id := range definitions {
		if err := follow(id); err != nil {
			return err
		}
	}
	var problem error
	inv.visitMetricInputs(func(refs *[]UsedInput) {
		previous := ""
		for _, ref := range *refs {
			if ref.ID <= previous {
				problem = errors.New("metric input references must be sorted and unique")
				return
			}
			previous = ref.ID
			if _, ok := definitions[ref.ID]; !ok {
				problem = fmt.Errorf("metric references unknown input %s", ref.ID)
				return
			}
		}
	})
	return problem
}
