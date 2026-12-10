package cijobs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

// VerifyOptions name a stored inventory, its private map and the evidence it claims.
type VerifyOptions struct {
	Inventory, Private string
	Dir, Parts         string
	States             []string
	Sweep, SweepHour   string
	ProducerProof      string
	Rereads            []string
}

// Finding is one condition the stored inventory fails.
type Finding struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type verifier struct {
	findings    []Finding
	names       map[string]string
	useEvidence bool
}

func (v *verifier) fail(code, format string, args ...any) {
	v.findings = append(v.findings, Finding{Code: code, Detail: fmt.Sprintf(format, args...)})
}
func (v *verifier) name(id string) string {
	if n, ok := v.names[id]; ok {
		return id + " (" + n + ")"
	}
	return id
}
func near(a, b float64) bool { return math.Abs(a-b) <= 1e-9*max(1, math.Abs(a), math.Abs(b)) }

// Verify rebuilds the inventory from population.json, every installation's state and its
// hash-verified parts, then names each way the stored inventory differs from that evidence,
// each incompleteness it hides, and each check the evidence itself fails. A field is never
// trusted because the inventory copies it.
func Verify(o VerifyOptions) ([]Finding, error) {
	v := &verifier{names: map[string]string{}}
	raw, err := os.ReadFile(o.Inventory)
	if err != nil {
		return nil, err
	}
	if err = ValidateInventory(raw); err != nil {
		v.fail("schema", "%v", err)
		return v.findings, nil
	}
	var got Inventory
	if err = json.Unmarshal(raw, &got); err != nil {
		return nil, err
	}
	var private PrivateInventory
	v.useEvidence = got.Evidence.UsedInputs != nil || got.DistinctSubjects.UsedInputs != nil
	for _, axis := range got.Axes {
		v.useEvidence = v.useEvidence || axis.UsedInputs != nil
		for _, component := range axis.Components {
			v.useEvidence = v.useEvidence || component.UsedInputs != nil
		}
	}
	for _, repository := range got.Repositories {
		for _, axis := range repository.Axes {
			v.useEvidence = v.useEvidence || axis.UsedInputs != nil
			for _, component := range axis.Components {
				v.useEvidence = v.useEvidence || component.UsedInputs != nil
			}
		}
	}
	for _, size := range got.Sizes {
		v.useEvidence = v.useEvidence || size.UsedInputs != nil
	}
	for _, retained := range got.Retained {
		v.useEvidence = v.useEvidence || retained.Messages.UsedInputs != nil || retained.Bytes.UsedInputs != nil
	}
	praw, err := os.ReadFile(o.Private)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(praw, &private); err != nil {
		return nil, fmt.Errorf("decode the private inventory: %w", err)
	}
	sum := sha256.Sum256(raw)
	if private.InventorySHA256 != hex.EncodeToString(sum[:]) {
		v.fail("private-map", "the private map was written for an inventory whose sha256 is %s, not this one's %s", private.InventorySHA256, hex.EncodeToString(sum[:]))
	}
	key, err := hex.DecodeString(private.Key)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("the private map holds no 32-byte opaque id key")
	}
	for _, n := range private.Names {
		v.names[n.ID] = n.Name
	}
	built, err := BuildInventory(SummaryOptions{Dir: o.Dir, Parts: o.Parts, States: o.States, Sweep: o.Sweep, SweepHour: o.SweepHour, ProducerProof: o.ProducerProof, Key: key, Command: got.Command})
	if err != nil {
		return nil, fmt.Errorf("rebuild the inventory from its evidence: %w", err)
	}
	for _, n := range built.Private.Names {
		v.names[n.ID] = n.Name
	}
	if got.Framing == nil && got.StoredSizeDistributions == nil {
		restoreArchivalSizes(built)
	}
	want := built.Inventory
	v.population(o, built, got)
	v.states(o, built)
	v.status(want, got)
	v.window(want, got)
	v.repositories(built, want, got)
	v.axes(want, got)
	v.distributions(filepath.Dir(o.Inventory), built, got)
	v.rest(want, got)
	if got.Framing != nil {
		wf, gf := *want.Framing, *got.Framing
		if !v.useEvidence {
			wf.UsedInputs, gf.UsedInputs = nil, nil
		}
		if !reflect.DeepEqual(wf, gf) {
			v.fail("framing", "the common full-topic framing differs from the rebuilt input basis")
		}
	}
	v.sweepModel(got)
	for _, path := range o.Rereads {
		v.reread(path, got)
	}
	return v.findings, nil
}

