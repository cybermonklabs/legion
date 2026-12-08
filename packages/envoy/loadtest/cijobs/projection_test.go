package cijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRebuiltPayloadsCoverEveryTemplate(t *testing.T) {
	t.Parallel()
	templates, err := payloadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	record := json.RawMessage(`{ "id":9007199254740993, "run_id":9007199254740995, "name":"<x> & y", "steps":[{"number":1}] }`)
	repository := json.RawMessage(`{"id":9007199254740997,"full_name":"owner-a/repo-0001"}`)
	for axis := range templates {
		t.Run(axis, func(t *testing.T) {
			for _, repo := range []json.RawMessage{nil, repository} {
				body, err := RebuildPayload(axis, record, repo)
				if err != nil {
					t.Fatal(err)
				}
				var members map[string]json.RawMessage
				if err = json.Unmarshal(body, &members); err != nil {
					t.Fatal(err)
				}
				kind, _, _ := strings.Cut(axis, ".")
				if !bytes.Contains(members[kind], []byte("9007199254740993")) {
					t.Fatal("integer id was rounded")
				}
				var scratch bytes.Buffer
				n, err := compactLen(members[kind], &scratch)
				if err != nil {
					t.Fatal(err)
				}
				r := 0
				if repo != nil {
					r, err = compactLen(repo, &scratch)
					if err != nil {
						t.Fatal(err)
					}
				}
				want, err := payloadSize(axis, n, r)
				if err != nil || len(body) != want {
					t.Fatalf("%s: rebuilt=%d length-only=%d: %v", axis, len(body), want, err)
				}
			}
		})
	}
}

func TestProjectionUsesCountWeightedSizes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bins     []WeightedSizeBin
		mean     float64
		p50, max int
	}{
		{"unequal mass", []WeightedSizeBin{{10, 9}, {1000, 1}}, 109, 10, 1000},
		{"unit exact half", []WeightedSizeBin{{10, 1}, {1000, 1}}, 505, 10, 1000},
		{"fractional exact half", []WeightedSizeBin{{10, 0.25}, {1000, 0.25}}, 505, 10, 1000},
		{"fractional above half", []WeightedSizeBin{{10, 0.25}, {1000, 0.75}}, 752.5, 1000, 1000},
	} {
		t.Run(row.name, func(t *testing.T) {
			d, err := distributionFromBins(row.bins)
			if err != nil || d.Stats.Mean == nil || *d.Stats.Mean != row.mean || d.Stats.P50 == nil || *d.Stats.P50 != row.p50 || d.Stats.Max == nil || *d.Stats.Max != row.max {
				t.Fatalf("weighted statistics %+v: %v", d.Stats, err)
			}
		})
	}
	unit := []int{10, 20, 30, 40}
	d, err := distributionFromBins([]WeightedSizeBin{{10, 1}, {20, 1}, {30, 1}, {40, 1}})
	if err != nil || *d.Stats.P50 != NearestRank(unit, 50) {
		t.Fatal("unit weights differ from NearestRank")
	}
	empty, err := distributionFromBins(nil)
	if err != nil || empty.Messages != 0 || empty.Stats.Mean != nil || empty.Stats.P50 != nil || empty.Stats.Max != nil {
		t.Fatal("empty distribution became numeric")
	}
}

