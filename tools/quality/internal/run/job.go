package run

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// defaultJobMinutes is GitHub's job timeout when a job names none.
const defaultJobMinutes = 360

// The three files a step's tools write besides GitHub's file commands, each named by an
// environment variable of this name: a line in IncompleteFile is a tool the step could not
// provision (the image runner's refusal, a missing loader), which makes the step incomplete
// whatever its exit; a name=version line in ToolsFile is a tool it ran, for its result; a line
// in NotesFile is a part the step did not read that decides no verdict, for its result.
const (
	IncompleteFile = "QUALITY_PREPUSH_INCOMPLETE"
	ToolsFile      = "QUALITY_PREPUSH_TOOLS"
	NotesFile      = "QUALITY_PREPUSH_NOTES"
	// RunIncompleteFile names the run's own file, which a tool writes `<job id>\t<why>` to when a
	// step's background work (a harness) could not provision it after its step ended: the
	// job's failed steps are then incomplete.
	RunIncompleteFile = "QUALITY_PREPUSH_RUN_INCOMPLETE"
)

// sharedStep is one preparation the run does once: its first job runs it, and every other job
// whose step is the same command waits for it and takes its effects.
type sharedStep struct {
	done   chan struct{}
	effect stepEffect
}

// stepEffect is what a finished step left its job: its outcome, outputs, environment, PATH
// additions and installed tools.
type stepEffect struct {
	outcome string
	reason  string
	outputs map[string]string
	env     map[string]string
	path    []string
	tools   map[string]string
	// unread is a step a select-only run did not run: its outputs and outcome are unknown.
	unread bool
}

// jobState is one running job's view: its contexts in the local view and in CI's, the
// environment and PATH its steps have added, and its tools.
type jobState struct {
	mu    sync.Mutex
	n     *node
	local Contexts
	ci    Contexts
	env   map[string]string
	path  []string
	tools map[string]string
	temp  string
	logs  string
	ctx   context.Context
	// clock is the job's timeout-minutes, spent while its steps run.
	clock   *jobClock
	failed  string
	results []string
	// groups are the process groups the job's scripts ran in, by the identity of their result.
	groups map[string]int
}

// exitGrace is how long a job's end waits for what its steps started to exit by itself.
var exitGrace = 3 * time.Second

// runJob runs a selected job's steps: each preparation, completion and step that writes the
// job's environment alone and in order, each check beside the checks around it once the steps
// before it that it depends on are done, and nothing past the job's last check or completion
// unless the job is needed only for what it computes.
func (e *executor) runJob(ctx context.Context, n *node, local, ci Contexts) {
	job := n.job
	dir := filepath.Join(e.opts.Out, "jobs", fmt.Sprintf("%s-%08x", sanitize(n.display), crc32.ChecksumIEEE([]byte(n.key))))
	js := &jobState{n: n, local: local, ci: ci, env: map[string]string{}, tools: map[string]string{}, temp: filepath.Join(dir, "temp"), logs: filepath.Join(dir, "logs")}
	for _, d := range []string{js.temp, js.logs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			e.incompleteJob(n, err.Error())
			return
		}
	}
	minutes := float64(defaultJobMinutes)
	if job.TimeoutMinutes != "" {
		v, err := Interpolate(job.TimeoutMinutes, local)
		if err == nil {
			minutes, err = strconv.ParseFloat(v, 64)
		}
		if err != nil {
			e.incompleteJob(n, "its timeout-minutes cannot be read: "+fmt.Sprint(err))
			return
		}
	}
	js.ctx = ctx
	js.clock = newJobClock(time.Duration(minutes*float64(time.Minute)), fmt.Errorf("the job's timeout-minutes, %v, ended", minutes))
	runnerTemp := map[string]any{"temp": js.temp}
	for _, c := range []*Contexts{&js.local, &js.ci} {
		c.Runner = maps.Clone(c.Runner)
		maps.Copy(c.Runner, runnerTemp)
	}
	jobText := ""
	for _, layer := range []map[string]string{n.wf.Env, job.Env} {
		for _, raw := range layer {
			jobText += "\n" + raw
		}
	}
	if !e.reads(ctx, js, jobText) {
		return
	}
	for _, layer := range []map[string]string{n.wf.Env, job.Env} {
		for k, raw := range layer {
			v, err := Interpolate(raw, js.local)
			if err != nil {
				e.incompleteJob(n, fmt.Sprintf("its env %s cannot be read: %v", k, err))
				return
			}
			js.env[k] = v
		}
	}
	js.syncEnv()

	last := len(job.Steps) - 1
	if holdsVerdict(job.Steps) {
		for i, s := range job.Steps {
			if verdictStep(s) {
				last = i
			}
		}
	}
	running := map[string]chan struct{}{}
	var all []chan struct{}
	waitAll := func() {
		for _, d := range all {
			<-d
		}
	}
	for i, s := range job.Steps[:last+1] {
		if !s.Marker.Runs() {
			js.unread(s, s.Marker.String())
			continue
		}
		done := make(chan struct{})
		if s.ID != "" {
			running[s.ID] = done
		}
		barrier := s.Marker.Class != ClassCheck || writesJobState(s)
		text := stepText(s)
		if barrier {
			waitAll()
			if e.reads(ctx, js, text) {
				e.step(js, s, i)
			}
			close(done)
			all = append(all, done)
			continue
		}
		var deps []chan struct{}
		for _, id := range stepRefs(s) {
			if d, ok := running[id]; ok {
				deps = append(deps, d)
			}
		}
		all = append(all, done)
		go func() {
			defer close(done)
			for _, d := range deps {
				<-d
			}
			if e.reads(ctx, js, text) {
				e.step(js, s, i)
			}
		}()
	}
	waitAll()
	e.leftRunning(js)
	e.unprovisioned(js)
	for _, s := range job.Steps[last+1:] {
		js.unread(s, "it comes after the job's last check or completion, so this command does not run it")
	}
	n.result = ResultSuccess
	if js.failed != "" {
		n.result, n.reason = ResultFailure, js.failed
	}
	n.outputs, n.ciOutputs = map[string]string{}, map[string]string{}
	outText := ""
	for _, expr := range job.Outputs {
		outText += "\n" + expr
	}
	e.reads(ctx, js, outText)
	for name, expr := range job.Outputs {
		v, err := Interpolate(expr, js.local)
		if err != nil {
			n.outputs[name] = ""
			e.mu.Lock()
			e.reasons = append(e.reasons, fmt.Sprintf("%s: its output %s cannot be read: %v", n.display, name, err))
			e.mu.Unlock()
			continue
		}
		n.outputs[name], n.ciOutputs[name] = v, v
	}
	if n == e.router {
		e.routeOutputs(js)
	}
}