// population checks the population against its own source lines and every installation's
// repository-list answers, the reads the inventory's population was made from.
func (v *verifier) population(o VerifyOptions, built *Summary, got Inventory) {
	p := built.Population
	lines, err := json.Marshal(p.Evidence)
	if err != nil {
		v.fail("population-source", "the population's evidence lines do not encode: %v", err)
		return
	}
	derived, err := PopulationFromLogs(lines, p.AppID)
	switch {
	case err != nil:
		v.fail("population-source", "the population's evidence lines do not parse: %v", err)
	case !derived.Complete || len(p.Snapshot) == 0:
		v.fail("population-source", "the population's source is not a deployed github_installation_list line: its evidence holds %s (%s)", derived.Source, derived.Proof)
	}
	snapshot := snapshotInstallations(p)
	listed := []string{}
	for _, installation := range p.Installations {
		listed = append(listed, installation.ID)
	}
	slices.Sort(listed)
	if snapshot != nil && !slices.Equal(snapshot, listed) {
		v.fail("installation-set", "the source snapshot lists installations %v and the population %v", snapshot, listed)
	}
	if got.Population.SourceKind != built.Inventory.Population.SourceKind {
		v.fail("population-source", "the inventory names its source %s; population.json is %s", got.Population.SourceKind, built.Inventory.Population.SourceKind)
	}
	if !slices.Equal(got.Population.SnapshotInstallations, built.Inventory.Population.SnapshotInstallations) {
		v.fail("installation-set", "the inventory's snapshot installations %v differ from the source snapshot's %v", got.Population.SnapshotInstallations, built.Inventory.Population.SnapshotInstallations)
	}
	gotIDs, wantIDs := []string{}, []string{}
	for _, i := range got.Population.Installations {
		gotIDs = append(gotIDs, i.ID)
	}
	for _, i := range built.Inventory.Population.Installations {
		wantIDs = append(wantIDs, i.ID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		v.fail("installation-set", "the inventory's installations %v differ from the collected installations %v", gotIDs, wantIDs)
	}
	parts := o.Parts
	if parts == "" {
		parts = o.Dir
	}
	for _, installation := range p.Installations {
		names := map[string]bool{}
		total, read := -1, true
		for _, part := range installation.Parts {
			if err := verifyPart(parts, part); err != nil {
				v.fail("population-evidence", "installation %s: repository-list part %s: %v", installation.ID, part.Name, err)
				read = false
				break
			}
			_ = walkRawPart(filepath.Join(parts, part.Name), func(a Answer) error {
				if a.Purpose != "installation-repositories" || a.Status != 200 {
					return nil
				}
				var body struct {
					Total *int `json:"total_count"`
					Repos []struct {
						Name string `json:"full_name"`
					} `json:"repositories"`
				}
				if json.Unmarshal(a.Body, &body) == nil {
					for _, r := range body.Repos {
						names[r.Name] = true
					}
					if body.Total != nil {
						total = *body.Total
					}
				}
				return nil
			})
		}
		if !read || len(installation.Parts) == 0 {
			continue
		}
		population := map[string]bool{}
		for _, r := range installation.Repositories {
			population[r.Name] = true
			if !names[r.Name] {
				v.fail("population-repositories", "population.json lists %s for installation %s and no repository-list answer does", r.Name, installation.ID)
			}
		}
		for name := range names {
			if !population[name] {
				v.fail("population-repositories", "the repository %s is missing from the population: installation %s's repository-list answers list it", name, installation.ID)
			}
		}
		if total >= 0 && total != len(names) {
			v.fail("population-repositories", "installation %s's repository-list answers hold %d repositories and report total_count %d", installation.ID, len(names), total)
		}
	}
}

// states compares each saved collection state with the cursor its own uploaded answers replay to.
func (v *verifier) states(o VerifyOptions, built *Summary) {
	for _, installation := range built.Population.Installations {
		ev := built.evidence[installation.ID]
		if ev == nil {
			v.fail("state-missing", "installation %s has no collection state to read", installation.ID)
			continue
		}
		saved, derived := ev.saved, ev.derived
		if !saved.Done || !ev.done {
			v.fail("unfinished", "installation %s's collection has not finished the window (state done: %t; uploaded answers finish it: %t)", installation.ID, saved.Done, ev.done)
		}
		end := saved.WindowEnd
		if start, discovery, err := window(end); err != nil || !saved.WindowStart.Equal(start) || !saved.DiscoveryStart.Equal(discovery) {
			v.fail("window", "installation %s's state starts its window at %s and its discovery at %s; the window ends %s, so they must be %s and %s", installation.ID, saved.WindowStart.Format(time.RFC3339), saved.DiscoveryStart.Format(time.RFC3339), end.Format(time.RFC3339), start.Format(time.RFC3339), discovery.Format(time.RFC3339))
		}
		if len(ev.problems) > 0 || saved.Seq != derived.Seq {
			continue
		}
		for i := range saved.Repositories {
			if i >= len(derived.Repositories) {
				break
			}
			s, d := saved.Repositories[i], derived.Repositories[i]
			where := installation.ID + " " + s.Name
			for _, r := range s.Ranges {
				if r.Total > 1000 && r.From.Before(r.To) {
					v.fail("range", "%s: the discovery range %s to %s holds %d runs, above 1,000, unsplit", where, r.From.Format(time.RFC3339), r.To.Format(time.RFC3339), r.Total)
				}
			}
			if !sameJSON(s.Ranges, d.Ranges) {
				v.fail("state", "%s: the state's %d discovery ranges differ from the %d its uploaded answers prove", where, len(s.Ranges), len(d.Ranges))
			}
			if s.Unreadable != d.Unreadable || s.Stage != d.Stage {
				v.fail("state", "%s: the state's stage %s (unreadable %t) differs from its answers' %s (unreadable %t)", where, s.Stage, s.Unreadable, d.Stage, d.Unreadable)
			}
			if !sameJSON(s.Failures, d.Failures) {
				v.fail("state", "%s: the state's %d recorded failures differ from the %d its answers hold", where, len(s.Failures), len(d.Failures))
			}
			for _, run := range d.Runs {
				kept := s.run(run.ID)
				switch {
				case kept == nil:
					v.fail("state", "%s: run %d is missing from the state", where, run.ID)
				case kept.Attempt != run.Attempt || len(kept.Attempts) != len(run.Attempts):
					v.fail("attempt", "%s: the state holds %d attempts of run %d; its answers hold %d (the omitted attempt)", where, max(kept.Attempt, len(kept.Attempts)), run.ID, max(run.Attempt, len(run.Attempts)))
				case kept.Omitted != run.Omitted || kept.Cause != run.Cause:
					v.fail("state", "%s: run %d's omission (%t, %s) differs from its answers' (%t, %s)", where, run.ID, kept.Omitted, kept.Cause, run.Omitted, run.Cause)
				}
			}
			if s.SettledRuns != d.SettledRuns || len(s.Heads) != len(d.Heads) || !sameJSON(s.Sample, d.Sample) {
				v.fail("state", "%s: the state's settled runs, frame or sample differ from those its answers prove", where)
			}
		}
	}
}

// sameJSON compares two state values as their saved form, without the indexes a reader builds.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func (v *verifier) status(want, got Inventory) {
	if got.Status == StatusComplete {
		for _, c := range want.Causes {
			v.fail("complete-mark", "the inventory is marked COMPLETE beside the cause %s: %s", c.Code, v.describe(c))
		}
	}
	listed := map[string]bool{}
	for _, c := range got.Causes {
		listed[c.Code+"\x00"+c.Repository+"\x00"+c.Installation+"\x00"+c.Detail] = true
	}
	for _, c := range want.Causes {
		if got.Status != StatusComplete && !listed[c.Code+"\x00"+c.Repository+"\x00"+c.Installation+"\x00"+c.Detail] {
			v.fail("cause-missing", "the inventory does not list the cause %s: %s", c.Code, v.describe(c))
		}
	}
	if got.Status == StatusIncomplete && len(want.Causes) == 0 {
		v.fail("status", "the inventory is marked INCOMPLETE and its evidence names no incompleteness")
	}
}
func (v *verifier) describe(c Cause) string {
	where := ""
	if c.Repository != "" {
		where = v.name(c.Repository) + ": "
	} else if c.Installation != "" {
		where = c.Installation + ": "
	}
	return where + c.Detail
}

