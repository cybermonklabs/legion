package mergebotgithub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const ownCITrustedRef = "HEAD"

const ownCIWorkflowDir = ".github/workflows/"

// ownCIWorkflowNodesMost is the most YAML nodes the reader reads in one copy of the workflow file, its
// aliases resolved and each 64 bytes of a node's text counting as one more node: seven times the
// 2,264 of the largest copy of ci.yaml the default branch has held. A copy of 5,400 one-line steps,
// at the budget, takes about 26 MB of allocation through the whole read, and a flow sequence just
// under ownCIWorkflowBytesMost about 35 MB before the budget refuses it.
const ownCIWorkflowNodesMost = 1 << 14

// ownCIWorkflowBytesMost is the most bytes the reader reads in one copy of the workflow file: about
// four times the 57 KB of the largest copy of ci.yaml the default branch has held.
const ownCIWorkflowBytesMost = 256 << 10

func (r Reads) ownCIWorkflowFact(ctx context.Context, token, owner, name string, run delivery.FetchedRun, job delivery.FetchedJob, failed string, passing mergebot.OwnCI) (mergebot.OwnCI, error) {
	why, err := r.ownCIWorkflowKept(ctx, token, owner, name, run, job, failed)
	switch {
	case err != nil:
		return ownCIFact(mergebot.OwnCIUnread, run.RunID, "workflow"), err
	case why != "":
		return ownCIFact(mergebot.OwnCINotPassed, run.RunID, why), nil
	}
	return passing, nil
}

func (r Reads) ownCIWorkflowKept(ctx context.Context, token, owner, name string, run delivery.FetchedRun, job delivery.FetchedJob, failed string) (string, error) {
	if !strings.HasPrefix(run.Path, ownCIWorkflowDir) || strings.ContainsAny(run.Path, "@?#") {
		return "", fmt.Errorf("the run's workflow path %q is not a file of %s", run.Path, ownCIWorkflowDir)
	}
	head, err := r.ownCIWorkflowAt(ctx, token, owner, name, run.HeadSHA, run.Path)
	if err != nil {
		return "", err
	}
	trusted, err := r.ownCIWorkflowAt(ctx, token, owner, name, ownCITrustedRef, run.Path)
	if err != nil {
		return "", err
	}
	why, err := ownCIWorkflowBroken(&head, trusted, job.Steps, failed)
	if err != nil {
		return "", fmt.Errorf("the default branch's %s: %w", run.Path, err)
	}
	if why == "" {
		return "", nil
	}
	fork, err := r.client.MergeBase(ctx, token, owner, name, ownCITrustedRef, run.HeadSHA)
	if err != nil {
		return "", err
	}
	forked, err := r.ownCIWorkflowAt(ctx, token, owner, name, fork, run.Path)
	if err != nil {
		return "", err
	}
	var judged *ownCIWorkflowFile
	if !bytes.Equal(head.text, forked.text) {
		judged = &head
	} else if why, _ = ownCIWorkflowBroken(nil, trusted, job.Steps, failed); why == "" {
		return "", nil
	}
	if again, err := ownCIWorkflowBroken(judged, forked, job.Steps, failed); err == nil && again == "" {
		return "", nil
	}
	return why, nil
}

// ownCIWorkFree is the keys of a step that may differ between the rules' copy and the head's, and
// nothing else may: they are its work. The reader cannot tell whether a step's work does what it
// says, and that work, with its job's env (ownCIJobFree), is the one thing a head may change
// without refusal. run is its script and uses the action
// it runs; with is that action's inputs and env the environment its script and action read. An
// honest change of the build changes these (a new flag, an action's new version, a new variable),
// and the reader cannot tell an honest one from a hostile one: a script that now ends in || true is
// a script change like any other. Every other key of a step (name, id, if, continue-on-error,
// shell, working-directory, timeout-minutes, background and the rest), also a key GitHub adds
// later, decides whether and how that work runs, so it must stand in the head as it stands in the
// rules' copy. parallel: is left out of a group step's comparison because its steps are compared
// as steps of their own.
var ownCIWorkFree = []string{"run", "uses", "with", "env", "parallel"}

// ownCIJobFree is the keys of a job that may differ: its steps, which ownCIKeepsSteps judges one
// by one, and its env, which is part of its steps' work as a step's env is. Every other key of the
// job (runs-on, container, services, defaults, if, needs, strategy, continue-on-error,
// timeout-minutes, permissions, name and the rest), also a key GitHub adds later, must stand as in
// the rules' copy: each decides whether the job runs, where, under which shell, or whether its
// failure counts. A container, for one, makes sh the default shell in place of bash.
var ownCIJobFree = []string{"steps", "env"}

