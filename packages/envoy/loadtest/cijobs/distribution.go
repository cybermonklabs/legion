package cijobs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// WeightedSizeBin is represented message mass, not a size-sample count.
type WeightedSizeBin struct {
	SizeBytes int     `json:"size_bytes"`
	Messages  float64 `json:"messages"`
}

type WeightedSizeStats struct {
	Mean *float64 `json:"mean"`
	P50  *int     `json:"p50"`
	Max  *int     `json:"max"`
}

// SizePopulation reconciles one repository/component before any numeric bins merge.
// SourceRecords counts unique collected records; a template contributes none.
type SizePopulation struct {
	Repository       string      `json:"repository"`
	Component        string      `json:"component"`
	Action           string      `json:"action"`
	Messages         float64     `json:"messages"`
	SourceRecords    int         `json:"source_records"`
	SampledMessages  float64     `json:"sampled_messages"`
	TemplateMessages float64     `json:"template_messages"`
	Mark             string      `json:"mark"`
	Basis            string      `json:"basis"`
	UsedInputs       []UsedInput `json:"used_inputs"`
}

type StoredSizeDistribution struct {
	Kind          string            `json:"kind"`
	Action        string            `json:"action"`
	Messages      float64           `json:"messages"`
	SourceRecords int               `json:"source_records"`
	Stats         WeightedSizeStats `json:"statistics"`
	Mark          string            `json:"mark"`
	Basis         string            `json:"basis"`
	UsedInputs    []UsedInput       `json:"used_inputs"`
	Populations   []SizePopulation  `json:"populations"`
	Omissions     []string          `json:"omissions"`
	Parts         []DataPart        `json:"parts"`
	bins          []WeightedSizeBin
	// records counts the axis's distinct collected records. A record belongs to the one
	// repository whose read answered it, so each repository's distinct records add up without a
	// set that spans repositories.
	records int
}

// weightedSample is the represented mass at each stored size. A repository's sample also keeps
// the records it rests on, as indices into that repository's sourceTable; a sample with no table
// only merges bins and keeps no records.
type weightedSample struct {
	bins    map[int]float64
	table   *sourceTable
	records map[uint32]struct{}
}

func (s *weightedSample) add(size int, weight float64, source InputSource) {
	if weight <= 0 {
		return
	}
	if s.bins == nil {
		s.bins = map[int]float64{}
	}
	s.bins[size] += weight
	s.record(source)
}

// record keeps source among the records the sample rests on; a source with no answer sequence
// is no record.
func (s *weightedSample) record(source InputSource) {
	if source.Seq == 0 || s.table == nil {
		return
	}
	if s.records == nil {
		s.records = map[uint32]struct{}{}
	}
	s.records[s.table.intern(source)] = struct{}{}
}
func (s *weightedSample) rows() []WeightedSizeBin {
	if s == nil {
		return nil
	}
	out := make([]WeightedSizeBin, 0, len(s.bins))
	for size, weight := range s.bins {
		if weight > 0 {
			out = append(out, WeightedSizeBin{size, weight})
		}
	}
	slices.SortFunc(out, func(a, b WeightedSizeBin) int { return cmp.Compare(a.SizeBytes, b.SizeBytes) })
	return out
}

// distributionFromBins requires already reconciled, sorted, unique positive bins.
func distributionFromBins(bins []WeightedSizeBin) (StoredSizeDistribution, error) {
	d := StoredSizeDistribution{bins: bins, Parts: []DataPart{}, Populations: []SizePopulation{}, Omissions: []string{}, UsedInputs: []UsedInput{}}
	var moment float64
	previous := -1
	for _, b := range bins {
		if b.SizeBytes <= 0 || b.SizeBytes <= previous || b.Messages <= 0 || math.IsNaN(b.Messages) || math.IsInf(b.Messages, 0) {
			return d, errors.New("distribution sizes must be positive, sorted and unique, with finite positive mass")
		}
		previous = b.SizeBytes
		d.Messages += b.Messages
		moment += float64(b.SizeBytes) * b.Messages
	}
	if math.IsInf(d.Messages, 0) || math.IsInf(moment, 0) {
		return d, errors.New("distribution arithmetic overflow")
	}
	if d.Messages == 0 {
		return d, nil
	}
	d.Stats.Mean = new(moment / d.Messages)
	d.Stats.Max = new(bins[len(bins)-1].SizeBytes)
	var mass float64
	for _, b := range bins {
		mass += b.Messages
		if mass >= d.Messages/2 {
			d.Stats.P50 = new(b.SizeBytes)
			break
		}
	}
	return d, nil
}

func massAgrees(a, b float64) bool {
	if a == 0 || b == 0 {
		return a == b
	}
	return math.Abs(a-b) <= 1e-9*max(1, math.Abs(b))
}