func (v *verifier) window(want, got Inventory) {
	if !reflect.DeepEqual(want.Window, got.Window) {
		v.fail("window", "the inventory's window %s to %s with discovery from %s is not the states' %s to %s with discovery from %s", got.Window.Start.Format(time.RFC3339), got.Window.End.Format(time.RFC3339), got.Window.DiscoveryStart.Format(time.RFC3339), want.Window.Start.Format(time.RFC3339), want.Window.End.Format(time.RFC3339), want.Window.DiscoveryStart.Format(time.RFC3339))
	}
}

func (v *verifier) repositories(built *Summary, want, got Inventory) {
	stored := map[string]RepositoryInventory{}
	for _, r := range got.Repositories {
		stored[r.ID] = r
	}
	for _, w := range want.Repositories {
		g, ok := stored[w.ID]
		if !ok {
			v.fail("repository-missing", "the repository %s of installation %s is missing from the inventory", v.name(w.ID), w.Installation)
			continue
		}
		delete(stored, w.ID)
		where := v.name(w.ID)
		if w.Excluded && (!g.Excluded || g.Read != "excluded" || len(g.Axes) > 0) {
			v.fail("excluded-read", "%s is excluded by the operator and never read; the inventory lists it as read", where)
		}
		if g.Excluded != w.Excluded || g.Read != w.Read || g.Installation != w.Installation {
			v.fail("repository", "%s: the inventory says excluded %t, read %s; its evidence says excluded %t, read %s", where, g.Excluded, g.Read, w.Excluded, w.Read)
		}
		if g.Runs != w.Runs || g.RunAttempts != w.RunAttempts || g.ApprovalEntries != w.ApprovalEntries {
			v.fail("repository", "%s: the inventory counts %d runs, %d attempts and %d approval entries; the evidence %d, %d and %d", where, g.Runs, g.RunAttempts, g.ApprovalEntries, w.Runs, w.RunAttempts, w.ApprovalEntries)
		}
		for _, refusal := range w.DeploymentRefusals {
			if !slices.Contains(g.DeploymentRefusals, refusal) {
				v.fail("refusal", "%s: the inventory omits the %s refusal of answer %d (HTTP %d, %s: %s) or its cause, which its raw answer holds", where, refusal.Purpose, refusal.Seq, refusal.Status, refusal.Cause, refusal.Message)
			}
		}
		if len(g.DeploymentRefusals) != len(w.DeploymentRefusals) {
			v.fail("refusal", "%s: the inventory lists %d deployment refusals; the raw answers hold %d", where, len(g.DeploymentRefusals), len(w.DeploymentRefusals))
		}
		if !reflect.DeepEqual(g.WaitingModels, w.WaitingModels) {
			v.fail("waiting", "%s: the inventory's %d model waiting entries differ from the %d its approval and deployment answers give", where, len(g.WaitingModels), len(w.WaitingModels))
		}
		for _, m := range g.WaitingModels {
			if m.CountMark != Model || m.TimingMark != Model {
				v.fail("waiting-mark", "%s: a waiting from an approval entry with no joined job (%s) is marked %s/%s; it is always MODEL", where, m.Run, m.CountMark, m.TimingMark)
			}
		}
		if !reflect.DeepEqual(g.Copies, w.Copies) {
			v.fail("copies", "%s: the inventory's check-run frame and sample differ from the evidence's", where)
		}
		for _, axis := range CIAxes {
			ga, wa := g.Axes[axis], w.Axes[axis]
			v.usedInputs(where+" "+axis, wa.UsedInputs, ga.UsedInputs)
			if !near(ga.Total, wa.Total) {
				v.fail("count", "%s: %s counts %.6g; the records at each action's own timestamp give %.6g%s", where, axis, ga.Total, wa.Total, v.explain(built, w, axis, ga.Total, wa))
			}
			for name, wp := range wa.Components {
				gp := ga.Components[name]
				v.usedInputs(where+" "+axis+" "+name, wp.UsedInputs, gp.UsedInputs)
				if !near(gp.Total, wp.Total) && near(ga.Total, wa.Total) {
					v.fail("count", "%s: %s %s counts %.6g; the evidence gives %.6g", where, axis, name, gp.Total, wp.Total)
				}
				if gp.CountMark != wp.CountMark {
					v.fail("mark", "%s: %s %s is marked %s; its rule makes it %s", where, axis, name, gp.CountMark, wp.CountMark)
				}
				for day := range wp.Daily {
					if day < len(gp.Daily) && !near(gp.Daily[day], wp.Daily[day]) && near(gp.Total, wp.Total) {
						v.fail("count", "%s: %s %s on day %d counts %.6g; the evidence gives %.6g", where, axis, name, day+1, gp.Daily[day], wp.Daily[day])
					}
				}
			}
			if !reflect.DeepEqual(ga.PeakHour, wa.PeakHour) || !reflect.DeepEqual(ga.BusiestMinute, wa.BusiestMinute) || !near(ga.MeanPerSecond, wa.MeanPerSecond) {
				if near(ga.Total, wa.Total) {
					v.fail("statistics", "%s: %s's mean, peak hour or busiest minute differ from its records'", where, axis)
				}
			}
		}
	}
	for id := range stored {
		v.fail("repository-extra", "the inventory lists %s, which no installation's population holds", v.name(id))
	}
}

