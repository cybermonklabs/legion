package cijobs

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// SummaryOptions name the evidence an inventory is built from. Dir is the collection
// directory: population.json, each installation's state and its parts.
type SummaryOptions struct {
	Dir           string
	Parts         string
	States        []string
	Sweep         string
	SweepHour     string
	ProducerProof string
	Out           string
	Key           []byte
	Command       []string
}

// Summary is a built inventory with what only its private readers may see.
type Summary struct {
	Inventory  Inventory
	Private    PrivateInventory
	Population Population
	evidence   map[string]*installationEvidence
	sweep      *SweepReadings
	ids        *opaqueIDs
	// edges holds the source evidence of every published use, written as the input-evidence rows.
	edges inputEdges
	// subjectInputs are the representation and derivation inputs of distinct_subjects beyond its
	// count uses; modelTopics are the counted messages whose record is not collected.
	subjectInputs []UsedInput
	modelTopics   float64
	// kindRecords counts each kind's distinct collected records, added one repository at a time.
	kindRecords map[string]int
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (p ProducerProof) problems() []string {
	var out []string
	if p.ProducerCheck == "" {
		out = append(out, "it names no producer check")
	}
	if !fullCommit.MatchString(p.MergeCommit) || p.PassHead != p.MergeCommit {
		out = append(out, "the producer check's pass is not at the producer's full merge commit")
	}
	if !strings.Contains(p.ImageRef, "@sha256:") {
		out = append(out, "the deployed image is not named by its digest")
	}
	if p.ImageSource != "https://github.com/cybermonklabs/legion" {
		out = append(out, "the deployed image's source label is not this repository")
	}
	if !fullCommit.MatchString(p.ImageRevision) {
		out = append(out, "the deployed image's revision label is not a full commit")
	}
	if p.CompareStatus != "ahead" && p.CompareStatus != "identical" {
		out = append(out, "the deployed image's revision does not hold the producer's merge")
	}
	if p.ReadAt.IsZero() {
		out = append(out, "it does not say when it was read")
	}
	return out
}

// publicArgv keeps a command's flags and replaces the values that name private infrastructure.
func publicArgv(argv []string) []string {
	out := slices.Clone(argv)
	for i := 1; i < len(out); i++ {
		switch strings.TrimLeft(out[i-1], "-") {
		case "dir", "out", "parts", "state", "sweep", "sweep-hour", "producer-proof", "key-file", "key-from", "inventory", "private", "reread":
			if strings.HasPrefix(out[i-1], "-") {
				out[i] = "<path>"
			}
		case "project":
			out[i] = "<project>"
		case "relay-service":
			out[i] = "<relay-service>"
		}
	}
	return out
}
func publicCommand(command string) string {
	var argv []string
	if json.Unmarshal([]byte(command), &argv) != nil {
		return command
	}
	return strings.Join(publicArgv(argv), " ")
}
func publicReading(v ReadingValue) ReadingValue {
	v.Command = publicCommand(v.Command)
	return v
}

// snapshotInstallations are the installation ids of the population's own snapshot line.
func snapshotInstallations(p Population) []string {
	if len(p.Snapshot) == 0 {
		return nil
	}
	parsed, err := PopulationFromLogs(slices.Concat([]byte("["), p.Snapshot, []byte("]")), p.AppID)
	if err != nil || !parsed.Complete {
		return nil
	}
	ids := []string{}
	for _, installation := range parsed.Installations {
		ids = append(ids, installation.ID)
	}
	slices.Sort(ids)
	return ids
}

type periods struct {
	total         float64
	daily, hourly []float64
	peak, minute  *Period
}

func periodStats(w ReadingWindow, minutes map[int]float64) periods {
	hours := int(w.To.Sub(w.From) / time.Hour)
	p := periods{daily: make([]float64, max(hours/24, 1)), hourly: make([]float64, hours)}
	best := -1
	for _, m := range slices.Sorted(maps.Keys(minutes)) {
		n := minutes[m]
		p.total += n
		p.hourly[m/60] += n
		p.daily[min(m/1440, len(p.daily)-1)] += n
		if n > 0 && (best < 0 || n > minutes[best]) {
			best = m
		}
	}
	if best >= 0 {
		p.minute = &Period{Start: w.From.Add(time.Duration(best) * time.Minute), Count: minutes[best], PerSecond: minutes[best] / 60}
	}
	if hour := busiestIndex(p.hourly); hour >= 0 {
		p.peak = &Period{Start: w.From.Add(time.Duration(hour) * time.Hour), Count: p.hourly[hour], PerSecond: p.hourly[hour] / 3600}
	}
	return p
}
func busiestIndex(values []float64) int {
	best := -1
	for i, n := range values {
		if n > 0 && (best < 0 || n > values[best]) {
			best = i
		}
	}
	return best
}

func readSweep(path string) (*SweepReadings, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var readings SweepReadings
	if err = json.Unmarshal(raw, &readings); err != nil {
		return nil, "", err
	}
	sum, err := fileSHA256(path)
	return &readings, sum, err
}
func perSecond(seconds float64, values ...ReadingValue) map[string]*float64 {
	out := map[string]*float64{}
	for i, name := range []string{"writes", "list_requests", "redelivery_requests"} {
		if values[i].Value != nil {
			out[name] = new(*values[i].Value / seconds)
		} else {
			out[name] = nil
		}
	}
	return out
}

// BuildInventory derives every count from population.json and the uploaded parts each state
// names with a matching size and hash. An answer in an open or unuploaded part counts nowhere.
func BuildInventory(o SummaryOptions) (*Summary, error) {
	population, err := readPopulation(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("read population.json: %w", err)
	}
	ids, err := newOpaqueIDs(o.Key)
	if err != nil {
		return nil, err
	}
	s := &Summary{Population: population, evidence: map[string]*installationEvidence{}, ids: ids}
	inv := &s.Inventory
	inv.Schema, inv.PercentileRule, inv.DeliveryBasis, inv.Command = InventorySchema, PercentileRule, DeliveryBasis, publicArgv(o.Command)
	inv.Causes, inv.Repositories, inv.Sizes, inv.Retained = []Cause{}, []RepositoryInventory{}, []SizeEntry{}, []RetainedKind{}
	inv.StoredSizeDistributions = map[string]StoredSizeDistribution{}
	cause := func(c Cause) { inv.Causes = append(inv.Causes, c) }
	slices.SortFunc(population.Installations, func(a, b Installation) int { return cmp.Compare(a.ID, b.ID) })
	pairs := []string{}
	for _, installation := range population.Installations {
		for _, repo := range installation.Repositories {
			pairs = append(pairs, repo.Name, ids.id("repository", repo.Name))
		}
	}
	for _, installation := range population.Installations {
		if installation.Owner != "" {
			pairs = append(pairs, installation.Owner, ids.id("owner", installation.Owner))
		}
	}
	redact := strings.NewReplacer(pairs...)

	// States: one for each installation of the population, each fixing the same window.
	paths := map[string]string{}
	for _, path := range o.States {
		state, err := LoadState(path)
		if err != nil {
			return nil, fmt.Errorf("read state %s: %w", filepath.Base(path), err)
		}
		paths[state.Installation] = path
	}
	saved := map[string]State{}
	var end time.Time
	for _, installation := range population.Installations {
		path, named := paths[installation.ID]
		if !named && len(o.States) == 0 {
			path = filepath.Join(o.Dir, StateName(installation.ID))
		}
		state, err := LoadState(path)
		if path == "" || errors.Is(err, os.ErrNotExist) {
			cause(Cause{Code: "state-missing", Installation: ids.id("installation", installation.ID), Detail: "this installation of the population has no collection state, so none of its repositories is counted"})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the state of installation %s: %w", installation.ID, err)
		}
		if state.Installation != installation.ID || state.Version != 1 || state.Reread != nil {
			return nil, fmt.Errorf("the state of installation %s is not its collection state", installation.ID)
		}
		if !end.IsZero() && !state.WindowEnd.Equal(end) {
			return nil, errors.New("the installations' states fix different windows")
		}
		end = state.WindowEnd
		paths[installation.ID] = path
		saved[installation.ID] = state
	}
	if end.IsZero() {
		return nil, errors.New("no installation of the population has a collection state, so no window is fixed")
	}
	start, discovery, err := window(end)
	if err != nil {
		return nil, fmt.Errorf("the states' window: %w", err)
	}
	w := ReadingWindow{From: start, To: end.UTC()}
	seconds := w.To.Sub(w.From).Seconds()
	inv.Window = InventoryWindow{Start: w.From, End: w.To, DiscoveryStart: discovery, Seconds: int(seconds), Basis: "The 7 complete UTC days before the collection's first batch, fixed in each installation's state at that batch; discovery starts 65 days earlier, since a run may be re-run for 30 days and last 35."}

	// Population source and its external proof.
	pop := &inv.Population
	pop.AppID, pop.Source, pop.Complete, pop.Proof = population.AppID, population.Source, population.Complete, population.Proof
	pop.SourceKind = "github_installation_list"
	if population.Proof == ProvisionalProof || len(population.Snapshot) == 0 {
		pop.SourceKind = "github_rate_reading"
	}
	if !population.SnapshotAt.IsZero() {
		pop.SnapshotAt = new(population.SnapshotAt)
	}
	pop.SnapshotInstallations, pop.Installations = []string{}, []InventoryInstallation{}
	snapshot := snapshotInstallations(population)
	for _, id := range snapshot {
		pop.SnapshotInstallations = append(pop.SnapshotInstallations, ids.id("installation", id))
	}
	slices.Sort(pop.SnapshotInstallations)
	if !population.Complete || pop.SourceKind != "github_installation_list" {
		cause(Cause{Code: "population-source", Detail: "the population is not one complete deployed github_installation_list answer (" + population.Proof + "); legacy github_rate_reading lines name installations provisionally and prove no list"})
	} else {
		listed := []string{}
		for _, installation := range population.Installations {
			listed = append(listed, installation.ID)
		}
		if !slices.Equal(snapshot, listed) {
			cause(Cause{Code: "installation-set", Detail: fmt.Sprintf("the source snapshot lists %d installations and the population %d; the two sets must be equal", len(snapshot), len(listed))})
		}
	}
	if o.ProducerProof == "" {
		cause(Cause{Code: "producer-proof", Detail: "no external proof of the deployed complete-list producer was supplied"})
	} else {
		raw, err := os.ReadFile(o.ProducerProof)
		if err != nil {
			return nil, fmt.Errorf("read the producer proof: %w", err)
		}
		var proof ProducerProof
		if err = json.Unmarshal(raw, &proof); err != nil {
			return nil, fmt.Errorf("decode the producer proof: %w", err)
		}
		pop.ProducerProof = &proof
		for _, problem := range proof.problems() {
			cause(Cause{Code: "producer-proof", Detail: problem})
		}
		if inv.Evidence.ProducerProofSHA256, err = fileSHA256(o.ProducerProof); err != nil {
			return nil, err
		}
	}
	if inv.Evidence.PopulationSHA256, err = fileSHA256(filepath.Join(o.Dir, "population.json")); err != nil {
		return nil, err
	}
	inv.Evidence.States = []StateEvidence{}

	// Replay each installation's uploaded parts and total its repositories.
	subjects := subjectSet{}
	minutes := int(w.To.Sub(w.From) / time.Minute)
	axisMinutes := map[string][]float64{}
	components := map[countKey]*Component{}
	for _, spec := range componentSpecs {
		components[countKey{spec.Axis, spec.Name}] = &Component{Name: spec.Name, CountMark: spec.CountMark, TimingMark: spec.TimingMark, Basis: spec.Basis, Source: spec.Source, UsedInputs: []UsedInput{}}
	}
	for _, axis := range CIAxes {
		axisMinutes[axis] = make([]float64, minutes)
	}
	samples := map[string]*sizeSample{}
	sizeInputs := map[string][]UsedInput{}
	for _, installation := range population.Installations {
		state, ok := saved[installation.ID]
		if !ok {
			continue
		}
		installationID := ids.id("installation", installation.ID)
		here := func(c Cause) { c.Installation = installationID; cause(c) }
		if !state.WindowStart.Equal(start) || !state.DiscoveryStart.Equal(discovery) {
			here(Cause{Code: "window", Detail: fmt.Sprintf("the state starts its window at %s and its discovery at %s; 7 and 72 days before the window's end are %s and %s", state.WindowStart.Format(time.RFC3339), state.DiscoveryStart.Format(time.RFC3339), start.Format(time.RFC3339), discovery.Format(time.RFC3339))})
		}
		listed := map[string]string{}
		for _, repo := range installation.Repositories {
			listed[repo.Name] = repo.Excluded
		}
		inState := map[string]bool{}
		for _, repo := range state.Repositories {
			inState[repo.Name] = true
			if excluded, ok := listed[repo.Name]; !ok {
				here(Cause{Code: "population-mismatch", Repository: ids.id("repository", repo.Name), Detail: "the state holds a repository the installation's repository list does not"})
			} else if (excluded != "") != (repo.Excluded != "") {
				here(Cause{Code: "population-mismatch", Repository: ids.id("repository", repo.Name), Detail: "the state and the population disagree on whether this repository is excluded"})
			}
		}
		for _, repo := range installation.Repositories {
			if !inState[repo.Name] {
				here(Cause{Code: "population-mismatch", Repository: ids.id("repository", repo.Name), Detail: "a repository of the installation's repository list is missing from the collection state"})
			}
		}
		if !installation.Listed {
			here(Cause{Code: "population-unlisted", Detail: "the installation's repository list was not read to its last page"})
		}
		parts := o.Parts
		if parts == "" {
			parts = o.Dir
		}
		ev := replayParts(parts, state, w, discovery, true, subjects)
		s.evidence[installation.ID] = ev
		for _, problem := range ev.problems {
			here(Cause{Code: "evidence", Detail: redact.Replace(problem)})
		}
		if !ev.done {
			here(Cause{Code: "collection-unfinished", Detail: fmt.Sprintf("the uploaded answers end at %d with reads still required: the window is unfinished", ev.derived.Seq)})
		}
		if !state.Done {
			here(Cause{Code: "collection-unfinished", Detail: "the saved state is not done: the window is unfinished"})
		}
		if state.Seq > ev.derived.Seq {
			here(Cause{Code: "unuploaded-answers", Detail: fmt.Sprintf("the saved state holds answers to %d and the uploaded parts to %d; the later answers contribute nothing", state.Seq, ev.derived.Seq)})
		}
		if state.Pace.Stopped {
			here(Cause{Code: "secondary-limit-stop", Detail: "the installation's job is stopped after six secondary-limit answers"})
		}
		stateSum, err := fileSHA256(paths[installation.ID])
		if err != nil {
			return nil, err
		}
		evidence := StateEvidence{Installation: installationID, SHA256: stateSum, LocalSeq: state.Seq, Parts: []PartEvidence{}}
		for _, part := range ev.parts {
			evidence.Parts = append(evidence.Parts, PartEvidence{Size: part.Size, SHA256: part.SHA256, First: part.First, Last: part.Last})
		}
		inv.Evidence.States = append(inv.Evidence.States, evidence)
		entry := InventoryInstallation{ID: installationID, Repositories: len(state.Repositories), Done: ev.done, UploadedThroughSeq: ev.derived.Seq, RequestCounts: ev.derived.RequestCounts, ActionsStateAnswers: ev.derived.ActionsStateCounts, Limit: ev.derived.Pace.Limit, Remaining: ev.derived.Pace.Remaining}
		if entry.RequestCounts == nil {
			entry.RequestCounts = map[string]int{}
		}
		if !ev.first.IsZero() {
			entry.FirstAnswerAt, entry.LastAnswerAt = new(ev.first), new(ev.last)
		}
		if !state.Pace.ResumedFromUploadAt.IsZero() {
			entry.RecoveryResumedAt = new(state.Pace.ResumedFromUploadAt)
		}
		var charges requestCharges
		if raw, err := os.ReadFile(filepath.Join(o.Dir, "ci-request-charges-"+installation.ID+".json")); err == nil && json.Unmarshal(raw, &charges) == nil && !charges.RecoveryNotBefore.IsZero() {
			entry.RecoveryWaitUntil = new(charges.RecoveryNotBefore)
		}
		for i := range ev.derived.Repositories {
			repo, counts := &ev.derived.Repositories[i], ev.repos[i]
			repoID := ids.id("repository", repo.Name)
			name := ids.names[repoID]
			name.Installation, name.Excluded = installation.ID, repo.Excluded
			ids.names[repoID] = name
			at := func(c Cause) { c.Repository = repoID; here(c) }
			out := RepositoryInventory{ID: repoID, Installation: installationID, Read: "read", Axes: map[string]RepoAxis{}, DeploymentRefusals: []DeploymentRefusal{}, WaitingModels: []WaitingModel{}}
			if repo.Excluded != "" {
				entry.Excluded++
				out.Excluded, out.Read = true, "excluded"
				inv.Repositories = append(inv.Repositories, out)
				continue
			}
			before := len(inv.Causes)
			if repo.Unreadable {
				at(Cause{Code: "repository-unreadable", Detail: "the repository's run list could not be read; it has no count"})
			}
			for _, f := range repo.Failures {
				if f.Purpose == "deployments" || f.Purpose == "deployment-statuses" || runFamily(f.Purpose) {
					continue
				}
				at(Cause{Code: "read-failed", Seq: f.Seq, Detail: fmt.Sprintf("a required %s read answered HTTP %d: %s", f.Purpose, f.Status, redact.Replace(f.Cause))})
			}
			for _, c := range counts.runCauses {
				at(Cause{Code: c.Code, Seq: c.Seq, Detail: ids.id("run", repo.Name+"#"+fmt.Sprint(c.Run)) + ": " + c.Text})
			}
			// A state whose discovery began later than 65 days before the window leaves out runs
			// created before its start that still had deliveries inside the window.
			if state.DiscoveryStart.After(discovery) {
				for _, run := range counts.early {
					if run.Created.Before(state.DiscoveryStart) {
						at(Cause{Code: "discovery-start", Detail: fmt.Sprintf("%s, created %s before the state's discovery start %s, has deliveries inside the window; a discovery from that start leaves it out", ids.id("run", repo.Name+"#"+fmt.Sprint(run.ID)), run.Created.Format(time.RFC3339), state.DiscoveryStart.Format(time.RFC3339))})
					}
				}
			}
			if counts.copies == nil {
				if ev.done {
					at(Cause{Code: "checks-unread", Detail: "no check-run read of this repository is in the uploaded evidence"})
				}
			} else if counts.copies.Frame > 0 && counts.copies.Sampled == 0 {
				at(Cause{Code: "checks-unsampled", Detail: fmt.Sprintf("%d frame heads and no sampled head could be read, so the other-App check-run estimate is unknown", counts.copies.Frame)})
			}
			if len(inv.Causes) > before || !ev.done {
				out.Read = "incomplete"
			}
			out.Runs, out.RunAttempts, out.ApprovalEntries, out.Copies = counts.runs, counts.attempts, counts.entries, counts.copies
			for _, f := range counts.refused {
				f.Environment, f.Message = ids.id("environment", repo.Name+"#"+f.Environment), redact.Replace(f.Message)
				out.DeploymentRefusals = append(out.DeploymentRefusals, f)
			}
			s.Private.Refusals = append(s.Private.Refusals, counts.calls...)
			for _, model := range counts.waiting {
				m := model.WaitingModel
				m.Run, m.Environment, m.Reason = ids.id("run", repo.Name+"#"+fmt.Sprint(model.run)), ids.id("environment", repo.Name+"#"+m.Environment), redact.Replace(m.Reason)
				out.WaitingModels = append(out.WaitingModels, m)
			}
			if repo.Unreadable {
				out.Read = "unreadable"
				inv.Repositories = append(inv.Repositories, out)
				continue
			}
			if err := s.addRepositoryDistributions(repo.Name, counts); err != nil {
				return nil, err
			}
			for subject := range counts.subjects {
				subjects[subject] = struct{}{}
			}
			s.modelTopics += counts.modelTopics
			s.subjectInputs = mergeUsedInputs(s.subjectInputs, counts.subjectUses.public(&s.edges, ids, repo.Name))
			for _, axis := range CIAxes {
				merged := map[int]float64{}
				repoAxis := RepoAxis{Components: map[string]RepoPart{}, UsedInputs: []UsedInput{}}
				for _, spec := range componentSpecs {
					if spec.Axis != axis {
						continue
					}
					key := countKey{axis, spec.Name}
					part := RepoPart{Records: counts.records[key], UsedInputs: counts.uses[key].public(&s.edges, ids, repo.Name)}
					part.CountMark = componentMark(part.UsedInputs, false, spec.CountMark)
					repoAxis.UsedInputs = mergeUsedInputs(repoAxis.UsedInputs, part.UsedInputs)
					var own map[int]float64
					if t := counts.parts[key]; t != nil {
						own = t.minutes
					}
					stats := periodStats(w, own)
					part.Total, part.Daily = stats.total, stats.daily
					repoAxis.Components[spec.Name] = part
					for m, n := range own {
						merged[m] += n
						axisMinutes[axis][m] += n
					}
					components[key].Count += stats.total
					components[key].Records += part.Records
					components[key].UsedInputs = mergeUsedInputs(components[key].UsedInputs, part.UsedInputs)
				}
				stats := periodStats(w, merged)
				repoAxis.Total, repoAxis.Daily, repoAxis.MeanPerSecond, repoAxis.PeakHour, repoAxis.BusiestMinute = stats.total, stats.daily, stats.total/seconds, stats.peak, stats.minute
				out.Axes[axis] = repoAxis
				for _, spec := range componentSpecs {
					if spec.Axis == axis {
						sizeInputs[axis] = mergeUsedInputs(sizeInputs[axis], counts.sizeUses[countKey{axis, spec.Name}].public(&s.edges, ids, repo.Name))
					}
				}
				if sample := counts.sizes[axis]; sample != nil {
					if samples[axis] == nil {
						samples[axis] = &sizeSample{}
					}
					samples[axis].body = append(samples[axis].body, sample.body...)
					samples[axis].stored = append(samples[axis].stored, sample.stored...)
				}
			}
			inv.Repositories = append(inv.Repositories, out)
			// The repository's publication ends here, so its table holds every source its published
			// uses' edges index.
			s.edges.publishTable(ids, repo.Name, &counts.table)
			// The repository's per-record sets are published above. Dropping them here, not at the
			// end, keeps one installation's sets in memory at a time rather than every one's. Its
			// sizes and byCreated stay: verify reads them from the built summary.
			counts.releaseProvenance()
			counts.subjects = nil
		}
		pop.Installations = append(pop.Installations, entry)
	}

	// Axis statistics and the combined busiest hour.
	inv.Axes = map[string]Axis{}
	combined := make([]float64, minutes/60)
	stats := map[string]periods{}
	for _, axis := range CIAxes {
		dense := map[int]float64{}
		for m, n := range axisMinutes[axis] {
			if n != 0 {
				dense[m] = n
			}
		}
		stats[axis] = periodStats(w, dense)
		for hour, n := range stats[axis].hourly {
			combined[hour] += n
		}
	}
	busiest := busiestIndex(combined)
	if busiest >= 0 {
		inv.CombinedBusiestHour = &Period{Start: w.From.Add(time.Duration(busiest) * time.Hour), Count: combined[busiest], PerSecond: combined[busiest] / 3600}
	}
	command := fmt.Sprintf("ci-jobs population and ci-jobs collect -window-end %s for each installation until exit 0, ci-jobs upload after each batch, then %s", w.To.Format(time.RFC3339), strings.Join(inv.Command, " "))
	for _, axis := range CIAxes {
		kind, action, _ := strings.Cut(axis, ".")
		a := Axis{Kind: kind, Action: action, Total: stats[axis].total, Mark: Measured, Window: w, Command: command, MeanPerSecond: stats[axis].total / seconds, PeakHour: stats[axis].peak, BusiestMinute: stats[axis].minute, Daily: stats[axis].daily, Hourly: stats[axis].hourly, Components: []Component{}}
		a.OneTimesBasis = "the axis's count in the busiest UTC clock hour of all CI deliveries together, over 3,600 seconds"
		if busiest >= 0 {
			a.OneTimesPerSecond = new(stats[axis].hourly[busiest] / 3600)
		} else {
			a.OneTimesBasis += "; no CI delivery is counted in the window, so no hour is busiest"
		}
		sources := []string{}
		for _, spec := range componentSpecs {
			if spec.Axis != axis {
				continue
			}
			component := *components[countKey{axis, spec.Name}]
			component.CountMark = componentMark(component.UsedInputs, false, spec.CountMark)
			component.TimingMark = componentMark(component.UsedInputs, true, spec.TimingMark)
			a.Components = append(a.Components, component)
			a.UsedInputs = mergeUsedInputs(a.UsedInputs, component.UsedInputs)
			if len(component.UsedInputs) > 0 && !slices.Contains(sources, spec.Source) {
				sources = append(sources, spec.Source)
			}
		}
		a.Mark = inputMark(a.UsedInputs, true, true, false)
		if len(sources) == 0 {
			sources = append(sources, "No applicable count or timing input was reconstructed; consult the repository read status and incompleteness causes. Missing evidence is not a measured absence.")
		}
		a.Source = strings.Join(sources, "; ")
		inv.Axes[axis] = a
	}

	// Sizes, distinct subjects and the 72-hour retained population.
	for _, axis := range CIAxes {
		kind, action, _ := strings.Cut(axis, ".")
		template, err := templateFor(axis)
		if err != nil {
			return nil, err
		}
		entry := SizeEntry{Kind: kind, Action: action, Mark: Model, StoredMark: Model, StoredBasis: StoredBasis, Template: "octokit/webhooks@" + OctokitCommit + ":" + template.path}
		entry.Basis = "No delivery of this event is recorded. The body is GitHub's pinned example payload with its " + kind + " object replaced by each collected record and its repository by the run list's own."
		switch {
		case strings.HasPrefix(axis, "workflow_job.") && (action == "queued" || action == "waiting"):
			entry.Basis += " The job record is taken without its steps."
		case axis == "workflow_run.in_progress":
			entry.Basis += " GitHub publishes no in_progress example at that commit, so the template is the requested example with its action changed (derived)."
		}
		if axis == "workflow_job.waiting" {
			entry.Basis += " For an approval entry that no deployment joins to a job, the record is the run's lowest-numbered job."
		}
		sample := samples[axis]
		if sample == nil && inv.Axes[axis].Total > 0 {
			// Preserve the old unweighted example sample, but frame it with this
			// repository's real topic. Weighted populations are reconciled separately.
			for _, repository := range inv.Repositories {
				if repository.Axes[axis].Total <= 0 {
					continue
				}
				repoName := ids.names[repository.ID].Name
				subject, err := StoredTopic(repoName, kind, template.routing, action)
				if err != nil {
					return nil, err
				}
				sample = &sizeSample{body: []int{template.whole}, stored: []int{template.whole + len(subject) + StoredHeaderBytes(subject)}}
				break
			}
			entry.Basis += " No collected record could be rebuilt for this action, so the one unweighted sample is the example's own bytes."
		}
		if sample != nil {
			entry.Body, entry.Stored = sizeTriple(sample.body), sizeTriple(sample.stored)
		}
		entry.UsedInputs = mergeUsedInputs(inv.Axes[axis].UsedInputs, sizeInputs[axis])
		entry.UsedInputs = mergeUsedInputs(entry.UsedInputs, []UsedInput{
			{ID: ids.id("input", axis+"#raw-body-basis"), Purpose: "raw-body representation", SizeOrWeightUse: true, Mark: Model, Reason: entry.Basis, Inputs: inputIDs(entry.UsedInputs)},
			{ID: ids.id("input", axis+"#stored-basis"), Purpose: "stored-framing", SizeOrWeightUse: true, Mark: Model, Reason: StoredBasis, Inputs: inputIDs(entry.UsedInputs)},
		})
		entry.Mark, entry.StoredMark = inputMark(entry.UsedInputs, true, true, true), inputMark(entry.UsedInputs, true, true, true)
		inv.Sizes = append(inv.Sizes, entry)
	}
	inv.DistinctSubjects = ValueStatement{Value: new(float64(len(subjects)) + s.modelTopics), Mark: Model, Basis: "Distinct full sanitized topics of every counted message: owner/repository, kind, record routing id and action, under the common ForwardMsgID framing. A topic is exact where the message's record is collected (a job, a run, a joined waiting, and an Actions check-run copy by the id its own job's check_run_url names); a message whose record is not collected (an H/S-expanded other-App check run, an unjoined approval's waiting, template-filled mass, or a job with no parseable check_run_url) counts as one distinct MODEL topic for each represented message."}
	inv.DistinctSubjects.UsedInputs = []UsedInput{}
	for _, axis := range CIAxes {
		inv.DistinctSubjects.UsedInputs = mergeUsedInputs(inv.DistinctSubjects.UsedInputs, inv.Axes[axis].UsedInputs)
	}
	inv.DistinctSubjects.UsedInputs = mergeUsedInputs(inv.DistinctSubjects.UsedInputs, s.subjectInputs)
	inv.DistinctSubjects.UsedInputs = mergeUsedInputs(inv.DistinctSubjects.UsedInputs, []UsedInput{{ID: ids.id("input", "distinct-subjects#subject-form"), Purpose: "subject form", SizeOrWeightUse: true, Mark: Model, Reason: inv.DistinctSubjects.Basis, Inputs: inputIDs(inv.DistinctSubjects.UsedInputs)}})
	if err := s.finishDistributions(); err != nil {
		return nil, err
	}
	inv.Framing = &FramingBasis{Version: CommonFraming, Mark: Model, GUIDCharacters: 36, HeaderFixedBytes: 71, Basis: StoredBasis, UsedInputs: inv.DistinctSubjects.UsedInputs}
	for _, kind := range []string{"workflow_job", "check_run", "workflow_run"} {
		retained := RetainedKind{Kind: kind}
		messages, bytes := 0.0, 0.0
		countUses, byteUses := []UsedInput{}, []UsedInput{}
		for _, axis := range CIAxes {
			if !strings.HasPrefix(axis, kind+".") {
				continue
			}
			countUses = mergeUsedInputs(countUses, inv.Axes[axis].UsedInputs)
			for _, entry := range inv.Sizes {
				if entry.Kind == kind && entry.Action == inv.Axes[axis].Action {
					byteUses = mergeUsedInputs(byteUses, entry.UsedInputs)
				}
			}
			rate := inv.Axes[axis].MeanPerSecond
			messages += 259200 * rate
		}
		retained.Messages = ValueStatement{Value: new(messages), Mark: inputMark(countUses, true, true, false), Basis: "259,200 seconds times the kind's 7-day mean rate", UsedInputs: countUses}
		distribution := inv.StoredSizeDistributions[kind]
		byteUses = mergeUsedInputs(byteUses, distribution.UsedInputs)
		if distribution.Stats.Mean != nil {
			bytes = messages * *distribution.Stats.Mean
		}
		retained.Bytes = ValueStatement{Value: new(bytes), Mark: inputMark(byteUses, true, true, true), Basis: "The kind's 72-hour message count times its count-weighted raw stored mean; " + StoredBasis, UsedInputs: byteUses}
		inv.Retained = append(inv.Retained, retained)
	}

	// Sweep readings of the same window.
	if o.Sweep == "" {
		cause(Cause{Code: "sweep", Detail: "no sweep reading of the window was supplied, so the sweep's writes and requests are unknown"})
	} else {
		readings, sum, err := readSweep(o.Sweep)
		if err != nil {
			return nil, fmt.Errorf("read the sweep readings: %w", err)
		}
		s.sweep = readings
		inv.Evidence.SweepReadingsSHA256 = sum
		if !readings.Window.From.Equal(w.From) || !readings.Window.To.Equal(w.To) {
			cause(Cause{Code: "sweep", Detail: fmt.Sprintf("the sweep reading covers %s to %s, not the inventory's window", readings.Window.From.Format(time.RFC3339), readings.Window.To.Format(time.RFC3339))})
		}
		if !readings.Complete {
			cause(Cause{Code: "sweep", Detail: fmt.Sprintf("the sweep reading is incomplete for %d reasons it lists; a value it could not read is unknown, never 0", len(readings.Causes))})
		}
		if readings.SweepRequestCap != SweepRequestCap || readings.FailedRequests.Value != nil && *readings.FailedRequests.Value != float64(readings.FailedSweeps*SweepRequestCap) {
			cause(Cause{Code: "sweep", Detail: fmt.Sprintf("the sweep reading models its failed sweeps as %s requests with cap %d, not %d failed sweeps × the sweep's cap of %d; read the window again", number(readings.FailedRequests.Value), readings.SweepRequestCap, readings.FailedSweeps, SweepRequestCap)})
		}
		sweep := &SweepInventory{ReadingsSHA256: sum, Complete: readings.Complete, SummarySweeps: readings.SummarySweeps, FailedSweeps: readings.FailedSweeps, SummaryRequestLower: readings.SummaryRequestLower, SummaryRequestUpper: readings.SummaryRequestUpper, BusiestSummaryRequestUpper: readings.BusiestSummaryRequestUpper, SweepRequestCap: readings.SweepRequestCap, FailedModelSharePercent: readings.FailedModelSharePercent, ProfileRedeliveryBasis: readings.ProfileRedeliveryBasis, MeanGapSeconds: readings.MeanGapSeconds}
		sweep.SummaryRange, sweep.FailedRequests, sweep.RedeliveryRequests = publicReading(readings.SummaryRangeProvenance), publicReading(readings.FailedRequests), publicReading(readings.RedeliveryRequests)
		sweep.FailureShare, sweep.RelayDeliveries, sweep.Writes, sweep.ListRequests = publicReading(readings.FailureShare), publicReading(readings.RelayDeliveries), publicReading(readings.Writes), publicReading(readings.ListRequests)
		sweep.MeanPerSecond = perSecond(readings.Window.To.Sub(readings.Window.From).Seconds(), readings.Writes, readings.ListRequests, readings.RedeliveryRequests)
		sweep.OneTimesBasis = "The sweep's sources were read over the whole window, so mean_per_second is the window's mean. Its rate in the combined busiest hour is stated only where a second reading of that hour is supplied."
		if o.SweepHour != "" && inv.CombinedBusiestHour != nil {
			hour, hourSum, err := readSweep(o.SweepHour)
			if err != nil {
				return nil, fmt.Errorf("read the busiest hour's sweep readings: %w", err)
			}
			from := inv.CombinedBusiestHour.Start
			if !hour.Window.From.Equal(from) || !hour.Window.To.Equal(from.Add(time.Hour)) || !hour.Complete {
				cause(Cause{Code: "sweep", Detail: "the second sweep reading is incomplete or does not cover the combined busiest hour starting " + from.Format(time.RFC3339)})
			} else {
				sweep.BusiestHour = &SweepHour{ReadingsSHA256: hourSum, Window: hour.Window, PerSecond: perSecond(3600, hour.Writes, hour.ListRequests, hour.RedeliveryRequests)}
			}
		}
		inv.Sweep = sweep
	}

	// Each cause marks only the CI-stream actions and kinds it affects.
	if err := s.applyCauseOmissions(); err != nil {
		return nil, err
	}
	s.normalizeInputEvidence()
	slices.SortFunc(inv.Causes, func(a, b Cause) int {
		return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(a.Installation, b.Installation), cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Detail, b.Detail))
	})
	inv.Causes = slices.Compact(inv.Causes)
	inv.Status, inv.SupportsEnablement = StatusComplete, true
	inv.Statement = "Every repository of every listed installation was read over the whole window from uploaded evidence."
	if len(inv.Causes) > 0 {
		inv.Status, inv.SupportsEnablement, inv.Statement = StatusIncomplete, false, NoEnablement
	}
	s.Private.Schema, s.Private.Key = PrivateInventorySchema, hex.EncodeToString(ids.key)
	for _, id := range slices.Sorted(maps.Keys(ids.names)) {
		s.Private.Names = append(s.Private.Names, ids.names[id])
	}
	return s, nil
}
