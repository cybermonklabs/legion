package run

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nektos/act/pkg/workflowpattern"
)

// ExecOptions is how ExecuteCI runs a plan on this machine.
type ExecOptions struct {
	// Workspace is the execution tree at the checked merge: every step's GITHUB_WORKSPACE.
	Workspace string
	// Home is every step's HOME, owned by the command.
	Home string
	// Out is this invocation's own directory: logs, runner temp, the event payload, artifacts.
	Out string
	// Jobs bounds the step processes that run at once; 0 is one.
	Jobs int
	// Path are directories first on every step's PATH; BasePath the runner's own PATH after the
	// directories each job's steps add.
	Path, BasePath []string
	// BaseEnv is the rest of every step's environment: locale, proxies, certificates.
	BaseEnv []string
	// Actions are the command's implementations of the remote actions a prepare step may name.
	Actions map[string]LocalAction
	// Secret wraps a command that must receive the named secret, so the secret reaches that
	// child alone; nil when no secret can be handed.
	Secret func(names []string) (wrap, env []string, err error)
	// Changed is the change's file list, base M to head H, which a workflow's `paths:` reads.
	Changed []string
	// RunIncomplete is the run's file RunIncompleteFile names, or "" for none.
	RunIncomplete string
	// TempDir holds the steps' captured output and script files; "" is this process's TMPDIR.
	TempDir string
	// StepEnv, when set, gives the variables to set in step s's environment on top of env, the
	// step's own.
	StepEnv func(s *Step, env map[string]string) map[string]string
	// SelectOnly runs the router job alone and decides every other step without running it.
	SelectOnly bool
	// RecordGroup, when set, records each step's process group as it starts, beside the tree, so
	// a run that dies leaves them for the next run to end.
	RecordGroup func(pgid int) error
	// RunToken is the value every step holds in gitx.RunTokenEnv: a group still running at a job's
	// end is the job's own only when a process of it holds it.
	RunToken string
	// Log receives one line as each step starts and ends.
	Log io.Writer
	// Unrouted runs workflows that hold no paths filter, as pull_request_target's do: their own
	// conditions alone select the work, so a run with no router is no unknown selection.
	Unrouted bool
	// Exclusive, when set, names the steps that take every slot, so that no other step runs beside
	// them: a step of several GiB, two of which would not fit the machine's memory together.
	Exclusive func(s *Step) bool
}

// LocalAction is the command's own implementation of a remote action.
type LocalAction func(ctx context.Context, call ActionCall) (ActionEffect, error)

// ActionCall is one call of a remote action: its inputs, interpolated, and where it runs.
type ActionCall struct {
	Uses       string
	With       map[string]string
	Env        []string
	Workspace  string
	Home       string
	RunnerTemp string
	Job        string
}

// ActionEffect is what a local action left the job: its outputs, the directories it put on
// PATH, the environment it set, the tools it installed with their versions, or why it could not.
type ActionEffect struct {
	Outputs    map[string]string
	Path       []string
	Env        map[string]string
	Tools      map[string]string
	Failed     string
	Incomplete string
}

// ExecuteCI runs the selected work of plan under selection: every job a pull request's run
// would start whose steps hold a check or a completion, the jobs those need, and in each such job
// the preparation, checks and completions its conditions select. A step outside the scope is not
// run. The router job (the one whose step runs the paths filter) is run in full, and its outputs
// are read twice: as CI computes them, and with each path-routed output read as the filter's
// own verdict (the lane rewrite), which is what selects the run's work; each step's result says
// which view selected it.
func ExecuteCI(ctx context.Context, plan CIPlan, selection CISelection, opts ExecOptions) (CIResult, error) {
	if opts.Jobs <= 0 {
		opts.Jobs = 1
	}
	e := &executor{
		plan:  plan,
		sel:   selection,
		opts:  opts,
		slots: make(chan struct{}, opts.Jobs),
		once:  map[string]*sharedStep{},
		res:   CIResult{Selection: selection, Started: time.Now()},
	}
	nodes, err := e.graph()
	if err != nil {
		return CIResult{}, err
	}
	var wg sync.WaitGroup
	for _, n := range nodes {
		if !n.needed {
			continue
		}
		go func() {
			for _, m := range n.needs {
				<-m.done
			}
			close(n.needsDone)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.runNode(ctx, n)
		}()
	}
	wg.Wait()
	for _, n := range nodes {
		if !n.needed {
			e.notRun(n, "its workflow's jobs the run reaches hold no check")
		}
	}
	e.res.Finished = time.Now()
	e.verdict(ctx)
	sort.SliceStable(e.res.Steps, func(i, j int) bool { return e.res.Steps[i].Identity < e.res.Steps[j].Identity })
	return e.res, nil
}