// explain names the counting mistake a wrong repository count matches, where one does.
func (v *verifier) explain(built *Summary, w RepositoryInventory, axis string, got float64, want RepoAxis) string {
	for _, ev := range built.evidence {
		for i, repo := range ev.derived.Repositories {
			if built.ids.id("repository", repo.Name) != w.ID {
				continue
			}
			counts := ev.repos[i]
			if n, ok := counts.byCreated[axis]; ok && near(n, got) && !near(n, want.Total) {
				return fmt.Sprintf(": it counts each job at its created_at (%.6g), an action counted outside its own timestamp", n)
			}
		}
	}
	if axis == "workflow_job.waiting" && got > want.Total {
		if w.ApprovalEntries == 0 {
			return ": the repository's runs have no approval history, so the extra waiting comes from environment use alone"
		}
		return ": the extra waiting has no matching approval entry naming its job's environment"
	}
	return ""
}

func (v *verifier) axes(want, got Inventory) {
	for _, axis := range CIAxes {
		ga, wa := got.Axes[axis], want.Axes[axis]
		v.usedInputs(axis, wa.UsedInputs, ga.UsedInputs)
		if !v.useEvidence {
			// Archival inventories retain their original catalogue-based mark/source
			// contract. They make no claim to have reconstructed use evidence, so each
			// component keeps its rule's fixed marks, not the marks its used inputs give.
			wa.Mark = Measured
			sources := []string{}
			for _, spec := range componentSpecs {
				if spec.Axis != axis {
					continue
				}
				for i, c := range wa.Components {
					if c.Name != spec.Name {
						continue
					}
					wa.Components[i].CountMark, wa.Components[i].TimingMark = spec.CountMark, spec.TimingMark
					if spec.CountMark == Model && (c.Count > 0 || c.Records > 0) {
						wa.Mark = Model
					}
				}
				if !slices.Contains(sources, spec.Source) {
					sources = append(sources, spec.Source)
				}
			}
			wa.Source = strings.Join(sources, "; ")
		}
		if !near(ga.Total, wa.Total) {
			v.fail("count", "%s totals %.6g; its records give %.6g", axis, ga.Total, wa.Total)
		}
		if ga.Mark != wa.Mark {
			v.fail("mark", "%s is marked %s; its components make it %s", axis, ga.Mark, wa.Mark)
		}
		if ga.Source != wa.Source || ga.Command != wa.Command || !reflect.DeepEqual(ga.Window, wa.Window) {
			v.fail("provenance", "%s's window, source or command differs from the rules that count it", axis)
		}
		for _, wc := range wa.Components {
			i := slices.IndexFunc(ga.Components, func(c Component) bool { return c.Name == wc.Name })
			if i < 0 {
				v.fail("component", "%s has no %s component", axis, wc.Name)
				continue
			}
			gc := ga.Components[i]
			v.usedInputs(axis+" "+wc.Name, wc.UsedInputs, gc.UsedInputs)
			if gc.CountMark != wc.CountMark || gc.TimingMark != wc.TimingMark {
				v.fail("mark", "%s %s is marked count %s, time %s; its rule makes it count %s, time %s", axis, wc.Name, gc.CountMark, gc.TimingMark, wc.CountMark, wc.TimingMark)
			}
			if !near(gc.Count, wc.Count) || gc.Records != wc.Records {
				v.fail("count", "%s %s counts %.6g from %d records; the evidence gives %.6g from %d", axis, wc.Name, gc.Count, gc.Records, wc.Count, wc.Records)
			}
			if gc.Basis != wc.Basis || gc.Source != wc.Source {
				v.fail("provenance", "%s %s's basis or source differs from its rule's", axis, wc.Name)
			}
		}
		if !reflect.DeepEqual(ga.Hourly, wa.Hourly) || !reflect.DeepEqual(ga.Daily, wa.Daily) || !reflect.DeepEqual(ga.PeakHour, wa.PeakHour) || !reflect.DeepEqual(ga.BusiestMinute, wa.BusiestMinute) || !reflect.DeepEqual(ga.OneTimesPerSecond, wa.OneTimesPerSecond) {
			v.fail("statistics", "%s's hourly counts, peak hour, busiest minute or one-times rate differ from its records'", axis)
		}
	}
	if !reflect.DeepEqual(want.CombinedBusiestHour, got.CombinedBusiestHour) {
		v.fail("statistics", "the combined busiest hour differs from the records'")
	}
}

