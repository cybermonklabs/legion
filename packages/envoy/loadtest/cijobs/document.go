package cijobs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	InventoryFile        = "ci-inventory.json"
	PrivateInventoryFile = "ci-inventory-private.json"
	InventoryDocument    = "ci-inventory.md"
)

// Summarize finishes immutable distribution and source-evidence parts before
// hashing the inventory. The private map binds those exact final manifest bytes.
func Summarize(o SummaryOptions) (*Summary, error) {
	s, err := BuildInventory(o)
	if err != nil {
		return nil, err
	}
	out := o.Out
	if out == "" {
		out = o.Dir
	}
	if err = os.MkdirAll(out, 0700); err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(s.Inventory.StoredSizeDistributions)) {
		d := s.Inventory.StoredSizeDistributions[key]
		if err = writeDistribution(out, "ci-stored-raw-"+key, &d, DefaultPartBytes); err != nil {
			return nil, err
		}
		s.Inventory.StoredSizeDistributions[key] = d
	}
	if err = s.writeInputEvidence(out, DefaultPartBytes); err != nil {
		return nil, err
	}
	raw, err := encodeIndented(s.Inventory)
	if err != nil {
		return nil, err
	}
	if err = ValidateInventory(raw); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	s.Private.InventorySHA256, s.Private.Command = hex.EncodeToString(sum[:]), o.Command
	if s.sweep != nil {
		s.Private.SweepCommand = s.sweep.Writes.Command
	}
	private, err := encodeIndented(s.Private)
	if err != nil {
		return nil, err
	}
	for name, body := range map[string][]byte{InventoryFile: raw, PrivateInventoryFile: private, InventoryDocument: []byte(s.Document())} {
		if err = os.WriteFile(filepath.Join(out, name), body, 0600); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// FirstLine is the document's first line: the status, what it supports and each cause.
func (inv Inventory) FirstLine() string {
	if inv.Status == StatusComplete {
		return "COMPLETE: " + inv.Statement
	}
	counts := map[string]int{}
	codes := []string{}
	for _, c := range inv.Causes {
		if counts[c.Code] == 0 {
			codes = append(codes, c.Code)
		}
		counts[c.Code]++
	}
	for i, code := range codes {
		codes[i] = fmt.Sprintf("%s (%d)", code, counts[code])
	}
	return "INCOMPLETE: " + NoEnablement + " Causes: " + strings.Join(codes, ", ") + "."
}

func number(v *float64) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.6g", *v)
}
func whole(v *int) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprint(*v)
}
func periodText(p *Period) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%s: %.6g (%.6g/s)", p.Start.Format("2006-01-02T15:04Z"), p.Count, p.PerSecond)
}
func moment(t *time.Time) string {
	if t == nil {
		return "none"
	}
	return t.Format(time.RFC3339)
}
func purposeCounts(counts map[string]int) string {
	parts := []string{}
	for _, purpose := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s %d", purpose, counts[purpose]))
	}
	return strings.Join(parts, ", ")
}

