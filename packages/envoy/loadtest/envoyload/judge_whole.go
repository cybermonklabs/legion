package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

const (
	recordedAfterSlack = time.Second
	settleLead         = 10 * time.Second
	scrapeGapSlack     = 1.5
	evaluatorReadSlack = 0.2
	coreEvidenceName   = "core.evidence"
)

var processMemorySources = map[string]string{"harness": "rss", "program": "rss", "nats_server": "cgroup", postgresProgram: "pss", evaluatorProgram: "rss"}

var finalizationOrder = []string{"workload_cut", "stop", "collect", "finalize_output", "shutdown_evidence", "finalizers", "write_results"}

func wholeIssues(ctx context.Context, in *JudgeInput, v *judgeView) []string {
	var issues issueList
	for _, name := range []string{"cluster", "programs", "phases", "steps", "consumer_reads", "processes", "stored_rows", "evaluator", "not_run"} {
		if why, absent := v.absent[name]; absent {
			issues.addf("%s", why)
		}
	}
	if len(issues) > 0 {
		return issues
	}
	for _, part := range []struct {
		name        string
		held, asked bool
	}{{"audit", v.audit != nil, v.run.Run.Audit != nil}, {"replay", v.replay != nil, v.run.Run.Corpus != nil}} {
		if part.held != part.asked {
			issues.addf("the record holds a part %s: %v, and its run file asks for one: %v", part.name, part.held, part.asked)
		}
	}
	servers, replicas := clusterIssues(v)
	return slices.Concat(issues, harnessIdentityIssues(v), targetIdentityIssues(v), profileVersionIssues(v, in), servers, replicas, chartIssues(v), v.programIssues(), v.routeIssues(),
		v.outputIssues(), in.outputPartIssues(ctx), v.endIssues(), in.artifactIssues(ctx), in.eventRowIssues(ctx, v), v.endStopIssues(), v.evaluatorIssues(), v.unscheduledIssues(), v.eventIssues(), in.eventCopyIssues(ctx, v),
		durableIssues(ctx, in, v), in.answerIssues(ctx, v), in.storedRowIssues(ctx, v), in.auditReadIssues(ctx, v.audit), in.auditRecordIssues(ctx, v), in.driveRecordIssues(ctx, v), v.phaseTimeIssues(), in.transcriptIssues(ctx, v), in.measureIssues(v), v.serviceConsumerIssues(), in.followIssues(ctx, v))
}

func (v *judgeView) brokenBuildIssues() []string {
	rec := v.rec
	issues := issueList(harnessIdentityIssues(v))
	if len(rec.Builds) != len(v.run.Builds) {
		issues.addf("the record names %d builds under test, and its run file %d", len(rec.Builds), len(v.run.Builds))
	} else {
		for i, want := range v.run.Builds {
			if b := rec.Builds[i]; !builtAs(want, b) || deref(b.Digest) != want.Digest || b.Commit != nil || b.BinarySHA256 != nil || deref(b.Error) == "" {
				issues.addf("the record holds the build %d as %+v, and not as the failure of %s %s", i, b, want.Program, want.Digest)
			}
		}
	}
	if !reflect.DeepEqual(rec.Failures, buildFailures(rec.Builds)) {
		issues.addf("the attempt failed by %+v, which are not its builds' errors", rec.Failures)
	}
	if a := rec.Attempt; a.StartedAt.IsZero() || !a.StartedAt.Before(a.EndedAt) || !a.EndedAt.Before(a.DeadlineAt) {
		issues.addf("the attempt ran from %s to %s, before its deadline at %s", a.StartedAt, a.EndedAt, a.DeadlineAt)
	}
	if held := rec.LoadSections; held != nil && !reflect.DeepEqual(*held, LoadSections{}) || rec.Finalization != nil || rec.Harness.Rules != nil || rec.Harness.Prometheus != nil ||
		len(rec.EventParts)+len(rec.ProcessOutput)+len(rec.Finalizers)+len(rec.Execution.Artifacts) > 0 {
		issues.addf("the record holds parts of a run that started")
	}
	return issues
}

func reconcileWhole(whole []string, clauses []ClauseVerdict) []string {
	named := map[string]bool{}
	for _, clause := range clauses {
		for _, issue := range clause.issues {
			named[issue] = true
		}
	}
	return slices.DeleteFunc(whole, func(issue string) bool { return named[issue] })
}

func (run *EffectiveRun) generation(program, instance string) (RunProgram, RunGeneration) {
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			if p.Program == program && g.InstanceID == instance {
				return p, g
			}
		}
	}
	return RunProgram{Program: program}, RunGeneration{InstanceID: instance}
}

func (v *judgeView) beforeCounters(program string) bool {
	return slices.ContainsFunc(v.run.Builds, func(b BuildSpec) bool { return b.Program == program && b.Drive == "" && b.BeforeCounters })
}

func (v *judgeView) programIssues() []string {
	var issues issueList
	instances, programOf := startedGenerations(v.run)
	for _, p := range v.programs {
		switch {
		case programOf[p.InstanceID] == p.Program && p.Drive == "":
		case p.Program == ProgramObserver && p.InstanceID == HarnessObserverUser && !p.Measured && v.run.watched():
			continue
		case p.Drive != "" && len(v.drives[p.Drive]) > 0 && !p.Measured:
		default:
			issues.addf("the record names the program %s %s of the drive %q, measured %v, which its run file does not start", p.Program, p.InstanceID, p.Drive, p.Measured)
			continue
		}
		issues = append(issues, v.processIdentityIssues(p)...)
	}
	for _, instance := range instances {
		program, generation := v.run.generation(programOf[instance], instance)
		rows := slices.DeleteFunc(slices.Clone(v.programs), func(p jvProgram) bool {
			return p.Program != program.Program || p.InstanceID != instance || p.Drive != ""
		})
		if len(rows) != 1 {
			issues.addf("the record names %s %s %d times, not once, and its run file starts it", program.Program, instance, len(rows))
			continue
		}
		machine := program.MachineID
		if program.Program == programDispatch {
			machine = cmp.Or(machine, programDispatch)
		}
		p := rows[0]
		got := RunProgram{Program: deref(p.Build), Mode: deref(p.Mode), MachineID: deref(p.MachineID), Edge: deref(p.Edge),
			Generations: []RunGeneration{{InstanceID: p.InstanceID, Address: p.Address, InboxPrefix: p.InboxPrefix, NATSUser: p.NATSUser}}}
		want := RunProgram{Program: program.Program, Mode: program.Mode, MachineID: machine, Edge: program.Edge,
			Generations: []RunGeneration{{InstanceID: instance, Address: generation.Address, InboxPrefix: cmp.Or(generation.InboxPrefix, p.InboxPrefix), NATSUser: cmp.Or(generation.NATSUser, p.NATSUser)}}}
		if p.Edge == nil {
			issues.addf("the record names %s %s and does not say whether it is the edge listener", program.Program, instance)
		}
		if !reflect.DeepEqual(got, want) || !p.Measured || p.Account != AccountENVOY {
			issues.addf("the record names %s %s as %+v in the account %s, measured %v, and its run file as %+v", program.Program, instance, got, p.Account, p.Measured, want)
		}
		if first := v.phases; len(first) > 0 && instance == firstGeneration(program) && p.StartedAt.After(first[0].StartedAt) {
			issues.addf("%s %s started at %s, after the load did", program.Program, instance, p.StartedAt)
		}
		if names := v.openedClientNames(program, generation); !v.opened(program.Program, names, p.ConnectionNames) {
			issues.addf("the record names the connections %q of %s %s, and its build opens %q, each with the build's version", p.ConnectionNames, program.Program, instance, names)
		}
	}
	return issues
}

func (v *judgeView) openedClientNames(program RunProgram, generation RunGeneration) []string {
	return openedClientNames(program, generation, v.beforeCounters(program.Program))
}

func openedClientNames(program RunProgram, generation RunGeneration, beforeCounters bool) []string {
	names := programClientNames(program, generation)
	switch {
	case program.Program == programDispatch && beforeCounters:
		names = []string{"dispatch", "dispatch-agent-stream", "dispatch-legion-intake"}
	case program.Program == programDispatch:
		// These two intakes need a GitHub App, which a run gives a drive's Dispatch alone.
		names = slices.DeleteFunc(names, func(name string) bool { return name == "dispatch-intake" || name == "dispatch-job-intake" })
	case program.Program == programListener && beforeCounters:
		names[slices.Index(names, listenerConnectionName(generation.InstanceID))] = "envoy"
	}
	slices.Sort(names)
	return names
}

const clientVersion = " legion@"

// driveClientNames are the connections of a program that a drive starts for itself, each with its
// build's version.
func driveClientNames(program, drive, instance string, build BuildSpec) []string {
	names := openedClientNames(RunProgram{Program: program}, RunGeneration{InstanceID: instance}, build.BeforeCounters)
	if program == programDispatch {
		names = []string{"dispatch", "dispatch-agent-stream"}
		if drive == handbackDrive {
			names = append(names, "dispatch-intake", "dispatch-job-intake")
		}
		if !build.BeforeCounters {
			names = append(names, "dispatch-ci-intake", "dispatch-legion-intake", "dispatch-private-projects")
		}
		slices.Sort(names)
	}
	for i := range names {
		names[i] += clientVersion + build.revision()
	}
	return names
}

func clientsOf(names []string) []string {
	clients := make([]string, 0, len(names))
	for _, name := range names {
		client, _, _ := strings.Cut(name, clientVersion)
		clients = append(clients, client)
	}
	return clients
}

func (v *judgeView) opened(program string, clients, names []string) bool {
	var shown, versions []string
	for _, name := range names {
		client, version, _ := strings.Cut(name, clientVersion)
		shown, versions = append(shown, client), append(versions, version)
	}
	if !slices.Equal(shown, clients) || len(slices.Compact(versions)) != 1 {
		return false
	}
	for _, b := range v.rec.Builds {
		if b.Program != program || b.Drive != "" {
			continue
		}
		// A build with a patch has no version, and the version of a build by digest is in no other place.
		if len(b.Controls) > 0 {
			return versions[0] == ""
		}
		return b.Commit == nil && versions[0] != "" || versions[0] == deref(b.Commit)
	}
	return false
}

func firstGeneration(program RunProgram) string {
	if len(program.Generations) == 0 {
		return ""
	}
	return program.Generations[0].InstanceID
}

func (v *judgeView) output(program, instance string) *ProcessOutput {
	for i := range v.rec.ProcessOutput {
		if o := &v.rec.ProcessOutput[i]; o.Program == program && o.InstanceID == instance {
			return o
		}
	}
	return nil
}