func writeDistribution(dir, prefix string, d *StoredSizeDistribution, target int64) error {
	writer := newDataParts(dir, prefix, target)
	for _, b := range d.bins {
		if err := writer.add(b); err != nil {
			writer.abort()
			return err
		}
	}
	parts, err := writer.finish()
	if err == nil {
		d.Parts = parts
	}
	return err
}

// WalkStoredSizeDistribution verifies all file bytes, rows, cross-part ordering,
// statistics and mass while retaining only the current row. An empty population
// requires empty parts and null statistics, not a synthetic zero-byte bin.
func WalkStoredSizeDistribution(dir string, d StoredSizeDistribution, visit func(WeightedSizeBin) error) error {
	var mass, moment float64
	previous := 0
	var p50 *int
	err := walkDataParts(dir, d.Parts, func(raw json.RawMessage) error {
		var b WeightedSizeBin
		if err := strictDataRow(raw, &b); err != nil {
			return err
		}
		if b.SizeBytes <= previous || b.Messages <= 0 || math.IsNaN(b.Messages) || math.IsInf(b.Messages, 0) {
			return errors.New("distribution ordering, uniqueness or positive mass differs")
		}
		previous = b.SizeBytes
		mass += b.Messages
		moment += float64(b.SizeBytes) * b.Messages
		if p50 == nil && mass >= d.Messages/2 {
			p50 = new(b.SizeBytes)
		}
		if visit != nil {
			return visit(b)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !massAgrees(mass, d.Messages) {
		return fmt.Errorf("distribution weight %g differs from represented count %g", mass, d.Messages)
	}
	if mass == 0 {
		if len(d.Parts) != 0 || d.Stats.Mean != nil || d.Stats.P50 != nil || d.Stats.Max != nil {
			return errors.New("empty distribution must have empty parts and null statistics")
		}
		return nil
	}
	if math.IsInf(moment, 0) || d.Stats.Mean == nil || d.Stats.P50 == nil || d.Stats.Max == nil || !near(*d.Stats.Mean, moment/mass) || p50 == nil || *d.Stats.P50 != *p50 || *d.Stats.Max != previous {
		return errors.New("weighted distribution statistics differ from its bins")
	}
	return nil
}

func (s *Summary) addRepositoryDistributions(repo string, c *repoCounts) error {
	inv := &s.Inventory
	if s.kindRecords == nil {
		s.kindRecords = map[string]int{}
	}
	// The repository's distinct records of each kind, across that kind's actions.
	kindRecords := map[string]map[uint32]struct{}{}
	for _, axis := range CIAxes {
		kind, action, _ := strings.Cut(axis, ".")
		d := inv.StoredSizeDistributions[axis]
		d.Kind, d.Action = kind, action
		axisRecords := map[uint32]struct{}{}
		if kindRecords[kind] == nil {
			kindRecords[kind] = map[uint32]struct{}{}
		}
		for _, spec := range componentSpecs {
			if spec.Axis != axis {
				continue
			}
			key := countKey{axis, spec.Name}
			total := 0.0
			if t := c.parts[key]; t != nil {
				total = t.total()
			}
			sample := c.weighted[key]
			basis := "Each collected record represents its own counted action at weight 1."
			if spec.Name == otherApps {
				basis = "Each retained other-App check record has this repository's actual H/S weight."
			}
			if axis == "workflow_job.waiting" {
				basis = "Each counted waiting uses its joined job at weight 1."
				if spec.Name == waitingUnjoined {
					basis = "An unjoined approval uses its run's lowest-numbered job as a MODEL size representative, at weight 1 for each counted approval."
				}
			}
			uses := mergeUsedInputs(c.uses[key].public(&c.table, s.ids, repo), c.sizeUses[key].public(&c.table, s.ids, repo))
			if kind == "check_run" && spec.Name == actionsJobs {
				sample = &weightedSample{table: &c.table}
				reps := c.representatives[axis]
				for _, rep := range reps {
					sample.record(rep.source)
					if total > 0 {
						sample.add(rep.stored, total/float64(len(reps)), rep.source)
					}
				}
				basis = "Collected Actions check records represent this repository/action's Actions-job copy count, rescaled to M/S; no pooled count is introduced."
			}
			rows := sample.rows()
			mass := 0.0
			for _, b := range rows {
				mass += b.Messages
			}
			sampledMass := mass
			templateMass := 0.0
			if mass > total && !massAgrees(mass, total) {
				return fmt.Errorf("%s %s size mass %g exceeds count %g", repo, axis, mass, total)
			}
			if !massAgrees(mass, total) {
				if kind == "check_run" && spec.Name == otherApps {
					return fmt.Errorf("%s %s lost H/S-weighted records", repo, axis)
				}
				t, err := templateFor(axis)
				if err != nil {
					return err
				}
				subject, err := StoredTopic(repo, kind, t.routing, action)
				if err != nil {
					return err
				}
				templateMass = total - mass
				rows = append(rows, WeightedSizeBin{t.whole + len(subject) + StoredHeaderBytes(subject), templateMass})
				basis += " Missing representative sizes use the pinned example for their full remaining counted mass, with this repository's full topic; templates are zero collected records."
			}
			mass = 0
			for _, b := range rows {
				mass += b.Messages
			}
			if !massAgrees(mass, total) {
				return fmt.Errorf("%s %s component %s weight %g differs from count %g", repo, axis, spec.Name, mass, total)
			}
			basis += " Raw payload templates are octokit/webhooks@" + OctokitCommit + " " + axis + ". " + StoredBasis
			model := UsedInput{ID: s.ids.id("input", repo+"#"+axis+"#"+spec.Name+"#size-population"), Purpose: "raw size population", SizeOrWeightUse: true, Mark: Model, Reason: basis, Inputs: inputIDs(uses)}
			for i := range sampleRecords(sample) {
				axisRecords[i] = struct{}{}
				kindRecords[kind][i] = struct{}{}
				model.Sources = append(model.Sources, s.ids.publicSource(repo, c.table.sources[i]))
			}
			slices.SortFunc(model.Sources, compareInputSource)
			uses = mergeUsedInputs(uses, []UsedInput{model})
			// Distinct topics: an Actions copy takes its topic from its job's check run (count.go);
			// every other message whose record is not collected is one distinct MODEL topic.
			topics := templateMass
			switch spec.Name {
			case actionsJobs:
				topics = 0
			case otherApps, waitingUnjoined:
				topics = total
			}
			if topics > 0 {
				c.modelTopics += topics
				s.subjectInputs = mergeUsedInputs(s.subjectInputs, []UsedInput{{ID: s.ids.id("input", repo+"#"+axis+"#"+spec.Name+"#subject-topics"), Purpose: "represented distinct subjects", SizeOrWeightUse: true, Mark: Model, Reason: "Each message of " + spec.Name + " whose record is not collected (H/S-expanded other-App runs, unjoined approvals, template-filled mass) is a distinct record id, so each represented message is one distinct MODEL topic.", Inputs: inputIDs(uses)}})
			}
			p := SizePopulation{Repository: s.ids.id("repository", repo), Component: spec.Name, Action: action, Messages: total, SourceRecords: len(sampleRecords(sample)), SampledMessages: sampledMass, TemplateMessages: templateMass, Mark: inputMark(uses, true, true, true), Basis: basis, UsedInputs: uses}
			d.Populations = append(d.Populations, p)
			d.UsedInputs = mergeUsedInputs(d.UsedInputs, uses)
			d.bins = append(d.bins, rows...)
		}
		d.records += len(axisRecords)
		inv.StoredSizeDistributions[axis] = d
	}
	for kind, records := range kindRecords {
		s.kindRecords[kind] += len(records)
	}
	return nil
}
func sampleRecords(s *weightedSample) map[uint32]struct{} {
	if s == nil {
		return nil
	}
	return s.records
}

func (s *Summary) finishDistributions() error {
	inv := &s.Inventory
	for _, axis := range CIAxes {
		d := inv.StoredSizeDistributions[axis]
		d.Kind, d.Action, _ = strings.Cut(axis, ".")
		for _, entry := range inv.Sizes {
			if entry.Kind+"."+entry.Action == axis {
				d.UsedInputs = mergeUsedInputs(d.UsedInputs, entry.UsedInputs)
			}
		}
		if d.Populations == nil {
			d.Populations = []SizePopulation{}
		}
		merged := &weightedSample{}
		for _, b := range d.bins {
			merged.add(b.SizeBytes, b.Messages, InputSource{})
		}
		stats, err := distributionFromBins(merged.rows())
		if err != nil {
			return err
		}
		d.bins, d.Stats, d.Messages = stats.bins, stats.Stats, stats.Messages
		if !massAgrees(d.Messages, inv.Axes[axis].Total) {
			return fmt.Errorf("%s distribution weight differs from axis count", axis)
		}
		d.SourceRecords = d.records
		d.Mark = inputMark(d.UsedInputs, true, true, true)
		d.Basis = "Count-weighted raw stored sizes. p50 is the smallest size reaching half the positive mass; mean is sum(size*mass)/mass. " + StoredBasis
		d.Parts = []DataPart{}
		d.Omissions = []string{}
		switch d.Kind {
		case "workflow_job":
			d.Omissions = append(d.Omissions, "Waiting without a retained positive approval entry, including timer-only waiting, is outside the counted waiting model; its population is not known.")
		case "check_run":
			d.Omissions = append(d.Omissions,
				"check_run.requested_action and check_run.rerequested are uncounted: the retained-record model counts created and completed only.",
				"Other-App check runs from unobservable deleted or force-replaced history outside the retained SHA frame are uncounted; their population is not known.")
		}
		inv.StoredSizeDistributions[axis] = d
	}
	for _, kind := range []string{"workflow_job", "check_run", "workflow_run"} {
		d := StoredSizeDistribution{Kind: kind, UsedInputs: []UsedInput{}, Populations: []SizePopulation{}, Parts: []DataPart{}, Omissions: []string{}}
		merged := &weightedSample{}
		for _, axis := range CIAxes {
			if !strings.HasPrefix(axis, kind+".") {
				continue
			}
			a := inv.StoredSizeDistributions[axis]
			for _, b := range a.bins {
				merged.add(b.SizeBytes, b.Messages, InputSource{})
			}
			d.UsedInputs = mergeUsedInputs(d.UsedInputs, a.UsedInputs)
			d.Populations = append(d.Populations, a.Populations...)
			d.Omissions = append(d.Omissions, a.Omissions...)
			d.Basis = a.Basis
		}
		stats, err := distributionFromBins(merged.rows())
		if err != nil {
			return err
		}
		d.bins, d.Stats, d.Messages = stats.bins, stats.Stats, stats.Messages
		d.SourceRecords = s.kindRecords[kind]
		d.Mark = inputMark(d.UsedInputs, true, true, true)
		slices.Sort(d.Omissions)
		d.Omissions = slices.Compact(d.Omissions)
		inv.StoredSizeDistributions[kind] = d
	}
	return nil
}

// ReferencedFiles lists the immutable files to copy/upload beside the exact
// inventory bytes. Calibration must add new references, never replace raw files.
func (inv Inventory) ReferencedFiles() []DataPart {
	out := slices.Clone(inv.Evidence.InputSources)
	keys := make([]string, 0, len(inv.StoredSizeDistributions))
	for key := range inv.StoredSizeDistributions {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		out = append(out, inv.StoredSizeDistributions[key].Parts...)
	}
	return out
}

var checkAxes = []string{"check_run.created", "check_run.completed"}

// causeAxes is the one table of the CI-stream actions an inventory cause leaves uncounted or
// unknown, by cause code; an action outside a cause's entry is not a lower bound for it.
// A code that is not in the table fails BuildInventory, so a new cause must say what it affects.
//
// The run causes name every action: an omitted or unfinished run returns before any of its
// jobs, Actions check copies, run events or approvals is counted. The population, state,
// window, evidence, collection, upload and read-failure causes bound every action as well.
// The sweep's writes and requests are no CI-stream message.
var causeAxes = map[string][]string{
	"sweep":                  nil,
	"checks-unread":          checkAxes,
	"checks-unsampled":       checkAxes,
	"check-time-unplaced":    checkAxes,
	"attempt-record-missing": {"workflow_run.in_progress", "workflow_run.completed"},
	"run-unfinished":         CIAxes,
	"run-failed-read":        CIAxes,
	"run-not-found":          CIAxes,
	"state-missing":          CIAxes,
	"population-source":      CIAxes,
	"installation-set":       CIAxes,
	"producer-proof":         CIAxes,
	"window":                 CIAxes,
	"population-mismatch":    CIAxes,
	"population-unlisted":    CIAxes,
	"evidence":               CIAxes,
	"collection-unfinished":  CIAxes,
	"unuploaded-answers":     CIAxes,
	"secondary-limit-stop":   CIAxes,
	"repository-unreadable":  CIAxes,
	"read-failed":            CIAxes,
	"discovery-start":        CIAxes,
}

// applyCauseOmissions adds each cause to the actions causeAxes names and to their kinds, once
// every cause, the sweep's included, is known.
func (s *Summary) applyCauseOmissions() error {
	inv := &s.Inventory
	scoped := map[string][]string{}
	for _, c := range inv.Causes {
		axes, ok := causeAxes[c.Code]
		if !ok {
			return fmt.Errorf("cause code %q has no entry in causeAxes: name the CI-stream actions it affects", c.Code)
		}
		for _, axis := range axes {
			scoped[axis] = append(scoped[axis], c.Code+": "+c.Detail)
		}
	}
	for _, axis := range CIAxes {
		kind, _, _ := strings.Cut(axis, ".")
		for _, key := range []string{axis, kind} {
			d := inv.StoredSizeDistributions[key]
			d.Omissions = append(d.Omissions, scoped[axis]...)
			inv.StoredSizeDistributions[key] = d
		}
	}
	for key, d := range inv.StoredSizeDistributions {
		slices.Sort(d.Omissions)
		d.Omissions = slices.Compact(d.Omissions)
		inv.StoredSizeDistributions[key] = d
	}
	return nil
}