func projectionFixture(t *testing.T) (Inventory, PrivateInventory, ProjectionInputs) {
	t.Helper()
	inv := Inventory{
		Status: StatusComplete, Window: InventoryWindow{Start: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), Seconds: 604800, Basis: "derived seven-day fixture"},
		Axes: map[string]Axis{}, StoredSizeDistributions: map[string]StoredSizeDistribution{},
		Framing:  &FramingBasis{Version: CommonFraming, Mark: Model, GUIDCharacters: 36, HeaderFixedBytes: 71, Basis: StoredBasis},
		Evidence: InventoryEvidence{UsedInputs: []UsedInput{{ID: "count", CountUse: true, TimingUse: true, Mark: Measured, Purpose: "derived record counts", Reason: "derived fixture"}, {ID: "size", SizeOrWeightUse: true, Mark: Measured, Purpose: "derived byte measurements", Reason: "derived fixture"}}},
	}
	for _, axis := range CIAxes {
		kind, action, _ := strings.Cut(axis, ".")
		inv.Axes[axis] = Axis{Kind: kind, Action: action, UsedInputs: refsOf([]string{"count"})}
	}
	for _, kind := range projectionKinds {
		d, err := distributionFromBins(nil)
		if err != nil {
			t.Fatal(err)
		}
		d.Kind, d.Mark, d.Basis, d.UsedInputs = kind, Measured, "derived weighted sizes", refsOf([]string{"count", "size"})
		inv.StoredSizeDistributions[kind] = d
		inv.Retained = append(inv.Retained, RetainedKind{Kind: kind, Messages: ValueStatement{Value: new(0.0)}, Bytes: ValueStatement{Value: new(0.0)}})
	}
	id := func(slug string) ArtifactRevision {
		return ArtifactRevision{Reference: "dispatch://TEST-1/artifact/" + slug, Version: 1, FileSHA256: strings.Repeat("a", 64)}
	}
	inputs := ProjectionInputs{Schema: ProjectionInputsSchema, Inventory: id("inventory-json"), Private: id("private-json"), Evidence: ProjectionBinding{Path: "evidence.json", Identity: id("evidence-json")}, Candidates: []ProjectionCandidate{}, Kinds: []ProjectionKindInputs{}}
	for _, kind := range projectionKinds {
		inputs.Kinds = append(inputs.Kinds, ProjectionKindInputs{Kind: kind, Candidates: []string{}, Cause: "derived: no format supplied", WaitingIssue: "TEST-2"})
	}
	return inv, PrivateInventory{}, inputs
}

func setProjectionPopulation(t *testing.T, inv *Inventory, kind, action string, bins []WeightedSizeBin) {
	t.Helper()
	d, err := distributionFromBins(bins)
	if err != nil {
		t.Fatal(err)
	}
	old := inv.StoredSizeDistributions[kind]
	d.Kind, d.Mark, d.Basis, d.UsedInputs, d.Omissions = kind, old.Mark, old.Basis, old.UsedInputs, old.Omissions
	inv.StoredSizeDistributions[kind] = d
	a := inv.Axes[kind+"."+action]
	a.Total, a.MeanPerSecond, a.OneTimesPerSecond = d.Messages, d.Messages/604800, new(99.0)
	inv.Axes[kind+"."+action] = a
	for i := range inv.Retained {
		if inv.Retained[i].Kind == kind {
			count := a.MeanPerSecond * 259200
			bytes := 0.0
			if d.Stats.Mean != nil {
				bytes = count * *d.Stats.Mean
			}
			inv.Retained[i].Messages.Value, inv.Retained[i].Bytes.Value = new(count), new(bytes)
		}
	}
}

func projectionKind(t *testing.T, p *Projection, kind string) *ProjectionKind {
	t.Helper()
	for i := range p.Kinds {
		if p.Kinds[i].Kind == kind {
			return &p.Kinds[i]
		}
	}
	t.Fatalf("missing kind %s", kind)
	return nil
}

func TestProjectionKindsMatchTheContract(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	p, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, k := range p.Kinds {
		got = append(got, k.Kind)
	}
	if !slices.Equal(got, []string{"workflow_job", "check_run", "workflow_run"}) {
		t.Fatalf("contract kinds: %v", got)
	}
	for _, change := range []func(*Projection){
		func(p *Projection) { p.Kinds = p.Kinds[:2] },
		func(p *Projection) { p.Kinds[1] = p.Kinds[0] },
	} {
		copy := cloneProjection(t, p)
		change(&copy)
		raw, _ := encodeIndented(copy)
		if err := ValidateProjection(raw); err == nil {
			t.Fatal("missing or repeated kind passed")
		}
	}
}