// ownCIWorkflowFree is the keys of the workflow file that may differ: its jobs, which the reader
// judges one by one, its env, which is its steps' work, and on: and concurrency:, which decide
// which events start a run and which run GitHub cancels. No expression of a step reads those two,
// and the reader judges one pull_request run that has already run: the head's on: cannot change
// what its steps saw, and a cancelled run does not pass. Every other key, name: (which
// github.workflow reads), run-name:, permissions:, defaults: and any key GitHub adds later, must
// stand as in the rules' copy.
var ownCIWorkflowFree = []string{"jobs", "env", "on", "concurrency"}

// ownCIWorkflowBroken is the first rule of the rules copy that the run breaks, in this order, or ""
// where it breaks none: the run's listing (required_step); a job of the head's copy that may be
// named ci (workflow_job); such a job's continue-on-error (tolerated_job); a tolerance under its
// steps (tolerated_step); then the workflow's keys (ownCIWorkflowFree), the job's keys and its
// steps (required_step). With head nil, only the listing is judged.
func ownCIWorkflowBroken(head *ownCIWorkflowFile, rules ownCIWorkflowFile, steps []delivery.FetchedStep, failed string) (string, error) {
	var keys []string
	for key, job := range rules.Jobs {
		if job.namedCI(key) {
			keys = append(keys, key)
		}
	}
	if len(keys) != 1 {
		return "", fmt.Errorf("%d jobs named %s, not one", len(keys), mergebot.CICheck)
	}
	rulesKey := keys[0]
	rulesCI := rules.Jobs[rulesKey]
	required, mustRun := map[string][]ownCIRequired{}, map[string]bool{}
	for _, step := range ownCIFlatSteps(rulesCI.Steps) {
		name, named := strings.CutPrefix(step.key(), "name:")
		if !named {
			continue
		}
		must := ownCIAlways(step.If)
		mustRun[name] = mustRun[name] || must
		required[name] = append(required[name], ownCIRequired{optional: !must, always: step.If.Kind != 0})
	}
	for name := range required {
		if !mustRun[name] {
			delete(required, name)
		}
	}
	if !ownCIRequiredListed(steps, required, failed) {
		return "required_step", nil
	}
	if head == nil {
		return "", nil
	}
	type judged struct {
		job, kin ownCIWorkflowJob
		allowed  []ownCITolerance
	}
	tolerated := ownCITolerated(rulesCI)
	var jobs []judged
	for _, key := range slices.Sorted(maps.Keys(head.Jobs)) {
		candidate := head.Jobs[key]
		if !candidate.mayBeNamedCI(key) {
			continue
		}
		at := judged{job: candidate, kin: rulesCI, allowed: tolerated}
		if same, found := rules.Jobs[key]; found && key != rulesKey && ownCIKin(same, candidate) {
			at.kin, at.allowed = same, slices.Clone(tolerated)
			for _, rule := range ownCITolerated(same) {
				if name, named := strings.CutPrefix(rule.key, "name:"); !named || required[name] == nil {
					at.allowed = append(at.allowed, rule)
				}
			}
		}
		jobs = append(jobs, at)
	}
	if len(jobs) == 0 {
		return "workflow_job", nil
	}
	for _, at := range jobs {
		if at.job.tolerates && !at.kin.tolerates && !rulesCI.tolerates {
			return "tolerated_job", nil
		}
	}
	for _, at := range jobs {
		for _, found := range ownCITolerating(at.job) {
			if !slices.ContainsFunc(at.allowed, found.same) {
				return "tolerated_step", nil
			}
		}
	}
	if !ownCISameKeys(rules.root, head.root, ownCIWorkflowFree...) {
		return "required_step", nil
	}
	for _, at := range jobs {
		if !ownCISameKeys(at.kin.node, at.job.node, ownCIJobFree...) || !ownCIKeepsSteps(at.kin, at.job) {
			return "required_step", nil
		}
	}
	return "", nil
}

// ownCIKin is whether a head job that may be named ci, other than job ci, is judged against the
// rules' job of the same key instead of job ci: every key of the two but steps and env is the same
// (ownCIJobFree), and its name reads no needs output, which another job's steps set. Then GitHub
// names it in the head as it names it in the rules' copy, as its name, strategy and the rest are
// the rules' own.
func ownCIKin(rules, head ownCIWorkflowJob) bool {
	text, _ := ownCIScalar(&head.Name)
	return ownCISameKeys(rules.node, head.node, ownCIJobFree...) && !strings.Contains(text, "needs")
}