type executor struct {
	plan  CIPlan
	sel   CISelection
	opts  ExecOptions
	slots chan struct{}
	// exclusive is held while an exclusive step takes every slot.
	exclusive sync.Mutex
	// prep is held by each preparation: the jobs' installs and generators share this machine's
	// tree, HOME and caches, where CI gives each job a runner of its own, so they run one at a
	// time. A check takes no lock: it starts once its own job's preparations are done, beside
	// another job's preparation.
	prep sync.Mutex
	// commands holds one lock for each preparation command (commandLock).
	commands map[string]*sync.Mutex
	mu       sync.Mutex
	once     map[string]*sharedStep
	res      CIResult
	// router is the node whose steps run the paths filter, and filterSteps those steps' ids, in
	// order: ci.yaml's changes job once ran three.
	router      *node
	filterSteps []string
	reasons     []string
}

// node is one job of the run: a job with steps, or a call of a reusable workflow.
type node struct {
	key, display string
	wf           *Workflow
	job          *Job
	caller       *node
	needs        []*node
	callees      []*node
	needed       bool
	done         chan struct{}
	// decided closes once the job's own decision is made: run or not, and a call's inputs read.
	// A called job waits for its call's decision; a job that needs the call waits for done,
	// which a call closes once its called jobs have ended, as GitHub's run does.
	decided chan struct{}
	decide  sync.Once
	// needsDone closes when every job n needs has ended; inputsReady when a call's inputs are all
	// read. A job whose condition holds whatever its needs decide starts before needsDone, and
	// each of its reads of what they decide waits for it.
	needsDone   chan struct{}
	inputsReady chan struct{}

	// Written by the node's own goroutine before done closes; mu guards inputs, which a call
	// that started early finishes after its needs end, and pending names those inputs.
	mu         sync.Mutex
	pending    map[string]bool
	inputsErr  error
	result     string
	reason     string
	outputs    map[string]string
	ciOutputs  map[string]string
	inputs     map[string]any
	ciInputs   map[string]any
	secrets    map[string]string
	selectedCI bool
	// recorded is set, before its caller is decided, on a called job whose steps the caller's
	// incompleteJob recorded already.
	recorded bool
}