func TestProjectionRetainedBytesUseWeightedMeans(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	setProjectionPopulation(t, &inv, "check_run", "created", []WeightedSizeBin{{100, 63}, {1000, 7}})
	d := inv.StoredSizeDistributions["check_run"]
	d.Populations = []SizePopulation{{Component: otherApps, Action: "created", Messages: 63, SourceRecords: 21}, {Component: actionsJobs, Action: "created", Messages: 7, TemplateMessages: 7}}
	inv.StoredSizeDistributions["check_run"] = d
	p, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	k := projectionKind(t, &p, "check_run")
	for name, pair := range map[string][2]float64{"count": {*k.Count.One.Value, 30}, "mean": {*k.Raw.Statistics.Mean.Value, 190}, "raw 1x": {*k.Raw.Retained.One.Value, 5700}, "raw 10x": {*k.Raw.Retained.Ten.Value, 57000}} {
		if !massAgrees(pair[0], pair[1]) {
			t.Errorf("%s = %g, want literal %g", name, pair[0], pair[1])
		}
	}
	compact, _ := distributionFromBins([]WeightedSizeBin{{90, 70}})
	form := projectionForm(compact, k.Count, []UsedInput{inv.Evidence.UsedInputs[1]}, nil, "derived compact", Measured)
	if *form.Retained.One.Value != 2700 || *form.Retained.Ten.Value != 27000 {
		t.Fatalf("compact bytes: %+v", form.Retained)
	}
	raw, _ := json.Marshal(k.Compact)
	for _, numeric := range []string{"statistics", "retained", "distribution"} {
		if bytes.Contains(raw, []byte(`"`+numeric+`"`)) {
			t.Fatalf("unknown compact has %s: %s", numeric, raw)
		}
	}
}

func TestProjectionUsesSevenDayMeanAndExactTenTimes(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	setProjectionPopulation(t, &inv, "workflow_job", "queued", []WeightedSizeBin{{10, 1}})
	p, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	k := projectionKind(t, &p, "workflow_job")
	expectedRate := float64(1.0 / 604800)
	expectedCount := expectedRate * 259200
	if *k.Count.One.Value != expectedCount || *k.Count.Ten.Value != 10**k.Count.One.Value {
		t.Fatalf("mean-rate fractional count: got %.17g / %.17g, want %.17g / %.17g", *k.Count.One.Value, *k.Count.Ten.Value, expectedCount, 10*expectedCount)
	}
	zero := projectionKind(t, &p, "workflow_run")
	if *zero.Count.One.Value != 0 || *zero.Raw.Retained.Ten.Value != 0 || zero.Raw.Statistics.Mean.Value != nil {
		t.Fatalf("zero kind: %+v", zero)
	}
	empty, private, inputs := projectionFixture(t)
	if p, err = projectRaw(empty, private, inputs); err != nil || len(p.Kinds) != 3 {
		t.Fatalf("empty inventory: %v", err)
	}
	inv.Retained[0].Bytes.Value = new(10.0)
	if _, err = projectRaw(inv, private, inputs); err == nil || !strings.Contains(err.Error(), "retained_72h") {
		t.Fatalf("conflicting authoritative total accepted: %v", err)
	}
}

func TestProjectionPropagatesModelsAndSources(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		positive, used, timing bool
	}{
		{"positive plus used model zero", true, true, false}, {"all zero model", false, true, false},
		{"positive model zero timing", true, true, true}, {"empty model timing", false, true, true},
		{"unused catalogue model", true, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			inv, private, inputs := projectionFixture(t)
			if row.positive {
				setProjectionPopulation(t, &inv, "workflow_job", "queued", []WeightedSizeBin{{10, 1}})
			}
			model := UsedInput{ID: "zero-model", Purpose: "applied zero decision", CountUse: !row.timing, TimingUse: row.timing, Mark: Model, Reason: "derived absence/window rule, with no positive record"}
			inv.Evidence.UsedInputs = append(inv.Evidence.UsedInputs, model)
			if row.used {
				a := inv.Axes["workflow_job.waiting"]
				a.UsedInputs = refsOf([]string{"count", model.ID})
				inv.Axes["workflow_job.waiting"] = a
				d := inv.StoredSizeDistributions["workflow_job"]
				d.UsedInputs = append(d.UsedInputs, UsedInput{ID: model.ID})
				inv.StoredSizeDistributions["workflow_job"] = d
			}
			p, err := projectRaw(inv, private, inputs)
			if err != nil {
				t.Fatal(err)
			}
			k := projectionKind(t, &p, "workflow_job")
			for _, m := range []ProjectionMetric{k.Count.One, k.Count.Ten, k.Raw.Statistics.P50, k.Raw.Statistics.Mean, k.Raw.Statistics.Max, k.Raw.Retained.One, k.Raw.Retained.Ten} {
				want := Measured
				if row.used {
					want = Model
				}
				if m.Mark != want || row.used && !slices.Contains(m.Inputs, model.ID) {
					t.Errorf("lost logical zero dependency: %+v", m)
				}
			}
		})
	}
}

