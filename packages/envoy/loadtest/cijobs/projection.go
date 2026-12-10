package cijobs

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	ProjectionSchema           = "ci-projection-v1"
	ProjectionFile             = "ci-projection.json"
	ProjectionDocument         = "ci-projection.md"
	ProjectionInputsSchema     = "ci-projection-inputs-v1"
	ProjectionEvidenceSchema   = "ci-projection-evidence-v1"
	ProjectionRetentionSeconds = 259200
)

var projectionKinds = []string{"workflow_job", "check_run", "workflow_run"}

// ProjectionBinding couples a local file with the immutable version whose bytes it holds.
// Paths in an input manifest are relative to that manifest, not to the process directory.
type ProjectionBinding struct {
	Path     string           `json:"path"`
	Identity ArtifactRevision `json:"identity"`
}

type ProjectionPredecessor struct {
	Identity ArtifactRevision `json:"identity"`
	Post     string           `json:"post"`
}

// ProjectionInputs contains identities, not precomputed sizes or asserted probe outcomes.
// Each kind tries its encoders in order, then its field-list transformations in order.
type ProjectionInputs struct {
	Schema          string                 `json:"schema"`
	Inventory       ArtifactRevision       `json:"inventory"`
	Private         ArtifactRevision       `json:"private"`
	Evidence        ProjectionBinding      `json:"evidence"`
	Candidates      []ProjectionCandidate  `json:"candidates"`
	Kinds           []ProjectionKindInputs `json:"kinds"`
	Deployed        *DeployedFormat        `json:"deployed_format,omitempty"`
	Predecessor     *ProjectionPredecessor `json:"predecessor,omitempty"`
	StreamDirectory string                 `json:"stream_directory,omitempty"`
	CacheDirectory  string                 `json:"cache_directory,omitempty"`
}

type ProjectionKindInputs struct {
	Kind         string   `json:"kind"`
	Candidates   []string `json:"candidates"`
	Cause        string   `json:"cause"`
	WaitingIssue string   `json:"waiting_issue"`
}

// ProjectionCandidate reuses the gate for both source routes. A field list has a
// hash-bound document and a commit-held transformation with the very same commit.
// DriverFile is optional for the embedded candidate driver, otherwise hash checked.
type ProjectionCandidate struct {
	ID             string             `json:"id"`
	Source         CompactSource      `json:"source"`
	DriverFile     string             `json:"driver_file,omitempty"`
	Document       *ProjectionBinding `json:"document,omitempty"`
	Transformation *EncoderCandidate  `json:"transformation,omitempty"`
	fields         map[string][]string
}

func (c ProjectionCandidate) encoder() EncoderCandidate {
	if c.Source.Kind == CompactEncoder && c.Source.Encoder != nil {
		return *c.Source.Encoder
	}
	if c.Transformation != nil {
		return *c.Transformation
	}
	return EncoderCandidate{}
}

func (c ProjectionCandidate) validate() error {
	if c.ID == "" || strings.ContainsAny(c.ID, "/\\.") {
		return errors.New("a compact candidate needs a simple nonempty id")
	}
	if err := c.Source.Validate(); err != nil {
		return err
	}
	e := c.encoder()
	if e.Driver.Commit == "" {
		return errors.New("the projection pins the driver's full source commit as well as its file hash")
	}
	if c.DriverFile != "" && !localMember(c.DriverFile) {
		return errors.New("driver_file must stay inside the input manifest directory")
	}
	if c.Source.Kind == CompactEncoder {
		if c.Document != nil || c.Transformation != nil {
			return errors.New("an encoder names no separate field-list transformation")
		}
		return nil
	}
	if c.Document == nil || c.Transformation == nil {
		return errors.New("a field-list source needs its document bytes and an executable transformation")
	}
	f := c.Source.FieldList
	if err := c.Document.Identity.validate(); err != nil {
		return err
	}
	if c.Document.Identity.Reference != f.Document || c.Document.Identity.Version != f.Version {
		return errors.New("field-list document/version differs from its source identity")
	}
	if err := e.Validate(); err != nil {
		return err
	}
	if e.Revision.Kind != RevisionCommit || e.Revision.Commit.Commit != f.TransformationCommit {
		return errors.New("field-list transformation must run at the field list's transformation commit")
	}
	return nil
}