// graph is the run's job graph: every job of every workflow the event starts, each reusable
// workflow's jobs under the job that calls it, and which of them the run needs.
func (e *executor) graph() ([]*node, error) {
	var nodes []*node
	var add func(wf *Workflow, caller *node, prefix string) error
	add = func(wf *Workflow, caller *node, prefix string) error {
		byID := map[string]*node{}
		var own []*node
		for _, j := range wf.Jobs {
			n := &node{key: prefix + wf.Path + "#" + j.ID, wf: wf, job: j, caller: caller, done: make(chan struct{}), decided: make(chan struct{}), needsDone: make(chan struct{}), inputsReady: make(chan struct{})}
			// GitHub names a job by its name:, else its id, and a called workflow's job after the
			// job that calls it. A name that holds an expression is named by its value, read with
			// the run's contexts; one that reads what this run cannot know keeps its text.
			n.display = firstNonEmpty(j.Name, j.ID)
			if strings.Contains(j.Name, "${{") {
				if name, err := Interpolate(j.Name, e.sel.Contexts); err == nil && name != "" {
					n.display = name
				}
			}
			if caller != nil {
				n.display = caller.display + " / " + n.display
			}
			byID[j.ID] = n
			own = append(own, n)
			nodes = append(nodes, n)
			if caller != nil {
				caller.callees = append(caller.callees, n)
			}
			if j.Called != nil {
				if err := add(j.Called, n, n.key+">"); err != nil {
					return err
				}
			}
		}
		for _, n := range own {
			for _, need := range n.job.Needs {
				m := byID[need]
				if m == nil {
					return fmt.Errorf("%s: job %s needs %s, which the workflow does not hold", wf.Path, n.job.ID, need)
				}
				n.needs = append(n.needs, m)
			}
		}
		return nil
	}
	for _, wf := range e.plan.Roots {
		on, err := e.triggered(wf)
		if err != nil {
			return nil, err
		}
		if !on {
			continue
		}
		if err := add(wf, nil, ""); err != nil {
			return nil, err
		}
	}
	for _, n := range nodes {
		for _, s := range n.job.Steps {
			if s.Uses != "" {
				if name, ok := RemoteName(s.Uses); ok && name == "dorny/paths-filter" {
					if e.router != nil && e.router != n {
						return nil, fmt.Errorf("both %s and %s run the paths filter", e.router.key, n.key)
					}
					e.router = n
					e.filterSteps = append(e.filterSteps, s.ID)
				}
			}
		}
	}
	// A job is needed when it holds a check or a completion, and so is every job it needs and
	// the call that starts it.
	var need func(n *node)
	need = func(n *node) {
		if n.needed {
			return
		}
		n.needed = true
		for _, m := range n.needs {
			need(m)
		}
		if n.caller != nil {
			need(n.caller)
		}
	}
	for _, n := range nodes {
		if n.job.Called == nil && holdsVerdict(n.job.Steps) {
			need(n)
		}
	}
	return nodes, nil
}

// RemoteName is the path of a remote `uses:` without its ref, and whether uses names one.
func RemoteName(uses string) (string, bool) {
	if uses == "" || strings.HasPrefix(uses, "./") || strings.HasPrefix(uses, "docker://") {
		return "", false
	}
	name, _, _ := strings.Cut(uses, "@")
	return name, true
}

// holdsVerdict reports whether steps, or a local action they call, hold a check or a completion.
func holdsVerdict(steps []*Step) bool {
	for _, s := range steps {
		switch s.Marker.Class {
		case ClassCheck, ClassCompletion:
			return true
		}
		if s.Action != nil && s.Marker.Runs() && holdsVerdict(s.Action.Steps) {
			return true
		}
	}
	return false
}

// Started is each root of plan that selection's event starts, given the change's files.
func Started(plan CIPlan, selection CISelection, changed []string) ([]*Workflow, error) {
	e := &executor{sel: selection, opts: ExecOptions{Changed: changed}}
	var out []*Workflow
	for _, wf := range plan.Roots {
		ok, err := e.triggered(wf)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, wf)
		}
	}
	return out, nil
}

// triggered reports whether the selection's event starts wf: its event, the action's types, the
// base branch and the changed paths, as the workflow's own `on:` reads them.
func (e *executor) triggered(wf *Workflow) (bool, error) {
	if !slices.Contains(wf.On, e.sel.Event) {
		return false, nil
	}
	f := wf.Triggers[e.sel.Event]
	if len(f.Types) > 0 && !slices.Contains(f.Types, e.sel.Action) {
		return false, nil
	}
	if len(f.Types) == 0 && (e.sel.Event == "pull_request" || e.sel.Event == "pull_request_target") && !slices.Contains([]string{"opened", "synchronize", "reopened"}, e.sel.Action) {
		return false, nil
	}
	// act's workflowpattern is GitHub's filter pattern reading: Skip is true when no name
	// matches the include patterns, Filter when every name matches the ignore patterns.
	for _, f := range []struct {
		patterns []string
		names    []string
		match    func([]*workflowpattern.WorkflowPattern, []string, workflowpattern.TraceWriter) bool
	}{
		{f.Branches, []string{e.sel.TargetRef}, workflowpattern.Skip},
		{f.BranchesIgnore, []string{e.sel.TargetRef}, workflowpattern.Filter},
		{f.Paths, e.opts.Changed, workflowpattern.Skip},
		{f.PathsIgnore, e.opts.Changed, workflowpattern.Filter},
	} {
		if len(f.patterns) == 0 {
			continue
		}
		compiled, err := workflowpattern.CompilePatterns(f.patterns...)
		if err != nil {
			return false, fmt.Errorf("%s: the filter patterns %v do not compile: %w", wf.Path, f.patterns, err)
		}
		if f.match(compiled, f.names, &workflowpattern.EmptyTraceWriter{}) {
			return false, nil
		}
	}
	return true, nil
}