// Document is ci-inventory.md: the private reading of the inventory, with real names.
func (s *Summary) Document() string {
	inv := s.Inventory
	names := map[string]PrivateName{}
	for _, n := range s.Private.Names {
		names[n.ID] = n
	}
	name := func(id string) string {
		if n, ok := names[id]; ok {
			if n.Kind == "run" || n.Kind == "environment" {
				_, short, _ := strings.Cut(n.Name, "#")
				return short
			}
			return n.Name
		}
		return id
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("%s", inv.FirstLine())
	line("")
	line("# CI job inventory")
	line("")
	line("Written by `%s`.", strings.Join(s.Private.Command, " "))
	line("%s", inv.DeliveryBasis)
	line("Each p50 and p99 is by %s.", inv.PercentileRule)
	line("")
	line("## Incompleteness causes")
	line("")
	if len(inv.Causes) == 0 {
		line("None.")
	}
	for _, c := range inv.Causes {
		where := ""
		if c.Installation != "" {
			where += " installation " + name(c.Installation)
		}
		if c.Repository != "" {
			where += " " + name(c.Repository)
		}
		if c.Seq != 0 {
			where += fmt.Sprintf(" (answer %d)", c.Seq)
		}
		line("- `%s`%s: %s", c.Code, where, c.Detail)
	}
	line("")
	line("## Window")
	line("")
	line("%s to %s UTC (%d seconds); discovery from %s.", inv.Window.Start.Format(time.RFC3339), inv.Window.End.Format(time.RFC3339), inv.Window.Seconds, inv.Window.DiscoveryStart.Format(time.RFC3339))
	line("%s", inv.Window.Basis)
	line("")
	line("All CI deliveries counted in the hours starting 04:00, 12:00 and 20:00 UTC of each day:")
	line("")
	line("| Day | 04Z | 12Z | 20Z |")
	line("| --- | --- | --- | --- |")
	for day := 0; day*24 < len(inv.Axes[CIAxes[0]].Hourly); day++ {
		cells := []string{}
		for _, hour := range []int{4, 12, 20} {
			sum := 0.0
			for _, axis := range CIAxes {
				sum += inv.Axes[axis].Hourly[day*24+hour]
			}
			cells = append(cells, fmt.Sprintf("%.6g", sum))
		}
		line("| %s | %s |", inv.Window.Start.AddDate(0, 0, day).Format("2006-01-02"), strings.Join(cells, " | "))
	}
	line("")
	line("The busiest UTC clock hour of all CI deliveries together: %s.", periodText(inv.CombinedBusiestHour))
	line("")
	line("## Population")
	line("")
	pop := inv.Population
	line("App %s; source kind `%s` (%s); snapshot at %s; complete: %t.", pop.AppID, pop.SourceKind, pop.Source, moment(pop.SnapshotAt), pop.Complete)
	line("Proof: %s.", pop.Proof)
	if p := pop.ProducerProof; p != nil {
		line("Producer proof, read %s: check `%s` passed at %s, the producer's merge %s; deployed image `%s`, source %s, revision %s, compare status `%s`.", p.ReadAt.Format(time.RFC3339), p.ProducerCheck, p.PassHead, p.MergeCommit, p.ImageRef, p.ImageSource, p.ImageRevision, p.CompareStatus)
	} else {
		line("No producer proof was supplied.")
	}
	line("Each repository is read through the broker's read grant of the App's own installation, or the operator's alternate broker profile for another owner.")
	line("")
	line("| Installation | Repositories | Excluded | Done | Uploaded through answer | First answer | Last answer | Limit | Remaining | Recovery resumed | Recovery wait until |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, i := range pop.Installations {
		line("| %s | %d | %d | %t | %d | %s | %s | %d | %d | %s | %s |", name(i.ID), i.Repositories, i.Excluded, i.Done, i.UploadedThroughSeq, moment(i.FirstAnswerAt), moment(i.LastAnswerAt), i.Limit, i.Remaining, moment(i.RecoveryResumedAt), moment(i.RecoveryWaitUntil))
	}
	line("")
	line("GitHub requests in the uploaded evidence, by purpose (measured):")
	line("")
	for _, i := range pop.Installations {
		line("- %s: %s", name(i.ID), purposeCounts(i.RequestCounts))
	}
	for _, i := range pop.Installations {
		if len(i.ActionsStateAnswers) > 0 {
			line("- %s, answered from the Actions-history directory and not sent to GitHub: %s", name(i.ID), purposeCounts(i.ActionsStateAnswers))
		}
	}
	line("")
	line("Excluded repositories, listed and never read:")
	line("")
	excluded := 0
	for _, n := range s.Private.Names {
		if n.Kind == "repository" && n.Excluded != "" {
			excluded++
			line("- %s: %s", n.Name, n.Excluded)
		}
	}
	if excluded == 0 {
		line("None.")
	}
	line("")
	line("## Deliveries by kind and action")
	line("")
	line("| Kind and action | Total | Mark | Mean /s | Peak hour | Busiest minute | One times /s |")
	line("| --- | --- | --- | --- | --- | --- | --- |")
	for _, axis := range CIAxes {
		a := inv.Axes[axis]
		line("| %s | %.6g | %s | %.6g | %s | %s | %s |", axis, a.Total, a.Mark, a.MeanPerSecond, periodText(a.PeakHour), periodText(a.BusiestMinute), number(a.OneTimesPerSecond))
	}
	line("")
	for _, axis := range CIAxes {
		a := inv.Axes[axis]
		line("`%s`: window %s to %s; source: %s; command: `%s`; one times: %s.", axis, a.Window.From.Format(time.RFC3339), a.Window.To.Format(time.RFC3339), a.Source, a.Command, a.OneTimesBasis)
		for _, c := range a.Components {
			line("- %s: %.6g from %d records; count %s, time %s. %s", c.Name, c.Count, c.Records, c.CountMark, c.TimingMark, c.Basis)
		}
		line("")
	}
	line("## Used inputs")
	line("")
	line("A mark follows the count, timing and size/weight inputs actually applied, including modelled zero and out-of-window decisions. An unused catalogue branch changes no mark. A component's count or timing with no applied input of that use keeps its rule's mark.")
	if inv.Evidence.UsedInputs == nil {
		line("This archival inventory has no used-input evidence. Missing information does not mean unused; re-summarize its saved uploaded parts with the previous private key before projecting from it.")
	} else {
		line("The [inventory JSON](%s) defines each logical use once. Metrics reference its stable id; derived uses reference their dependencies. Bounded source-evidence parts retain each exact opaque part/hash/answer/record identity once with its use edges. The private map resolves parts; its key reproduces each source record's id from the retained answer. References are never expanded by message weight.", InventoryFile)
		line("")
		line("| Input | Purpose | Count use | Timing use | Size/weight use | Mark | Source references | Reason |")
		line("| --- | --- | --- | --- | --- | --- | --- | --- |")
		for _, use := range inv.Evidence.UsedInputs {
			line("| %s | %s | %t | %t | %t | %s | %d | %s |", use.ID, use.Purpose, use.CountUse, use.TimingUse, use.SizeOrWeightUse, use.Mark, use.SourceCount, use.Reason)
		}
	}
	for _, part := range inv.Evidence.InputSources {
		line("- [Source evidence](%s): %d rows, %d bytes, sha256 `%s`.", part.Path, part.Rows, part.Bytes, part.SHA256)
	}
	line("")
	line("## By repository")
	line("")
	line("| Repository | Read | Kind and action | Total | Mean /s | Peak hour | Busiest minute |")
	line("| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range inv.Repositories {
		rows := 0
		for _, axis := range CIAxes {
			if a, ok := r.Axes[axis]; ok && a.Total > 0 {
				rows++
				line("| %s | %s | %s | %.6g | %.6g | %s | %s |", name(r.ID), r.Read, axis, a.Total, a.MeanPerSecond, periodText(a.PeakHour), periodText(a.BusiestMinute))
			}
		}
		if rows == 0 {
			line("| %s | %s | none counted | | | | |", name(r.ID), r.Read)
		}
	}
	line("")
	line("## Waiting counted from approval entries that no deployment joins to a job")
	line("")
	line("| Repository | Run | Environment | Time field | Time | In window | Count | Time mark | Reason |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range inv.Repositories {
		for _, m := range r.WaitingModels {
			line("| %s | %s | %s | %s | %s | %t | %s | %s | %s |", name(r.ID), name(m.Run), name(m.Environment), m.Field, m.At.Format(time.RFC3339), m.InWindow, m.CountMark, m.TimingMark, m.Reason)
		}
	}
	line("")
	line("## Deployment and status reads that were refused")
	line("")
	calls := map[string]string{}
	for _, c := range s.Private.Refusals {
		calls[fmt.Sprintf("%s#%d", c.Repository, c.Seq)] = c.Call
	}
	line("| Repository | Read | Environment | Answer | HTTP | Cause | Message | Accepted permissions | Call | Model waiting counts |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range inv.Repositories {
		for _, f := range r.DeploymentRefusals {
			line("| %s | %s | %s | %d | %d | %s | %s | %s | `%s` | %.6g |", name(r.ID), f.Purpose, name(f.Environment), f.Seq, f.Status, f.Cause, f.Message, f.AcceptedPermissions, calls[fmt.Sprintf("%s#%d", name(r.ID), f.Seq)], r.Axes["workflow_job.waiting"].Components[waitingUnjoined].Total)
		}
	}
	line("")
	line("## Other Apps' check runs")
	line("")
	line("| Repository | Frame heads (H) | Sampled heads (S) | Weight | Other-App records | Known losses | Model |")
	line("| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range inv.Repositories {
		if c := r.Copies; c != nil {
			line("| %s | %d | %d | %s | %d | %d | %s |", name(r.ID), c.Frame, c.Sampled, number(c.Weight), c.Records, c.KnownLosses, c.Model)
		}
	}
	line("")
	line("## Sizes")
	line("")
	line("| Kind and action | Mark | Records | Body p50 | Body p99 | Body max | Stored p50 | Stored p99 | Stored max |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, e := range inv.Sizes {
		line("| %s.%s | %s | %d | %s | %s | %s | %s | %s | %s |", e.Kind, e.Action, e.Mark, e.Body.N, whole(e.Body.P50), whole(e.Body.P99), whole(e.Body.Max), whole(e.Stored.P50), whole(e.Stored.P99), whole(e.Stored.Max))
	}
	line("")
	for _, e := range inv.Sizes {
		line("- `%s.%s`: template `%s`. %s", e.Kind, e.Action, e.Template, e.Basis)
	}
	line("")
	line("Stored sizes: %s", StoredBasis)
	line("Distinct subjects: %s (%s; %s).", number(inv.DistinctSubjects.Value), inv.DistinctSubjects.Mark, inv.DistinctSubjects.Basis)
	if inv.StoredSizeDistributions != nil {
		line("")
		line("Count-weighted raw stored distributions; sample n above is not a message weight. Weighted p50 is the smallest size reaching half the positive mass.")
		line("")
		line("| Population | Messages | Actual unique source records | Weighted mean bytes | Weighted p50 | Weighted max | Mark | Distribution parts |")
		line("| --- | --- | --- | --- | --- | --- | --- | --- |")
		for _, key := range slices.Sorted(maps.Keys(inv.StoredSizeDistributions)) {
			d := inv.StoredSizeDistributions[key]
			links := []string{}
			for i, part := range d.Parts {
				links = append(links, fmt.Sprintf("[part %d](%s)", i+1, part.Path))
			}
			line("| %s | %.6g | %d | %s | %s | %s | %s | %s |", key, d.Messages, d.SourceRecords, number(d.Stats.Mean), whole(d.Stats.P50), whole(d.Stats.Max), d.Mark, strings.Join(links, ", "))
		}
		line("")
		for _, kind := range []string{"workflow_job", "check_run", "workflow_run"} {
			for _, omission := range inv.StoredSizeDistributions[kind].Omissions {
				line("- `%s` omission/coverage boundary: %s", kind, omission)
			}
		}
	}
	line("")
	line("## The CI stream's 72-hour retained population")
	line("")
	line("| Kind | Messages | Bytes | Mark |")
	line("| --- | --- | --- | --- |")
	for _, r := range inv.Retained {
		line("| %s | %s | %s | %s |", r.Kind, number(r.Messages.Value), number(r.Bytes.Value), r.Bytes.Mark)
	}
	line("")
	line("Messages: %s. Bytes: %s", inv.Retained[0].Messages.Basis, inv.Retained[0].Bytes.Basis)
	line("")
	line("## The redelivery sweep")
	line("")
	if sweep := inv.Sweep; sweep == nil {
		line("No sweep reading was supplied; its writes and requests are unknown.")
	} else {
		line("Read with `%s`.", s.Private.SweepCommand)
		line("%d sweeps logged a summary and %d failed. The sweeps that logged a summary sent between %.6g and %.6g redelivery requests; the busiest of them sent at most %s.", sweep.SummarySweeps, sweep.FailedSweeps, sweep.SummaryRequestLower, sweep.SummaryRequestUpper, number(sweep.BusiestSummaryRequestUpper))
		share := "unknown"
		if p := sweep.FailedModelSharePercent; p != nil {
			share = fmt.Sprintf("%.3g%%", *p)
		}
		line("Each failed sweep counts the sweep's own cap of %d requests (MODEL): %s requests, %s of the profile's redelivery-request axis.", sweep.SweepRequestCap, number(sweep.FailedRequests.Value), share)
		line("The profile's redelivery-request axis: %s.", sweep.ProfileRedeliveryBasis)
		line("")
		line("| Value | Window total | Mean /s | Mark | Source | Basis |")
		line("| --- | --- | --- | --- | --- | --- |")
		for _, row := range []struct {
			label, rate string
			v           ReadingValue
		}{{"Bucket writes", "writes", sweep.Writes}, {"List requests", "list_requests", sweep.ListRequests}, {"Redelivery requests (profile axis)", "redelivery_requests", sweep.RedeliveryRequests}, {"Failed sweeps' requests", "", sweep.FailedRequests}, {"Relay deliveries", "", sweep.RelayDeliveries}, {"Failure share", "", sweep.FailureShare}} {
			rate := ""
			if row.rate != "" {
				rate = number(sweep.MeanPerSecond[row.rate])
			}
			line("| %s | %s | %s | %s | %s | %s |", row.label, number(row.v.Value), rate, row.v.Mark, row.v.Source, row.v.Basis)
		}
		line("")
		line("%s", sweep.OneTimesBasis)
		if hour := sweep.BusiestHour; hour != nil {
			line("In the combined busiest hour: writes %s/s, list requests %s/s, redelivery requests %s/s.", number(hour.PerSecond["writes"]), number(hour.PerSecond["list_requests"]), number(hour.PerSecond["redelivery_requests"]))
		}
	}
	line("")
	line("## Evidence")
	line("")
	line("`population.json` sha256 %s; sweep readings sha256 %s; producer proof sha256 %s.", inv.Evidence.PopulationSHA256, inv.Evidence.SweepReadingsSHA256, inv.Evidence.ProducerProofSHA256)
	for _, state := range inv.Evidence.States {
		line("- %s: state sha256 %s, local answers to %d, %d uploaded parts read.", name(state.Installation), state.SHA256, state.LocalSeq, len(state.Parts))
	}
	return b.String()
}