func (v *judgeView) processIdentityIssues(p jvProgram) []string {
	var issues issueList
	o := v.output(p.Program, p.InstanceID)
	if o == nil || o.WaitResult == nil {
		issues.addf("the record holds no whole output of %s %s, which it names as a program", p.Program, p.InstanceID)
		return issues
	}
	if p.PID == nil || deref(o.PID) != *p.PID {
		issues.addf("the record names %s %s as process %d, and its output as process %d", p.Program, p.InstanceID, deref(p.PID), deref(o.PID))
	}
	if late := o.StartedAt.Sub(p.StartedAt); late < 0 || late > recordedAfterSlack {
		issues.addf("%s %s started at %s, and its output at %s", p.Program, p.InstanceID, p.StartedAt, o.StartedAt)
	}
	switch {
	case p.EndedAt == nil && p.Program != programDispatch:
		issues.addf("%s %s has no end", p.Program, p.InstanceID)
	case p.EndedAt != nil && !p.EndedAt.Equal(o.WaitResult.At):
		issues.addf("%s %s ended at %s, and its Wait returned at %s", p.Program, p.InstanceID, *p.EndedAt, o.WaitResult.At)
	}
	if ended := v.rec.Attempt.EndedAt; o.WaitResult.At.Before(o.StartedAt) || o.WaitResult.At.After(ended) {
		issues.addf("the Wait for %s %s returned at %s, outside of its run, which ended at %s", p.Program, p.InstanceID, o.WaitResult.At, ended)
	}
	if build, built := buildFor(v.run.Builds, p.Program, p.Drive); p.Drive != "" && built {
		want := driveClientNames(p.Program, p.Drive, p.InstanceID, build)
		// Not each build before the counters gives its version with a client's name.
		if named := clientsOf(want); !slices.Equal(p.ConnectionNames, want) && !(build.BeforeCounters && slices.Equal(p.ConnectionNames, named)) {
			issues.addf("the record names the connections %q of the drive's %s %s, and its build opens %q", p.ConnectionNames, p.Program, p.InstanceID, want)
		}
	}
	if p.Drive != "" && !slices.ContainsFunc(v.drives[p.Drive], func(d jvDrive) bool {
		return !p.StartedAt.Before(d.StartedAt) && p.EndedAt != nil && !p.EndedAt.After(deref(d.EndedAt))
	}) {
		issues.addf("%s %s of the drive %s ran from %s to %v, and no record of the drive holds that time", p.Program, p.InstanceID, p.Drive, p.StartedAt, p.EndedAt)
	}
	if p.R7ProcessID != nil {
		issues.addf("%s %s names the process id %q of another harness", p.Program, p.InstanceID, *p.R7ProcessID)
	}
	return issues
}

func (v *judgeView) routeIssues() []string {
	var issues issueList
	type row struct{ build, method, path string }
	var owed []row
	for _, p := range v.run.Run.Programs {
		if p.Program == programProbe || len(p.Generations) == 0 || p.Program == programDispatch && !v.run.Dispatch {
			continue
		}
		for _, route := range probedRoutes(p.Program) {
			owed = append(owed, row{p.Program, route.Method, route.Path})
		}
	}
	held := make([]row, 0, len(v.routes))
	var lacking []jvNotRun
	servesQuestions := slices.ContainsFunc(v.routes, func(r jvRoute) bool { return r.Build == programDispatch && r.Served })
	for _, r := range v.routes {
		held = append(held, row{r.Build, r.Method, r.Path})
		if r.Error != nil || r.Status == 0 || r.NotServed != (r.Status == http.StatusNotFound) || r.Served == r.NotServed {
			issues.addf("the route %s %s of %s is recorded served %v and not served %v by the status %d (%s)", r.Method, r.Path, r.Build, r.Served, r.NotServed, r.Status, deref(r.Error))
		}
		if r.Served && r.Status != http.StatusOK && (r.Method == http.MethodGet && r.Path == metricsPath || r.Status != http.StatusBadRequest) {
			issues.addf("the build of %s answered the probe of %s %s with %d, which is neither its answer nor its refusal of an empty request", r.Build, r.Method, r.Path, r.Status)
		}
		if r.NotServed && !(r.Build == programDispatch && servesQuestions) {
			lacking = append(lacking, jvNotRun{Name: "not_served", Build: r.Build, Route: r.Path, BeforeCounters: v.beforeCounters(r.Build)})
		}
	}
	if !slices.Equal(held, owed) {
		issues.addf("the record asks its builds for the routes %v, and the programs of its run file serve %v", held, owed)
	}
	for _, l := range lacking {
		if !slices.Contains(v.notRun, l) {
			issues.addf("the build of %s serves no %s, and not_run does not say so", l.Build, l.Route)
		}
	}
	for _, n := range v.notRun {
		if n.Name == "not_served" && !slices.Contains(lacking, n) {
			issues.addf("not_run says that the build of %s serves no %s, and its route probe does not", n.Build, n.Route)
		}
	}
	if !reflect.DeepEqual(v.programsNotRun, []jvProgramNotRun{{Program: programDispatch, Mode: redeliverWebhooksMode, Reason: redeliverWebhooksWhy}}) {
		issues.addf("the record names the programs %+v as not run", v.programsNotRun)
	}
	return issues
}

func (v *judgeView) outputIssues() []string {
	var issues issueList
	seen := map[string]bool{}
	for _, o := range v.rec.ProcessOutput {
		if seen[o.InstanceID] {
			issues.addf("the record holds two outputs of %s", o.InstanceID)
		}
		seen[o.InstanceID] = true
		switch o.InstanceID {
		case evaluatorInstanceID, postgresProgram:
		default:
			if !slices.ContainsFunc(v.programs, func(p jvProgram) bool { return p.InstanceID == o.InstanceID && p.Program == o.Program }) &&
				!strings.HasPrefix(o.InstanceID, postgresProgram+"-") {
				issues.addf("the record holds an output of %s %s, which it does not name as a program", o.Program, o.InstanceID)
			}
		}
		if o.PID == nil || *o.PID <= 0 {
			issues.addf("the output of %s names no process", o.InstanceID)
		}
		if w := o.WaitResult; w != nil {
			want := ""
			switch {
			case w.Signal != nil:
				want = "signal: " + *w.Signal
			case w.ExitCode == nil:
				want = "an exit code"
			case *w.ExitCode != 0:
				want = fmt.Sprintf("exit status %d", *w.ExitCode)
			}
			if deref(w.Error) != want || w.At.Before(o.StartedAt) || w.Signal != nil && w.ExitCode != nil {
				issues.addf("the Wait of %s returned %q at %s, after its start at %s, which is not %q", o.InstanceID, deref(w.Error), w.At, o.StartedAt, want)
			}
		}
		names := make([]string, 0, len(o.Streams))
		for _, s := range o.Streams {
			names = append(names, s.Stream)
			var length int64
			for i, part := range s.Parts {
				if part.Index != i || part.Offset != length || part.Object != fmt.Sprintf("output/%s/%s-%d", o.InstanceID, s.Stream, i) || !sha256Pattern.MatchString(part.SHA256) {
					issues.addf("part %d of the %s of %s is %+v, which does not follow the part before it", i, s.Stream, o.InstanceID, part)
				}
				length += part.Length
			}
			if length != s.Bytes {
				issues.addf("the %s of %s holds %d bytes, and its parts %d", s.Stream, o.InstanceID, s.Bytes, length)
			}
		}
		if !slices.Equal(names, []string{"stdout", "stderr"}) {
			issues.addf("the output of %s holds the streams %v, not stdout and stderr", o.InstanceID, names)
		}
	}
	return issues
}

func (in *JudgeInput) artifactIssues(ctx context.Context) []string {
	var issues issueList
	for _, a := range in.Record.Execution.Artifacts {
		if _, err := in.citedObject(ctx, &a.ObjectRef); err != nil {
			issues.addf("the artifact %s: %v", a.Path, err)
		}
	}
	return issues
}

func (v *judgeView) endIssues() []string {
	var issues issueList
	rec := v.rec
	if !rec.LoadOffered {
		issues.addf("the record says that the run offered no load")
	}
	for _, failure := range rec.Failures {
		issues.addf("the attempt failed: %s: %s", failure.Kind, failure.Detail)
	}
	if x := rec.Execution; len(x.MissingArtifacts) > 0 || len(x.Artifacts) < len(jobServers) {
		issues.addf("the attempt stored %d artifacts, without %v, fewer than one log of each of %d servers", len(x.Artifacts), x.MissingArtifacts, len(jobServers))
	} else {
		for i, server := range jobServers {
			if a := x.Artifacts[i]; a.Path != server+".log" || a.Object != "artifacts/"+a.Path || a.Bytes == 0 {
				issues.addf("artifact %d is %q in %q of %d bytes, not the log of %s", i, a.Path, a.Object, a.Bytes, server)
			}
		}
	}
	for i, part := range rec.EventParts {
		if part.Object != fmt.Sprintf("events-%d.jsonl", i) || part.Bytes == 0 {
			issues.addf("event part %d is %q of %d bytes, which does not follow the part before it", i, part.Object, part.Bytes)
		}
	}
	named := map[string]bool{}
	for _, f := range rec.Finalizers {
		if named[f.Name] {
			issues.addf("the record holds two results of finalizer %s", f.Name)
		}
		named[f.Name] = true
		if f.Name != coreEvidenceName {
			continue
		}
		counted := map[string]any{"builds": float64(len(rec.Builds)), "event_parts": float64(len(rec.EventParts)), "process_outputs": float64(len(rec.ProcessOutput)), "problems": []any{}}
		if f.Observer != ObserverCore || !reflect.DeepEqual(f.Record, counted) {
			issues.addf("the finalizer %s of %s counted %v, and the record holds %v", f.Name, f.Observer, f.Record, counted)
		}
	}
	if !named[coreEvidenceName] {
		issues.addf("the record holds no result of finalizer %s", coreEvidenceName)
	}
	f, a := rec.Finalization, rec.Attempt
	if f == nil || f.WorkloadCutAt == nil || f.StopStartedAt == nil || f.CompletedAt == nil {
		issues.addf("the record holds no whole finalization")
		return issues
	}
	steps, ordered := make([]string, 0, len(f.Order)), true
	for i, step := range f.Order {
		steps = append(steps, step.Step)
		ordered = ordered && (i == 0 || !step.At.Before(f.Order[i-1].At))
	}
	if !slices.Equal(steps, finalizationOrder) {
		issues.addf("the finalization ran the steps %v, not %v", steps, finalizationOrder)
		return issues
	}
	if !ordered || !f.Order[0].At.Equal(*f.WorkloadCutAt) || !f.Order[1].At.Equal(*f.StopStartedAt) || !f.Order[len(f.Order)-1].At.Equal(*f.CompletedAt) {
		issues.addf("the finalization's steps %v do not follow each other from its cut at %s and its stop at %s to its end at %s", f.Order, *f.WorkloadCutAt, *f.StopStartedAt, *f.CompletedAt)
	}
	if bound := DefaultFinalizationBound; f.BoundS != bound.Seconds() || f.CompletedAt.Sub(*f.WorkloadCutAt) > bound {
		issues.addf("the finalization took %s of a bound of %gs, not at most %s", f.CompletedAt.Sub(*f.WorkloadCutAt), f.BoundS, bound)
	}
	if last := a.EndedAt.Sub(*f.CompletedAt); a.StartedAt.IsZero() || last < 0 || last > recordedAfterSlack || !a.EndedAt.Before(a.DeadlineAt) ||
		slices.ContainsFunc(v.programs, func(p jvProgram) bool { return p.StartedAt.Before(a.StartedAt) }) {
		issues.addf("the attempt ran from %s to %s, before its deadline at %s, which does not hold its programs and its finalization", a.StartedAt, a.EndedAt, a.DeadlineAt)
	}
	return issues
}