// runNode waits for what n needs, decides whether it runs, and runs its steps. A job whose
// condition holds whatever its needs decide (earlyStart) starts without waiting for them; each of
// its reads of their results waits (awaitReads).
func (e *executor) runNode(ctx context.Context, n *node) {
	defer close(n.done)
	defer n.markDecided()
	cancelled := func() {
		n.result, n.reason = ResultCancelled, "cancelled: "+context.Cause(ctx).Error()
		e.notRun(n, n.reason)
	}
	if n.caller != nil {
		select {
		case <-n.caller.decided:
		case <-ctx.Done():
			cancelled()
			return
		}
		if n.caller.result != ResultSuccess {
			n.result, n.reason = ResultSkipped, "the job that calls its workflow did not run: "+n.caller.reason
			if !n.recorded {
				e.notRun(n, n.reason)
			}
			return
		}
	}
	if !earlyStart(n.job.If) {
		select {
		case <-n.needsDone:
		case <-ctx.Done():
			cancelled()
			return
		}
	}
	if err := e.awaitReads(ctx, n, n.job.If); err != nil {
		e.incompleteJob(n, err.Error())
		return
	}
	c, ci := e.jobContexts(n)
	run, err := Condition(n.job.If, c)
	if err != nil {
		e.incompleteJob(n, "its condition cannot be judged: "+err.Error())
		return
	}
	n.selectedCI, _ = Condition(n.job.If, ci)
	if n.caller != nil {
		n.selectedCI = n.selectedCI && n.caller.selectedCI
	}
	// A job runs when either view selects it: CI's own conditions, or the lane rewrite's. A
	// condition that reads a lane output negated (`!= 'true'`) is true in CI's view alone.
	if !run && !n.selectedCI {
		n.result, n.reason = ResultSkipped, fmt.Sprintf("its condition %q is false", n.job.If)
		e.notRun(n, n.reason)
		return
	}
	if n.job.Called != nil {
		if err := e.callInputs(n, c, ci); err != nil {
			e.incompleteJob(n, err.Error())
			return
		}
		n.result = ResultSuccess
		n.markDecided()
		n.result = callResult(ctx, n)
		return
	}
	if n.job.Strategy != nil {
		e.incompleteJob(n, "UNKNOWN: a job with a strategy matrix is not expanded by this command")
		return
	}
	if n.job.Container != "" {
		e.incompleteJob(n, "UNKNOWN: the job runs in the container "+n.job.Container+", which this command does not start")
		return
	}
	e.runJob(ctx, n, c, ci)
}

func (n *node) markDecided() {
	n.decide.Do(func() { close(n.decided) })
}

// callResult waits for a call's called jobs to end and is the call's result: failure when one of
// them failed or was cancelled, success otherwise.
func callResult(ctx context.Context, n *node) string {
	result := ResultSuccess
	for _, c := range n.callees {
		if !c.needed {
			// A called job the run never starts (it holds no check, and no needed job needs it).
			continue
		}
		select {
		case <-c.done:
		case <-ctx.Done():
			return ResultCancelled
		}
		if c.result == ResultFailure || c.result == ResultCancelled {
			result = ResultFailure
		}
	}
	return result
}