// ownCITolerance is a mapping under a job's steps that lets a failure pass: a step of the job
// (step), or a mapping that is not one, such as an action's input named continue-on-error, with the
// key it would have as a step.
type ownCITolerance struct {
	node *yaml.Node
	key  string
	step *ownCIWorkflowStep
}

// same is whether the tolerance is the rules' tolerance: a step with the same key and every key but
// its work the same (ownCIWorkFree), or for a step without a key, and for a mapping that is not a
// step, the same YAML node. A step's tolerance and an input's are never taken for each other.
func (t ownCITolerance) same(rule ownCITolerance) bool {
	if (t.step == nil) != (rule.step == nil) {
		return false
	}
	if t.step == nil || t.key == "" || rule.key == "" {
		return ownCISameNode(rule.node, t.node)
	}
	return t.key == rule.key && ownCISameKeys(rule.node, t.node, ownCIWorkFree...)
}

// ownCITolerating is each mapping under the job's steps that lets a failure pass, wherever an alias
// gives it its continue-on-error (ownCIToleratingSteps). The head's copy and the rules' copy are
// read the same way.
func ownCITolerating(job ownCIWorkflowJob) []ownCITolerance {
	flat := ownCIFlatSteps(job.Steps)
	steps := make(map[*yaml.Node]*ownCIWorkflowStep, len(flat))
	for _, step := range flat {
		steps[step.node] = step
	}
	var found []ownCITolerance
	for _, node := range ownCIToleratingSteps(&job.tree, map[*yaml.Node]bool{}, nil) {
		if step := steps[node]; step != nil {
			found = append(found, ownCITolerance{node: node, key: step.key(), step: step})
			continue
		}
		found = append(found, ownCITolerance{node: node})
	}
	return found
}

// ownCITolerated is the rules job's tolerating mappings (ownCITolerating), but its steps whose key
// a step of the job also holds without letting a failure pass.
func ownCITolerated(job ownCIWorkflowJob) []ownCITolerance {
	held := map[string]bool{}
	for _, step := range ownCIFlatSteps(job.Steps) {
		if !step.tolerates {
			held[step.key()] = true
		}
	}
	var tolerated []ownCITolerance
	for _, rule := range ownCITolerating(job) {
		if rule.key == "" || !held[rule.key] {
			tolerated = append(tolerated, rule)
		}
	}
	return tolerated
}

type ownCIRequired struct {
	optional bool
	always   bool
}

func ownCIRequiredListed(steps []delivery.FetchedStep, required map[string][]ownCIRequired, failed string) bool {
	failedAt := -1
	if failed != "" {
		failedAt = slices.IndexFunc(steps, func(step delivery.FetchedStep) bool {
			return step.Name == failed && step.Conclusion != nil && *step.Conclusion != "success" && *step.Conclusion != "skipped"
		})
	}
	for name, needs := range required {
		found := 0
		for i, step := range steps {
			if step.Name != name {
				continue
			}
			if found == len(needs) || step.Conclusion == nil {
				return false
			}
			need := needs[found]
			found++
			switch conclusion := *step.Conclusion; {
			case conclusion == "success":
			case i == failedAt:
			case conclusion == "skipped" && need.optional:
			case conclusion == "skipped" && failedAt >= 0 && i > failedAt && !need.always:
			default:
				return false
			}
		}
		if found != len(needs) {
			return false
		}
	}
	return true
}