type endStop struct {
	Outcome     string         `json:"outcome"`
	Error       *string        `json:"error"`
	AtS         float64        `json:"at_s"`
	Phase       *string        `json:"phase"`
	Params      map[string]any `json:"params"`
	NotRunRoute *string        `json:"not_run_route"`
	StartedAt   time.Time      `json:"started_at"`
	EndedAt     *time.Time     `json:"ended_at"`
	Evidence    evidenceList   `json:"evidence"`
	Listeners   []struct {
		InstanceID string    `json:"instance_id"`
		SIGTERMAt  time.Time `json:"sigterm_at"`
	} `json:"listeners"`
}

func (v *judgeView) endStopIssues() []string {
	var issues issueList
	var events struct {
		Stops []endStop `json:"run_end_stop"`
	}
	if err := json.Unmarshal(v.rec.LoadSections.Events, &events); err != nil || len(events.Stops) != 1 {
		issues.addf("the record holds %d stops of the run's listeners at its end, not one (%v)", len(events.Stops), err)
		return issues
	}
	stop, f := events.Stops[0], v.rec.Finalization
	if stop.Outcome != "made" || stop.Error != nil || stop.AtS != 0 || stop.Phase != nil || len(stop.Params) > 0 || stop.NotRunRoute != nil || stop.EndedAt == nil {
		issues.addf("the stop of the run's listeners at its end reads %s (%s) in phase %q at %gs", stop.Outcome, deref(stop.Error), deref(stop.Phase), stop.AtS)
		return issues
	}
	if f != nil && f.WorkloadCutAt != nil && f.StopStartedAt != nil && (stop.StartedAt.Before(f.WorkloadCutAt.Add(-recordedAfterSlack)) || stop.EndedAt.Before(stop.StartedAt) || stop.EndedAt.After(*f.StopStartedAt)) {
		issues.addf("the stop of the run's listeners ran from %s to %s, not between the cut of the load at %s and the finalization's stop at %s", stop.StartedAt, *stop.EndedAt, *f.WorkloadCutAt, *f.StopStartedAt)
	}
	kinds := make([]string, 0, len(stop.Evidence))
	for _, e := range stop.Evidence {
		kinds = append(kinds, e.Kind)
		if e.Object != nil || e.At.Before(stop.StartedAt) || e.At.After(*stop.EndedAt) {
			issues.addf("the evidence %s of the stop at the run's end is of %s, outside of it", e.Kind, e.At)
		}
	}
	owed := make([]string, len(stop.Listeners), len(stop.Listeners)+2)
	for i := range owed {
		owed[i] = "process_wait"
	}
	if owed = append(owed, "registration_transcripts", "recipient_transcripts"); !slices.Equal(kinds, owed) {
		issues.addf("the stop of %d listeners at the run's end holds the evidence %v, not %v", len(stop.Listeners), kinds, owed)
		return issues
	}
	for _, e := range stop.Evidence[len(stop.Listeners):] {
		if e.Detail != "[]" {
			issues.addf("the stop at the run's end holds %s of its own, and it asks for none", e.Kind)
		}
	}
	stopped := map[string]bool{}
	for i, l := range stop.Listeners {
		o := v.output(programListener, l.InstanceID)
		if o == nil || o.WaitResult == nil || stopped[l.InstanceID] {
			issues.addf("the run's end stops the listener %s, whose output the record does not hold, or twice", l.InstanceID)
			continue
		}
		stopped[l.InstanceID] = true
		var wait struct {
			InstanceID string `json:"instance_id"`
			ExitCode   *int   `json:"exit_code"`
			Signal     string `json:"signal"`
			StdoutEOF  bool   `json:"stdout_eof"`
			StderrEOF  bool   `json:"stderr_eof"`
		}
		w := o.WaitResult
		err := json.Unmarshal([]byte(stop.Evidence[i].Detail), &wait)
		if err != nil || !restated(stop.Evidence[i].Detail, wait) || wait.InstanceID != l.InstanceID || !reflect.DeepEqual(wait.ExitCode, w.ExitCode) || wait.Signal != deref(w.Signal) || !wait.StdoutEOF || !wait.StderrEOF {
			issues.addf("the stop of %s at the run's end shows the Wait %s, and its output another", l.InstanceID, stop.Evidence[i].Detail)
		}
		if l.SIGTERMAt.Before(stop.StartedAt) || w.At.Before(l.SIGTERMAt) || stop.Evidence[i].At.Before(w.At) {
			issues.addf("%s got its SIGTERM at %s and ended at %s, outside of the stop from %s", l.InstanceID, l.SIGTERMAt, w.At, stop.StartedAt)
		}
	}
	for _, p := range v.programs {
		if p.Program == programListener && p.Measured && p.EndedAt != nil && p.EndedAt.After(stop.StartedAt) && !stopped[p.InstanceID] {
			issues.addf("the listener %s ended at %s, after the stop at the run's end began, which does not name it", p.InstanceID, *p.EndedAt)
		}
	}
	return issues
}

func (v *judgeView) evaluatorIssues() []string {
	var issues issueList
	e, h := v.evaluator, v.rec.Harness
	intervals := EvaluatorIntervals{ProbeScrapeS: probeScrapeInterval.Seconds(), ListenerScrapeS: listenerScrapeInterval.Seconds(), DispatchScrapeS: dispatchScrapeInterval.Seconds(),
		EvaluationS: evaluationInterval.Seconds(), AlertReadS: alertReadInterval.Seconds()}
	if e.Intervals != intervals {
		issues.addf("the evaluator ran at the intervals %+v, not %+v", e.Intervals, intervals)
	}
	if h.Prometheus == nil || e.PrometheusVersion == "" || h.Prometheus.Version != e.PrometheusVersion || !sha256Pattern.MatchString(h.Prometheus.ArchiveSHA256) {
		issues.addf("the evaluator ran Prometheus %q, and the harness fetched %+v", e.PrometheusVersion, h.Prometheus)
	}
	if h.Rules == nil || h.Rules.Source != rulesSourcePath || h.Rules.Rendered != e.RulesRendered || e.RulesSource != rulesSourcePath || e.RulesCommitted != rulesCommittedPath || !strings.HasSuffix(e.RulesRendered, evaluatorRulesFile) {
		issues.addf("the evaluator loaded %q, rendered from %q beside %q, and the harness states %+v", e.RulesRendered, e.RulesSource, e.RulesCommitted, h.Rules)
	}
	if e.ReadFailures != 0 || len(e.ReadErrors) > 0 {
		issues.addf("%d reads of the evaluator's answers failed, %d of them listed", e.ReadFailures, len(e.ReadErrors))
	}
	instances, programOf := startedGenerations(v.run)
	owed := map[string]string{}
	for _, instance := range instances {
		_, generation := v.run.generation(programOf[instance], instance)
		owed[programOf[instance]+"-"+instance] = "http://" + generation.Address + metricsPath
	}
	seen := map[string]bool{}
	for _, target := range e.Targets {
		interval := listenerScrapeInterval
		if strings.HasPrefix(target.ScrapePool, programProbe+"-") {
			interval = probeScrapeInterval
		}
		if url, found := owed[target.ScrapePool]; !found || url != target.ScrapeURL || seen[target.ScrapePool] {
			issues.addf("the evaluator scraped %q of the pool %q, which is no program that the run file starts, or twice", target.ScrapeURL, target.ScrapePool)
		}
		seen[target.ScrapePool] = true
		if len(target.Scrapes) == 0 {
			issues.addf("the evaluator never scraped %s", target.ScrapePool)
		}
		for i, scrape := range target.Scrapes {
			if scrape.At.IsZero() || scrape.At.After(scrape.ReadAt) || (scrape.Health == "up") != (scrape.Error == "") || scrape.Health != "up" && scrape.Health != "down" ||
				i > 0 && (!scrape.At.After(target.Scrapes[i-1].At) || scrape.At.Sub(target.Scrapes[i-1].At).Seconds() > scrapeGapSlack*interval.Seconds()) {
				issues.addf("the scrape %d of %s reads %+v, which does not follow the scrape before it by its interval", i, target.ScrapePool, scrape)
			}
		}
	}
	for _, pool := range slices.Sorted(maps.Keys(owed)) {
		if !seen[pool] {
			issues.addf("the evaluator scraped no target of the pool %s, whose program the run file starts", pool)
		}
	}
	return append(issues, v.alertIssues()...)
}

func (v *judgeView) alertIssues() []string {
	var issues issueList
	e := v.evaluator
	var first time.Time
	for _, rule := range e.Rules {
		name := rule.Group + "/" + rule.Alert
		if rule.Status != ruleNotRun && (rule.Health != "ok" || rule.LastError != "" || len(rule.Transitions) == 0) {
			issues.addf("rule %s reads health %q (%s) after %d transitions", name, rule.Health, rule.LastError, len(rule.Transitions))
		}
		if rule.Status == ruleNotRun && (rule.Health != "" || len(rule.Transitions) > 0) {
			issues.addf("rule %s was not run, and reads health %q after %d transitions", name, rule.Health, len(rule.Transitions))
		}
		for i, t := range rule.Transitions {
			if first.IsZero() || t.ReadAt.Before(first) {
				first = t.ReadAt
			}
			if (t.At == nil) != (t.State == "unknown") || t.At != nil && (t.At.IsZero() || t.At.After(t.ReadAt)) || i > 0 && (t.ReadAt.Before(rule.Transitions[i-1].ReadAt) || t.State == rule.Transitions[i-1].State) {
				issues.addf("the transition %d of rule %s reads %+v, which does not follow the one before it", i, name, t)
			}
		}
	}
	issues = append(issues, v.activeAlertIssues()...)
	if f := v.rec.Finalization; f != nil && f.WorkloadCutAt != nil && !first.IsZero() {
		if due := f.WorkloadCutAt.Sub(first).Seconds() / alertReadInterval.Seconds(); relDiff(float64(e.Reads), due) > evaluatorReadSlack && relDiff(float64(e.Reads)-1, due) > evaluatorReadSlack {
			issues.addf("the evaluator read its rules and alerts %d times, and its run asks for %.0f", e.Reads, due)
		}
	}
	for _, m := range e.MetricsAtStart {
		if m.ReadAt.IsZero() || !first.IsZero() && m.ReadAt.After(first) {
			issues.addf("the /metrics answer of %s from the run's start is of %s, after the evaluator's first read", m.InstanceID, m.ReadAt)
		}
	}
	return issues
}