// earlyStart reports whether a job's condition holds whatever the jobs it needs decide: it reads
// none of them and calls always() or cancelled(), so no implicit success() reads their results.
func earlyStart(cond string) bool {
	c := strings.ToLower(cond)
	return !strings.Contains(c, "needs.") && !strings.Contains(c, "success()") && !strings.Contains(c, "failure()") &&
		(strings.Contains(c, "always()") || strings.Contains(c, "cancelled()"))
}

var inputRef = regexp.MustCompile(`inputs\.([A-Za-z0-9_-]+)`)

// awaitReads waits until what text reads of n's needs and of its call's inputs is decided: the
// jobs n needs have ended where text reads needs, and the call's inputs that read needs are read
// where text reads one of them.
func (e *executor) awaitReads(ctx context.Context, n *node, text string) error {
	wait := func(ch <-chan struct{}) error {
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("cancelled: %w", context.Cause(ctx))
		}
	}
	if strings.Contains(text, "needs.") {
		// A called job's own needs, and its call's: CI starts the called workflow only once the
		// jobs its call needs have ended.
		for m := n; m != nil; m = m.caller {
			if err := wait(m.needsDone); err != nil {
				return err
			}
		}
	}
	if n.caller == nil || len(n.caller.pending) == 0 {
		return nil
	}
	for _, m := range inputRef.FindAllStringSubmatch(text, -1) {
		if n.caller.pending[m[1]] {
			if err := wait(n.caller.inputsReady); err != nil {
				return err
			}
			return n.caller.inputsErr
		}
	}
	return nil
}

// jobContexts is the contexts a job's condition and steps read: the run's own, with the job's
// needs and inputs, in the local view and in CI's.
func (e *executor) jobContexts(n *node) (Contexts, Contexts) {
	c := e.sel.Contexts.Clone()
	c.Github = maps.Clone(c.Github)
	c.Github["job"] = n.job.ID
	c.Env = map[string]string{}
	c.Needs = map[string]Need{}
	c.Steps = map[string]StepState{}
	c.Unread = map[string]string{}
	ci := c.Clone()
	ci.Needs = map[string]Need{}
	status := ResultSuccess
	for _, m := range n.needs {
		select {
		case <-m.done:
		default:
			// Not ended yet: a job that started early reads it only after awaitReads.
			continue
		}
		c.Needs[m.job.ID] = Need{Outputs: m.outputs, Result: m.result}
		ci.Needs[m.job.ID] = Need{Outputs: m.ciOutputs, Result: m.result}
		if e.opts.SelectOnly && m != e.router {
			for _, v := range []*Contexts{&c, &ci} {
				if v.UnreadNeeds == nil {
					v.UnreadNeeds = map[string]string{}
				}
				v.UnreadNeeds[strings.ToLower(m.job.ID)] = "a select-only run did not run"
			}
		}
		if m.result != ResultSuccess {
			status = ResultFailure
		}
	}
	c.JobStatus, ci.JobStatus = status, status
	if n.caller != nil {
		n.caller.mu.Lock()
		c.Inputs, ci.Inputs = maps.Clone(n.caller.inputs), maps.Clone(n.caller.ciInputs)
		n.caller.mu.Unlock()
		c.Secrets, ci.Secrets = n.caller.secrets, n.caller.secrets
	} else {
		c.NoInputs, ci.NoInputs = true, true
	}
	return c, ci
}