// ownCIKeepsSteps is whether the head's job keeps the steps of the rules' job, each in the same
// order relative to the others it keeps and in the same parallel: group. A step with a key (its
// literal name, else its id, else for a nameless step its action or script) stands among the head's
// steps under that key with every key but its work (ownCIWorkFree) the same: its name, id, if:,
// continue-on-error, shell, working-directory, timeout-minutes, background and any other key. So
// an expression that reads a step by its id reads the same step, and a step's work cannot go under
// another condition, tolerance, shell or directory while it keeps its name. A step named by an
// expression has no key and stands as the same YAML node. A step that must run (no if: other than
// always() and no continue-on-error) with neither a name nor an id is not named in the run's
// listing, so nothing requires it.
//
// Each kept step stands where the rules' copy has it: among the job's own steps where it is one of
// them, else under a parallel: step that holds the head's copies of the same kept steps and none
// of another group's, with every key of its own but its work and parallel: the same. A step that
// runs beside another does not wait for it, so a group is part of how a step runs; so is its order,
// since a step that reads another's outcome sees nothing before it.
//
// The head may hold steps besides those, which either run, and fail the job when they fail, or are
// tolerated, which the tolerance check judges. But a step the head adds that does the work of a
// named rules step that must run (ownCIWorkForm) must run as one such step runs: every key of it
// but its name, id and work the same as that step's, and among the job's own steps or in a group
// as that step is. Otherwise a pull request could give a step's name to another and run its
// unchanged work under a condition, a tolerance, another shell or in another directory. The steps
// the head keeps for the rules' steps are not judged so: a change of their work is a change of
// what they do, which the reader does not judge. The check is linear in the steps: the rules'
// steps that must run go in buckets by their work, each with the set of the forms of their other
// keys.
func ownCIKeepsSteps(rules, head ownCIWorkflowJob) bool {
	kept, keptGroup := ownCIGroupedSteps(rules.Steps)
	held, heldGroup := ownCIGroupedSteps(head.Steps)
	keys := make([]string, len(held))
	for i, step := range held {
		keys[i] = step.key()
	}
	used, match := make([]bool, len(held)), map[int]int{}
	var pair func(rule, step int) bool
	pair = func(rule, step int) bool {
		if rule < 0 || step < 0 {
			return rule == step
		}
		if at, found := match[rule]; found {
			return at == step
		}
		if used[step] || !ownCISameKeys(kept[rule].node, held[step].node, ownCIWorkFree...) {
			return false
		}
		match[rule], used[step] = step, true
		return pair(keptGroup[rule], heldGroup[step])
	}
	runsAs := func(step *ownCIWorkflowStep, group int) string {
		return fmt.Sprintf("%t:%s", group < 0, ownCIFormBut(step.node, ownCIRunsAsFree...))
	}
	work := map[string]map[string]bool{}
	last := -1
	for k, step := range kept {
		key := step.key()
		named := strings.HasPrefix(key, "name:") || strings.HasPrefix(key, "id:")
		must := ownCIAlways(step.If) && !step.tolerates
		if must && !named {
			continue
		}
		keyless := key == ""
		if must && (step.Run.Kind != 0 || step.Uses.Kind != 0) {
			form := ownCIWorkForm(step)
			if work[form] == nil {
				work[form] = map[string]bool{}
			}
			work[form][runsAs(step, keptGroup[k])] = true
		}
		at := -1
		for i := last + 1; i < len(held); i++ {
			if used[i] || keys[i] != key {
				continue
			}
			if keyless && ownCISameNode(step.node, held[i].node) || !keyless && ownCISameKeys(step.node, held[i].node, ownCIWorkFree...) {
				at = i
				break
			}
		}
		if at < 0 {
			return false
		}
		match[k], used[at], last = at, true, at
		if !pair(keptGroup[k], heldGroup[at]) {
			return false
		}
	}
	for i, step := range held {
		if used[i] || step.Run.Kind == 0 && step.Uses.Kind == 0 {
			continue
		}
		if forms, found := work[ownCIWorkForm(step)]; found && !forms[runsAs(step, heldGroup[i])] {
			return false
		}
	}
	return true
}

// ownCIRunsAsFree is the keys of a step that ownCIKeepsSteps leaves out where it asks whether an
// added step runs as a rules step with the same work runs: its name and id, which name it, and its
// work.
var ownCIRunsAsFree = []string{"name", "id", "run", "uses", "with", "env", "parallel"}

// ownCIWorkForm is a text that two steps share exactly when the runner gives them the same work:
// the same run: script, the same action and the same inputs. The runner reads an absent with:, a
// null one and an empty one as no inputs, an input's name in any case, the inputs in any order,
// and an action's owner and repository in any case, so the form does the same. Any other change
// of the text is a change of the work.
func ownCIWorkForm(step *ownCIWorkflowStep) string {
	var b strings.Builder
	if step.Run.Kind != 0 {
		b.WriteString("run")
		ownCIWriteForm(&b, &step.Run, false)
	}
	if step.Uses.Kind != 0 {
		b.WriteString("uses")
		text, scalar := ownCIScalar(&step.Uses)
		switch {
		case !scalar:
			ownCIWriteForm(&b, &step.Uses, false)
		default:
			if !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "docker://") {
				spec, ref, pinned := strings.Cut(text, "@")
				parts := strings.SplitN(spec, "/", 3)
				for i := 0; i < len(parts) && i < 2; i++ {
					parts[i] = strings.ToLower(parts[i])
				}
				if text = strings.Join(parts, "/"); pinned {
					text += "@" + ref
				}
			}
			fmt.Fprintf(&b, "%d:%s", len(text), text)
		}
	}
	with := ownCIField(step.node, "with")
	if with == nil {
		return b.String()
	}
	switch with = ownCIResolved(with); {
	case with.Kind == yaml.MappingNode:
		type input struct {
			name  string
			value *yaml.Node
		}
		inputs := make([]input, 0, len(with.Content)/2)
		for i := 0; i+1 < len(with.Content); i += 2 {
			inputs = append(inputs, input{strings.ToLower(ownCIResolved(with.Content[i]).Value), with.Content[i+1]})
		}
		slices.SortStableFunc(inputs, func(a, b input) int { return strings.Compare(a.name, b.name) })
		for _, in := range inputs {
			fmt.Fprintf(&b, "with%d:%s", len(in.name), in.name)
			ownCIWriteForm(&b, in.value, false)
		}
	case with.Kind == yaml.ScalarNode && with.Tag == "!!null":
	default:
		b.WriteString("with")
		ownCIWriteForm(&b, with, false)
	}
	return b.String()
}