// verdictStep reports whether a job's step is, or calls an action that holds, a check or a
// completion.
func verdictStep(s *Step) bool {
	return holdsVerdict([]*Step{s})
}

// stepText is every field of a step, and of the steps of the local action it calls, that reads
// what the jobs it needs decided: each expression, and a download of an artifact, which another
// job of the run uploads, read as `needs.` (CI starts no job before the jobs it needs end).
func stepText(s *Step) string {
	text := s.If + "\n" + s.Run
	for _, v := range s.Env {
		text += "\n" + v
	}
	for _, v := range s.With {
		text += "\n" + v
	}
	if name, ok := RemoteName(s.Uses); ok && name == "actions/download-artifact" {
		text += "\nneeds.*"
	}
	if s.Action != nil {
		for _, c := range s.Action.Steps {
			text += "\n" + stepText(c)
		}
	}
	return text
}

// reads waits until what text reads of the job's needs and call inputs is decided, then refreshes
// the job's view of them. It reports false, having made the job incomplete, when the wait ended
// on a cancellation or the inputs could not be read.
func (e *executor) reads(ctx context.Context, js *jobState, text string) bool {
	if !strings.Contains(text, "needs.") && !strings.Contains(text, "inputs.") {
		return true
	}
	if err := e.awaitReads(ctx, js.n, text); err != nil {
		e.incompleteJob(js.n, err.Error())
		return false
	}
	c, ci := e.jobContexts(js.n)
	js.mu.Lock()
	defer js.mu.Unlock()
	js.local.Needs, js.ci.Needs = c.Needs, ci.Needs
	js.local.Inputs, js.ci.Inputs = c.Inputs, ci.Inputs
	return true
}