func (v *verifier) rest(want, got Inventory) {
	v.usedInputs("evidence", want.Evidence.UsedInputs, got.Evidence.UsedInputs)
	if !v.useEvidence {
		for i := range want.Sizes {
			want.Sizes[i].UsedInputs = nil
		}
		want.DistinctSubjects.UsedInputs = nil
		for i := range want.Retained {
			want.Retained[i].Messages.UsedInputs, want.Retained[i].Bytes.UsedInputs = nil, nil
			want.Retained[i].Messages.Mark, want.Retained[i].Bytes.Mark = Model, Model
		}
	}
	if v.useEvidence {
		for i, entry := range want.Sizes {
			if i < len(got.Sizes) {
				v.usedInputs(entry.Kind+"."+entry.Action+" sizes", entry.UsedInputs, got.Sizes[i].UsedInputs)
			}
		}
		v.usedInputs("distinct subjects", want.DistinctSubjects.UsedInputs, got.DistinctSubjects.UsedInputs)
		for i, retained := range want.Retained {
			if i < len(got.Retained) {
				v.usedInputs(retained.Kind+" retained messages", retained.Messages.UsedInputs, got.Retained[i].Messages.UsedInputs)
				v.usedInputs(retained.Kind+" retained bytes", retained.Bytes.UsedInputs, got.Retained[i].Bytes.UsedInputs)
			}
		}
	}
	if !reflect.DeepEqual(want.Sizes, got.Sizes) {
		v.fail("sizes", "the sizes differ from those the rebuilt payloads give")
	}
	if !reflect.DeepEqual(want.DistinctSubjects, got.DistinctSubjects) || !reflect.DeepEqual(want.Retained, got.Retained) {
		v.fail("retained", "the distinct subjects or the 72-hour retained population differ from the counts'")
	}
	if !reflect.DeepEqual(want.Sweep, got.Sweep) {
		v.fail("sweep", "the sweep values differ from the sweep readings'")
	}
	if want.Evidence.PopulationSHA256 != got.Evidence.PopulationSHA256 || want.Evidence.SweepReadingsSHA256 != got.Evidence.SweepReadingsSHA256 || want.Evidence.ProducerProofSHA256 != got.Evidence.ProducerProofSHA256 || !reflect.DeepEqual(want.Evidence.States, got.Evidence.States) {
		v.fail("evidence", "the inventory names other evidence files or parts than those read")
	}
	if !reflect.DeepEqual(want.Population, got.Population) {
		v.fail("population", "the inventory's population section differs from population.json, its states and the producer proof")
	}
	if want.PercentileRule != got.PercentileRule || want.DeliveryBasis != got.DeliveryBasis || !strings.EqualFold(want.Schema, got.Schema) {
		v.fail("provenance", "the inventory's percentile rule or delivery basis differs")
	}
}