// ownCISameKeys is whether two mappings, or two absent nodes, hold the same keys, but the free
// ones, each with the same YAML node (ownCISameNode). The keys may stand in any order. A copy that
// ownCIWorkflowRead read repeats no key of a job's or a step's mapping, nor of defaults:.
func ownCISameKeys(rules, head *yaml.Node, free ...string) bool {
	if rules == nil || head == nil {
		return rules == head
	}
	a, b := ownCIResolved(rules), ownCIResolved(head)
	if a.Kind == 0 || b.Kind == 0 {
		return a.Kind == b.Kind
	}
	if a.Kind != yaml.MappingNode || b.Kind != yaml.MappingNode {
		return ownCISameNode(a, b)
	}
	fields := func(node *yaml.Node) map[string]*yaml.Node {
		out := make(map[string]*yaml.Node, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := ownCIResolved(node.Content[i])
			if !slices.Contains(free, key.Value) {
				out[key.Value] = node.Content[i+1]
			}
		}
		return out
	}
	x, y := fields(a), fields(b)
	if len(x) != len(y) {
		return false
	}
	for key, value := range x {
		other, found := y[key]
		if !found || !ownCISameNode(value, other) {
			return false
		}
	}
	return true
}

// ownCIFormBut is a text that two steps share exactly when all their keys but the given ones hold
// the same YAML nodes (ownCISameNode), in any order.
func ownCIFormBut(step *yaml.Node, but ...string) string {
	step = ownCIResolved(step)
	type field struct {
		key   string
		value *yaml.Node
	}
	var fields []field
	for i := 0; i+1 < len(step.Content); i += 2 {
		if key := ownCIResolved(step.Content[i]).Value; !slices.Contains(but, key) {
			fields = append(fields, field{key, step.Content[i+1]})
		}
	}
	slices.SortFunc(fields, func(a, b field) int { return strings.Compare(a.key, b.key) })
	var b strings.Builder
	for _, f := range fields {
		fmt.Fprintf(&b, "%d:%s", len(f.key), f.key)
		ownCIWriteForm(&b, f.value, true)
	}
	return b.String()
}

// ownCIWriteForm writes a node's kind, text and children, each text with its length before it, and
// with tags its tag, so that two forms with tags are the same exactly when the nodes are
// (ownCISameNode). A step's work is written without tags: the runner reads a script and an
// action's inputs as strings, so an input 3 and an input '3' are the same work. A copy that
// ownCIWorkflowRead read is within its budget of nodes and text once its aliases are resolved, so
// the forms of all its steps together are bounded by that budget.
func ownCIWriteForm(b *strings.Builder, node *yaml.Node, tags bool) {
	node = ownCIResolved(node)
	tag := ""
	if tags {
		tag = node.ShortTag()
	}
	fmt.Fprintf(b, "(%d %s %d:%s %d", node.Kind, tag, len(node.Value), node.Value, len(node.Content))
	for _, child := range node.Content {
		ownCIWriteForm(b, child, tags)
	}
	b.WriteByte(')')
}