// ProjectionEvidenceIndex pins the private inventory layout without changing the
// already hashed inventory. Root distinguishes inventory files from collection files.
type ProjectionEvidenceIndex struct {
	Schema    string                   `json:"schema"`
	Inventory ArtifactRevision         `json:"inventory"`
	Private   ArtifactRevision         `json:"private"`
	Files     []ProjectionEvidenceFile `json:"files"`
}

type ProjectionEvidenceFile struct {
	Root     string           `json:"root"`
	Path     string           `json:"path"`
	Identity ArtifactRevision `json:"identity"`
}

type ProjectionMetric struct {
	Value      *float64 `json:"value"`
	Unit       string   `json:"unit"`
	Mark       string   `json:"mark"`
	Inputs     []string `json:"inputs"`
	LowerBound bool     `json:"lower_bound"`
	Basis      string   `json:"basis"`
}

type ProjectionScale struct {
	One ProjectionMetric `json:"one_times"`
	Ten ProjectionMetric `json:"ten_times"`
}

type ProjectionStatistics struct {
	P50  ProjectionMetric `json:"p50"`
	Mean ProjectionMetric `json:"mean"`
	Max  ProjectionMetric `json:"max"`
}

type ProjectionForm struct {
	Distribution  []DataPart           `json:"distribution"`
	Messages      ProjectionMetric     `json:"represented_messages"`
	SourceRecords int                  `json:"source_records"`
	Statistics    ProjectionStatistics `json:"statistics"`
	Retained      ProjectionScale      `json:"retained_bytes"`
}