func (v *verifier) usedInputs(where string, want, got []UsedInput) {
	if !v.useEvidence || reflect.DeepEqual(want, got) {
		return
	}
	for i, use := range want {
		if i >= len(got) || !reflect.DeepEqual(use, got[i]) {
			v.fail("used-inputs", "%s: used input %s (%s), including its source references, differs from replayed evidence", where, use.ID, use.Purpose)
			return
		}
	}
	v.fail("used-inputs", "%s: the inventory has extra used inputs not applied by replay", where)
}

func (v *verifier) distributions(dir string, built *Summary, got Inventory) {
	if got.StoredSizeDistributions == nil {
		return
	} // Archival absence is not a zero distribution.
	if len(got.StoredSizeDistributions) != 12 {
		v.fail("distribution-weight", "the inventory must name nine action and three kind distributions")
	}
	for key, want := range built.Inventory.StoredSizeDistributions {
		d, ok := got.StoredSizeDistributions[key]
		if !ok {
			v.fail("distribution-weight", "missing %s distribution", key)
			continue
		}
		n := 0
		err := WalkStoredSizeDistribution(dir, d, func(b WeightedSizeBin) error {
			if n >= len(want.bins) || b.SizeBytes != want.bins[n].SizeBytes || !massAgrees(b.Messages, want.bins[n].Messages) {
				return fmt.Errorf("%s bin %d differs from replayed record/H/S/template weights", key, n+1)
			}
			n++
			return nil
		})
		if err != nil || n != len(want.bins) {
			v.fail("distribution-weight", "%s distribution: %v (read %d of %d rebuilt bins)", key, err, n, len(want.bins))
		}
		d.Parts, want.Parts = nil, nil
		d.bins, want.bins = nil, nil
		d.records, want.records = 0, 0
		if !v.useEvidence {
			d.UsedInputs, want.UsedInputs = nil, nil
			for i := range want.Populations {
				want.Populations[i].UsedInputs = nil
			}
			for i := range d.Populations {
				d.Populations[i].UsedInputs = nil
			}
		}
		if !reflect.DeepEqual(d, want) {
			v.fail("distribution-weight", "%s distribution population, statistics, marks or used inputs differ from replayed evidence", key)
		}
	}
	if !v.useEvidence {
		return
	}
	next, stop := iter.Pull(built.edges.rows())
	defer stop()
	index := 0
	err := WalkInputEvidence(dir, got, func(row InputEvidenceRow) error {
		if want, ok := next(); !ok || !reflect.DeepEqual(row, want) {
			return errors.New("source identities or logical-use edges differ from replayed evidence")
		}
		index++
		return nil
	})
	if err != nil || index != built.edges.rowCount() {
		v.fail("used-inputs", "source evidence: %v (read %d of %d rebuilt identities)", err, index, built.edges.rowCount())
	}
}