// routeOutputs reads the router job's paths filter steps: their verdicts, CI's outputs, and the
// outputs the lane rewrite reads, each path-routed output as its own filter step's verdict.
func (e *executor) routeOutputs(js *jobState) {
	n := js.n
	f := Filters{Verdicts: map[string]string{}, Changes: maps.Clone(n.ciOutputs), Rewritten: map[string]string{}}
	var reasons []string
	for _, step := range e.filterSteps {
		state, ran := js.local.Steps[step]
		if !ran || state.Outcome != ResultSuccess {
			reasons = append(reasons, fmt.Sprintf("UNKNOWN: the paths filter step %s did not succeed, so no filter decided the run's work", step))
		}
		verdicts := map[string]string{}
		for k, v := range state.Outputs {
			if k != "changes" {
				f.Verdicts[k], verdicts[k] = v, v
			}
		}
		routed := regexp.MustCompile(`steps\.` + regexp.QuoteMeta(step) + `\.outputs\.([A-Za-z0-9_]+)`)
		for name, expr := range n.job.Outputs {
			for _, m := range routed.FindAllStringSubmatch(expr, -1) {
				if m[1] != name {
					continue
				}
				v, ok := verdicts[name]
				if !ok {
					if ran {
						reasons = append(reasons, fmt.Sprintf("the lane rewrite of needs.%s.outputs.%s names no generated filter %s", n.job.ID, name, name))
					}
					continue
				}
				if n.outputs[name] != v {
					f.Rewritten[name] = v
				}
				n.outputs[name] = v
			}
		}
	}
	for _, state := range js.local.Steps {
		if state.Outputs["every_filter"] == "true" {
			f.Generation = "a step of the router job wrote every_filter=true: the filter generation failed and every filter is '**'"
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reasons = append(e.reasons, reasons...)
	e.res.Filters = f
}

// unprovisioned makes each failed step of the job incomplete when a tool its work ran wrote to
// the run's file that it could not be provisioned for this job: the failure may be this
// machine's, so it is no verdict.
func (e *executor) unprovisioned(js *jobState) {
	if e.opts.RunIncomplete == "" {
		return
	}
	raw, err := os.ReadFile(e.opts.RunIncomplete)
	if err != nil {
		return
	}
	var why []string
	for _, line := range strings.Split(string(raw), "\n") {
		if job, text, ok := strings.Cut(line, "\t"); ok && job == js.n.job.ID && !slices.Contains(why, text) {
			why = append(why, text)
		}
	}
	if len(why) == 0 {
		return
	}
	reason := "a tool its work ran could not be provisioned: " + strings.Join(why, "; ")
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.res.Steps {
		r := &e.res.Steps[i]
		if r.Job == js.n.display && r.Status == StepFailed {
			r.Status, r.Reason = StepIncomplete, reason
		}
	}
}

// leftRunning ends what the job's scripts left running when the job ends, as a runner does, and
// makes each script whose work still ran incomplete: no completion joined that work, so its
// verdict was never read.
func (e *executor) leftRunning(js *jobState) {
	for identity, pgid := range js.groups {
		// A process the job's last step joined may still be exiting; what still runs after
		// exitGrace was left running.
		deadline := time.Now().Add(exitGrace)
		for proc.GroupAlive(pgid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !proc.GroupAlive(pgid) || (e.opts.RunToken != "" && !proc.GroupHoldsEnv(pgid, gitx.RunTokenEnv+"="+e.opts.RunToken)) {
			continue
		}
		proc.EndGroup(pgid)
		e.mu.Lock()
		for i := range e.res.Steps {
			r := &e.res.Steps[i]
			if r.Identity == identity && r.Status == StepPassed {
				r.Status, r.Reason = StepIncomplete, "work it started in the background still ran when its job ended, and no completion joined it"
			}
		}
		e.mu.Unlock()
	}
}

// keepGroup records the process group of the step identity, which has just ended, for the job's
// end to check, when work of it still runs; and drops each kept group that has ended since. A
// number is kept only while its group lives, so the job's end never signals one the kernel may
// have given another group.
func (js *jobState) keepGroup(identity string, pgid int) {
	for id, p := range js.groups {
		if !proc.GroupAlive(p) {
			delete(js.groups, id)
		}
	}
	if !proc.GroupAlive(pgid) {
		return
	}
	if js.groups == nil {
		js.groups = map[string]int{}
	}
	js.groups[identity] = pgid
}

// unread records a step the job does not run, so an expression that reads it is refused.
func (js *jobState) unread(s *Step, why string) {
	if s.ID == "" {
		return
	}
	js.mu.Lock()
	defer js.mu.Unlock()
	js.local.Unread[s.ID], js.ci.Unread[s.ID] = why, why
}

func (js *jobState) syncEnv() {
	js.local.Env = maps.Clone(js.env)
	js.ci.Env = maps.Clone(js.env)
}

// step runs one step of the job and records it.
func (e *executor) step(js *jobState, s *Step, index int) {
	js.mu.Lock()
	local, ci := js.local.Clone(), js.ci.Clone()
	status := ResultSuccess
	if js.failed != "" {
		status = ResultFailure
	}
	js.mu.Unlock()
	local.JobStatus, ci.JobStatus = status, status
	key := js.n.key + "/" + stepKey(s)
	res := StepResult{Identity: key, Index: index, File: s.File, Line: s.Line, Job: js.n.display, Name: s.Display(), Class: string(s.Marker.Class), SelectedBy: "ci"}
	if !js.n.selectedCI {
		res.SelectedBy = "lane"
	}
	effect := e.runStep(js, s, index, local, ci, &res)
	js.mu.Lock()
	defer js.mu.Unlock()
	if s.ID != "" && effect.unread {
		js.local.Unread[s.ID], js.ci.Unread[s.ID] = "a select-only run did not run it", "a select-only run did not run it"
	} else if s.ID != "" {
		st := stepState(effect, res.Advisory)
		js.local.Steps[s.ID], js.ci.Steps[s.ID] = st, st
	}
	maps.Copy(js.env, effect.env)
	js.path = append(slices.Clone(effect.path), js.path...)
	maps.Copy(js.tools, effect.tools)
	js.syncEnv()
	if (effect.outcome == ResultFailure || effect.outcome == ResultCancelled) && !res.Advisory && s.Marker.Class != ClassCheck && js.failed == "" {
		js.failed = fmt.Sprintf("%s %s", s.Display(), effect.outcome)
	}
	if s.Marker.Class == ClassCheck || s.Marker.Class == ClassCompletion || s.Marker.Class == ClassPrepare {
		if res.Status != "" {
			e.add(res)
		}
	}
}

// decideStep is the decision a job's loop and a composite action's loop make alike before a step
// runs, into res. c is the step's contexts, whose job status is failure when failed names the
// preparation before it that failed; alsoRuns is whether another view (CI's, beside the lane
// rewrite) runs it; continueOnError are the values that make its failure advisory. A condition or
// a continue-on-error that cannot be read makes the step incomplete, its outcome failure; a false
// condition makes it not applicable, or incomplete when a healthy job would run it. decided is
// false for a step that runs.
func decideStep(s *Step, c Contexts, failed string, alsoRuns bool, res *StepResult, continueOnError ...string) (effect stepEffect, decided bool) {
	run, err := Condition(s.If, c)
	if err != nil {
		res.Status, res.Reason = StepIncomplete, "its condition cannot be judged: "+err.Error()
		return stepEffect{outcome: ResultFailure, reason: res.Reason}, true
	}
	if !run && !alsoRuns {
		healthy := c
		healthy.JobStatus = ResultSuccess
		if would, _ := Condition(s.If, healthy); would && failed != "" {
			res.Status, res.Reason = StepIncomplete, "a preparation before it failed: "+failed
		} else {
			res.Status, res.Reason = StepNotApplicable, fmt.Sprintf("its condition %q is false", s.If)
		}
		return stepEffect{outcome: ResultSkipped}, true
	}
	for _, raw := range continueOnError {
		if raw == "" {
			continue
		}
		v, err := Interpolate(raw, c)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, "its continue-on-error cannot be read: "+err.Error()
			return stepEffect{outcome: ResultFailure, reason: res.Reason}, true
		}
		res.Advisory = res.Advisory || v == "true"
	}
	return stepEffect{}, false
}

// stepState is the state a step's effect leaves for later steps' expressions: an advisory step's
// failure concludes as a success.
func stepState(effect stepEffect, advisory bool) StepState {
	st := StepState{Outputs: effect.outputs, Outcome: effect.outcome, Conclusion: effect.outcome}
	if advisory && effect.outcome == ResultFailure {
		st.Conclusion = ResultSuccess
	}
	return st
}

// runStep decides and runs one step, filling res, and returns its effect.
func (e *executor) runStep(js *jobState, s *Step, index int, local, ci Contexts, res *StepResult) stepEffect {
	ciRun, ciErr := Condition(s.If, ci)
	ciRun = ciErr == nil && ciRun && js.n.selectedCI
	if !ciRun {
		res.SelectedBy = "lane"
	}
	if effect, decided := decideStep(s, local, js.failed, ciRun, res, js.n.job.ContinueOnError, s.ContinueOnError); decided {
		return effect
	}
	if e.opts.SelectOnly && js.n != e.router {
		res.Status, res.Reason = StepSelected, "its conditions select it; a select-only run runs no step outside the router"
		return stepEffect{outcome: ResultSuccess, unread: true}
	}
	// The router's preparation starts while other jobs prepare, so the filters are generated beside
	// the always-run jobs' setup. Any preparation still waits for the same command of another job
	// (the router's `bun install` and a lint job's, whose job environments differ and so are not
	// shared): two runs of one install into one tree at once race on its files.
	if s.Marker.Class == ClassPrepare {
		unlock := e.commandLock(s, js)
		defer unlock()
		if js.n != e.router {
			e.prep.Lock()
			defer e.prep.Unlock()
		}
	}
	var effect stepEffect
	switch {
	case s.Action != nil:
		effect = e.shared(js, s, local, res, func() stepEffect { return e.composite(js, s, local, res) })
	case s.Uses != "":
		effect = e.shared(js, s, local, res, func() stepEffect { return e.remote(js, s, local, res) })
	default:
		effect = e.shared(js, s, local, res, func() stepEffect { return e.script(js, s, local, nil, nil, "", res) })
	}
	res.Tools = maps.Clone(js.tools)
	maps.Copy(res.Tools, effect.tools)
	return effect
}

// commandLock takes the run's lock of a preparation's command: its action or script and its
// working directory, as written.
func (e *executor) commandLock(s *Step, js *jobState) func() {
	key := s.Uses + "\x00" + s.Run + "\x00" + firstNonEmpty(s.WorkingDirectory, js.n.job.Defaults.WorkingDirectory, js.n.wf.Defaults.WorkingDirectory)
	e.mu.Lock()
	if e.commands == nil {
		e.commands = map[string]*sync.Mutex{}
	}
	m, ok := e.commands[key]
	if !ok {
		m = &sync.Mutex{}
		e.commands[key] = m
	}
	e.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// shared runs a preparation once per run: a later job whose same step names the same command,
// inputs and environment takes the first one's effect. A preparation that writes its job's runner
// temp, which is the job's own, runs in each job.
func (e *executor) shared(js *jobState, s *Step, c Contexts, res *StepResult, run func() stepEffect) stepEffect {
	if s.Marker.Class != ClassPrepare || readsRunnerTemp(s) {
		return run()
	}
	key, err := sharedKey(s, c, js.n)
	if err != nil {
		return run()
	}
	e.mu.Lock()
	first, ok := e.once[key]
	if !ok {
		first = &sharedStep{done: make(chan struct{})}
		e.once[key] = first
	}
	e.mu.Unlock()
	if ok {
		<-first.done
		res.Status, res.Reason = statusOf(first.effect), "the same preparation an earlier job of this run did: "+first.effect.reason
		return first.effect
	}
	first.effect = run()
	close(first.done)
	return first.effect
}

// readsRunnerTemp reports whether a step, or a step of the action it calls, names its job's
// runner temp.
func readsRunnerTemp(s *Step) bool {
	text := stepText(s)
	return strings.Contains(text, "RUNNER_TEMP") || strings.Contains(text, "runner.temp")
}

// sharedKey is what makes two preparations the same: the action or script with its inputs and
// step environment, interpolated, its working directory and shell with the job's and the
// workflow's defaults, and the job's whole environment.
func sharedKey(s *Step, c Contexts, n *node) (string, error) {
	parts := map[string]any{
		"uses": s.Uses, "run": s.Run, "jobenv": c.Env,
		"shell": firstNonEmpty(s.Shell, n.job.Defaults.Shell, n.wf.Defaults.Shell),
		"dir":   firstNonEmpty(s.WorkingDirectory, n.job.Defaults.WorkingDirectory, n.wf.Defaults.WorkingDirectory),
	}
	for _, m := range []struct {
		name string
		v    map[string]string
	}{{"with", s.With}, {"env", s.Env}} {
		out := map[string]string{}
		for k, raw := range m.v {
			v, err := Interpolate(raw, c)
			if err != nil {
				return "", err
			}
			out[k] = v
		}
		parts[m.name] = out
	}
	run, err := Interpolate(s.Run, c)
	if err != nil {
		return "", err
	}
	parts["run"] = run
	raw, err := json.Marshal(parts)
	return string(raw), err
}

func statusOf(e stepEffect) string {
	switch e.outcome {
	case ResultSuccess:
		return StepPassed
	case ResultSkipped:
		return StepNotApplicable
	case ResultCancelled:
		return StepIncomplete
	}
	return StepFailed
}

// script runs a `run:` step: its body interpolated, its shell and working directory from the
// step, the job's defaults and the workflow's, with GitHub's file commands read back.
func (e *executor) script(js *jobState, s *Step, c Contexts, extraEnv map[string]string, extraPath []string, actionPath string, res *StepResult) stepEffect {
	job := js.n.job
	body, err := Interpolate(s.Run, c)
	if err != nil {
		res.Status, res.Reason = StepIncomplete, "its script cannot be read: "+err.Error()
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	shell := firstNonEmpty(s.Shell, job.Defaults.Shell, js.n.wf.Defaults.Shell)
	dir := firstNonEmpty(s.WorkingDirectory, job.Defaults.WorkingDirectory, js.n.wf.Defaults.WorkingDirectory)
	if dir, err = Interpolate(dir, c); err != nil {
		res.Status, res.Reason = StepIncomplete, "its working directory cannot be read: "+err.Error()
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	wd := e.opts.Workspace
	if dir != "" {
		wd = filepath.Join(e.opts.Workspace, dir)
		if filepath.IsAbs(dir) {
			wd = dir
		}
	}
	res.Command, res.Dir = body, wd
	env := maps.Clone(extraEnv)
	if env == nil {
		env = map[string]string{}
	}
	var secrets []string
	for k, raw := range s.Env {
		if ref, ok := secretRef(raw); ok {
			name, held := lookupFold(c.Secrets, ref)
			if !held {
				res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its env %s reads the secret %s, which this command cannot hand it", k, ref)
				return stepEffect{outcome: ResultCancelled, reason: res.Reason}
			}
			if name == "" {
				name = ref
			}
			if name != k {
				res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its env %s reads the secret %s under another name, which the broker cannot hand", k, ref)
				return stepEffect{outcome: ResultCancelled, reason: res.Reason}
			}
			secrets = append(secrets, name)
			continue
		}
		v, err := Interpolate(raw, c)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its env %s cannot be read: %v", k, err)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		env[k] = v
	}
	if strings.Contains(s.Run, "secrets.") {
		res.Status, res.Reason = StepIncomplete, "its script reads a secret inline, which no child can be handed without this command reading it"
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	timeout, err := e.stepTimeout(s, c)
	if err != nil {
		res.Status, res.Reason = StepIncomplete, err.Error()
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	files, err := os.MkdirTemp(js.temp, "_step-")
	if err != nil {
		res.Status, res.Reason = StepIncomplete, err.Error()
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	fileCmd := map[string]string{}
	for _, name := range []string{"GITHUB_OUTPUT", "GITHUB_ENV", "GITHUB_PATH", "GITHUB_STEP_SUMMARY", "GITHUB_STATE", IncompleteFile, ToolsFile, NotesFile} {
		p := filepath.Join(files, strings.ToLower(name))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			res.Status, res.Reason = StepIncomplete, err.Error()
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		fileCmd[name] = p
	}
	full := e.environment(js, s, actionPath, fileCmd, env, extraPath)
	cmd := proc.Command{ID: res.Identity, Dir: wd, Shell: shell, Body: body, Env: full, Timeout: timeout, TempDir: e.opts.TempDir}
	if e.opts.RecordGroup != nil {
		cmd.Started = func(pgid int) {
			if err := e.opts.RecordGroup(pgid); err != nil {
				e.logf("quality prepush: record the process group %d: %v", pgid, err)
			}
		}
	}
	if len(secrets) > 0 {
		if e.opts.Secret == nil {
			res.Status, res.Reason = StepIncomplete, "it needs the secret "+strings.Join(secrets, ", ")+", and this command has no broker to hand it"
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		wrap, brokerEnv, err := e.opts.Secret(secrets)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, err.Error()
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		cmd.Wrap, cmd.Env = wrap, append(cmd.Env, brokerEnv...)
	}
	// The slot is held until the step's end is logged, so the log never shows more steps running
	// than the slots allow.
	held := e.acquire(s)
	stepCtx, spent := js.clock.step(js.ctx)
	release := sync.OnceFunc(func() { spent(); held() })
	defer release()
	e.logf("▶ %s: %s", js.n.display, s.Display())
	out, err := proc.RunCommand(stepCtx, cmd)
	if err != nil {
		res.Status, res.Reason = StepIncomplete, err.Error()
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	res.Started, res.Finished = out.Started, out.Finished
	res.Seconds = out.Finished.Sub(out.Started).Seconds()
	code := out.ExitCode
	res.ExitCode = &code
	js.mu.Lock()
	res.Log = filepath.Join(js.logs, fmt.Sprintf("%03d-%s.log", len(js.results), sanitize(s.Display())))
	js.results = append(js.results, res.Log)
	js.keepGroup(res.Identity, out.PID)
	js.mu.Unlock()
	writeLog(res.Log, cmd, out)
	effect, ferr := readFileCommands(fileCmd)
	unprovisioned, uerr := os.ReadFile(fileCmd[IncompleteFile])
	if uerr != nil && ferr == nil {
		ferr = uerr
	}
	if tools, err := ReadKeyValues(fileCmd[ToolsFile]); err == nil {
		effect.tools = tools
	} else if ferr == nil {
		ferr = err
	}
	if notes, err := os.ReadFile(fileCmd[NotesFile]); err == nil {
		for _, l := range strings.Split(string(notes), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				res.Notes = append(res.Notes, l)
			}
		}
	} else if ferr == nil {
		ferr = err
	}
	switch {
	case out.Incomplete != "":
		res.Status, res.Reason = StepIncomplete, out.Incomplete
		effect.outcome = ResultCancelled
	case ferr != nil:
		res.Status, res.Reason = StepIncomplete, "its file commands cannot be read: "+ferr.Error()
		effect.outcome = ResultCancelled
	case strings.TrimSpace(string(unprovisioned)) != "":
		res.Status, res.Reason = StepIncomplete, "a tool it runs could not be provisioned: "+strings.TrimSpace(string(unprovisioned))+"; see "+res.Log
		effect.outcome = ResultFailure
	case code == 127:
		res.Status, res.Reason = StepIncomplete, "a program it runs is not on this machine (exit 127); see "+res.Log
		effect.outcome = ResultFailure
	case code != 0:
		res.Status, res.Reason = StepFailed, fmt.Sprintf("exit %d; see %s", code, res.Log)
		effect.outcome = ResultFailure
	default:
		res.Status = StepPassed
		effect.outcome = ResultSuccess
	}
	effect.reason = res.Reason
	e.logf("%s %s: %s (%s, %.1fs)", mark(res.Status), js.n.display, s.Display(), res.Status, res.Seconds)
	if res.Status != StepPassed {
		e.logf("    %s", proc.LastLines(out.Stdout+out.Stderr, 20))
	}
	release()
	return effect
}

func mark(status string) string {
	switch status {
	case StepPassed:
		return "✓"
	case StepFailed:
		return "✗"
	}
	return "?"
}

func writeLog(path string, cmd proc.Command, out proc.CommandResult) {
	var b strings.Builder
	fmt.Fprintf(&b, "# dir: %s\n# shell: %q\n# started %s, finished %s, exit %d", cmd.Dir, cmd.Shell, out.Started.UTC().Format(time.RFC3339Nano), out.Finished.UTC().Format(time.RFC3339Nano), out.ExitCode)
	if out.Incomplete != "" {
		fmt.Fprintf(&b, ", incomplete: %s", out.Incomplete)
	}
	fmt.Fprintf(&b, "\n# run:\n%s\n# stdout:\n%s\n# stderr:\n%s", cmd.Body, out.Stdout, out.Stderr)
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
}

func (e *executor) logf(format string, args ...any) {
	if e.opts.Log == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	fmt.Fprintf(e.opts.Log, format+"\n", args...)
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// stepTimeout is a step's timeout-minutes, or none.
func (e *executor) stepTimeout(s *Step, c Contexts) (time.Duration, error) {
	if s.TimeoutMinutes == "" {
		return 0, nil
	}
	v, err := Interpolate(s.TimeoutMinutes, c)
	if err != nil {
		return 0, fmt.Errorf("its timeout-minutes cannot be read: %w", err)
	}
	m, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("its timeout-minutes %q is no number", v)
	}
	return time.Duration(m * float64(time.Minute)), nil
}

// environment is a step's whole environment: the run's base, the runner's GITHUB_ and RUNNER_
// variables, the job's environment and the step's own, and PATH with the job's additions.
func (e *executor) environment(js *jobState, s *Step, actionPath string, files, step map[string]string, extraPath []string) []string {
	sel := e.sel
	gh := sel.Contexts.Github
	str := func(k string) string { return String(gh[k]) }
	runner := map[string]string{
		"CI": "true", "GITHUB_ACTIONS": "true", "HOME": e.opts.Home,
		"GITHUB_WORKSPACE": e.opts.Workspace, "GITHUB_EVENT_NAME": str("event_name"), "GITHUB_EVENT_PATH": str("event_path"),
		"GITHUB_SHA": str("sha"), "GITHUB_REF": str("ref"), "GITHUB_REF_NAME": str("ref_name"), "GITHUB_REF_TYPE": str("ref_type"),
		"GITHUB_HEAD_REF": str("head_ref"), "GITHUB_BASE_REF": str("base_ref"), "GITHUB_REPOSITORY": str("repository"),
		"GITHUB_REPOSITORY_OWNER": str("repository_owner"), "GITHUB_RUN_ATTEMPT": str("run_attempt"), "GITHUB_ACTOR": str("actor"),
		"GITHUB_SERVER_URL": str("server_url"), "GITHUB_API_URL": str("api_url"), "GITHUB_GRAPHQL_URL": str("graphql_url"),
		"GITHUB_WORKFLOW": js.n.wf.Name, "GITHUB_JOB": js.n.job.ID, "GITHUB_ACTION": firstNonEmpty(s.ID, "__run"),
		"RUNNER_TEMP": js.temp, "RUNNER_OS": String(sel.Contexts.Runner["os"]), "RUNNER_ARCH": String(sel.Contexts.Runner["arch"]),
		"RUNNER_TOOL_CACHE": filepath.Join(e.opts.Home, "toolcache"),
	}
	if e.opts.RunIncomplete != "" {
		runner[RunIncompleteFile] = e.opts.RunIncomplete
	}
	if actionPath != "" {
		runner["GITHUB_ACTION_PATH"] = actionPath
	}
	maps.Copy(runner, files)
	full := slices.Clone(e.opts.BaseEnv)
	js.mu.Lock()
	jobEnv, jobPath := maps.Clone(js.env), slices.Clone(js.path)
	js.mu.Unlock()
	merged := map[string]string{}
	maps.Copy(merged, runner)
	maps.Copy(merged, jobEnv)
	maps.Copy(merged, step)
	if e.opts.StepEnv != nil {
		maps.Copy(merged, e.opts.StepEnv(s, merged))
	}
	path := slices.Concat(e.opts.Path, extraPath, jobPath, e.opts.BasePath)
	merged["PATH"] = strings.Join(path, string(os.PathListSeparator))
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		full = append(full, k+"="+merged[k])
	}
	return full
}

// readFileCommands reads what a step wrote to GITHUB_OUTPUT, GITHUB_ENV and GITHUB_PATH.
func readFileCommands(files map[string]string) (stepEffect, error) {
	var effect stepEffect
	var err error
	if effect.outputs, err = ReadKeyValues(files["GITHUB_OUTPUT"]); err != nil {
		return effect, err
	}
	if effect.env, err = ReadKeyValues(files["GITHUB_ENV"]); err != nil {
		return effect, err
	}
	raw, err := os.ReadFile(files["GITHUB_PATH"])
	if err != nil {
		return effect, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			effect.path = append([]string{line}, effect.path...)
		}
	}
	return effect, nil
}

// ReadKeyValues reads a file command's `name=value` and `name<<DELIMITER` lines, as a runner
// reads GITHUB_OUTPUT and GITHUB_ENV:
// https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-commands#multiline-strings.
func ReadKeyValues(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if name, delim, ok := strings.Cut(line, "<<"); ok && !strings.Contains(name, "=") {
			var value []string
			closed := false
			for sc.Scan() {
				if sc.Text() == delim {
					closed = true
					break
				}
				value = append(value, sc.Text())
			}
			if !closed {
				return nil, fmt.Errorf("%s: %s<<%s is never closed", path, name, delim)
			}
			out[name] = strings.Join(value, "\n")
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s: the line %q is neither name=value nor name<<delimiter", path, line)
		}
		out[name] = value
	}
	return out, sc.Err()
}

// composite runs a local action's steps in order, with its inputs and its own steps context,
// and returns the call's effect: the action's outputs, and the environment and PATH its steps
// added.
func (e *executor) composite(js *jobState, call *Step, caller Contexts, res *StepResult) stepEffect {
	a := call.Action
	c := caller.Clone()
	c.Steps, c.Unread = map[string]StepState{}, map[string]string{}
	c.Inputs = map[string]any{}
	c.Github = maps.Clone(c.Github)
	c.Github["action_path"] = filepath.Join(e.opts.Workspace, strings.TrimPrefix(a.Path, "./"))
	for name, in := range a.Inputs {
		raw, ok := lookupFold(call.With, name)
		if !ok {
			raw = in.Default
		}
		v, err := Interpolate(raw, caller)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its input %s cannot be read: %v", name, err)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		c.Inputs[name] = v
	}
	for name := range call.With {
		if _, ok := lookupFold(a.Inputs, name); !ok {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("the call passes %s, which %s does not declare", name, a.File)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
	}
	callEnv := map[string]string{}
	for k, raw := range call.Env {
		v, err := Interpolate(raw, caller)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its env %s cannot be read: %v", k, err)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		callEnv[k] = v
	}
	actionPath := filepath.Join(e.opts.Workspace, strings.TrimPrefix(a.Path, "./"))
	total := stepEffect{env: map[string]string{}, outcome: ResultSuccess, tools: map[string]string{}}
	res.Command = call.Uses
	res.Started = time.Now()
	// The job's rules, inside the action: a failed check does not stop the children after it, and
	// a failed preparation or completion leaves the children after it that would run on a
	// healthy job incomplete, while those that run on a failed one (always(), failure()) run.
	prepFailed, checkFailed, checkIncomplete := "", "", ""
	for _, s := range a.Steps {
		if !s.Marker.Runs() {
			if s.ID != "" {
				c.Unread[s.ID] = s.Marker.String()
			}
			continue
		}
		c.JobStatus = ResultSuccess
		if prepFailed != "" {
			c.JobStatus = ResultFailure
		}
		child := StepResult{Identity: js.n.key + "/" + stepKey(call) + ">" + a.File + "#" + stepKey(s), Index: -1, File: s.File, Line: s.Line, Job: js.n.display, Name: s.Display(), Class: string(s.Marker.Class), SelectedBy: res.SelectedBy, Advisory: res.Advisory}
		effect, decided := decideStep(s, c, prepFailed, false, &child, s.ContinueOnError)
		switch {
		case decided:
		case s.Uses != "":
			effect = e.remoteIn(js, s, c, &child, total.path)
		default:
			extra := maps.Clone(callEnv)
			maps.Copy(extra, total.env)
			effect = e.script(js, s, c, extra, total.path, actionPath, &child)
		}
		if s.ID != "" {
			c.Steps[s.ID] = stepState(effect, child.Advisory)
		}
		maps.Copy(total.env, effect.env)
		total.path = append(slices.Clone(effect.path), total.path...)
		maps.Copy(total.tools, effect.tools)
		// A check child never stops the children after it, failed or incomplete; any other child
		// that did not succeed does. The call is incomplete when a child is, else failed when a
		// check failed.
		if child.Status == StepIncomplete && !child.Advisory && checkIncomplete == "" {
			checkIncomplete = s.Display() + ": " + child.Reason
		}
		if (effect.outcome == ResultFailure || effect.outcome == ResultCancelled) && !child.Advisory {
			switch {
			case s.Marker.Class == ClassCheck:
				if checkFailed == "" {
					checkFailed = s.Display() + ": " + child.Reason
				}
			case prepFailed == "":
				prepFailed = s.Display()
			}
		}
		e.add(child)
	}
	switch {
	case prepFailed != "":
		total.outcome, total.reason = ResultCancelled, "a preparation of the action failed: "+prepFailed
	case checkIncomplete != "":
		total.outcome, total.reason = ResultCancelled, checkIncomplete
	case checkFailed != "":
		total.outcome, total.reason = ResultFailure, checkFailed
	}
	total.outputs = map[string]string{}
	for name, expr := range a.Outputs {
		v, err := Interpolate(expr, c)
		if err != nil {
			total.outcome, total.reason = ResultCancelled, fmt.Sprintf("its output %s cannot be read: %v", name, err)
			break
		}
		total.outputs[name] = v
	}
	res.Finished = time.Now()
	res.Seconds = res.Finished.Sub(res.Started).Seconds()
	res.Status, res.Reason = statusOf(total), total.reason
	return total
}

// remote runs a job's step that names a remote action, through the command's own
// implementation of it.
func (e *executor) remote(js *jobState, s *Step, c Contexts, res *StepResult) stepEffect {
	return e.remoteIn(js, s, c, res, nil)
}

func (e *executor) remoteIn(js *jobState, s *Step, c Contexts, res *StepResult, extraPath []string) stepEffect {
	name, _ := RemoteName(s.Uses)
	impl, ok := e.opts.Actions[name]
	if !ok {
		res.Status, res.Reason = StepIncomplete, "UNKNOWN: this command has no implementation of "+name
		return stepEffect{outcome: ResultCancelled, reason: res.Reason}
	}
	with := map[string]string{}
	for k, raw := range s.With {
		v, err := Interpolate(raw, c)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its input %s cannot be read: %v", k, err)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		with[k] = v
	}
	env := map[string]string{}
	for k, raw := range s.Env {
		v, err := Interpolate(raw, c)
		if err != nil {
			res.Status, res.Reason = StepIncomplete, fmt.Sprintf("its env %s cannot be read: %v", k, err)
			return stepEffect{outcome: ResultCancelled, reason: res.Reason}
		}
		env[k] = v
	}
	full := e.environment(js, s, "", nil, env, extraPath)
	res.Command = s.Uses
	res.Started = time.Now()
	e.slots <- struct{}{}
	stepCtx, spent := js.clock.step(js.ctx)
	release := sync.OnceFunc(func() { spent(); <-e.slots })
	defer release()
	e.logf("▶ %s: %s", js.n.display, s.Display())
	got, err := impl(stepCtx, ActionCall{Uses: s.Uses, With: with, Env: full, Workspace: e.opts.Workspace, Home: e.opts.Home, RunnerTemp: js.temp, Job: js.n.display})
	res.Finished = time.Now()
	res.Seconds = res.Finished.Sub(res.Started).Seconds()
	effect := stepEffect{outputs: got.Outputs, env: got.Env, path: got.Path, tools: got.Tools, outcome: ResultSuccess}
	switch {
	case err != nil:
		res.Status, res.Reason = StepIncomplete, err.Error()
		effect.outcome = ResultCancelled
	case got.Incomplete != "":
		res.Status, res.Reason = StepIncomplete, got.Incomplete
		effect.outcome = ResultCancelled
	case got.Failed != "":
		res.Status, res.Reason = StepFailed, got.Failed
		effect.outcome = ResultFailure
	default:
		res.Status = StepPassed
	}
	effect.reason = res.Reason
	e.logf("%s %s: %s (%s, %.1fs) %s", mark(res.Status), js.n.display, s.Display(), res.Status, res.Seconds, res.Reason)
	release()
	return effect
}

// acquire takes a slot for step s, or every slot for a step opts.Exclusive names, and returns the
// release of what it took. One exclusive step takes the slots at a time, so two never hold part
// of them each and wait on the other.
func (e *executor) acquire(s *Step) func() {
	n := 1
	if e.opts.Exclusive != nil && e.opts.Exclusive(s) {
		n = cap(e.slots)
		e.exclusive.Lock()
		defer e.exclusive.Unlock()
	}
	for range n {
		e.slots <- struct{}{}
	}
	return func() {
		for range n {
			<-e.slots
		}
	}
}
