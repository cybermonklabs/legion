package cijobs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"
	"strings"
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

// inputEdges is the source evidence of every published use, held as (source, use) index pairs
// rather than as a source vector for each use: a large installation's uses name tens of millions
// of sources, most of them many times over.
type inputEdges struct {
	// sources holds the public form of each published repository's sourceTable, one table after
	// another. While a repository is published its table is not here yet, so its uses' edges index
	// it from len(sources) on; publishTable appends it once the repository's publication ends.
	sources []InputSource
	// uses is each use ID an edge names, by index; useIndex finds an ID's index.
	uses     []string
	useIndex map[string]uint32
	// edges are source index<<32 | use index. order rewrites them as source rank<<32 | use rank,
	// sorted and unique, and ranked names the index in sources of each source rank.
	edges  []uint64
	ranked []uint32
}

// add records that the published use id rests on each source of set, an index into the table of
// the repository being published.
func (e *inputEdges) add(id string, set map[uint32]struct{}) {
	if len(set) == 0 {
		return
	}
	use, ok := e.useIndex[id]
	if !ok {
		if uint64(len(e.uses)) > math.MaxUint32 {
			panic("the published uses outnumber what a uint32 indexes")
		}
		if e.useIndex == nil {
			e.useIndex = map[string]uint32{}
		}
		use = uint32(len(e.uses))
		e.useIndex[id] = use
		e.uses = append(e.uses, id)
	}
	base := uint64(len(e.sources))
	for i := range set {
		source := base + uint64(i)
		if source > math.MaxUint32 {
			panic("the published repositories hold more input sources than a uint32 indexes")
		}
		e.edges = append(e.edges, source<<32|uint64(use))
	}
}

// publishTable appends the public form of every source of repository's table, which the edges of
// the repository's published uses index. It runs once the repository's publication ends, since
// publishing a size population can still intern sources into the table.
func (e *inputEdges) publishTable(ids *opaqueIDs, repository string, table *sourceTable) {
	e.sources = slices.Grow(e.sources, len(table.sources))
	for _, source := range table.sources {
		e.sources = append(e.sources, ids.publicSource(repository, source))
	}
}

// order ranks the use IDs by string and the sources that edges name by compareInputSource, then
// rewrites the edges as source rank<<32 | use rank, sorted and unique: the evidence rows in order.
// Equal public sources share one rank, so each is one row.
func (e *inputEdges) order() {
	byID := make([]uint32, len(e.uses))
	for i := range byID {
		byID[i] = uint32(i)
	}
	slices.SortFunc(byID, func(a, b uint32) int { return strings.Compare(e.uses[a], e.uses[b]) })
	useRank := make([]uint32, len(e.uses))
	uses := make([]string, len(e.uses))
	for rank, i := range byID {
		useRank[i] = uint32(rank)
		uses[rank] = e.uses[i]
	}
	e.uses, e.useIndex = uses, nil

	// sourceRank first marks each source an edge names, then holds that source's rank.
	sourceRank := make([]uint32, len(e.sources))
	named := 0
	for _, edge := range e.edges {
		if sourceRank[edge>>32] == 0 {
			sourceRank[edge>>32] = 1
			named++
		}
	}
	ranked := make([]uint32, 0, named)
	for i, mark := range sourceRank {
		if mark != 0 {
			ranked = append(ranked, uint32(i))
		}
	}
	slices.SortFunc(ranked, func(a, b uint32) int { return compareInputSource(e.sources[a], e.sources[b]) })
	n := 0
	for _, i := range ranked {
		if n == 0 || compareInputSource(e.sources[ranked[n-1]], e.sources[i]) != 0 {
			ranked[n] = i
			n++
		}
		sourceRank[i] = uint32(n - 1)
	}
	e.ranked = ranked[:n]
	for k, edge := range e.edges {
		e.edges[k] = uint64(sourceRank[edge>>32])<<32 | uint64(useRank[uint32(edge)])
	}
	slices.Sort(e.edges)
	e.edges = slices.Compact(e.edges)
}

// rows yields the evidence rows in source order once order has run, building each row's inputs
// only as that row is yielded.
func (e *inputEdges) rows() iter.Seq[InputEvidenceRow] {
	return func(yield func(InputEvidenceRow) bool) {
		for edges := e.edges; len(edges) > 0; {
			rank := edges[0] >> 32
			n := 1
			for n < len(edges) && edges[n]>>32 == rank {
				n++
			}
			inputs := make([]string, n)
			for k, edge := range edges[:n] {
				inputs[k] = e.uses[uint32(edge)]
			}
			if !yield(InputEvidenceRow{e.sources[e.ranked[rank]], inputs}) {
				return
			}
			edges = edges[n:]
		}
	}
}

// rowCount is the number of rows rows yields.
func (e *inputEdges) rowCount() int { return len(e.ranked) }

func (s *Summary) normalizeInputEvidence() {
	byID := map[string]UsedInput{}
	s.Inventory.visitMetricInputs(func(uses *[]UsedInput) {
		refs := make([]UsedInput, 0, len(*uses))
		for _, u := range *uses {
			if _, exists := byID[u.ID]; !exists {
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
	s.edges.order()
	// The evidence edges now hold every source identity. Replay tallies keep their counts, not a
	// second copy of the per-record provenance sets.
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
	for row := range s.edges.rows() {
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