// sweepModel holds the document's own sweep values to P12's rule: each failed sweep counts the
// production sweep's request cap, and the profile's axis is the summary upper end plus that model.
func (v *verifier) sweepModel(got Inventory) {
	s := got.Sweep
	if s == nil {
		return
	}
	if s.SweepRequestCap != SweepRequestCap {
		v.fail("sweep-model", "the inventory's sweep cap is %d, not the production sweep's %d", s.SweepRequestCap, SweepRequestCap)
	}
	model := float64(s.FailedSweeps * SweepRequestCap)
	lines := s.SummarySweeps + s.FailedSweeps
	switch failed := s.FailedRequests.Value; {
	case failed == nil && lines > 0:
		v.fail("sweep-model", "the failed sweeps' requests are unknown beside %d sweep lines", lines)
	case failed != nil && *failed != model:
		v.fail("sweep-model", "the failed sweeps' requests are %g, not %d failed sweeps × the sweep's cap of %d = %g", *failed, s.FailedSweeps, SweepRequestCap, model)
	}
	if axis := s.RedeliveryRequests.Value; axis != nil && *axis != s.SummaryRequestUpper+model {
		v.fail("sweep-model", "the redelivery-request axis %g is not the summary upper end %g plus the failed-sweep model %g", *axis, s.SummaryRequestUpper, model)
	}
}