// ownCISameNode is whether two YAML trees are the same: the same kinds, tags and values, in the
// same order, aliases resolved, and comments and quoting aside. The tag counts because an
// expression reads it: true and 'true' are a boolean and a string, and matrix.flag == true holds
// for the first only. A copy that ownCIWorkflowAt read holds no alias that holds itself and no
// more than its budget of nodes, so the walk ends.
func ownCISameNode(rules, head *yaml.Node) bool {
	rules, head = ownCIResolved(rules), ownCIResolved(head)
	if rules.Kind != head.Kind || rules.Value != head.Value || len(rules.Content) != len(head.Content) || rules.ShortTag() != head.ShortTag() {
		return false
	}
	for i := range rules.Content {
		if !ownCISameNode(rules.Content[i], head.Content[i]) {
			return false
		}
	}
	return true
}

func ownCICondition(node yaml.Node) string {
	if node.Kind == 0 {
		return ""
	}
	text, scalar := ownCIScalar(&node)
	if !scalar {
		return "\x00"
	}
	text = strings.TrimSpace(text)
	if inner, wrapped := strings.CutPrefix(text, "${{"); wrapped {
		if inner, closed := strings.CutSuffix(inner, "}}"); closed {
			text = strings.TrimSpace(inner)
		}
	}
	return text
}

func ownCIAlways(node yaml.Node) bool {
	return node.Kind == 0 || ownCICondition(node) == "always()"
}

type ownCIWorkflowFile struct {
	Jobs map[string]ownCIWorkflowJob
	root *yaml.Node
	text []byte
}

type ownCIWorkflowJob struct {
	Name            yaml.Node
	ContinueOnError yaml.Node
	Steps           []ownCIWorkflowStep
	tree            yaml.Node
	node            *yaml.Node
	tolerates       bool
}

func (j *ownCIWorkflowJob) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		Name            yaml.Node `yaml:"name"`
		ContinueOnError yaml.Node `yaml:"continue-on-error"`
		Steps           yaml.Node `yaml:"steps"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	j.Name, j.ContinueOnError, j.tree, j.node = fields.Name, fields.ContinueOnError, fields.Steps, ownCIResolved(node)
	j.tolerates = ownCITolerates(j.ContinueOnError)
	if fields.Steps.Kind == 0 {
		return nil
	}
	return fields.Steps.Decode(&j.Steps)
}

type ownCIWorkflowStep struct {
	ownCIStepFields
	Parallel  []ownCIWorkflowStep
	node      *yaml.Node
	tolerates bool
}

func (s *ownCIWorkflowStep) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		ownCIStepFields `yaml:",inline"`
		Parallel        []ownCIWorkflowStep `yaml:"parallel"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	s.ownCIStepFields, s.Parallel, s.node = fields.ownCIStepFields, fields.Parallel, ownCIResolved(node)
	s.tolerates = ownCITolerates(s.ContinueOnError)
	return nil
}