type ProjectionProbe struct {
	Candidate string `json:"candidate"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
	Evidence  string `json:"evidence,omitempty"`
}

// ProjectionCompact is a wire union. Unknown has no numeric members, even nulls.
// A null source on a known controlled copy is shaped but semantically ineligible;
// CheckProjection reports source eligibility rather than hiding it behind parsing.
type ProjectionCompact struct {
	Status       string
	Cause        string
	WaitingIssue string
	Candidate    string
	Source       *CompactSource
	Form         *ProjectionForm
	Probes       []ProjectionProbe
}

type projectionKnown struct {
	Status    string            `json:"status"`
	Candidate string            `json:"candidate"`
	Source    *CompactSource    `json:"source"`
	Form      *ProjectionForm   `json:"form"`
	Probes    []ProjectionProbe `json:"probes"`
}

type projectionUnknown struct {
	Status       string            `json:"status"`
	Cause        string            `json:"cause"`
	WaitingIssue string            `json:"waiting_issue"`
	Probes       []ProjectionProbe `json:"probes"`
}

func (c ProjectionCompact) MarshalJSON() ([]byte, error) {
	if c.Status == "known" {
		return json.Marshal(projectionKnown{c.Status, c.Candidate, c.Source, c.Form, c.Probes})
	}
	return json.Marshal(projectionUnknown{c.Status, c.Cause, c.WaitingIssue, c.Probes})
}

func (c *ProjectionCompact) UnmarshalJSON(raw []byte) error {
	var tag struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &tag); err != nil {
		return err
	}
	if tag.Status == "known" {
		var k projectionKnown
		if err := strictDataRow(raw, &k); err != nil {
			return err
		}
		*c = ProjectionCompact{Status: k.Status, Candidate: k.Candidate, Source: k.Source, Form: k.Form, Probes: k.Probes}
		return nil
	}
	var u projectionUnknown
	if err := strictDataRow(raw, &u); err != nil {
		return err
	}
	if u.Status != "not known" {
		return fmt.Errorf("unknown compact status %q", u.Status)
	}
	*c = ProjectionCompact{Status: u.Status, Cause: u.Cause, WaitingIssue: u.WaitingIssue, Probes: u.Probes}
	return nil
}

type ProjectionKind struct {
	Kind    string            `json:"kind"`
	Count   ProjectionScale   `json:"messages"`
	Raw     ProjectionForm    `json:"raw"`
	Compact ProjectionCompact `json:"compact"`
}

type ProjectionMissingRepository struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Cause string `json:"cause"`
}

type ProjectionOmission struct {
	Code       string   `json:"code"`
	Detail     string   `json:"detail"`
	Repository string   `json:"repository,omitempty"`
	Kinds      []string `json:"kinds"`
}

type ProjectionLocalFile struct {
	Path     string           `json:"path"`
	Bytes    int64            `json:"bytes"`
	SHA256   string           `json:"sha256"`
	Identity ArtifactRevision `json:"identity"`
}

type ProjectionStream struct {
	Path            string `json:"path"`
	SHA256          string `json:"sha256"`
	InventorySHA256 string `json:"inventory_sha256"`
	PrivateSHA256   string `json:"private_sha256"`
	Framing         string `json:"framing"`
}

// Projection is private evidence: repository names and original-record references
// are deliberately retained here, never copied into public fixtures or staging.
type Projection struct {
	Schema              string                        `json:"schema"`
	Inventory           ArtifactRevision              `json:"inventory"`
	Private             ArtifactRevision              `json:"private"`
	EvidenceInput       ArtifactRevision              `json:"evidence_index"`
	CompactInputsSHA256 string                        `json:"compact_inputs_sha256"`
	Window              InventoryWindow               `json:"window"`
	RetentionSeconds    int                           `json:"retention_seconds"`
	Basis               string                        `json:"basis"`
	Status              string                        `json:"status"`
	MissingRepositories []ProjectionMissingRepository `json:"missing_repositories"`
	Omissions           []ProjectionOmission          `json:"omissions"`
	Predecessor         *ProjectionPredecessor        `json:"predecessor"`
	Framing             FramingBasis                  `json:"framing"`
	Stream              *ProjectionStream             `json:"stream"`
	Deployed            *DeployedFormat               `json:"deployed_format"`
	UsedInputs          []UsedInput                   `json:"used_inputs"`
	Kinds               []ProjectionKind              `json:"kinds"`
	Files               []ProjectionLocalFile         `json:"files"`
	Command             []string                      `json:"command"`
}

func projectionUses(inv Inventory, refs []UsedInput, countOnly bool) ([]UsedInput, error) {
	used := map[string]UsedInput{}
	var add func(string) error
	add = func(id string) error {
		if _, ok := used[id]; ok {
			return nil
		}
		i, ok := slices.BinarySearchFunc(inv.Evidence.UsedInputs, id, func(u UsedInput, id string) int { return strings.Compare(u.ID, id) })
		if !ok {
			return fmt.Errorf("missing actual-input evidence for %s: re-summarize from saved parts", id)
		}
		u := inv.Evidence.UsedInputs[i]
		if countOnly && !u.CountUse && !u.TimingUse {
			return nil
		}
		used[id] = u
		for _, child := range u.Inputs {
			if err := add(child); err != nil {
				return err
			}
		}
		return nil
	}
	for _, ref := range refs {
		if err := add(ref.ID); err != nil {
			return nil, err
		}
	}
	out := make([]UsedInput, 0, len(used))
	for _, u := range used {
		out = append(out, u)
	}
	return mergeUsedInputs(out), nil
}

func metric(value *float64, unit, mark, basis string, uses []UsedInput, lower bool) ProjectionMetric {
	return ProjectionMetric{Value: value, Unit: unit, Mark: mark, Inputs: inputIDs(uses), LowerBound: lower, Basis: basis}
}

func projectionForm(d StoredSizeDistribution, counts ProjectionScale, uses []UsedInput, omissions []string, basis, mark string) ProjectionForm {
	lower := len(omissions) > 0 || counts.One.LowerBound
	bytes := 0.0
	if d.Stats.Mean != nil {
		bytes = *counts.One.Value * *d.Stats.Mean
	}
	number := func(v *int) *float64 {
		if v == nil {
			return nil
		}
		return new(float64(*v))
	}
	parts := slices.Clone(d.Parts)
	if parts == nil {
		parts = []DataPart{}
	}
	stats := ProjectionStatistics{P50: metric(number(d.Stats.P50), "bytes/message", mark, basis, uses, lower), Mean: metric(d.Stats.Mean, "bytes/message", mark, basis, uses, lower), Max: metric(number(d.Stats.Max), "bytes/message", mark, basis, uses, lower)}
	all := mergeUsedInputs(uses, refsOf(counts.One.Inputs))
	totalMark := mark
	if counts.One.Mark == Model {
		totalMark = Model
	}
	return ProjectionForm{Distribution: parts, Messages: metric(new(d.Messages), "messages/window", mark, basis, uses, lower), SourceRecords: d.SourceRecords, Statistics: stats, Retained: ProjectionScale{One: metric(new(bytes), "bytes", totalMark, basis, all, lower), Ten: metric(new(10*bytes), "bytes", totalMark, basis, all, lower)}}
}

func projectRaw(inv Inventory, private PrivateInventory, inputs ProjectionInputs) (Projection, error) {
	p := Projection{Schema: ProjectionSchema, Inventory: inputs.Inventory, Private: inputs.Private, EvidenceInput: inputs.Evidence.Identity, CompactInputsSHA256: strings.Repeat("0", 64), Window: inv.Window, RetentionSeconds: ProjectionRetentionSeconds, Basis: "One logical CI-stream copy, present on each of three replicas. Record + full subject + Nats-Msg-Id header; no JetStream allocation, duplicate-map, harness-fill overhead or capacity claim. Sweep writes and requests are separate inventory values, not CI-stream messages.", Status: inv.Status, MissingRepositories: []ProjectionMissingRepository{}, Omissions: []ProjectionOmission{}, Predecessor: inputs.Predecessor, Deployed: inputs.Deployed, UsedInputs: slices.Clone(inv.Evidence.UsedInputs), Kinds: []ProjectionKind{}, Files: []ProjectionLocalFile{}, Command: []string{"ci-jobs", "projection"}}
	if inv.Framing == nil || inv.Framing.Version != CommonFraming || inv.Evidence.UsedInputs == nil || inv.StoredSizeDistributions == nil {
		return p, errors.New("projection requires weighted distributions, actual-input evidence and the current framing: re-summarize the same saved uploaded parts with -key-from the earlier private map")
	}
	p.Framing = *inv.Framing
	names := map[string]string{}
	exclusions := map[string]string{}
	for _, n := range private.Names {
		if n.Kind == "repository" {
			names[n.ID] = n.Name
			exclusions[n.ID] = n.Excluded
		}
	}
	for _, r := range inv.Repositories {
		if r.Excluded || r.Read != "read" {
			name := names[r.ID]
			if name == "" {
				name = "unknown"
			}
			cause := r.Read
			if exclusions[r.ID] != "" {
				cause += ": " + exclusions[r.ID]
			}
			p.MissingRepositories = append(p.MissingRepositories, ProjectionMissingRepository{ID: r.ID, Name: name, Cause: cause})
			if r.Excluded || r.Read == "unreadable" {
				p.Omissions = append(p.Omissions, ProjectionOmission{Code: "repository-not-counted", Detail: "Repository " + name + " is " + cause + "; its contribution is unknown.", Repository: r.ID, Kinds: slices.Clone(projectionKinds)})
			}
		}
	}
	for _, c := range inv.Causes {
		axes, ok := causeAxes[c.Code]
		if !ok {
			return p, fmt.Errorf("cause code %q has no coverage scope", c.Code)
		}
		kinds := []string{}
		for _, k := range projectionKinds {
			for _, a := range axes {
				if strings.HasPrefix(a, k+".") {
					kinds = append(kinds, k)
					break
				}
			}
		}
		p.Omissions = append(p.Omissions, ProjectionOmission{Code: c.Code, Detail: c.Detail, Repository: c.Repository, Kinds: kinds})
	}
	for _, kind := range projectionKinds {
		d, ok := inv.StoredSizeDistributions[kind]
		if !ok {
			return p, fmt.Errorf("missing %s weighted distribution: re-summarize saved parts", kind)
		}
		omissions := slices.Clone(d.Omissions)
		for _, o := range p.Omissions {
			if slices.Contains(o.Kinds, kind) {
				omissions = append(omissions, o.Code+": "+o.Detail)
			}
		}
		for _, o := range d.Omissions {
			p.Omissions = append(p.Omissions, ProjectionOmission{Code: "distribution-boundary", Detail: o, Kinds: []string{kind}})
		}
		var rate, total float64
		var countRefs []UsedInput
		for _, axis := range CIAxes {
			if strings.HasPrefix(axis, kind+".") {
				a, ok := inv.Axes[axis]
				if !ok || a.UsedInputs == nil {
					return p, fmt.Errorf("missing %s count/use evidence: re-summarize saved parts", axis)
				}
				rate += a.MeanPerSecond
				total += a.Total
				countRefs = mergeUsedInputs(countRefs, a.UsedInputs)
			}
		}
		if !massAgrees(total, d.Messages) {
			return p, fmt.Errorf("%s raw distribution mass %g differs from counted population %g", kind, d.Messages, total)
		}
		if total > 0 && (d.Stats.Mean == nil || d.Stats.P50 == nil || d.Stats.Max == nil) {
			return p, fmt.Errorf("%s positive population has no raw size evidence", kind)
		}
		countUses, err := projectionUses(inv, countRefs, true)
		if err != nil {
			return p, err
		}
		count := rate * ProjectionRetentionSeconds
		if math.IsNaN(count) || math.IsInf(count, 0) || count < 0 {
			return p, fmt.Errorf("%s count is not finite and nonnegative", kind)
		}
		basis := "Sum of this kind's seven-day mean_per_second × 259200 seconds; unrounded expected messages, not the busiest-hour rate."
		mark := inputMark(countUses, true, true, false)
		counts := ProjectionScale{One: metric(new(count), "messages", mark, basis, countUses, len(omissions) > 0), Ten: metric(new(10*count), "messages", mark, basis, countUses, len(omissions) > 0)}
		uses, err := projectionUses(inv, mergeUsedInputs(d.UsedInputs, countRefs), false)
		if err != nil {
			return p, err
		}
		form := projectionForm(d, counts, uses, omissions, d.Basis, inputMark(uses, true, true, true))
		retained := slices.IndexFunc(inv.Retained, func(r RetainedKind) bool { return r.Kind == kind })
		if retained < 0 || inv.Retained[retained].Messages.Value == nil || inv.Retained[retained].Bytes.Value == nil || !massAgrees(*inv.Retained[retained].Messages.Value, count) || !massAgrees(*inv.Retained[retained].Bytes.Value, *form.Retained.One.Value) {
			return p, fmt.Errorf("%s authoritative retained_72h disagrees with its count-weighted raw distribution", kind)
		}
		unknown := ProjectionCompact{Status: "not known", Cause: "no eligible compact source", WaitingIssue: "INFRA-8063", Probes: []ProjectionProbe{}}
		for _, ki := range inputs.Kinds {
			if ki.Kind == kind {
				unknown.Cause, unknown.WaitingIssue = ki.Cause, ki.WaitingIssue
			}
		}
		p.Kinds = append(p.Kinds, ProjectionKind{Kind: kind, Count: counts, Raw: form, Compact: unknown})
	}
	return p, nil
}

//go:embed testdata/ci-projection-v1.schema.json
var projectionSchemaJSON []byte

var projectionSchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(projectionSchemaJSON))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("urn:cijobs:ci-projection-v1", doc); err != nil {
		return nil, err
	}
	return compiler.Compile("urn:cijobs:ci-projection-v1")
})

// ValidateProjection checks the strict wire union before any semantic comparisons.
func ValidateProjection(raw []byte) error {
	s, err := projectionSchema()
	if err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if err = s.Validate(v); err != nil {
		return fmt.Errorf("projection kind inventory or wire shape: %w", err)
	}
	var p Projection
	if err = strictDataRow(raw, &p); err != nil {
		return err
	}
	definitions := map[string]UsedInput{}
	previous := ""
	for _, u := range p.UsedInputs {
		if u.ID <= previous {
			return errors.New("projection provenance: logical input definitions must be sorted and unique")
		}
		previous = u.ID
		definitions[u.ID] = u
	}
	for _, u := range p.UsedInputs {
		for _, id := range u.Inputs {
			if _, ok := definitions[id]; !ok {
				return fmt.Errorf("projection provenance: unknown derived input %s", id)
			}
		}
	}
	for _, k := range p.Kinds {
		metrics := []ProjectionMetric{k.Count.One, k.Count.Ten}
		forms := []ProjectionForm{k.Raw}
		if k.Compact.Form != nil {
			forms = append(forms, *k.Compact.Form)
		}
		for _, f := range forms {
			metrics = append(metrics, f.Messages, f.Statistics.P50, f.Statistics.Mean, f.Statistics.Max, f.Retained.One, f.Retained.Ten)
		}
		for _, m := range metrics {
			if !slices.IsSorted(m.Inputs) {
				return errors.New("projection provenance: actual-input references must be sorted")
			}
			for _, id := range m.Inputs {
				if _, ok := definitions[id]; !ok {
					return fmt.Errorf("projection provenance: unknown metric input %s", id)
				}
			}
		}
	}
	return nil
}

// ReadProjection validates the manifest, every private evidence file it lists and its
// copies of the inventory, private map and evidence index it names by identity.
func ReadProjection(path string) (Projection, []byte, error) {
	var p Projection
	raw, err := os.ReadFile(path)
	if err != nil {
		return p, nil, err
	}
	if err = ValidateProjection(raw); err != nil {
		return p, raw, err
	}
	if err = json.Unmarshal(raw, &p); err != nil {
		return p, raw, err
	}
	for _, f := range p.Files {
		if !localMember(f.Path) {
			return p, raw, fmt.Errorf("invalid projection evidence path %q", f.Path)
		}
		n, sum, err := partDigest(filepath.Join(filepath.Dir(path), filepath.FromSlash(f.Path)))
		if err != nil || n != f.Bytes || sum != f.SHA256 || sum != f.Identity.FileSHA256 {
			return p, raw, fmt.Errorf("projection evidence %s differs from its pinned bytes: %v", f.Path, err)
		}
	}
	for _, c := range projectionInputCopies(&p) {
		if _, err = projectionBoundPath(filepath.Dir(path), c); err != nil {
			return p, raw, fmt.Errorf("projection %w", err)
		}
	}
	for _, k := range p.Kinds {
		forms := []ProjectionForm{k.Raw}
		if k.Compact.Form != nil {
			forms = append(forms, *k.Compact.Form)
		}
		for _, f := range forms {
			integer := func(m ProjectionMetric) *int {
				if m.Value == nil {
					return nil
				}
				return new(int(*m.Value))
			}
			if f.Messages.Value == nil {
				return p, raw, errors.New("a known distribution has no represented mass")
			}
			d := StoredSizeDistribution{Messages: *f.Messages.Value, Stats: WeightedSizeStats{Mean: f.Statistics.Mean.Value, P50: integer(f.Statistics.P50), Max: integer(f.Statistics.Max)}, Parts: f.Distribution}
			if err = WalkStoredSizeDistribution(filepath.Dir(path), d, nil); err != nil {
				return p, raw, fmt.Errorf("%s projection distribution: %w", k.Kind, err)
			}
		}
	}
	return p, raw, nil
}

func compareMetric(got, want ProjectionMetric, label string) error {
	if got.Value == nil || want.Value == nil {
		if got.Value != nil || want.Value != nil {
			return fmt.Errorf("%s null/known state differs", label)
		}
	} else if (*got.Value == 0 || *want.Value == 0) && *got.Value != *want.Value || math.Abs(*got.Value-*want.Value) > 0.01*math.Abs(*want.Value) {
		return fmt.Errorf("%s numeric comparison: got %g, recomputed %g", label, *got.Value, *want.Value)
	}
	if got.LowerBound != want.LowerBound {
		return fmt.Errorf("coverage: %s lower-bound flag differs", label)
	}
	if got.Mark != want.Mark || got.Unit != want.Unit || !slices.Equal(got.Inputs, want.Inputs) {
		return fmt.Errorf("provenance: %s mark, unit or actual-input references differ", label)
	}
	return nil
}

func compareForm(got, want ProjectionForm, label string) error {
	for _, row := range []struct {
		g, w ProjectionMetric
		name string
	}{{got.Messages, want.Messages, "represented messages"}, {got.Statistics.P50, want.Statistics.P50, "p50"}, {got.Statistics.Mean, want.Statistics.Mean, "mean"}, {got.Statistics.Max, want.Statistics.Max, "max"}, {got.Retained.One, want.Retained.One, "retained 1x"}, {got.Retained.Ten, want.Retained.Ten, "retained 10x"}} {
		if err := compareMetric(row.g, row.w, label+" "+row.name); err != nil {
			return err
		}
	}
	if got.Retained.One.Value == nil || got.Retained.Ten.Value == nil || *got.Retained.Ten.Value != 10**got.Retained.One.Value {
		return fmt.Errorf("%s ten-times bytes are not exactly ten times", label)
	}
	if got.SourceRecords != want.SourceRecords || !sameJSON(got.Distribution, want.Distribution) {
		return fmt.Errorf("%s distribution/source evidence differs", label)
	}
	return nil
}

// CheckProjection compares a shaped claim with a newly computed projection. The
// independent external checker remains a separate implementation, not this helper.
func CheckProjection(got, want Projection) error {
	if got.Inventory != want.Inventory {
		return errors.New("inventory identity: the projection does not name the adopted immutable inventory version")
	}
	if len(got.Kinds) != 3 {
		return errors.New("kind inventory: exactly workflow_job, check_run and workflow_run are required")
	}
	if got.Status != want.Status || !sameJSON(got.MissingRepositories, want.MissingRepositories) || !sameJSON(got.Omissions, want.Omissions) {
		return errors.New("coverage: completeness, missing repositories or omissions differ")
	}
	for _, expected := range want.Kinds {
		at := slices.IndexFunc(got.Kinds, func(k ProjectionKind) bool { return k.Kind == expected.Kind })
		if at < 0 {
			return fmt.Errorf("kind inventory: missing %s", expected.Kind)
		}
		k := got.Kinds[at]
		for _, row := range []struct {
			g, w  ProjectionMetric
			label string
		}{{k.Count.One, expected.Count.One, "one-times count"}, {k.Count.Ten, expected.Count.Ten, "ten-times count"}} {
			if err := compareMetric(row.g, row.w, k.Kind+" "+row.label); err != nil {
				return err
			}
		}
		if k.Count.One.Value == nil || k.Count.Ten.Value == nil || *k.Count.Ten.Value != 10**k.Count.One.Value {
			return fmt.Errorf("%s count ten-times rule differs", k.Kind)
		}
		if err := compareForm(k.Raw, expected.Raw, k.Kind+" raw"); err != nil {
			return err
		}
		c, e := k.Compact, expected.Compact
		if c.Status == "known" {
			if c.Source == nil || c.Source.Validate() != nil || c.Form == nil {
				return fmt.Errorf("source eligibility: %s numeric compact has no valid source identity", k.Kind)
			}
			if c.Source.Kind == CompactFieldList {
				for _, m := range []ProjectionMetric{c.Form.Statistics.P50, c.Form.Statistics.Mean, c.Form.Statistics.Max, c.Form.Retained.One, c.Form.Retained.Ten} {
					if m.Mark != Model {
						return fmt.Errorf("provenance: %s field-list compact must be MODEL", k.Kind)
					}
				}
			}
			defs := map[string]UsedInput{}
			for _, u := range got.UsedInputs {
				defs[u.ID] = u
			}
			for _, m := range []ProjectionMetric{c.Form.Statistics.P50, c.Form.Statistics.Mean, c.Form.Statistics.Max, c.Form.Retained.One, c.Form.Retained.Ten} {
				uses := []UsedInput{}
				for _, id := range m.Inputs {
					u, ok := defs[id]
					if !ok {
						return fmt.Errorf("provenance: unknown compact input %s", id)
					}
					uses = append(uses, u)
				}
				if err := CheckCompactMark(m.Mark, *c.Source, got.Deployed, uses); err != nil {
					return fmt.Errorf("measured eligibility: %s: %w", k.Kind, err)
				}
			}
			if e.Status != "known" || c.Candidate != e.Candidate || !sameJSON(c.Source, e.Source) {
				return fmt.Errorf("source eligibility: %s is not computed by the first covering/running source", k.Kind)
			}
			if err := compareForm(*c.Form, *e.Form, k.Kind+" compact"); err != nil {
				return err
			}
		} else if c.Status != "not known" || e.Status != "not known" || c.Cause != e.Cause || c.WaitingIssue != e.WaitingIssue || !sameJSON(c.Probes, e.Probes) {
			return fmt.Errorf("source eligibility: %s unknown cause/probes differ", k.Kind)
		}
	}
	if got.Private != want.Private || got.EvidenceInput != want.EvidenceInput || got.CompactInputsSHA256 != want.CompactInputsSHA256 || !sameJSON(got.Window, want.Window) || got.RetentionSeconds != ProjectionRetentionSeconds || !sameJSON(got.Framing, want.Framing) || !sameJSON(got.Stream, want.Stream) || !sameJSON(got.Deployed, want.Deployed) || !sameJSON(got.Predecessor, want.Predecessor) || !sameJSON(got.UsedInputs, want.UsedInputs) {
		return errors.New("provenance: pinned input, stream, framing, predecessor or logical-use identity differs")
	}
	return nil
}

func (p Projection) document(identity *ArtifactRevision) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## CI stream: projected 72-hour population\n\nInventory **%s**. %s\n\n", p.Status, p.Basis)
	fmt.Fprintf(&b, "Inventory: %s. Private evidence index: %s.\n\n", artifactLink(p.Inventory), artifactLink(p.EvidenceInput))
	if identity != nil {
		fmt.Fprintf(&b, "Full projection and per-value provenance: %s.\n\n", artifactLink(*identity))
	}
	if p.Predecessor != nil {
		fmt.Fprintf(&b, "Replaces [%s](%s), %s, including an inventory-version-only replacement.\n\n", p.Predecessor.Post, p.Predecessor.Post, artifactLink(p.Predecessor.Identity))
	}
	fmt.Fprintln(&b, "| Kind | Messages 1× / 10× | Raw p50 / mean / max (bytes) | Raw bytes 1× / 10× | Compact p50 / mean / max; bytes 1× / 10× |")
	fmt.Fprintln(&b, "| --- | --- | --- | --- | --- |")
	show := func(m ProjectionMetric) string {
		value := "null (empty population)"
		if m.Value != nil {
			value = fmt.Sprintf("%.12g", *m.Value)
		}
		bound := ""
		if m.LowerBound {
			bound = "; lower bound"
		}
		return value + " " + m.Mark + bound
	}
	stats := func(f ProjectionForm) string {
		return show(f.Statistics.P50) + " / " + show(f.Statistics.Mean) + " / " + show(f.Statistics.Max)
	}
	for _, k := range p.Kinds {
		compact := "not known: " + k.Compact.Cause + " (" + k.Compact.WaitingIssue + ")"
		if k.Compact.Form != nil {
			compact = stats(*k.Compact.Form) + "; " + show(k.Compact.Form.Retained.One) + " / " + show(k.Compact.Form.Retained.Ten)
		}
		fmt.Fprintf(&b, "| %s | %s / %s | %s | %s / %s | %s |\n", k.Kind, show(k.Count.One), show(k.Count.Ten), stats(k.Raw), show(k.Raw.Retained.One), show(k.Raw.Retained.Ten), compact)
	}
	if len(p.MissingRepositories) > 0 {
		fmt.Fprintln(&b, "\nMissing/excluded repositories (private evidence):")
		for _, r := range p.MissingRepositories {
			fmt.Fprintf(&b, "- %s (%s): %s.\n", r.Name, r.ID, r.Cause)
		}
	}
	if len(p.Omissions) > 0 {
		fmt.Fprintln(&b, "\nOmissions and coverage boundaries:")
		seen := map[string]bool{}
		for _, o := range p.Omissions {
			if !seen[o.Detail] {
				fmt.Fprintf(&b, "- %s: %s.\n", strings.Join(o.Kinds, ", "), o.Detail)
				seen[o.Detail] = true
			}
		}
	}
	fmt.Fprintln(&b, "\nCounts use the seven-day mean × 259,200, never the busiest hour; 10× is exactly 10×. MODEL is not a measured storage or capacity claim. Full weighted bins and execution evidence stay in the linked private files.")
	for _, f := range p.Files {
		if strings.HasPrefix(filepath.Base(f.Path), "ci-compact-") {
			fmt.Fprintf(&b, "- %s\n", artifactLink(f.Identity))
		}
	}
	return b.String()
}

func artifactLink(a ArtifactRevision) string {
	return fmt.Sprintf("[%s@v%d](%s@v%d), SHA-256 `%s`", a.Reference, a.Version, a.Reference, a.Version, a.FileSHA256)
}

// Document renders summaries and immutable input/predecessor links, never full bins.
func (p Projection) Document() string { return p.document(nil) }