func (v *verifier) reread(path string, got Inventory) {
	raw, err := os.ReadFile(path)
	if err != nil {
		v.fail("reread", "read %s: %v", filepath.Base(path), err)
		return
	}
	var r RereadResult
	if err = json.Unmarshal(raw, &r); err != nil {
		v.fail("reread", "decode %s: %v", filepath.Base(path), err)
		return
	}
	compared := CompareReread(got, r.Day, r.Counts)
	for _, c := range compared {
		if !c.Agree {
			v.fail("reread", "%s %s on %s: the re-read counts %.6g and the inventory %.6g, past 5%%", v.name(c.Repository), c.Axis, r.Day.Format(time.DateOnly), c.Reread, c.Inventory)
		}
	}
}

// restoreArchivalSizes checks immutable pre-extension inventories on their
// original byte basis. New writers never select this historical interpretation.
func restoreArchivalSizes(built *Summary) {
	const basis = "MODEL from INFRA-8063's contract: the rebuilt body, the subject notifications.ci.<owner>.<repo>.<kind> and a header block that carries the delivery GUID as Nats-Msg-Id. The CI-lane envelope's own fields and JetStream's per-message record are not in it until the stored bytes are measured on the CI stream."
	inv := &built.Inventory
	subjects := map[string]bool{}
	means := map[string]*float64{}
	for i, e := range inv.Sizes {
		axis := e.Kind + "." + e.Action
		sample := &sizeSample{}
		for _, ev := range built.evidence {
			for index, c := range ev.repos {
				repo := ev.derived.Repositories[index]
				if repo.Unreadable || repo.Excluded != "" {
					continue
				}
				subject := "notifications.ci." + strings.ReplaceAll(repo.Name, "/", ".") + "." + e.Kind
				if c.sizes[axis] != nil {
					for _, body := range c.sizes[axis].body {
						sample.add(body, len(subject)+63)
					}
				}
				for _, r := range inv.Repositories {
					if r.ID == built.ids.id("repository", repo.Name) && r.Axes[axis].Total > 0 {
						subjects[subject] = true
					}
				}
			}
		}
		if len(sample.body) == 0 && inv.Axes[axis].Total > 0 {
			t, _ := templateFor(axis)
			sample.add(t.whole, 63+len("notifications.ci.owner.repository.")+len(e.Kind))
			e.Basis = strings.Replace(e.Basis, "the one unweighted sample", "the one sample", 1)
		}
		e.Body, e.Stored = sizeTriple(sample.body), sizeTriple(sample.stored)
		e.StoredBasis = basis
		e.UsedInputs = nil
		inv.Sizes[i] = e
		means[axis] = e.Stored.Mean
	}
	inv.DistinctSubjects = ValueStatement{Value: new(float64(len(subjects))), Mark: Model, Basis: "subjects notifications.ci.<owner>.<repo>.<kind> with at least one counted delivery in the window; the subject form is INFRA-8063's contract"}
	for i, r := range inv.Retained {
		bytes := 0.0
		known := true
		for _, axis := range CIAxes {
			if !strings.HasPrefix(axis, r.Kind+".") {
				continue
			}
			rate := inv.Axes[axis].MeanPerSecond
			if rate == 0 {
				continue
			}
			if means[axis] == nil {
				known = false
				continue
			}
			bytes += 259200 * rate * *means[axis]
		}
		r.Bytes = ValueStatement{Mark: Model, Basis: "259,200 seconds times each action's 7-day mean rate times its mean stored size; " + basis}
		if known {
			r.Bytes.Value = new(bytes)
		}
		inv.Retained[i] = r
	}
}