type ownCIStepFields struct {
	Name            yaml.Node `yaml:"name"`
	ID              yaml.Node `yaml:"id"`
	Uses            yaml.Node `yaml:"uses"`
	Run             yaml.Node `yaml:"run"`
	If              yaml.Node `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
}

// ownCIFlatSteps is each step of a job, the steps under a parallel: step included, in the order the
// file holds them. It is a list of pointers into the decoded file, so that a job of thousands of
// steps costs a pointer each time the reader walks it, not a copy of each step.
func ownCIFlatSteps(steps []ownCIWorkflowStep) []*ownCIWorkflowStep {
	flat, _ := ownCIGroupedSteps(steps)
	return flat
}

// ownCIGroupedSteps is ownCIFlatSteps with, for each step, the index of the parallel: step it
// stands under, or -1 for one of the job's own steps.
func ownCIGroupedSteps(steps []ownCIWorkflowStep) ([]*ownCIWorkflowStep, []int) {
	var flat []*ownCIWorkflowStep
	var group []int
	var walk func([]ownCIWorkflowStep, int)
	walk = func(steps []ownCIWorkflowStep, parent int) {
		for i := range steps {
			at := len(flat)
			flat, group = append(flat, &steps[i]), append(group, parent)
			walk(steps[i].Parallel, at)
		}
	}
	walk(steps, -1)
	return flat, group
}

func ownCIToleratingSteps(node *yaml.Node, seen map[*yaml.Node]bool, found []*yaml.Node) []*yaml.Node {
	node = ownCIResolved(node)
	if seen[node] {
		return found
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode && ownCIMappingTolerates(node) {
		found = append(found, node)
	}
	for _, child := range node.Content {
		found = ownCIToleratingSteps(child, seen, found)
	}
	return found
}

// ownCIMappingTolerates is whether a mapping lets a failure pass by a continue-on-error of its own.
// A copy that ownCIWorkflowRead read holds no merge key, so no other mapping gives it one.
func ownCIMappingTolerates(node *yaml.Node) bool {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key, _ := ownCIScalar(node.Content[i]); key == "continue-on-error" && ownCITolerates(*node.Content[i+1]) {
			return true
		}
	}
	return false
}

func (r Reads) ownCIWorkflowAt(ctx context.Context, token, owner, name, ref, path string) (ownCIWorkflowFile, error) {
	text, err := r.client.File(ctx, token, owner, name, ref, path)
	if err != nil {
		return ownCIWorkflowFile{}, err
	}
	file, err := ownCIWorkflowRead(text)
	if err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s: %w", path, ref, err)
	}
	return file, nil
}

// ownCIWorkflowRead reads a copy of the workflow file. It reads at most ownCIWorkflowBytesMost
// bytes, and walks the file's nodes before the typed decode, which would otherwise build each node
// of an alias that holds itself or that doubles at each of forty levels, and report each pair of a
// mapping's repeated keys.
func ownCIWorkflowRead(text []byte) (ownCIWorkflowFile, error) {
	if len(text) > ownCIWorkflowBytesMost {
		return ownCIWorkflowFile{}, fmt.Errorf("it holds %d bytes, more than %d", len(text), ownCIWorkflowBytesMost)
	}
	var document yaml.Node
	documents := yaml.NewDecoder(bytes.NewReader(text))
	if err := documents.Decode(&document); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if err := documents.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return ownCIWorkflowFile{}, errors.New("it holds more than one YAML document")
	}
	budget := ownCIWorkflowNodesMost
	if err := ownCIWithinBudget(&document, &budget); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if err := ownCIRepeatedKey(&document); err != nil {
		return ownCIWorkflowFile{}, err
	}
	var fields struct {
		Jobs map[string]ownCIWorkflowJob `yaml:"jobs"`
	}
	if err := document.Decode(&fields); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if len(fields.Jobs) == 0 {
		return ownCIWorkflowFile{}, errors.New("it holds no jobs")
	}
	root := ownCIResolved(&document)
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = ownCIResolved(root.Content[0])
	}
	return ownCIWorkflowFile{Jobs: fields.Jobs, root: root, text: text}, nil
}

// ownCIWithinBudget is nil where the tree under node, with its aliases resolved, is within budget
// and holds no merge key: one for each node, and one more for each 64 bytes of its text, so that a
// long script that a thousand aliases repeat counts as what the reader would compare. GitHub runs
// no workflow that holds a merge key (<<), so the reader reads none either, and a decode never
// builds the mappings that one would give.
func ownCIWithinBudget(node *yaml.Node, budget *int) error {
	node = ownCIResolved(node)
	if *budget -= 1 + len(node.Value)/64; *budget < 0 {
		return fmt.Errorf("it holds more than %d YAML nodes once its aliases are resolved, each 64 bytes of text counting as one more", ownCIWorkflowNodesMost)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			if key := ownCIResolved(child); key.Kind == yaml.ScalarNode && key.Value == "<<" {
				return fmt.Errorf("it holds a YAML merge key at line %d, which GitHub does not run", child.Line)
			}
		}
		if err := ownCIWithinBudget(child, budget); err != nil {
			return err
		}
	}
	return nil
}

// ownCIRepeatedKey is an error where a mapping that the typed decode or the reader reads repeats a
// key: the file's own mapping, its jobs:, each job, each step and parallel: step under a job's
// steps:, and the workflow's and each job's defaults: and defaults: run:. The decode refuses such a
// file too, after it reports each pair of the mapping's repeats, so that two thousand repeats of
// one key take hundreds of megabytes; refusing it first changes no answer. The reader compares a
// job's and a step's keys as a set (ownCISameKeys), which a repeat would leave unclear. A repeat in
// another mapping, such as a step's env:, is GitHub's to judge, and GitHub runs such a file.
func ownCIRepeatedKey(document *yaml.Node) error {
	root := ownCIResolved(document)
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = ownCIResolved(root.Content[0])
	}
	seen := map[*yaml.Node]bool{}
	if err := ownCIUniqueMapping(root, seen); err != nil {
		return err
	}
	jobs := ownCIField(root, "jobs")
	if err := ownCIUniqueMapping(jobs, seen); err != nil {
		return err
	}
	if jobs == nil {
		return nil
	}
	if jobs = ownCIResolved(jobs); jobs.Kind != yaml.MappingNode {
		return nil
	}
	for i := 1; i < len(jobs.Content); i += 2 {
		if err := ownCIUniqueMapping(jobs.Content[i], seen); err != nil {
			return err
		}
		if err := ownCIUniqueSteps(ownCIField(jobs.Content[i], "steps"), seen); err != nil {
			return err
		}
	}
	return nil
}

func ownCIUniqueSteps(steps *yaml.Node, seen map[*yaml.Node]bool) error {
	if steps == nil {
		return nil
	}
	if steps = ownCIResolved(steps); steps.Kind != yaml.SequenceNode {
		return nil
	}
	for _, step := range steps.Content {
		if err := ownCIUniqueKeys(step, seen); err != nil {
			return err
		}
		if err := ownCIUniqueSteps(ownCIField(step, "parallel"), seen); err != nil {
			return err
		}
	}
	return nil
}

// ownCIUniqueMapping is ownCIUniqueKeys for a job or the file's own mapping, and for its defaults:
// and the run: under it.
func ownCIUniqueMapping(node *yaml.Node, seen map[*yaml.Node]bool) error {
	if err := ownCIUniqueKeys(node, seen); err != nil {
		return err
	}
	defaults := ownCIField(node, "defaults")
	if err := ownCIUniqueKeys(defaults, seen); err != nil {
		return err
	}
	return ownCIUniqueKeys(ownCIField(defaults, "run"), seen)
}

// ownCIUniqueKeys is an error where the mapping repeats a key: the same kind and text, as the
// decode compares keys, with an alias key resolved to its target, which the decode reads it as.
func ownCIUniqueKeys(node *yaml.Node, seen map[*yaml.Node]bool) error {
	if node == nil {
		return nil
	}
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode || seen[node] {
		return nil
	}
	seen[node] = true
	type key struct {
		kind  yaml.Kind
		value string
	}
	keys := map[key]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		resolved := ownCIResolved(node.Content[i])
		at := key{resolved.Kind, resolved.Value}
		if keys[at] {
			return fmt.Errorf("it repeats the key %q at line %d", resolved.Value, node.Content[i].Line)
		}
		keys[at] = true
	}
	return nil
}

// ownCIField is the value of a key of a mapping node, or nil where it is not a mapping or lacks
// the key. It reads keys only, never a value of the same text.
func ownCIField(node *yaml.Node, key string) *yaml.Node {
	if node == nil {
		return nil
	}
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if text, scalar := ownCIScalar(node.Content[i]); scalar && text == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func ownCIResolved(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

func ownCIScalar(node *yaml.Node) (string, bool) {
	node = ownCIResolved(node)
	if node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return "", false
	}
	return node.Value, true
}

func ownCIText(node *yaml.Node) (string, bool) {
	text, scalar := ownCIScalar(node)
	if !scalar || strings.Contains(text, "${{") {
		return "", false
	}
	return text, true
}

func ownCITolerates(node yaml.Node) bool {
	if node.Kind == 0 {
		return false
	}
	resolved := ownCIResolved(&node)
	var value bool
	return resolved.Kind != yaml.ScalarNode || resolved.Tag != "!!bool" || resolved.Decode(&value) != nil || value
}

func (j ownCIWorkflowJob) namedCI(key string) bool {
	if name, literal := ownCIText(&j.Name); literal {
		return name == mergebot.CICheck
	}
	return key == mergebot.CICheck
}

func (j ownCIWorkflowJob) mayBeNamedCI(key string) bool {
	if j.namedCI(key) {
		return true
	}
	if j.Name.Kind == 0 {
		return false
	}
	text, scalar := ownCIScalar(&j.Name)
	start, end := strings.Index(text, "${{"), strings.LastIndex(text, "}}")
	if !scalar || start < 0 {
		return !scalar || strings.TrimSpace(text) == mergebot.CICheck
	}
	prefix, suffix := strings.TrimLeft(text[:start], " \t"), ""
	if end > start {
		suffix = strings.TrimRight(text[end+2:], " \t")
	}
	ci := mergebot.CICheck
	return len(prefix)+len(suffix) <= len(ci) && strings.HasPrefix(ci, prefix) && strings.HasSuffix(ci, suffix)
}

func (s ownCIWorkflowStep) key() string {
	if s.Name.Kind != 0 {
		if name, literal := ownCIText(&s.Name); literal {
			return "name:" + name
		}
		return ""
	}
	for _, field := range []struct {
		prefix string
		node   *yaml.Node
	}{{"id:", &s.ID}, {"uses:", &s.Uses}, {"run:", &s.Run}} {
		if field.node.Kind != 0 {
			if text, scalar := ownCIScalar(field.node); scalar {
				return field.prefix + text
			}
			return ""
		}
	}
	return ""
}