func TestProjectionPreservesCoverageAndLowerBounds(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	inv.Status = StatusIncomplete
	inv.Causes = []Cause{{Code: "state-missing", Detail: "installation state missing"}, {Code: "population-source", Detail: "installation population unproven"}, {Code: "run-failed-read", Repository: "repository-a", Detail: "omitted run"}, {Code: "checks-unsampled", Repository: "repository-b", Detail: "unsampled other-App history"}}
	inv.Repositories = []RepositoryInventory{{ID: "repository-a", Read: "unreadable"}, {ID: "repository-b", Read: "incomplete"}, {ID: "repository-c", Excluded: true, Read: "excluded"}}
	private.Names = []PrivateName{{ID: "repository-a", Kind: "repository", Name: "owner-a/repo-a"}, {ID: "repository-b", Kind: "repository", Name: "owner-a/repo-b"}}
	setProjectionPopulation(t, &inv, "workflow_job", "waiting", []WeightedSizeBin{{100, 1}})
	p, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != StatusIncomplete || len(p.MissingRepositories) != 3 || p.MissingRepositories[0].Name != "owner-a/repo-a" || p.MissingRepositories[2].Name != "unknown" {
		t.Fatalf("missing repositories: %+v", p.MissingRepositories)
	}
	for _, k := range p.Kinds {
		if !k.Count.One.LowerBound || !k.Raw.Retained.Ten.LowerBound {
			t.Errorf("coverage not bounded: %+v", k)
		}
	}
	if *projectionKind(t, &p, "workflow_job").Count.One.Value == 0 {
		t.Fatal("counted waiting was dropped")
	}
	if len(p.Omissions) < len(inv.Causes) {
		t.Fatal("non-repository omissions lost")
	}
}