// callInputs evaluates a reusable workflow call's `with:` and `secrets:` into its workflow's
// inputs, each input's default where the call names none. A call that started before its needs
// ended leaves each input that reads them pending, and reads those once the needs end, closing
// inputsReady; a call with none pending closes it at once.
func (e *executor) callInputs(n *node, c, ci Contexts) error {
	called := n.job.Called
	n.inputs, n.ciInputs = map[string]any{}, map[string]any{}
	n.pending = map[string]bool{}
	needsEnded := false
	select {
	case <-n.needsDone:
		needsEnded = true
	default:
	}
	read := func(c, ci Contexts, names func(string) bool) (map[string]any, map[string]any, error) {
		local, ciView := map[string]any{}, map[string]any{}
		for name, in := range called.Inputs {
			if !names(name) {
				continue
			}
			raw, ok := lookupFold(n.job.With, name)
			if !ok && in.Required {
				return nil, nil, fmt.Errorf("the call passes no %s, which %s requires", name, called.Path)
			}
			if !ok {
				raw = in.Default
			}
			for _, view := range []struct {
				c   Contexts
				out map[string]any
			}{{c, local}, {ci, ciView}} {
				v, err := Interpolate(raw, view.c)
				if err != nil {
					return nil, nil, fmt.Errorf("the call's input %s cannot be read: %w", name, err)
				}
				view.out[name] = typedInput(v, in.Type)
			}
		}
		return local, ciView, nil
	}
	for name := range called.Inputs {
		if raw, _ := lookupFold(n.job.With, name); !needsEnded && strings.Contains(raw, "needs.") {
			n.pending[name] = true
		}
	}
	local, ciView, err := read(c, ci, func(name string) bool { return !n.pending[name] })
	if err != nil {
		return err
	}
	n.inputs, n.ciInputs = local, ciView
	for name := range n.job.With {
		if _, ok := lookupFold(called.Inputs, name); !ok {
			return fmt.Errorf("the call passes %s, which %s does not declare", name, called.Path)
		}
	}
	n.secrets = map[string]string{}
	if n.job.SecretsInherit {
		maps.Copy(n.secrets, c.Secrets)
	}
	for name, expr := range n.job.Secrets {
		ref, ok := secretRef(expr)
		if !ok {
			return fmt.Errorf("the call's secret %s is %q, which this command cannot hand on", name, expr)
		}
		if _, held := lookupFold(c.Secrets, ref); held {
			n.secrets[name] = ref
		}
	}
	if len(n.pending) == 0 {
		close(n.inputsReady)
		return nil
	}
	go func() {
		defer close(n.inputsReady)
		<-n.needsDone
		c, ci := e.jobContexts(n)
		local, ciView, err := read(c, ci, func(name string) bool { return n.pending[name] })
		if err == nil {
			n.mu.Lock()
			maps.Copy(n.inputs, local)
			maps.Copy(n.ciInputs, ciView)
			n.mu.Unlock()
		}
		n.inputsErr = err
	}()
	return nil
}

// typedInput is a reusable workflow's input value as its type reads it.
func typedInput(v, typ string) any {
	switch typ {
	case "boolean":
		return v == "true"
	case "number":
		var f float64
		if _, err := fmt.Sscan(v, &f); err == nil {
			return f
		}
	}
	return v
}

// secretRef is the name of the secret expr reads whole, `${{ secrets.NAME }}`.
func secretRef(expr string) (string, bool) {
	m := secretExpr.FindStringSubmatch(strings.TrimSpace(expr))
	if m == nil {
		return "", false
	}
	return m[1], true
}

var secretExpr = regexp.MustCompile(`^\$\{\{\s*secrets\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}$`)

// notRun records every verdict step of n as not applicable, with the reason.
func (e *executor) notRun(n *node, reason string) {
	if n.job.Called != nil {
		return
	}
	e.record(n, n.job.Steps, StepNotApplicable, reason)
}

// incompleteJob makes a job that should run but cannot incomplete: its result is cancelled, with
// the reason, and every verdict step of it and of the jobs it calls is recorded incomplete, once:
// a called job of it records nothing more.
func (e *executor) incompleteJob(n *node, reason string) {
	n.result, n.reason = ResultCancelled, reason
	e.mu.Lock()
	e.reasons = append(e.reasons, n.display+": "+reason)
	e.mu.Unlock()
	var walk func(*node)
	walk = func(m *node) {
		m.recorded = true
		if m.job.Called == nil {
			e.record(m, m.job.Steps, StepIncomplete, reason)
		}
		for _, c := range m.callees {
			walk(c)
		}
	}
	walk(n)
}