var alertLevels = map[string]int{"pending": 1, "firing": 2}

// activeAlertIssues holds each alert to the states of its rule, and each rise of a rule to an alert
// that the same read saw rise.
func (v *judgeView) activeAlertIssues() []string {
	var issues issueList
	rules, rose := map[string][]RuleTransition{}, map[string]bool{}
	for _, rule := range v.evaluator.Rules {
		rules[rule.Alert] = append(rules[rule.Alert], rule.Transitions...)
	}
	levelAt := func(name string, at time.Time) int {
		level := 0
		for _, t := range rules[name] {
			if !t.ReadAt.After(at) {
				level = alertLevels[t.State]
			}
		}
		return level
	}
	for i, alert := range v.evaluator.Alerts {
		if slices.ContainsFunc(v.evaluator.Alerts[:i], func(a ActiveAlert) bool {
			return a.ActiveAt.Equal(alert.ActiveAt) && maps.Equal(a.Labels, alert.Labels)
		}) {
			issues.addf("the alert %v that was active from %s is listed twice", alert.Labels, alert.ActiveAt)
		}
		name, last := alert.Labels["alertname"], AlertStateRead{}
		for _, state := range alert.States {
			if level := alertLevels[state.State]; level == 0 || level > levelAt(name, state.ReadAt) || state.State == last.State || !state.ReadAt.After(last.ReadAt) {
				issues.addf("an alert %v was %s at %s, after it was %q at %s, and its rule was not", alert.Labels, state.State, state.ReadAt, last.State, last.ReadAt)
			}
			rose[name+" "+state.State+" "+state.ReadAt.Format(time.RFC3339Nano)], last = true, state
		}
		if len(alert.States) == 0 {
			issues.addf("an alert %v was in no state", alert.Labels)
			continue
		}
		if seen := alert.States[0].ReadAt; alert.ActiveAt.After(seen) || seen.Sub(alert.ActiveAt) > evaluationInterval+2*alertReadInterval {
			issues.addf("an alert %v was active from %s, and first read at %s", alert.Labels, alert.ActiveAt, seen)
		}
		if alert.LastReadAt.Before(last.ReadAt) || alert.LastReadAt.After(v.rec.Attempt.EndedAt) || levelAt(name, alert.LastReadAt) < alertLevels[last.State] {
			issues.addf("an alert %v was %s at %s and last read at %s, when its rule was not", alert.Labels, last.State, last.ReadAt, alert.LastReadAt)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		level := 0
		for _, t := range rules[name] {
			if at := alertLevels[t.State]; at > level && !rose[name+" "+t.State+" "+t.ReadAt.Format(time.RFC3339Nano)] {
				issues.addf("rule %s was %s at %s, and no alert of it", name, t.State, t.ReadAt)
			}
			level = alertLevels[t.State]
		}
	}
	return issues
}

func (v *judgeView) unscheduledIssues() []string {
	var issues issueList
	for _, p := range v.phases {
		i := slices.IndexFunc(v.run.Run.Phases, func(phase RunPhase) bool { return phase.Name == p.Name })
		if i < 0 || len(v.run.Run.Phases[i].Steps) > 0 && len(v.run.Run.Phases[i].Events) > 0 {
			continue
		}
		var events []string
		for _, e := range v.run.Run.Phases[i].Events {
			events = append(events, e.Event)
		}
		fault := ""
		if f := v.run.Run.Phases[i].Fault; f != nil {
			fault, events = f.Fault, append(events, f.Fault)
		}
		if !slices.Equal(slices.Sorted(slices.Values(p.Events)), slices.Sorted(slices.Values(events))) || deref(p.Fault) != fault {
			issues.addf("phase %s names the events %v and the fault %q, and its run file %v and %q", p.Name, p.Events, deref(p.Fault), events, fault)
		}
	}
	scheduled := map[string]bool{"run_end_stop": true}
	planted := map[string]bool{}
	for _, p := range v.run.Run.Phases {
		for _, e := range p.Events {
			scheduled[e.Event] = true
		}
		if p.Fault != nil {
			planted[p.Fault.Fault] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.events)) {
		if !scheduled[name] {
			issues.addf("the record holds the event %s, which its run file does not schedule", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.drives)) {
		if !scheduled[name] {
			issues.addf("the record holds the drive %s, which its run file does not schedule", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.faults)) {
		if !planted[name] {
			issues.addf("the record holds the fault %s, which its run file does not plant", name)
		}
	}
	return issues
}

func (v *judgeView) phaseTimeIssues() []string {
	var issues issueList
	before := v.rec.Attempt.StartedAt
	for _, p := range v.phases {
		times := []time.Time{before, p.PreparedAt, p.StartedAt, p.RampEndAt, p.EndedAt}
		if p.SettledAt != nil {
			times = append(times, *p.SettledAt)
		}
		times = append(times, p.ComparisonCutAt)
		if !slices.IsSortedFunc(times, time.Time.Compare) || p.PreparedAt.IsZero() || p.SettledAt != nil && p.SettledAt.Sub(p.EndedAt) > v.run.Settle+settleLead {
			issues.addf("the times of phase %s do not follow each other from its preparation at %s to its cut at %s, with its settle in %s", p.Name, p.PreparedAt, p.ComparisonCutAt, v.run.Settle)
		}
		before = p.ComparisonCutAt
	}
	for i, s := range v.steps[:min(len(v.steps), len(v.phases))] {
		if s.StartedAt.Before(v.phases[i].EndedAt) || i+1 < len(v.phases) && s.EndedAt.After(v.phases[i+1].PreparedAt) {
			issues.addf("%s was read from %s to %s, and not between its phase and the next", stepName(s), s.StartedAt, s.EndedAt)
		}
		if s.EndedAt.After(before) {
			before = s.EndedAt
		}
	}
	if f := v.rec.Finalization; f != nil && f.WorkloadCutAt != nil && len(v.phases) > 0 && before.After(f.WorkloadCutAt.Add(recordedAfterSlack)) {
		issues.addf("the last phase and its reads ended at %s, after the run's load at %s", before, *f.WorkloadCutAt)
	}
	return issues
}

// readFailureIssues holds the failures that a step lists of its reads to the reads themselves: one for
// each that did not complete, in its words, and one where they took longer than five seconds.
func readFailureIssues(s StepRecord) []string {
	issues := issueList(repeatedFailures(stepName(s), s.Failures))
	var owed []string
	for i := range s.Servers {
		for _, read := range stepReads(&s.Servers[i]) {
			if read.StartedAt.Before(s.StartedAt) || read.StartedAt.After(s.EndedAt) {
				issues.addf("%s has a read of %s from %s, outside of its own time from %s to %s", stepName(s), s.Servers[i].Server, read.StartedAt, s.StartedAt, s.EndedAt)
			}
			if read.CompletedAt == nil || read.Error != nil {
				owed = append(owed, cmp.Or(deref(read.Error), "missing required read"))
			}
		}
		if len(s.Servers[i].JSZPages) == 0 {
			owed = append(owed, "missing jsz account pages")
		}
	}
	if span := deref(s.Collection.SpanS); span > stepReadSpan.Seconds() {
		owed = append(owed, fmt.Sprintf("required read span is %.6fs, above 5s", span))
	}
	left := slices.DeleteFunc(slices.Clone(s.Failures), func(f FailureRecord) bool { return strings.HasPrefix(f.Kind, "audit-") })
	for _, words := range owed {
		at := slices.IndexFunc(left, func(f FailureRecord) bool { return f.Kind == "step_read" && strings.Contains(f.Detail, words) })
		if at < 0 {
			issues.addf("%s lists no failure of its reads for %q", stepName(s), words)
			continue
		}
		left = slices.Delete(left, at, at+1)
	}
	for _, f := range left {
		issues.addf("%s lists the failure %s that none of its reads shows: %s", stepName(s), f.Kind, clipMessage([]byte(f.Detail)))
	}
	return issues
}

func (in *JudgeInput) measureIssues(v *judgeView) []string {
	var issues issueList
	excusing := slices.ContainsFunc(v.run.Builds, func(b BuildSpec) bool { return b.Drive == "" && b.BeforeCounters })
	planned := owedSteps(v.run)
	for i, p := range v.phases {
		if p.Load == nil || i >= len(planned) {
			continue
		}
		step, partly := planned[i], excusing || planned[i].phase.ReplayRatePerS != nil
		scheduled := cached(in.cache, "scheduled families", inputOf(step.profile.Version, step.profile.Axes, v.run.Run.Seed, step.ramp, step.duration, step.phase.ReplayRatePerS, excusing), func() map[string]FamilyStores {
			return step.scheduledFamilies(v.run.Run.Seed, excusing)
		})
		for _, family := range slices.Sorted(maps.Keys(p.Load.StoredByFamily)) {
			f := p.Load.StoredByFamily[family]
			_, profiled := step.profile.Axes.StoredPerSByFamily.Value[family]
			switch want := scheduled[family]; {
			case f.Excused != 0 && !excusing:
				issues.addf("phase %s excuses %g of the family %s, and no build of its run may leave a message out", p.Name, f.Excused, family)
			case !profiled && f.Profile != 0:
				issues.addf("phase %s sets the family %s beside %g messages of its profile, which has none of it", p.Name, family, f.Profile)
			case partly && scheduled != nil && (f.Excused != want.Excused || relDiff(f.Profile, want.Profile) > 1e-9):
				issues.addf("phase %s sets the family %s beside %g messages and excuses %g, and its schedule %g and %g", p.Name, family, f.Profile, f.Excused, want.Profile, want.Excused)
			}
		}
		if s := p.Sessions; (s.Dropped > 0) != (s.DropsStartedAt != nil) || (s.Dropped > 0) != (s.DropsEndedAt != nil) {
			issues.addf("phase %s dropped %d sessions, and the times of its drops say otherwise", p.Name, s.Dropped)
		}
		if s := p.Sessions; s.DropsStartedAt != nil && s.DropsEndedAt != nil {
			var stops []StopTranscript
			before := v.rec.Attempt.StartedAt
			if i > 0 {
				before = v.phases[i-1].ComparisonCutAt
			}
			err := json.Unmarshal(p.Stops, &stops)
			dropped := countOf(stops, func(stop StopTranscript) bool {
				return !stop.StartedAt.Before(*s.DropsStartedAt) && !stop.Delete.AnsweredAt.After(*s.DropsEndedAt)
			})
			if err != nil || dropped != s.Dropped || s.DropsStartedAt.Before(before) || s.DropsEndedAt.After(p.PreparedAt) {
				issues.addf("phase %s dropped %d sessions from %s to %s, and its stops show %d of them, after the phase before at %s and before its own preparation at %s", p.Name, s.Dropped, s.DropsStartedAt, s.DropsEndedAt, dropped, before, p.PreparedAt)
			}
		}
	}
	owed := slices.Sorted(slices.Values(clusterAccounts(v.run)))
	for _, s := range v.steps {
		issues = append(issues, readFailureIssues(s)...)
		if s.IncludingAuditAdvisories != (v.audit != nil) {
			issues.addf("%s says %v that it holds the audit's advisories", stepName(s), s.IncludingAuditAdvisories)
		}
		for _, sv := range s.Servers {
			var accounts []string
			for _, a := range sv.AdvisorySubscribers {
				accounts = append(accounts, a.Account)
			}
			if slices.Sort(accounts); !slices.Equal(accounts, owed) {
				issues.addf("%s read the audit subscribers of the accounts %v on server %s, and the cluster has %v", stepName(s), accounts, sv.Server, owed)
			}
		}
	}
	if v.evaluator == nil {
		return issues
	}
	late := func(at, read time.Time) bool { return read.Before(at) || read.Sub(at) > 2*alertReadInterval }
	for _, target := range v.evaluator.Targets {
		if n := countOf(target.Scrapes, func(s TargetScrape) bool { return late(s.At, s.ReadAt) }); n > 0 {
			issues.addf("%d scrapes of %s were read before they ran, or more than %s after", n, target.ScrapeURL, 2*alertReadInterval)
		}
	}
	for _, rule := range v.evaluator.Rules {
		if n := countOf(rule.Transitions, func(t RuleTransition) bool { return t.At != nil && late(*t.At, t.ReadAt) }); n > 0 {
			issues.addf("%d states of rule %s/%s were read before they began, or more than %s after", n, rule.Group, rule.Alert, 2*alertReadInterval)
		}
	}
	return issues
}

func (v *judgeView) serviceConsumerIssues() []string {
	var issues issueList
	for _, p := range v.phases {
		s := p.ServiceConsumers
		if !s.From.Equal(p.RampEndAt) || !s.Until.Equal(p.EndedAt) || p.Counts != nil && s.Stored != p.Counts.Stored {
			issues.addf("phase %s compares its service consumers with %d stored messages from %s to %s, which is not its measured window", p.Name, s.Stored, s.From, s.Until)
		}
		for _, c := range s.Consumers {
			told := c.Eligible
			for _, n := range c.Excluded {
				told += n
			}
			if told != s.Stored || c.Name == "" || c.Samples < 1 || c.FirstReadAt.Before(s.From) || c.LastReadAt.Before(c.FirstReadAt) || c.LastReadAt.After(s.Until) {
				issues.addf("phase %s read its service consumer %s %d times from %s to %s and says of %d of its %d stored messages if it takes them", p.Name, c.Name, c.Samples, c.FirstReadAt, c.LastReadAt, told, s.Stored)
			}
		}
	}
	return issues
}

type askedFollow struct {
	session string
	at      int64
}

type followTranscripts struct {
	registered map[askedFollow]RegistrationTranscript
	stops      []StopTranscript
}

func (p jvPhase) followTranscripts() followTranscripts {
	read := followTranscripts{registered: map[askedFollow]RegistrationTranscript{}}
	registrations, _, err := p.transcripts()
	if errors.Join(err, json.Unmarshal(p.Stops, &read.stops)) != nil {
		return read
	}
	for _, r := range registrations {
		read.registered[askedFollow{r.SessionID, r.SentAt.UnixNano()}] = r
	}
	return read
}

func (in *JudgeInput) followIssues(ctx context.Context, v *judgeView) []string {
	var issues issueList
	if v.changes == nil {
		return issues
	}
	registered, stopped, clients := map[askedFollow]RegistrationTranscript{}, map[askedFollow]StopTranscript{}, map[string]map[string]bool{}
	wrong := sessionFaults{}
	for _, p := range v.phases {
		read := cached(in.cache, "follows", slices.Concat(p.Registrations, p.Stops), func() followTranscripts { return p.followTranscripts() })
		maps.Copy(registered, read.registered)
		for _, r := range read.registered {
			if clients[r.SessionID] == nil {
				clients[r.SessionID] = map[string]bool{}
			}
			clients[r.SessionID][r.ClientInstanceID] = true
		}
		for _, s := range read.stops {
			key := askedFollow{s.SessionID, s.Delete.AnsweredAt.UnixNano()}
			_, twice := stopped[key]
			wrong.note(twice, "stops that stand in it twice", s.SessionID, s.StartedAt)
			wrong.note(!clients[s.SessionID][s.ClientInstanceID], "stops by a client that never registered its session", s.SessionID, s.StartedAt)
			stopped[key] = s
		}
	}
	v.noteTopics(registered, in.eventRows(ctx).failed, wrong)
	for _, c := range v.changes.Follows {
		key, shown := askedFollow{c.SessionID, c.AskedAt.UnixNano()}, true
		switch c.Change {
		case ChangeFollow:
			r, held := registered[key]
			shown = held && slices.Equal(r.Topics, c.Topics) && (c.AnsweredAt == nil) == (r.Status != http.StatusOK) && (c.AnsweredAt == nil || c.AnsweredAt.Equal(r.At))
			delete(registered, key)
		case ChangeStop:
			if shown = c.AnsweredAt != nil && len(c.Topics) == 0; shown {
				key.at = c.AnsweredAt.UnixNano()
				s, held := stopped[key]
				shown = held && !c.AskedAt.Before(s.StartedAt) && !c.AskedAt.After(*c.AnsweredAt)
				delete(stopped, key)
			}
		}
		wrong.note(!shown, "changes of what a session follows that no transcript of the session shows, or that stand in it twice", c.SessionID, c.AskedAt)
	}
	for _, stop := range stopped {
		wrong.note(stop.Delete.Status == http.StatusOK, "stops that ended no following", stop.SessionID, stop.StartedAt)
	}
	away, made := map[string]SessionAbsence{}, v.madeAbsences()
	for _, a := range v.changes.Absences {
		last, twice := away[a.SessionID]
		wrong.note(!slices.ContainsFunc(made[a.SessionID], func(m span) bool { return !a.From.Before(m.from) && !a.From.After(m.until) }),
			"absences that no event and no planted fault made", a.SessionID, a.From)
		wrong.note(clients[a.SessionID] == nil, "absences of a session that never registered", a.SessionID, a.From)
		wrong.note(a.From.Before(v.rec.Attempt.StartedAt) || a.From.After(v.rec.Attempt.EndedAt) || a.Until != nil && !a.From.Before(*a.Until), "absences that are no time of the attempt", a.SessionID, a.From)
		wrong.note(twice && (last.Until == nil || a.From.Before(*last.Until)), "absences that begin in another of their session", a.SessionID, a.From)
		away[a.SessionID] = a
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("the record holds %d %s, the first of %s", wrong[what].count, what, wrong[what].first)
	}
	return issues
}

type span struct{ from, until time.Time }

// madeAbsences are the times at which the run took each session away, by the evidence of what took it:
// absent_recipients until it stored the session's message, revoke_credential as it began the
// session's reload, count_at_send until it was armed, and role_transfer_unread_mail until its first send.
func (v *judgeView) madeAbsences() map[string][]span {
	made := map[string][]span{}
	for _, e := range v.events["absent_recipients"] {
		var stored []PathMessage
		_ = e.Evidence.read("messages_stored", &stored)
		for _, m := range stored {
			made[m.SessionID] = append(made[m.SessionID], span{e.StartedAt, m.Stored.StoredAt})
		}
	}
	for _, e := range v.events["revoke_credential"] {
		var revoked []R3RevokedSession
		_ = json.Unmarshal(e.Sessions, &revoked)
		for i, reload := range e.Reloads[:min(len(e.Reloads), len(revoked))] {
			made[revoked[i].SessionID] = append(made[revoked[i].SessionID], span{reload.StartedAt.Add(-callReadWithin), reload.StartedAt})
		}
	}
	for _, f := range v.faults["count_at_send"] {
		var absent []string
		if f.Evidence.read("absent_sessions", &absent) != nil || f.Boundaries.ArmedAt == nil {
			continue
		}
		for _, session := range absent {
			made[session] = append(made[session], span{f.StartedAt, *f.Boundaries.ArmedAt})
		}
	}
	for _, f := range v.faults["role_transfer_unread_mail"] {
		var act StoreFaultAct
		if f.Evidence.read("fault_act", &act) == nil && len(act.Sends) > 0 {
			made[act.Target] = append(made[act.Target], span{act.ActedAt, act.Sends[0].At})
		}
	}
	return made
}

type readTranscripts struct {
	issues     issueList
	streams    map[string]bool
	sessions   int
	ready      int                   // those that registered by the start of the phase's clock
	clients    map[sessionClient]int // the starts of the consumer of each
	stops      map[sessionClient]stopSpan
	keepAlives int
	delivered  StreamReads
	again      int // the receipts numbered 1 that were not their session's first of the message
	reloaded   int // the receipts of a later delivery that a reload of the harness kept the earlier ones from
}

type sessionClient struct{ session, instance string }

type clientStartedAt struct {
	sessionClient
	start uint64
}

type stopSpan struct{ asked, answered time.Time }

type programSpan struct{ Started, Ended time.Time }

func (s programSpan) holds(at time.Time) bool { return !at.Before(s.Started) && !at.After(s.Ended) }

var namelessInboxBuilds = []string{"5f3d552e3706edee7885b891890dc17c03e8090e", "a5fdab4c2282fe94a35a5b09304b8336464ac9b6"}

func (v *judgeView) namelessInboxListeners() []programSpan {
	var spans []programSpan
	for _, p := range v.programs {
		if p.Program != programListener || p.Drive == "" || p.EndedAt == nil {
			continue
		}
		if build, _ := buildFor(v.run.Builds, p.Program, p.Drive); slices.Contains(namelessInboxBuilds, build.revision()) {
			spans = append(spans, programSpan{p.StartedAt, *p.EndedAt})
		}
	}
	return spans
}

// readTranscripts reads the transcripts of each phase once for a judgement.
func (in *JudgeInput) readTranscripts(v *judgeView) []readTranscripts {
	if in.transcripts != nil {
		return in.transcripts
	}
	addresses := map[string]string{}
	for _, p := range v.programs {
		if p.Program == programListener {
			addresses[p.InstanceID] = p.Address
		}
	}
	plugins, _ := sessionPlugins(v.run.Run.Knobs[sessionPluginsKnob])
	nameless, reloads := v.namelessInboxListeners(), v.reloads()
	in.transcripts = make([]readTranscripts, len(v.phases))
	for i, p := range v.phases {
		in.transcripts[i] = cached(in.cache, "transcripts", slices.Concat(inputOf(addresses, plugins, nameless, reloads, p.PhaseMeasures), p.StoredRows, p.Registrations, p.Frames, p.Stops), func() readTranscripts {
			return p.readTranscripts(addresses, plugins, nameless, reloads)
		})
	}
	return in.transcripts
}

// reloads are the harness's own reloads of the servers' authorization, which cut calls of a listener off.
func (v *judgeView) reloads() []HarnessReload {
	var all []HarnessReload
	for _, name := range slices.Sorted(maps.Keys(v.events)) {
		for _, e := range v.events[name] {
			all = append(all, e.Reloads...)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.drives)) {
		for _, d := range v.drives[name] {
			all = append(all, d.Reloads...)
		}
	}
	return all
}

// reloadedReceipts names the phases in which a session received a message only at a later delivery,
// since the harness reloaded the servers' authorization while the message was on its way.
func (in *JudgeInput) reloadedReceipts(v *judgeView) string {
	var said []string
	for i, read := range in.readTranscripts(v) {
		if read.reloaded > 0 {
			said = append(said, fmt.Sprintf("%d in %s", read.reloaded, stepKey(v.phases[i].Name, deref(v.phases[i].Step))))
		}
	}
	if len(said) == 0 {
		return ""
	}
	return "; receipts that came at a later delivery beside a reload of the harness: " + strings.Join(said, ", ")
}

func (in *JudgeInput) transcriptIssues(ctx context.Context, v *judgeView) []string {
	var issues issueList
	if _, err := sessionPlugins(v.run.Run.Knobs[sessionPluginsKnob]); err != nil {
		issues.addf("the run file's plugins do not read: %v", err)
	}
	refused := v.refusedKeptFrames()
	streams, clients, stops := map[string]bool{}, map[sessionClient]bool{}, map[sessionClient]stopSpan{}
	var before stepSessions
	for i, p := range v.phases {
		read := in.readTranscripts(v)[i]
		issues = append(issues, read.issues...)
		for _, m := range p.StoredMessages {
			if m.Unreadable && !refused[m.StreamSeq] {
				issues.addf("phase %s calls message %d on %s unreadable, and no listener's line refuses it", p.Name, m.StreamSeq, m.Subject)
			}
		}
		maps.Copy(streams, read.streams)
		for client := range read.clients {
			clients[client] = true
		}
		maps.Copy(stops, read.stops)
		issues = append(issues, p.streamReadIssues(read, p.sessionConsumers(read.clients, clients, stops))...)
		s := p.Sessions
		if s.Carried+s.Dropped != before.Carried+before.Started && (i == 0 || v.phases[i-1].undisturbed()) || s.Started > read.sessions || read.sessions > s.Started+s.Carried && p.undisturbed() || s.Carried == 0 && s.Started != read.ready {
			issues.addf("phase %s started %d sessions beside %d carried and %d dropped, after a phase that had %d, and %d registered in it, %d of them before its clock", p.Name, s.Started, s.Carried, s.Dropped, before.Carried+before.Started, read.sessions, read.ready)
		}
		before = s
		if offered := offeredOf(p); offered.err == nil && math.Abs(offered.measures.KeepAlivesPerS*p.EndedAt.Sub(p.RampEndAt).Seconds()-float64(read.keepAlives)) > 0.01 {
			issues.addf("phase %s offered %g keep-alives a second, and its transcripts hold %d", p.Name, offered.measures.KeepAlivesPerS, read.keepAlives)
		}
		issues = append(issues, p.offeredRegistrationIssues()...)
	}
	if len(streams) > 1 {
		issues.addf("the transcripts name the streams %v, and nothing replaced the run's one", slices.Sorted(maps.Keys(streams)))
	} else if id, err := in.storedStreamID(ctx, v); err != nil || !streams[id] {
		issues.addf("the transcripts name the stream %v, and the stored /jsz answers %q: %v", slices.Sorted(maps.Keys(streams)), id, err)
	}
	return append(issues, v.copyOfIssues()...)
}

// copyOfIssues holds each message on a kept lane to the one that it is a copy of, by the role, the
// id and the sender that both have.
func (v *judgeView) copyOfIssues() []string {
	var issues issueList
	originals, first := map[uint64]StoredMessage{}, map[roleMessage]uint64{}
	for _, p := range v.phases {
		for _, m := range p.StoredMessages {
			if m.CopyOf != 0 {
				originals[m.CopyOf] = StoredMessage{}
			}
		}
	}
	for _, p := range v.phases {
		for _, m := range p.StoredMessages {
			if _, copied := originals[m.StreamSeq]; copied {
				originals[m.StreamSeq] = m
			}
			if original := originals[m.CopyOf]; m.CopyOf != 0 && (original.StreamSeq == 0 || original.EventID != m.EventID || original.Role != m.Role || original.SenderSession != m.SenderSession) {
				issues.addf("phase %s calls message %d on %s a copy of message %d, which is no earlier message of its role, id and sender", p.Name, m.StreamSeq, m.Subject, m.CopyOf)
			}
			if takeover := strings.HasPrefix(m.Subject, bus.TakeoverSubjectPrefix); m.EventID != "" && takeover {
				issues.addf("phase %s gives the takeover record %d the event id %s, and such a record has none", p.Name, m.StreamSeq, m.EventID)
			} else if m.EventID == "" && !takeover && !m.Control {
				issues.addf("phase %s holds the message %d of its load on %s with no event id", p.Name, m.StreamSeq, m.Subject)
			}
			role, _, kept := bus.ParseKeptRoleSubject(m.Subject)
			if kept && role != m.Role {
				issues.addf("phase %s holds message %d of the role %q on %s, the kept lane of another role", p.Name, m.StreamSeq, m.Role, m.Subject)
			}
			if m.Role == "" || m.EventID == "" {
				continue
			}
			key := roleMessage{m.Role, m.EventID}
			earlier, again := first[key]
			if kept && again && m.CopyOf == 0 {
				issues.addf("phase %s holds message %d on %s, which does not say that it is a copy of message %d", p.Name, m.StreamSeq, m.Subject, earlier)
			}
			if !again {
				first[key] = m.StreamSeq
			}
		}
	}
	return issues
}

// undisturbed is false beside an event that ends a session, a listener or a server: load can then be
// refused, and a delivery be lost, late or made again. A drive, a planted fault and the requests of an
// account without JetStream leave the load as it is.
func (p jvPhase) undisturbed() bool {
	return !slices.ContainsFunc(p.Events, func(name string) bool {
		return name != noJSRequestsEvent && slices.ContainsFunc(sideAEvents, func(e namedWaits) bool { return e.name == name })
	})
}

// registersMore is true where the phase's fault or drive registers a session beside the schedule.
func (p jvPhase) registersMore() bool {
	return slices.ContainsFunc(storeFaults, func(f namedWaits) bool { return f.name == deref(p.Fault) }) || slices.Contains(p.Events, "role_holder_kill")
}

// An event or a fault can keep a delivery from its session, or end a consumer between two reads.
const disturbedReads = 0.1

type readRange struct{ least, most int }

func (r readRange) holds(got int, slack float64) bool {
	return float64(got) >= float64(r.least)*(1-slack) && float64(got) <= float64(r.most)*(1+slack)
}

func (r readRange) String() string {
	switch r.most {
	case r.least:
		return strconv.Itoa(r.least)
	case math.MaxInt:
		return fmt.Sprintf("at least %d", r.least)
	}
	return fmt.Sprintf("%d to %d", r.least, r.most)
}

// sessionConsumers is how many session consumers the phase's consumer reads show. A consumer that
// ended before the ramp did is in none of them, and one that ended before the first read after the
// ramp may be in it or not. An event can make a session's consumer again, at a start of its own or at
// the same one, so beside an event the transcripts give no upper bound.
func (p jvPhase) sessionConsumers(registered map[sessionClient]int, all map[sessionClient]bool, stops map[sessionClient]stopSpan) readRange {
	first := p.EndedAt
	for _, c := range p.ServiceConsumers.Consumers {
		if c.FirstReadAt.Before(first) {
			first = c.FirstReadAt
		}
	}
	var shown readRange
	for client, starts := range registered {
		if stop, stopped := stops[client]; stopped && stop.asked.Before(first) {
			continue
		}
		if p.undisturbed() {
			starts = 1
		}
		shown.least += starts
	}
	if !p.undisturbed() {
		return readRange{shown.least, math.MaxInt}
	}
	for client := range all {
		if stop, stopped := stops[client]; !stopped || !stop.answered.Before(p.RampEndAt) {
			shown.most += max(1, registered[client]) // a listener that made the consumer again gave it another start
		}
	}
	return shown
}

func (p jvPhase) streamReadIssues(read readTranscripts, sessions readRange) []string {
	var issues issueList
	missed := len(p.LostDeliveries) + len(p.UndecidedDeliveries)
	taken := readRange{read.delivered.Deliveries - read.again, read.delivered.Deliveries + missed}
	slack := map[string]float64{}
	if len(p.Events) > 0 {
		slack[StreamReadSession] = disturbedReads
	}
	if !p.undisturbed() {
		slack[StreamReadListener], slack[StreamReadService], slack[StreamReadStandIn] = disturbedReads, disturbedReads, disturbedReads
		taken.most = math.MaxInt
	}
	consumers := map[string]readRange{StreamReadSession: sessions, StreamReadListener: {}, StreamReadService: {}, StreamReadStandIn: {}}
	deliveries := map[string]readRange{StreamReadSession: taken}
	for _, c := range p.ServiceConsumers.Consumers {
		if kind := serviceReadKind(c.Name, c.Durable); kind != "" {
			shown, first := consumers[kind], deliveries[kind]
			consumers[kind] = readRange{shown.least + 1, shown.most + 1}
			// stream_reads goes on after the last read of this comparison, until the phase has settled. A
			// new consumer can begin at messages that were stored before it, and a minute in which nobody
			// read the consumer's filter shows no message that it took. One that took no message is read
			// by nobody.
			more := 0
			if c.Eligible > 0 {
				more = c.Excluded[exclusionUnreadConsumer] + c.Excluded[exclusionCreatedAfterMessage] + c.Excluded[exclusionNoMinuteFilter]
			}
			deliveries[kind] = readRange{first.least + c.Eligible, first.most + c.Eligible + more}
		}
	}
	if got, want := p.StreamReads[StreamReadSession], read.delivered; p.undisturbed() {
		// A relay that starts again on the same consumer numbers what comes again from 1, and NATS
		// counts it as a second delivery. A message that its role's next holder took came to the relay of
		// a session that read nothing, which no transcript shows.
		if again := got.Redelivered - want.Redelivered; again < 0 || again > missed+read.again+len(p.RoleForwards) {
			issues.addf("phase %s holds %d second deliveries to sessions, and its transcripts %d", p.Name, got.Redelivered, want.Redelivered)
		}
		if got.Redelivered == 0 && got.Deliveries == want.Deliveries+missed && got.Bytes != want.Bytes+p.missedBytes() {
			issues.addf("phase %s holds %d bytes of deliveries to sessions, and its stored messages %d", p.Name, got.Bytes, want.Bytes+p.missedBytes())
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(consumers)) {
		got := p.StreamReads[kind]
		if !consumers[kind].holds(got.Consumers, slack[kind]) || !deliveries[kind].holds(got.Deliveries-got.Redelivered, slack[kind]) || got.Redelivered < 0 || (got.Deliveries == 0) != (got.Bytes == 0) {
			issues.addf("phase %s says that %d consumers of the kind %s took %d deliveries, %d of them second ones, of %d bytes, and its other parts show %v with %v first ones", p.Name, got.Consumers, kind, got.Deliveries, got.Redelivered, got.Bytes, consumers[kind], deliveries[kind])
		}
	}
	return issues
}

func (p jvPhase) missedBytes() uint64 {
	stored, sum := map[uint64]int{}, uint64(0)
	for _, m := range p.StoredMessages {
		stored[m.StreamSeq] = m.Bytes
	}
	for _, d := range slices.Concat(p.LostDeliveries, p.UndecidedDeliveries) {
		sum += uint64(stored[d.StreamSeq])
	}
	return sum
}

func (p jvPhase) readTranscripts(addresses map[string]string, plugins []sessionPlugin, nameless []programSpan, reloads []HarnessReload) readTranscripts {
	read := readTranscripts{streams: map[string]bool{}, clients: map[sessionClient]int{}, stops: map[sessionClient]stopSpan{}}
	registrations, frames, err := p.transcripts()
	if err != nil {
		read.issues.addf("the transcripts of phase %s do not read: %v", p.Name, err)
		return read
	}
	wrong := sessionFaults{}
	note := wrong.note
	ready := map[string]bool{}
	sessions, starts, asked := map[string]bool{}, map[clientStartedAt]bool{}, map[askedFollow]bool{}
	for _, r := range registrations {
		address, started := addresses[r.ListenerInstance]
		topics := slices.Compact(slices.Sorted(slices.Values(r.Topics)))
		note(!started || r.ListenerAddr != "http://"+address, "registrations at no listener of the run", r.SessionID, r.SentAt)
		note((r.Status == http.StatusOK) != (r.Err == ""), "registrations whose status and error disagree", r.SessionID, r.SentAt)
		note(!r.RequestRecorded || r.SentAt.IsZero() || r.At.Before(r.SentAt) || r.At.After(p.ComparisonCutAt), "registrations with no request before their answer", r.SessionID, r.SentAt)
		note(len(topics) == 0 || topics[0] == "" || len(topics) != len(r.Topics), "registrations of no topic, or of one twice", r.SessionID, r.SentAt)
		note(r.ResumePresent != (r.ResumeStreamID != "") || r.ResumePresent != (r.ResumeSeq > 0), "registrations that resume from half a position", r.SessionID, r.SentAt)
		note(r.ClientInstanceID == "" || r.DeliveryEpoch != r.ClientInstanceID, "registrations of no client, or of one client under another's delivery epoch", r.SessionID, r.SentAt)
		plugin := sessionPlugin{r.Plugin, r.PluginVersion}
		note(plugin != (sessionPlugin{}) && !slices.Contains(plugins, plugin) || plugin == (sessionPlugin{}) && len(plugins) > 0, "registrations of a plugin that the run file does not name", r.SessionID, r.SentAt)
		key := askedFollow{r.SessionID, r.SentAt.UnixNano()}
		note(asked[key], "registrations that stand in it twice", r.SessionID, r.SentAt)
		asked[key] = true
		if strings.HasPrefix(r.SessionID, harnessdrop.SessionPrefix) {
			sessions[r.SessionID] = true
			if !r.SentAt.After(p.StartedAt) {
				ready[r.SessionID] = true
			}
		}
		note(r.KeepAlive != (r.KeepAliveLagMS > 0), "registrations that are late as a keep-alive and are none, or the reverse", r.SessionID, r.SentAt)
		if r.Status == http.StatusOK {
			client := sessionClient{r.SessionID, r.ClientInstanceID}
			if start := (clientStartedAt{client, r.ConsumerStart}); !starts[start] {
				starts[start] = true
				read.clients[client]++
			}
		}
		if r.KeepAlive && !r.At.Before(p.RampEndAt) && r.At.Before(p.EndedAt) {
			read.keepAlives++
		}
		if r.ResumeStreamID != "" {
			read.streams[r.ResumeStreamID] = true
		}
	}
	read.sessions, read.ready = len(sessions), len(ready)
	var stops []StopTranscript
	if err := json.Unmarshal(p.Stops, &stops); err != nil {
		read.issues.addf("the stops of phase %s do not read: %v", p.Name, err)
	}
	for _, s := range stops {
		if s.Delete.Status == http.StatusOK {
			read.stops[sessionClient{s.SessionID, s.ClientInstanceID}] = stopSpan{s.StartedAt, s.Delete.AnsweredAt}
		}
		_, started := addresses[s.ListenerInstance]
		note(!started, "stops at no listener of the run", s.SessionID, s.StartedAt)
		note((s.Delete.Status == http.StatusOK) != (s.Delete.Err == "") || s.Delete.Status != http.StatusOK && s.Deleted != nil, "stops whose status and answer disagree", s.SessionID, s.StartedAt)
		note(s.StartedAt.IsZero() || s.Delete.AnsweredAt.Before(s.StartedAt) || s.Delete.AnsweredAt.After(p.ComparisonCutAt), "stops not made and answered before the phase's cut", s.SessionID, s.StartedAt)
		note(s.Delete.TookMS <= 0 || s.Delete.TookMS > float64(s.Delete.AnsweredAt.Sub(s.StartedAt))/float64(time.Millisecond)+1, "stops whose call took longer than the stop", s.SessionID, s.StartedAt)
		note(p.undisturbed() && s.Deleted != nil && !*s.Deleted, "stops of a session that was gone, with nothing that ended it", s.SessionID, s.StartedAt)
		for _, back := range s.RoleHandBacks {
			note(back.Role == "" || (back.Status == http.StatusOK) != (back.Err == "") || back.AnsweredAt.Before(s.StartedAt) || back.AnsweredAt.After(s.Delete.AnsweredAt), "role hand-backs that are not part of their stop", s.SessionID, s.StartedAt)
		}
	}
	stored, receipts := map[uint64][]StoredMessage{}, map[faultDeliveryKey]int{}
	for _, m := range p.StoredMessages {
		stored[m.StreamSeq] = append(stored[m.StreamSeq], m)
	}
	for _, f := range slices.SortedStableFunc(slices.Values(frames), func(a, b FrameTranscript) int { return a.ReceivedAt.Compare(b.ReceivedAt) }) {
		receipt := faultDeliveryKey{f.SessionID, f.StreamSeq}
		receipts[receipt]++
		later := p.undisturbed() && f.Delivered > receipts[receipt]
		if later && slices.ContainsFunc(reloads, func(r HarnessReload) bool { return !r.EndedAt.Before(f.StoredAt) && !r.StartedAt.After(f.ReceivedAt) }) {
			read.reloaded++
			later = false
		}
		note(later, "receipts of a later delivery than their session had, with nothing that kept the others from it", f.SessionID, f.ReceivedAt)
		_, started := addresses[f.ListenerInstance]
		messages, settled := stored[f.StreamSeq], f.AnswerWord == bus.RelayReplyDone && f.ReceiptAt != nil && f.AnswerErr == ""
		note(!started, "receipts from no listener of the run", f.SessionID, f.ReceivedAt)
		own := strings.HasSuffix(f.ReplyInbox, "."+f.SessionID) ||
			strings.Count(f.ReplyInbox, ".") == 1 && slices.ContainsFunc(nameless, func(s programSpan) bool { return s.holds(f.ReceivedAt) })
		note(!own || !strings.HasPrefix(f.ReplySubject, f.ReplyInbox+"."), "receipts that another session's inbox answers", f.SessionID, f.ReceivedAt)
		note(f.Delivered < 1 || f.ReceivedAt.Before(f.StoredAt.Add(-recordedAfterSlack)), "receipts of what was not stored or sent yet", f.SessionID, f.ReceivedAt)
		note((f.AnswerWord == "") != f.AnsweredAt.IsZero() || f.AnswerWord != "" && (f.AnsweredAt.Before(f.ReceivedAt) || f.AnsweredAt.After(p.ComparisonCutAt)), "receipts whose answer has no time between them and the cut", f.SessionID, f.ReceivedAt)
		note(f.ReceiptAt != nil && (f.AnswerWord != bus.RelayReplyDone || f.ReceiptAt.Before(f.ReceivedAt) || f.ReceiptAt.After(f.AnsweredAt)), "receipts told outside of their answer", f.SessionID, f.ReceivedAt)
		note(p.undisturbed() && !settled, "receipts that a session did not settle, with nothing that kept it from it", f.SessionID, f.ReceivedAt)
		next, _ := slices.BinarySearchFunc(p.StoredMessages, f.StreamSeq, func(m StoredMessage, seq uint64) int { return cmp.Compare(m.StreamSeq, seq) })
		note(p.Fault == nil && (next > 0 && f.StoredAt.Before(p.StoredMessages[next-1].StoredAt) || next < len(p.StoredMessages) && f.StoredAt.After(p.StoredMessages[next].StoredAt)),
			"receipts of a message at another place in the stream than its time gives", f.SessionID, f.ReceivedAt)
		note(len(messages) > 0 && !slices.ContainsFunc(messages, func(m StoredMessage) bool {
			return m.Subject == f.Subject && m.StoredAt.Equal(f.StoredAt) && m.EventID == f.EventID
		}),
			"receipts of a message that the stream stored otherwise", f.SessionID, f.ReceivedAt)
		read.streams[f.StreamID] = true
		if f.StoredAt.Before(p.RampEndAt) || !f.StoredAt.Before(p.EndedAt) {
			continue
		}
		if f.Delivered > 1 {
			read.delivered.Redelivered++
		} else {
			read.delivered.Deliveries++
			if receipts[receipt] > 1 {
				read.again++
			}
		}
		if len(messages) > 0 {
			read.delivered.Bytes += uint64(messages[0].Bytes)
		}
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		read.issues.addf("phase %s holds %d %s, the first of %s", p.Name, wrong[what].count, what, wrong[what].first)
	}
	return read
}

// sessionFaults counts each fault and names its earliest case, in whatever order they are noted.
type sessionFaults map[string]struct {
	count int
	first string
	at    time.Time
}

func (f sessionFaults) note(broken bool, what, session string, at time.Time) {
	if !broken {
		return
	}
	seen, named := f[what], session+" at "+at.Format(time.RFC3339Nano)
	if seen.count++; seen.count == 1 || at.Before(seen.at) || at.Equal(seen.at) && named < seen.first {
		seen.first, seen.at = named, at
	}
	f[what] = seen
}

func (in *JudgeInput) answerIssues(ctx context.Context, v *judgeView) []string {
	copies, forwards := v.forwardIssues()
	issues := issueList(forwards)
	failed, _ := v.failedBySteps(in.eventRows(ctx))
	roles := deref(v.changes).ledger()
	for i, p := range v.phases {
		answers := in.phaseAnswers(ctx, p)
		issues = append(issues, answers.issues...)
		issues = append(issues, p.sentIssues(answers, copies, roles)...)
		issues = append(issues, v.registrationIssues(p, failed[i])...)
		if owed := owedSteps(v.run); p.Load != nil && i < len(owed) {
			issues = append(issues, in.crossedIssues(p, owed[i], v.run.Run.Seed, answers.sent, failed[i])...)
		}
		for _, s := range v.steps {
			if s.Phase == p.Name && p.Step != nil && s.Index == *p.Step && !sameLatency(answers.acks, s.PublishAck) {
				issues.addf("%s records other publish-acknowledgement times than its phase's stored answers show", stepName(s))
			}
		}
	}
	return append(issues, in.readPositions(ctx, v).issues...)
}

func (in *JudgeInput) phaseAnswers(ctx context.Context, p jvPhase) phaseAnswers {
	return cached(in.cache, "answers", slices.Concat(inputOf(p.PhaseMeasures), in.partInput(p.RequestAnswers)), func() phaseAnswers { return requestTimings(ctx, in, p) })
}

func (in *JudgeInput) readAgain(ctx context.Context, held StepServerReads) StepServerReads {
	pages := 0
	reads := map[string]*TimedRead{"/debug/pprof/heap": &held.HeapProfile, debugHeapPath: &held.HeapDebug1, "/varz": &held.Varz, "/raftz": &held.Raftz,
		"memory.current": &held.MemoryCurrent, "memory.stat": &held.MemoryStat, "io.stat": &held.IOStat, "io.pressure": &held.IOPressure, "diskstats": &held.DiskStats}
	for i := range held.RaftzAccounts {
		reads["/raftz?acc="+url.QueryEscape(held.RaftzAccounts[i].Account)] = &held.RaftzAccounts[i].Read
	}
	collector := StepCollector{Read: func(ctx context.Context, _ StepServer, path string) ([]byte, error) {
		read := reads[path]
		if strings.HasPrefix(path, "/jsz?") && pages < len(held.JSZPages) {
			read = &held.JSZPages[pages]
			pages++
		}
		if read == nil {
			return nil, fmt.Errorf("the record holds no read of %s", path)
		}
		return in.citedObject(ctx, read.Object)
	}}
	return collector.collectServer(ctx, StepServer{Name: held.Server})
}

func (in *JudgeInput) stepReads(ctx context.Context, held StepServerReads) StepServerReads {
	return cached(in.cache, "step reads", readRefs(held), func() StepServerReads { return in.readAgain(ctx, held) })
}

func readRefs(held StepServerReads) []byte {
	refs := []any{held.Server}
	for _, account := range held.RaftzAccounts {
		refs = append(refs, account.Account)
	}
	held.AdvisorySubscribers = nil
	for _, read := range stepReads(&held) {
		refs = append(refs, read.Object)
	}
	return inputOf(refs, len(held.JSZPages))
}

func (in *JudgeInput) subscriberIssues(ctx context.Context, read AdvisorySubscriberRead) error {
	raw, err := in.citedObject(ctx, read.Read.Object)
	if err != nil {
		return err
	}
	subs, err := ParseSubsz(raw)
	if err != nil {
		return err
	}
	if count := max(subs.Total, len(subs.Subscriptions)); read.Subscriptions == nil || *read.Subscriptions != count {
		return fmt.Errorf("it lists %d subscribers", count)
	}
	return nil
}

func (in *JudgeInput) auditReadIssues(ctx context.Context, audit *AuditRecord) []string {
	var issues issueList
	if audit == nil {
		return issues
	}
	point := func(what, server string, p AuditVarzPoint) {
		if p.Read == nil || !readDone(*p.Read) {
			issues.addf("%s of server %s cites no whole /varz answer", what, server)
			return
		}
		raw, err := in.citedObject(ctx, p.Read.Object)
		if err != nil {
			issues.addf("%s of server %s: %v", what, server, err)
			return
		}
		stored, err := ParseVarz(raw)
		if err != nil || stored.ServerName != server || !sameJSON(auditVarzPoint(stored, p.Read), p) || p.Read.CompletedAt.Before(p.Read.StartedAt) {
			issues.addf("%s of server %s holds api.total %d at %s, and its stored /varz of %q %d at %s (%v)", what, server, p.APITotal, p.Now, stored.ServerName, stored.JetStream.Stats.API.Total, stored.Now, err)
		}
	}
	for _, q := range audit.QuietPoint {
		point("the quiet-point read", q.Server, q.AuditVarzPoint)
	}
	for _, s := range audit.Steps {
		for _, sv := range s.Servers {
			point("the first read of step "+stepKey(s.Phase, s.Index), sv.Server, sv.First)
			point("the second read of step "+stepKey(s.Phase, s.Index), sv.Server, sv.Second)
		}
	}
	for _, d := range audit.Drain {
		for i, p := range d.EqualReads {
			point(fmt.Sprintf("the drain read %d", i), d.Server, p)
		}
		if sys := d.SystemVarz; sys.Now == nil || sys.AnsweredAt == nil || sys.Now.Before(sys.RequestedAt) || sys.Now.After(*sys.AnsweredAt) {
			issues.addf("server %s's system-account /varz is not of a time between its request at %s and its answer", d.Server, sys.RequestedAt)
		}
	}
	for _, r := range audit.Readiness {
		raw, err := in.citedObject(ctx, r.Read.Object)
		if err != nil {
			issues.addf("the readiness read of account %s of server %s: %v", r.Account, r.Server, err)
			continue
		}
		stored, err := ParseSubsz(raw)
		if listed := slices.ContainsFunc(stored.Subscriptions, func(s SubszEntry) bool { return s.Account == auditAccount }); err != nil || r.Listed != listed {
			issues.addf("server %s's readiness for account %s says %v that the audit's subscription is listed, and its stored /subsz %v (%v)", r.Server, r.Account, r.Listed, listed, err)
		}
	}
	return issues
}

func readValues(r StepServerReads) map[string]any {
	accounts := slices.Clone(r.RaftzAccounts)
	for i := range accounts {
		accounts[i].Read = TimedRead{}
	}
	return map[string]any{"memory_current_bytes": r.MemoryCurrentBytes, "memory_stat_values": r.MemoryStatValues, "io_stat_values": r.IOStatValues, "io_pressure_values": r.IOPressureValues,
		"diskstats_values": r.DiskStatsValues, "memstats": r.MemStats, "memstats_sum_holds": r.MemStatsSumHolds, "raftz_accounts": accounts}
}

func (in *JudgeInput) storedReadIssues(ctx context.Context, v *judgeView) []string {
	var issues issueList
	ids := map[string]string{}
	for _, s := range v.cluster.Servers {
		ids[s.Name] = s.ServerID
	}
	for at, s := range v.steps {
		listed := make([]StepServerReads, 0, len(s.Servers))
		for _, held := range s.Servers {
			again := in.stepReads(ctx, held)
			where := stepName(s) + " server " + held.Server
			own := held
			own.AdvisorySubscribers = nil
			mine, stored := stepReads(&own), stepReads(&again)
			if len(mine) != len(stored) {
				issues.addf("%s holds %d reads, and its stored answers ask for %d", where, len(mine), len(stored))
				continue
			}
			for i := range mine {
				if deref(mine[i].Error) != deref(stored[i].Error) {
					issues.addf("%s: the stored answer of %s reads %q, and the record %q", where, stored[i].Path, deref(stored[i].Error), deref(mine[i].Error))
				}
			}
			values, want := readValues(held), readValues(again)
			for _, name := range slices.Sorted(maps.Keys(values)) {
				if !reflect.DeepEqual(values[name], want[name]) {
					issues.addf("%s: its %s is not what its stored answer holds", where, name)
				}
			}
			for _, read := range held.AdvisorySubscribers {
				if err := in.subscriberIssues(ctx, read); err != nil {
					issues.addf("%s: the stored /subsz answer of account %s: %v", where, read.Account, err)
				}
			}
			if again.VarzSnapshot.ServerName != held.Server || again.VarzSnapshot.Version != v.cluster.NATSServerVersion || again.VarzSnapshot.ServerID == "" {
				issues.addf("%s: its stored /varz is of the server %q, nats-server %s, and the cluster's is %s", where, again.VarzSnapshot.ServerName, again.VarzSnapshot.Version, v.cluster.NATSServerVersion)
			}
			if at == 0 && !v.serverKilledBefore(s) && again.VarzSnapshot.ServerID != ids[held.Server] {
				issues.addf("%s: its stored /varz is of the server id %s, and the cluster's is %s", where, again.VarzSnapshot.ServerID, ids[held.Server])
			}
			listed = append(listed, StepServerReads{Server: held.Server, Pages: again.Pages, JSZPages: held.JSZPages})
		}
		if at == len(v.steps)-1 && len(listed) == len(s.Servers) && !sameJSON(listedStreams(listed), v.cluster.Streams) {
			issues.addf("the cluster's streams are not those that the /jsz answers of %s list", stepName(s))
		}
		issues = append(issues, stepSpanIssues(s)...)
	}
	return issues
}

func (v *judgeView) serverKilledBefore(s StepRecord) bool {
	return slices.ContainsFunc(v.events["kill_nats_server"], func(e jvEvent) bool { return e.StartedAt.Before(s.StartedAt) })
}

func sameJSON(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && string(left) == string(right)
}

func stepSpanIssues(s StepRecord) []string {
	var issues issueList
	var first, last time.Time
	for i := range s.Servers {
		for _, read := range stepReads(&s.Servers[i]) {
			if first.IsZero() || read.StartedAt.Before(first) {
				first = read.StartedAt
			}
			if read.CompletedAt != nil && read.CompletedAt.After(last) {
				last = *read.CompletedAt
			}
			if read.CompletedAt != nil && read.CompletedAt.Before(read.StartedAt) {
				issues.addf("%s: a read of %s completed before it started", stepName(s), s.Servers[i].Server)
			}
		}
	}
	c := s.Collection
	switch {
	case c.LatestCompletion == nil || c.SpanS == nil:
		issues.addf("%s holds no window of its reads", stepName(s))
	case !c.EarliestStart.Equal(first) || c.LatestCompletion.Before(last) || len(s.Failures) == 0 && !c.LatestCompletion.Equal(last) ||
		relDiff(*c.SpanS, c.LatestCompletion.Sub(c.EarliestStart).Seconds()) > 1e-6:
		issues.addf("%s says that its reads ran from %s to %s, %gs, and they ran from %s to %s", stepName(s), c.EarliestStart, *c.LatestCompletion, *c.SpanS, first, last)
	case c.Within5S != (len(s.Failures) == 0 && *c.SpanS <= stepReadSpan.Seconds()):
		issues.addf("%s says %v that its reads stand within 5 seconds, with %d failures over %gs", stepName(s), c.Within5S, len(s.Failures), *c.SpanS)
	}
	if first.Before(s.StartedAt) || s.EndedAt.Before(last) {
		issues.addf("%s ran from %s to %s, and its reads from %s to %s", stepName(s), s.StartedAt, s.EndedAt, first, last)
	}
	return issues
}