func cloneProjection(t *testing.T, p Projection) Projection {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var copy Projection
	if err = json.Unmarshal(b, &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func TestProjectionVerificationControlsCoverV18(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	setProjectionPopulation(t, &inv, "check_run", "created", []WeightedSizeBin{{100, 70}})
	base, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	base.Kinds[1].Count.One.LowerBound = true
	a := newDerivedArtifact(t, func(s string) string { return s })
	a.candidate.Driver.Commit = strings.Repeat("c", 40)
	source := CompactSource{Kind: CompactEncoder, Encoder: &a.candidate}
	d, _ := distributionFromBins([]WeightedSizeBin{{90, 70}})
	known := projectionForm(d, base.Kinds[1].Count, inv.Evidence.UsedInputs, nil, "derived compact", Model)
	base.Kinds[1].Compact = ProjectionCompact{Status: "known", Form: &known, Source: &source, Candidate: "derived", Probes: []ProjectionProbe{{Candidate: "derived", Status: "selected", Detail: "derived encoder covers check_run"}}}
	rows := []struct {
		id, assertion string
		mutate        func(*Projection)
	}{
		{"C1", "count", func(p *Projection) { *p.Kinds[1].Count.One.Value *= 1.05 }},
		{"C2", "kind inventory", func(p *Projection) { p.Kinds = append(p.Kinds[:1], p.Kinds[2:]...) }},
		{"C3", "source eligibility", func(p *Projection) { p.Kinds[1].Compact.Source = nil }},
		{"C4", "provenance", func(p *Projection) {
			s := CompactSource{Kind: CompactFieldList, FieldList: &FieldListIdentity{Document: "dispatch://TEST-1/artifact/derived-field-list", Version: 1, TransformationCommit: strings.Repeat("f", 40)}}
			p.Kinds[1].Compact.Source = &s
			p.Kinds[1].Compact.Form.Statistics.Mean.Mark = Measured
		}},
		{"C5", "source eligibility", func(p *Projection) { p.Kinds[1].Compact.Candidate = "derived-unsupported" }},
		{"C6", "coverage", func(p *Projection) { p.Kinds[1].Count.One.LowerBound = false }},
		{"C7a", "measured eligibility", func(p *Projection) { p.Kinds[1].Compact.Form.Statistics.Mean.Mark = Measured }},
		{"C7b", "measured eligibility", func(p *Projection) {
			p.Deployed = &DeployedFormat{State: DeployObserved, Build: "derived", ByteSource: "derived bytes", ReadCommand: "derived read", ReadAt: inv.Window.End, FormatSHA256: oneCharacter(a.candidate.Format.SHA256)}
			p.Kinds[1].Compact.Form.Statistics.Mean.Mark = Measured
		}},
	}
	want := []string{"C1", "C2", "C3", "C4", "C5", "C6", "C7a", "C7b", "C8a", "C8b"}
	got := []string{}
	for _, row := range rows {
		got = append(got, row.id)
		t.Run(row.id, func(t *testing.T) {
			copy := cloneProjection(t, base)
			row.mutate(&copy)
			if row.id != "C2" {
				b, _ := encodeIndented(copy)
				if err := ValidateProjection(b); err != nil {
					t.Fatalf("semantic control is malformed: %v", err)
				}
			}
			if err := CheckProjection(copy, base); err == nil || !strings.Contains(err.Error(), row.assertion) {
				t.Fatalf("want %s: %v", row.assertion, err)
			}
		})
	}
	for _, row := range []struct{ id, stage string }{{"C8a", StageArtifact}, {"C8b", StageFormat}} {
		got = append(got, row.id)
		t.Run(row.id, func(t *testing.T) {
			c := a.candidate
			if row.id == "C8a" {
				revision := *c.Revision.Artifact
				revision.FileSHA256 = oneCharacter(revision.FileSHA256)
				c.Revision.Artifact = &revision
			} else {
				c.Format.SHA256 = oneCharacter(c.Format.SHA256)
			}
			streamDir := t.TempDir()
			stream := derivedStream(t, streamDir, 1<<20)
			work := filepath.Join(t.TempDir(), "gate")
			run, err := (&EncoderGate{Candidate: c, Driver: []byte(derivedEncoderDriver), Fetch: storeFetcher(a.bytes), Go: goForTest(t), Work: work}).Encode(context.Background(), streamDir, stream)
			if err == nil || !strings.Contains(err.Error(), row.stage) {
				t.Fatalf("wrong integrity failure: %v", err)
			}
			requireNoEncoderStart(t, run, work)
		})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("v18 controls %v, want %v", got, want)
	}
	if err := CheckProjection(base, base); err != nil {
		t.Fatalf("honest MODEL/no deploy: %v", err)
	}
}

func TestProjectionPinsItsInventoryAndReplacesItsPredecessor(t *testing.T) {
	t.Parallel()
	inv, private, inputs := projectionFixture(t)
	first, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	next := inputs
	next.Inventory.Version++
	next.Predecessor = &ProjectionPredecessor{Identity: ArtifactRevision{Reference: "dispatch://TEST-1/artifact/projection-json", Version: 1, FileSHA256: strings.Repeat("b", 64)}, Post: "https://example.invalid/projection/1"}
	second, err := projectRaw(inv, private, next)
	if err != nil {
		t.Fatal(err)
	}
	if err = CheckProjection(first, second); err == nil || !strings.Contains(err.Error(), "inventory identity") {
		t.Fatalf("old post adopted a new inventory: %v", err)
	}
	post := second.Document()
	for _, required := range []string{"@v2", next.Predecessor.Post, next.Inventory.FileSHA256} {
		if !strings.Contains(post, required) {
			t.Errorf("replacement lacks %s", required)
		}
	}
	if *first.Kinds[0].Count.One.Value != *second.Kinds[0].Count.One.Value {
		t.Fatal("metadata-only replacement changed counts")
	}
}

func TestProjectionSelectsTheFirstCoveringCompactInput(t *testing.T) {
	t.Parallel()
	a := newDerivedArtifact(t, func(s string) string { return s })
	a.candidate.Driver.Commit = strings.Repeat("c", 40)
	f := newCommitFixture(t)
	transform := EncoderCandidate{
		Revision: EncoderRevision{Kind: RevisionCommit, Commit: &CommitRevision{Repository: f.repo, Commit: f.first, Module: "mod", Package: "encoder"}},
		Format:   MemberIdentity{Member: "docs/format.txt", SHA256: sha256Hex(f.format)},
		Source:   MemberIdentity{Member: "mod/encoder/encoder.go", SHA256: sha256Hex(f.source)},
		Driver:   DriverIdentity{Path: "derived/adapter_test.go", Commit: f.first, FileSHA256: sha256Hex([]byte(derivedCommitAdapter))},
	}
	field := ProjectionCandidate{ID: "derived-list", Source: CompactSource{Kind: CompactFieldList, FieldList: &FieldListIdentity{Document: "dispatch://TEST-1/artifact/derived-list-json", Version: 1, TransformationCommit: f.first}}, Document: &ProjectionBinding{Path: "fields.json", Identity: ArtifactRevision{Reference: "dispatch://TEST-1/artifact/derived-list-json", Version: 1, FileSHA256: strings.Repeat("a", 64)}}, Transformation: &transform, fields: map[string][]string{"workflow_job": {"id"}, "check_run": {"id"}}}
	encoder := ProjectionCandidate{ID: "derived-encoder", Source: CompactSource{Kind: CompactEncoder, Encoder: &a.candidate}}
	for _, c := range []ProjectionCandidate{encoder, field} {
		if err := c.validate(); err != nil {
			t.Fatal(err)
		}
	}
	inv, private, inputs := projectionFixture(t)
	setProjectionPopulation(t, &inv, "workflow_job", "queued", []WeightedSizeBin{{10, 2}})
	setProjectionPopulation(t, &inv, "check_run", "created", []WeightedSizeBin{{100, 1}})
	setProjectionPopulation(t, &inv, "workflow_run", "requested", []WeightedSizeBin{{1000, 7}})
	streamDir := t.TempDir()
	stream := derivedStream(t, streamDir, 1<<20)
	stream.Components = []EncoderStreamComponent{
		{Repository: "repository-000000000001", Axis: "workflow_job.completed", Component: "derived", Counted: 1},
		{Repository: "repository-000000000001", Axis: "workflow_job.queued", Component: "derived", Counted: 1},
		{Repository: "repository-000000000001", Axis: "check_run.completed", Component: "derived", Counted: 1},
	}
	stream.Represented = []RepresentedMass{{Repository: "repository-000000000001", Axis: "workflow_run.requested", Component: "derived", Messages: 7, Mark: Model, Basis: RepresentationRule}}
	runs := map[string]*EncoderRun{}
	execute := func(ctx context.Context, c ProjectionCandidate) (*EncoderRun, error) {
		if run := runs[c.ID]; run != nil {
			return run, nil
		}
		driver := []byte(derivedEncoderDriver)
		if c.ID == field.ID {
			driver = []byte(derivedCommitAdapter)
		}
		run, err := (&EncoderGate{Candidate: c.encoder(), Driver: driver, Fetch: storeFetcher(a.bytes), Go: goForTest(t), Work: filepath.Join(t.TempDir(), "gate")}).Encode(ctx, streamDir, stream)
		if err == nil {
			runs[c.ID] = run
		}
		return run, err
	}
	for _, row := range []struct {
		name                   string
		job, check             []string
		jobSource, checkSource string
	}{
		{"encoder then list", []string{encoder.ID, field.ID}, []string{encoder.ID, field.ID}, encoder.ID, field.ID},
		{"list only", []string{field.ID}, []string{field.ID}, field.ID, field.ID},
		{"neither covers", nil, []string{encoder.ID}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			p, err := projectRaw(inv, private, inputs)
			if err != nil {
				t.Fatal(err)
			}
			in := inputs
			in.Kinds = slices.Clone(inputs.Kinds)
			in.Candidates = []ProjectionCandidate{encoder, field}
			in.Kinds[0].Candidates = row.job
			in.Kinds[1].Candidates = row.check
			in.Kinds[2].Candidates = []string{encoder.ID, field.ID}
			if err = selectProjectionSources(t.Context(), &p, inv, in, streamDir, stream, t.TempDir(), execute); err != nil {
				t.Fatal(err)
			}
			if p.Kinds[0].Compact.Candidate != row.jobSource || p.Kinds[1].Compact.Candidate != row.checkSource {
				t.Fatalf("per-kind precedence: %+v %+v", p.Kinds[0].Compact, p.Kinds[1].Compact)
			}
			if row.checkSource == field.ID && p.Kinds[1].Compact.Form.Statistics.Mean.Mark != Model {
				t.Fatal("field-list result is not MODEL")
			}
			if p.Kinds[2].Compact.Status != "not known" || !strings.Contains(p.Kinds[2].Compact.Cause, "No actual collected record") {
				t.Fatal("a template became a collected workflow_run")
			}
		})
	}
	p, err := projectRaw(inv, private, inputs)
	if err != nil {
		t.Fatal(err)
	}
	in := inputs
	in.Kinds = slices.Clone(inputs.Kinds)
	in.Candidates = []ProjectionCandidate{encoder, field}
	in.Kinds[0].Candidates = []string{encoder.ID, field.ID}
	failed := func(ctx context.Context, c ProjectionCandidate) (*EncoderRun, error) {
		if c.ID == encoder.ID {
			return &EncoderRun{Failure: "derived: verified encoder failed to run", Kinds: map[string]KindOutcome{}}, nil
		}
		return execute(ctx, c)
	}
	if err = selectProjectionSources(t.Context(), &p, inv, in, streamDir, stream, t.TempDir(), failed); err != nil || p.Kinds[0].Compact.Candidate != field.ID || len(p.Kinds[0].Compact.Probes) != 2 {
		t.Fatalf("non-running source fallback: %v %+v", err, p.Kinds[0].Compact)
	}
	calls := 0
	if err = selectProjectionSources(t.Context(), &p, inv, in, streamDir, stream, t.TempDir(), func(context.Context, ProjectionCandidate) (*EncoderRun, error) {
		calls++
		return nil, &EncoderGateError{Stage: StageArtifact, Detail: "derived wrong file hash"}
	}); err == nil || calls != 1 {
		t.Fatalf("integrity failure concealed by fallback: %v, %d calls", err, calls)
	}
	t.Run("partial records represent the counted population", func(t *testing.T) {
		setProjectionPopulation(t, &inv, "check_run", "created", []WeightedSizeBin{{100, 4}})
		stream.Components[2].Counted = 4
		stream.Represented = append(stream.Represented, RepresentedMass{Repository: "repository-000000000001", Axis: "check_run.completed", Component: "derived", Messages: 3, Mark: Model, Basis: RepresentationRule})
		runs = map[string]*EncoderRun{}
		p, err := projectRaw(inv, private, inputs)
		if err != nil {
			t.Fatal(err)
		}
		in := inputs
		in.Kinds = slices.Clone(inputs.Kinds)
		in.Candidates = []ProjectionCandidate{field}
		in.Kinds[1].Candidates = []string{field.ID}
		if err = selectProjectionSources(t.Context(), &p, inv, in, streamDir, stream, t.TempDir(), execute); err != nil {
			t.Fatal(err)
		}
		form := p.Kinds[1].Compact.Form
		if form == nil || form.SourceRecords != 1 || *form.Messages.Value != 4 || form.Statistics.Mean.Mark != Model {
			t.Fatalf("one collected record did not represent all four counted messages: %+v", form)
		}
	})
}