func (e *executor) record(n *node, steps []*Step, status, reason string) {
	for _, s := range steps {
		switch {
		case s.Marker.Class == ClassCheck || s.Marker.Class == ClassCompletion:
			index := s.Index
			if s.Job == "" {
				index = -1
			}
			e.add(StepResult{Identity: n.key + "/" + stepKey(s), Index: index, File: s.File, Line: s.Line, Job: n.display, Name: s.Display(), Class: string(s.Marker.Class), Status: status, Reason: reason})
		case s.Action != nil && s.Marker.Runs():
			e.record(n, s.Action.Steps, status, reason)
		}
	}
}

func stepKey(s *Step) string {
	if s.ID != "" {
		return s.ID
	}
	return fmt.Sprintf("#%d", s.Index)
}

func (e *executor) add(r StepResult) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.res.Steps = append(e.res.Steps, r)
}

// verdict is the run's: incomplete where selected work did not complete or the selection is
// unknown, failed where a selected check, completion or preparation failed, else passed.
func (e *executor) verdict(ctx context.Context) {
	reasons := slices.Clone(e.reasons)
	if e.res.Filters.Generation != "" {
		reasons = append(reasons, "the filters fell open, so every job was selected: "+e.res.Filters.Generation)
	}
	if e.router == nil && !e.opts.Unrouted {
		reasons = append(reasons, "UNKNOWN: no job the event starts runs the paths filter, so nothing selected the run's work")
	}
	failed, incomplete := false, len(reasons) > 0
	verdicts := 0
	for _, r := range e.res.Steps {
		switch r.Status {
		case StepFailed:
			if !r.Advisory {
				failed = true
				reasons = append(reasons, fmt.Sprintf("%s: %s failed", r.Job, r.Name))
			}
		case StepIncomplete:
			// A report-only step that never ran is no finding: incomplete whatever its severity.
			incomplete = true
			reasons = append(reasons, fmt.Sprintf("%s: %s is incomplete: %s", r.Job, r.Name, r.Reason))
		case StepPassed:
		}
		if r.Class == string(ClassCheck) && r.Status != StepNotApplicable {
			verdicts++
		}
	}
	if verdicts == 0 {
		incomplete = true
		reasons = append(reasons, "UNKNOWN: the run judged no check")
	}
	if ctx.Err() != nil {
		incomplete = true
		reasons = append(reasons, "cancelled: "+context.Cause(ctx).Error())
	}
	e.res.Reasons = reasons
	// A check that failed is a known failure whatever the incomplete ones would have found, so
	// failed outranks incomplete; both are among the reasons.
	switch {
	case failed:
		e.res.Verdict = StepFailed
	case incomplete:
		e.res.Verdict = StepIncomplete
	default:
		e.res.Verdict = StepPassed
	}
}

// stepRefs are the step ids a step's expressions and script read.
func stepRefs(s *Step) []string {
	text := s.If + "\n" + s.Run
	for _, v := range s.Env {
		text += "\n" + v
	}
	for _, v := range s.With {
		text += "\n" + v
	}
	var ids []string
	for _, m := range stepRef.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	return ids
}

var stepRef = regexp.MustCompile(`steps\.([A-Za-z_][A-Za-z0-9_-]*)`)

// writesJobState reports whether a step's script, or a step of the action it calls, writes the
// job's environment or PATH, which every later step of the job reads: a local action's remote
// child (a setup action) leaves PATH and variables the job takes too.
func writesJobState(s *Step) bool {
	if strings.Contains(s.Run, "GITHUB_ENV") || strings.Contains(s.Run, "GITHUB_PATH") {
		return true
	}
	if s.Action != nil {
		for _, c := range s.Action.Steps {
			if c.Uses != "" || writesJobState(c) {
				return true
			}
		}
	}
	return false
}

// sanitize is s as one path element.
func sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '-'
	}, s)
	if len(s) > 80 {
		s = s[:80]
	}
	return path.Clean(strings.Trim(s, "-."))
}
