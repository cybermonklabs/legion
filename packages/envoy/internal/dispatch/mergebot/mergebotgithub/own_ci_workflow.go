package mergebotgithub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const ownCITrustedRef = "HEAD"

const ownCIWorkflowDir = ".github/workflows/"

// ownCIWorkflowNodesMost is the most YAML nodes the reader reads in one copy of the workflow file, its
// aliases resolved and each 64 bytes of a node's text counting as one more node: seven times the
// 2,264 of the largest copy of ci.yaml the default branch has held. The budget bounds the reader's
// own work, not the parse: yaml.v3 builds its whole node tree before the budget can refuse a file,
// so ownCIWorkflowBytesMost is what bounds the cost of one copy. Measured through one Reads.OwnCI
// call: two copies of 5,300 one-line steps each, within the budget, take 28 MB of allocation; the
// largest of the files measured, a flow mapping of one-letter keys ({x,x,...}) that fills
// ownCIWorkflowBytesMost, takes 62 MB before the budget refuses it.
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
// judges one by one, its env, which is its steps' work, and concurrency:, which decides which run
// GitHub cancels. No context of a step reads concurrency:, and a cancelled run does not pass. Every
// other key must stand as in the rules' copy, also a key GitHub adds later: name: (which
// github.workflow reads), run-name:, permissions:, defaults:, and on:, which decides which events
// start a run, so that github.event and github.event_name hold only what a run of the rules' copy
// could hold.
var ownCIWorkflowFree = []string{"jobs", "env", "concurrency"}

// ownCIWorkflowBroken is the first rule of the rules copy that the run breaks, in this order, or ""
// where it breaks none: the run's listing (required_step); where the rules copy holds the step that
// runs the build (Build and test), under any condition, or the run lists one, and the run passed, a
// listing in which the build ran, Build and test a success (no_build), so a run that skipped a
// conditional build, or a run of a copy that held the build judged against a rules copy that holds
// none, does not pass with its build skipped; a job of the head's copy that may be named ci
// (workflow_job); such a job's continue-on-error (tolerated_job); a tolerance under its steps
// (tolerated_step); then the workflow's keys (ownCIWorkflowFree), the job's id, which github.job
// reads, its keys and its steps (required_step); and last a step added to such a job that GitHub
// may list as Build and test, whatever it runs (build_step), since the reader reads the build from
// the names in the listing. With head nil, only the listing is judged.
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
	required, mustRun, builds := map[string][]ownCIRequired{}, map[string]bool{}, false
	for _, step := range ownCIFlatSteps(rulesCI.Steps) {
		name, named := strings.CutPrefix(step.key(), "name:")
		if !named {
			continue
		}
		must := ownCIAlways(step.If)
		mustRun[name] = mustRun[name] || must
		required[name] = append(required[name], ownCIRequired{optional: !must, always: step.If.Kind != 0})
		builds = builds || name == runner.BazelBuildStep
	}
	for name := range required {
		if !mustRun[name] {
			delete(required, name)
		}
	}
	if !ownCIRequiredListed(steps, required, failed) {
		return "required_step", nil
	}
	listed, built := false, false
	for _, step := range steps {
		if step.Name == runner.BazelBuildStep {
			listed = true
			built = built || step.Conclusion != nil && *step.Conclusion == "success"
		}
	}
	if failed == "" && (builds || listed) && !built {
		return "no_build", nil
	}
	if head == nil {
		return "", nil
	}
	type judged struct {
		job, kin    ownCIWorkflowJob
		key, kinKey string
		allowed     ownCITolerances
	}
	tolerated := ownCITolerating(rulesCI)
	allowed := ownCIIndexed(tolerated)
	var jobs []judged
	for _, key := range slices.Sorted(maps.Keys(head.Jobs)) {
		candidate := head.Jobs[key]
		if !candidate.mayBeNamedCI(key) {
			continue
		}
		at := judged{job: candidate, kin: rulesCI, key: key, kinKey: rulesKey, allowed: allowed}
		if same, found := rules.Jobs[key]; found && key != rulesKey && ownCIKin(same, candidate) {
			kin := slices.Clone(tolerated)
			for _, rule := range ownCITolerating(same) {
				if name, named := strings.CutPrefix(rule.key, "name:"); !named || required[name] == nil {
					kin = append(kin, rule)
				}
			}
			at.kin, at.kinKey, at.allowed = same, key, ownCIIndexed(kin)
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
			if !at.allowed.holds(found) {
				return "tolerated_step", nil
			}
		}
	}
	if !ownCISameKeys(rules.root, head.root, ownCIWorkflowFree...) {
		return "required_step", nil
	}
	for _, at := range jobs {
		if at.key != at.kinKey || !ownCISameKeys(at.kin.node, at.job.node, ownCIJobFree...) || !ownCIKeepsSteps(at.kin, at.job) {
			return "required_step", nil
		}
	}
	// The listing names steps, so a head that adds a step GitHub may list as Build and test makes the
	// listing say the build ran while the build step skipped: GitHub lists the added step's success
	// under the name the reader reads. A head may add steps, but none of these.
	for _, at := range jobs {
		if ownCIBuildSteps(at.job) > ownCIBuildSteps(at.kin) {
			return "build_step", nil
		}
	}
	return "", nil
}

// ownCIBuildSteps is the number of the job's steps GitHub may list as Build and test
// (mayBeABuild), flattened through its groups, whatever each step runs and under which condition.
// The head keeps every step of the rules' job (ownCIKeepsSteps), so it holds more only where it adds
// one.
func ownCIBuildSteps(job ownCIWorkflowJob) int {
	count := 0
	for _, step := range ownCIFlatSteps(job.Steps) {
		if step.mayBeABuild() {
			count++
		}
	}
	return count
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
// (step), by a continue-on-error of its own or as a step of a parallel: group that lets a failure
// pass, whose steps may fail with it; or a mapping that is not a step, such as one under a key
// GitHub may add later. A mapping under a step's work (ownCIWorkFree) is none: an action's inputs
// and a step's env are work, which a head may change, and GitHub fails a step whose action or
// script fails, whatever an input or a variable named continue-on-error says.
type ownCITolerance struct {
	node *yaml.Node
	key  string
	nth  int
	form ownCIForm
	step *ownCIWorkflowStep
}

// ownCIStepAt is which tolerance one is: a step with a key (ownCIWorkflowStep.key) by that key, a
// step without one, named by an expression, by its form, so as the same YAML node, and a mapping
// that is not a step by its form; each with its place (nth) among the job's steps, or its
// mappings that let a failure pass, of that key or form. So a strict step and a tolerated step of
// one name keep apart, and one tolerated step of the rules' tolerates one step of the head's.
type ownCIStepAt struct {
	key  string
	form ownCIForm
	step bool
	nth  int
}

func (t ownCITolerance) at() ownCIStepAt {
	return ownCIStepAt{key: t.key, form: t.form, step: t.step != nil, nth: t.nth}
}

// ownCITolerances is the rules' tolerances by which one each is (ownCIStepAt), so that a head's
// tolerance is matched in constant time whatever the number of the rules'.
type ownCITolerances map[ownCIStepAt]ownCITolerance

func ownCIIndexed(rules []ownCITolerance) ownCITolerances {
	set := make(ownCITolerances, len(rules))
	for _, rule := range rules {
		set[rule.at()] = rule
	}
	return set
}

// holds is whether the tolerance is one of the rules': the same one (ownCIStepAt), and for a step
// with a key every key but its work the same (ownCIWorkFree). A step's tolerance and a mapping's
// are never taken for each other.
func (s ownCITolerances) holds(t ownCITolerance) bool {
	rule, found := s[t.at()]
	if !found || t.step == nil || t.key == "" {
		return found
	}
	return ownCISameKeys(rule.node, t.node, ownCIWorkFree...)
}

// ownCITolerating is each mapping under the job's steps that lets a failure pass, wherever an alias
// gives it its continue-on-error, a step once for each place it stands at. The head's copy and
// the rules' copy are read the same way. Each node's form is computed once (ownCIForms), so the
// read is linear in the job's nodes, aliases resolved, also where tolerated groups nest.
func ownCITolerating(job ownCIWorkflowJob) []ownCITolerance {
	flat, group := ownCIGroupedSteps(job.Steps)
	forms, count := ownCIForms{}, map[ownCIStepAt]int{}
	tolerates := make([]bool, len(flat))
	var found []ownCITolerance
	for i, step := range flat {
		at := ownCIStepAt{key: step.key(), step: true}
		if at.key == "" {
			at.form = forms.of(step.node)
		}
		nth := count[at]
		count[at]++
		tolerates[i] = step.tolerates || group[i] >= 0 && tolerates[group[i]]
		if tolerates[i] {
			found = append(found, ownCITolerance{node: step.node, key: at.key, nth: nth, form: at.form, step: step})
		}
		for k := 0; k+1 < len(step.node.Content); k += 2 {
			if key, _ := ownCIScalar(step.node.Content[k]); !slices.Contains(ownCIWorkFree, key) {
				found = ownCIToleratingMappings(step.node.Content[k], forms, count, found)
				found = ownCIToleratingMappings(step.node.Content[k+1], forms, count, found)
			}
		}
	}
	return found
}

// ownCIToleratingMappings appends each mapping under node, node included, that lets a failure pass
// by a continue-on-error of its own, as a tolerance that is not a step. A copy that
// ownCIWorkflowRead read holds no alias that holds itself, and no more than its budget of nodes
// once its aliases are resolved, so the walk ends and is linear in that budget.
func ownCIToleratingMappings(node *yaml.Node, forms ownCIForms, count map[ownCIStepAt]int, found []ownCITolerance) []ownCITolerance {
	node = ownCIResolved(node)
	if node.Kind == yaml.MappingNode && ownCIMappingTolerates(node) {
		at := ownCIStepAt{form: forms.of(node)}
		found = append(found, ownCITolerance{node: node, nth: count[at], form: at.form})
		count[at]++
	}
	for _, child := range node.Content {
		found = ownCIToleratingMappings(child, forms, count, found)
	}
	return found
}

// ownCIForm is a SHA-256 digest that two YAML trees share exactly when they are the same
// (ownCISameNode): the same kinds, tags and texts, a sequence's items in order and a mapping of
// keys that are text and none repeats in any order, aliases resolved, as ownCIWriteForm writes
// them with tags.
type ownCIForm [sha256.Size]byte

// ownCIForms is the form of each node a read asked for, each computed once from the node's own
// text and its children's forms, so that the forms of a tree and of every tree under it cost what
// the tree holds: a tolerated group under another is not written out again at each level.
type ownCIForms map[*yaml.Node]ownCIForm

func (f ownCIForms) of(node *yaml.Node) ownCIForm {
	node = ownCIResolved(node)
	if form, found := f[node]; found {
		return form
	}
	h := sha256.New()
	tag := node.ShortTag()
	fmt.Fprintf(h, "%d %d:%s %d:%s %d", node.Kind, len(tag), tag, len(node.Value), node.Value, len(node.Content))
	children := node.Content
	if at, unique := ownCIKeyIndex(node, true); unique && len(at) > 1 {
		children = make([]*yaml.Node, 0, len(node.Content))
		for _, key := range slices.Sorted(maps.Keys(at)) {
			children = append(children, node.Content[at[key]], node.Content[at[key]+1])
		}
	}
	for _, child := range children {
		form := f.of(child)
		h.Write(form[:])
	}
	var form ownCIForm
	h.Sum(form[:0])
	f[node] = form
	return form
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
	listed := make(map[string][]int, len(required))
	for i, step := range steps {
		if required[step.Name] != nil {
			listed[step.Name] = append(listed[step.Name], i)
		}
	}
	for name, needs := range required {
		found := 0
		for _, i := range listed[name] {
			step := steps[i]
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

// ownCIKeepsSteps is whether the head's job keeps every step of the rules' job, each in the same
// order relative to the others and in the same parallel: group. A step with a literal name or an
// id stands among the head's steps under that name or id; a step with neither stands among the
// head's steps with neither, the first such one after the steps before it; and each with every key
// but its work (ownCIWorkFree) the same: its name, id, if:, continue-on-error, shell,
// working-directory, timeout-minutes, background and any other key, a wait: step whole. So an
// expression that reads a step by its id reads the same step, and a step's work cannot go under
// another condition, tolerance, shell or directory, or out of the job, while its other keys stay.
// A step named by an expression stands as the same YAML node, its work included, as nothing else
// tells it apart.
//
// Each kept step stands where the rules' copy has it: among the job's own steps where it is one of
// them, else under a parallel: step that holds the head's copies of the same kept steps and none
// of another group's, with every key of its own but its work and parallel: the same. A step that
// runs beside another does not wait for it, so a group is part of how a step runs; so is its order,
// since a step that reads another's outcome sees nothing before it.
//
// The head may hold steps besides those, which either run, and fail the job when they fail, or are
// tolerated, which the tolerance check judges. But a step the head adds that does the work of a
// rules step that must run (ownCIWorkForm) must run as one such step runs: every key of it but its
// name, id and work the same as that step's, and among the job's own steps or in a group as that
// step is. Otherwise a pull request could give a step's name to another and run its unchanged work
// under a condition, a tolerance, another shell or in another directory. The steps the head keeps
// for the rules' steps are not judged so: a change of their work is a change of what they do,
// which the reader does not judge. The check is linear in the steps: each head step is looked at
// once after the step kept before it, and the rules' steps that must run go in buckets by their
// work, each with the set of the forms of their other keys.
func ownCIKeepsSteps(rules, head ownCIWorkflowJob) bool {
	kept, keptGroup := ownCIGroupedSteps(rules.Steps)
	held, heldGroup := ownCIGroupedSteps(head.Steps)
	keys := make([]string, len(held))
	for i, step := range held {
		keys[i] = step.key()
	}
	used, match := make([]bool, len(held)), map[int]int{}
	// fits is whether the head's step under group step may stand for the rules' step under group
	// rule: both among the job's own steps, or under group steps that stand for each other.
	fits := func(rule, step int) bool {
		for rule >= 0 && step >= 0 {
			if at, found := match[rule]; found {
				return at == step
			}
			if used[step] || !ownCISameKeys(kept[rule].node, held[step].node, ownCIWorkFree...) {
				return false
			}
			rule, step = keptGroup[rule], heldGroup[step]
		}
		return rule == step
	}
	pair := func(rule, step int) {
		for rule >= 0 && step >= 0 {
			if _, found := match[rule]; found {
				return
			}
			match[rule], used[step] = step, true
			rule, step = keptGroup[rule], heldGroup[step]
		}
	}
	runsAs := func(step *ownCIWorkflowStep, group int) string {
		return fmt.Sprintf("%t:%s", group < 0, ownCIFormBut(step.node, ownCIRunsAsFree...))
	}
	work := map[string]map[string]bool{}
	last := -1
	for k, step := range kept {
		if len(step.Parallel) > 0 {
			continue
		}
		key := step.key()
		named := strings.HasPrefix(key, "name:") || strings.HasPrefix(key, "id:")
		unnamed := step.Name.Kind == 0 && step.ID.Kind == 0
		if ownCIAlways(step.If) && !step.tolerates && (step.Run.Kind != 0 || step.Uses.Kind != 0) {
			form := ownCIWorkForm(step)
			if work[form] == nil {
				work[form] = map[string]bool{}
			}
			work[form][runsAs(step, keptGroup[k])] = true
		}
		at := -1
		for i := last + 1; i < len(held) && at < 0; i++ {
			other := held[i]
			switch {
			case used[i] || len(other.Parallel) > 0:
			case named && (keys[i] != key || !ownCISameKeys(step.node, other.node, ownCIWorkFree...)):
			case unnamed && (other.Name.Kind != 0 || other.ID.Kind != 0):
			case unnamed && !ownCISameKeys(step.node, other.node, ownCIWorkFree...):
				// The head's next step with neither name nor id stands for this one, or none does.
				return false
			case !named && !unnamed && !ownCISameNode(step.node, other.node):
			case fits(keptGroup[k], heldGroup[i]):
				at = i
			case unnamed:
				return false
			}
		}
		if at < 0 {
			return false
		}
		match[k], used[at], last = at, true, at
		pair(keptGroup[k], heldGroup[at])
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
// ones, each with the same value (ownCISameValue). The keys may stand in any order. A copy that
// ownCIWorkflowRead read repeats no key of the file's own mapping, a job's or a step's, nor of
// defaults:.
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
	x, y := ownCIFields(a, free), ownCIFields(b, free)
	if len(x) != len(y) {
		return false
	}
	if len(y) > 16 {
		at := make(map[string]*yaml.Node, len(y))
		for _, f := range y {
			at[f.key] = f.value
		}
		for _, f := range x {
			if other, found := at[f.key]; !found || !ownCISameValue(f.key, f.value, other) {
				return false
			}
		}
		return true
	}
	for _, f := range x {
		i := slices.IndexFunc(y, func(g ownCIKeyed) bool { return g.key == f.key })
		if i < 0 || !ownCISameValue(f.key, f.value, y[i].value) {
			return false
		}
	}
	return true
}

type ownCIKeyed struct {
	key   string
	value *yaml.Node
}

// ownCIFields is a mapping's keys but the free ones, with their values, in the file's order.
func ownCIFields(node *yaml.Node, free []string) []ownCIKeyed {
	fields := make([]ownCIKeyed, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := ownCIResolved(node.Content[i]).Value; !slices.Contains(free, key) {
			fields = append(fields, ownCIKeyed{key, node.Content[i+1]})
		}
	}
	return fields
}

// ownCISameValue is whether a key of a job or a step holds the same value in both copies: the same
// YAML node (ownCISameNode), but for if:, which GitHub always reads as an expression, so that
// if: a and if: ${{ a }} are the same condition.
func ownCISameValue(key string, rules, head *yaml.Node) bool {
	if key == "if" {
		a, scalar := ownCIConditionText(rules)
		b, other := ownCIConditionText(head)
		if scalar && other {
			return a == b
		}
	}
	return ownCISameNode(rules, head)
}

// ownCIFormBut is a text that two steps share exactly when all their keys but the given ones hold
// the same values (ownCISameValue), in any order.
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
		if text, scalar := ownCIConditionText(f.value); f.key == "if" && scalar {
			fmt.Fprintf(&b, "(condition %d:%s)", len(text), text)
			continue
		}
		ownCIWriteForm(&b, f.value, true)
	}
	return b.String()
}

// ownCIWriteForm writes a node's kind, text and children, each text with its length before it, and
// with tags its tag, so that two forms with tags are the same exactly when the nodes are
// (ownCISameNode): a mapping whose keys are text and none repeats in the order of its keys. A step's work is written without tags: the runner reads a script and an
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
	if at, unique := ownCIKeyIndex(node, tags); unique && len(at) > 1 {
		for _, key := range slices.Sorted(maps.Keys(at)) {
			ownCIWriteForm(b, node.Content[at[key]], tags)
			ownCIWriteForm(b, node.Content[at[key]+1], tags)
		}
		b.WriteByte(')')
		return
	}
	for _, child := range node.Content {
		ownCIWriteForm(b, child, tags)
	}
	b.WriteByte(')')
}

// ownCISameNode is whether two YAML trees are the same: the same kinds, tags and values, a
// sequence's items in the same order, aliases resolved, and comments and quoting aside. The tag
// counts because an expression reads it: true and 'true' are a boolean and a string, and
// matrix.flag == true holds for the first only. A mapping's keys may stand in any order
// (ownCISameMapping). A copy that ownCIWorkflowAt read holds no alias that holds itself and no
// more than its budget of nodes, so the walk ends.
func ownCISameNode(rules, head *yaml.Node) bool {
	rules, head = ownCIResolved(rules), ownCIResolved(head)
	if rules.Kind != head.Kind || rules.Value != head.Value || len(rules.Content) != len(head.Content) || rules.ShortTag() != head.ShortTag() {
		return false
	}
	if rules.Kind == yaml.MappingNode {
		return ownCISameMapping(rules, head)
	}
	for i := range rules.Content {
		if !ownCISameNode(rules.Content[i], head.Content[i]) {
			return false
		}
	}
	return true
}

// ownCISameMapping is whether two mappings of as many keys hold the same keys with the same
// values. YAML gives a mapping's keys no order, and GitHub reads none, so a reordered permissions:
// block is the same block. Where a mapping repeats a key or holds a key that is not text, the
// order counts, as which repeat GitHub reads is not the reader's to know.
func ownCISameMapping(rules, head *yaml.Node) bool {
	inOrder := true
	for i := 0; i+1 < len(rules.Content) && inOrder; i += 2 {
		inOrder = ownCISameNode(rules.Content[i], head.Content[i])
	}
	if inOrder {
		for i := 1; i < len(rules.Content); i += 2 {
			if !ownCISameNode(rules.Content[i], head.Content[i]) {
				return false
			}
		}
		return true
	}
	x, unique := ownCIKeyIndex(rules, true)
	if !unique {
		return false
	}
	y, unique := ownCIKeyIndex(head, true)
	if !unique {
		return false
	}
	for key, i := range x {
		j, found := y[key]
		if !found || !ownCISameNode(rules.Content[i+1], head.Content[j+1]) {
			return false
		}
	}
	return true
}

// ownCIKeyIndex is the place of each key of a mapping in its content, by the key's text and, with
// tags, its tag; false where the node is not a mapping, or a key repeats or is not text.
func ownCIKeyIndex(node *yaml.Node, tags bool) (map[string]int, bool) {
	if node.Kind != yaml.MappingNode {
		return nil, false
	}
	at := make(map[string]int, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := ownCIResolved(node.Content[i])
		if key.Kind != yaml.ScalarNode {
			return nil, false
		}
		text := key.Value
		if tags {
			text = key.ShortTag() + " " + text
		}
		if _, repeated := at[text]; repeated {
			return nil, false
		}
		at[text] = i
	}
	return at, true
}

// ownCIConditionText is the expression an if: holds: its text, without the ${{ }} around it where
// it is one expression, which GitHub reads as the same condition; false where it is not text. An
// expression ends at the first }} outside a quoted string, as GitHub's parser reads it: each quote
// opens or closes a string, so the ” that escapes a quote in one closes it and opens it again.
func ownCIConditionText(node *yaml.Node) (string, bool) {
	text, scalar := ownCIScalar(node)
	if !scalar {
		return "", false
	}
	text = strings.TrimSpace(text)
	inner, wrapped := strings.CutPrefix(text, "${{")
	quoted := false
	for i := 0; wrapped && i < len(inner); i++ {
		switch {
		case inner[i] == '\'':
			quoted = !quoted
		case !quoted && strings.HasPrefix(inner[i:], "}}"):
			// ${{ a }} == ${{ b }} stays whole: GitHub reads it as a string, which is always true.
			if i+len("}}") == len(inner) {
				return strings.TrimSpace(inner[:i]), true
			}
			return text, true
		}
	}
	return text, true
}

func ownCICondition(node yaml.Node) string {
	if node.Kind == 0 {
		return ""
	}
	text, scalar := ownCIConditionText(&node)
	if !scalar {
		return "\x00"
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

// read reads a job from its mapping, each key once in the order the file holds them, so that the
// read is linear in the job's keys; ownCIRepeatedKey has refused a repeat before.
func (j *ownCIWorkflowJob) read(node *yaml.Node) error {
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("the job at line %d is not a mapping", node.Line)
	}
	j.node = node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, _ := ownCIScalar(node.Content[i])
		switch value := node.Content[i+1]; key {
		case "name":
			j.Name = *value
		case "continue-on-error":
			j.ContinueOnError = *value
		case "steps":
			j.tree = *value
		}
	}
	j.tolerates = ownCITolerates(j.ContinueOnError)
	if j.tree.Kind == 0 {
		return nil
	}
	steps, err := ownCIReadSteps(&j.tree)
	j.Steps = steps
	return err
}

type ownCIWorkflowStep struct {
	ownCIStepFields
	Parallel  []ownCIWorkflowStep
	node      *yaml.Node
	tolerates bool
}

// read reads a step from its mapping as ownCIWorkflowJob.read reads a job.
func (s *ownCIWorkflowStep) read(node *yaml.Node) error {
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("the step at line %d is not a mapping", node.Line)
	}
	s.node = node
	var parallel *yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, _ := ownCIScalar(node.Content[i])
		switch value := node.Content[i+1]; key {
		case "name":
			s.Name = *value
		case "id":
			s.ID = *value
		case "uses":
			s.Uses = *value
		case "run":
			s.Run = *value
		case "if":
			s.If = *value
		case "continue-on-error":
			s.ContinueOnError = *value
		case "parallel":
			parallel = value
		}
	}
	s.tolerates = ownCITolerates(s.ContinueOnError)
	if parallel == nil {
		return nil
	}
	steps, err := ownCIReadSteps(parallel)
	s.Parallel = steps
	return err
}

// ownCIReadSteps reads a steps: or parallel: sequence; a null one holds no steps.
func ownCIReadSteps(node *yaml.Node) ([]ownCIWorkflowStep, error) {
	node = ownCIResolved(node)
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("the steps at line %d are not a sequence", node.Line)
	}
	steps := make([]ownCIWorkflowStep, len(node.Content))
	for i, item := range node.Content {
		if err := steps[i].read(item); err != nil {
			return nil, err
		}
	}
	return steps, nil
}

type ownCIStepFields struct {
	Name            yaml.Node
	ID              yaml.Node
	Uses            yaml.Node
	Run             yaml.Node
	If              yaml.Node
	ContinueOnError yaml.Node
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
// bytes, and walks the file's nodes within a budget before it reads the jobs, which would otherwise
// walk each node of an alias that holds itself or that doubles at each of forty levels. It reads
// the jobs and steps from the nodes itself, each key once: the typed decode compares each pair of
// a mapping's keys, which is quadratic in a mapping of thousands of keys.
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
	budget := ownCIWorkflowNodesMost + 1 // the document node, which holds the file's nodes
	if err := ownCIWithinBudget(&document, &budget); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if err := ownCIRepeatedKey(&document); err != nil {
		return ownCIWorkflowFile{}, err
	}
	root := ownCIResolved(&document)
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = ownCIResolved(root.Content[0])
	}
	if root.Kind != yaml.MappingNode {
		return ownCIWorkflowFile{}, errors.New("it is not a mapping")
	}
	jobs := ownCIField(root, "jobs")
	if jobs != nil {
		jobs = ownCIResolved(jobs)
	}
	if jobs == nil || jobs.Kind == yaml.ScalarNode && jobs.ShortTag() == "!!null" || jobs.Kind == yaml.MappingNode && len(jobs.Content) == 0 {
		return ownCIWorkflowFile{}, errors.New("it holds no jobs")
	}
	if jobs.Kind != yaml.MappingNode {
		return ownCIWorkflowFile{}, fmt.Errorf("its jobs at line %d are not a mapping", jobs.Line)
	}
	file := ownCIWorkflowFile{Jobs: make(map[string]ownCIWorkflowJob, len(jobs.Content)/2), root: root, text: text}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		key, scalar := ownCIScalar(jobs.Content[i])
		if !scalar {
			return ownCIWorkflowFile{}, fmt.Errorf("a job's key at line %d is not text", jobs.Content[i].Line)
		}
		var job ownCIWorkflowJob
		if err := job.read(jobs.Content[i+1]); err != nil {
			return ownCIWorkflowFile{}, err
		}
		file.Jobs[key] = job
	}
	return file, nil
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
			if key := ownCIResolved(child); key.Kind == yaml.ScalarNode && key.ShortTag() == "!!merge" {
				return fmt.Errorf("it holds a YAML merge key at line %d, which GitHub does not run", child.Line)
			}
		}
		if err := ownCIWithinBudget(child, budget); err != nil {
			return err
		}
	}
	return nil
}

// ownCIRepeatedKey is an error where a mapping whose keys the reader reads by name repeats a key:
// the file's own mapping, its jobs:, each job, each step and parallel: step under a job's steps:,
// and the workflow's and each job's defaults: and defaults: run:. The reader would read one of the
// repeats, and GitHub perhaps another, and it compares those mappings' keys as a set
// (ownCISameKeys), which a repeat would leave unclear. A repeat in another mapping, such as a
// step's env:, is compared in the file's order (ownCISameMapping), so two copies that repeat a key
// alike are the same, and GitHub judges such a file as it judges the rules' copy.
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
	return j.Name.Kind != 0 && ownCIMayRead(&j.Name, mergebot.CICheck)
}

// ownCIMayRead is whether GitHub may show the name node as name: a node that is not one scalar, a
// scalar that is name, or an expression whose text around it is name's start and end.
func ownCIMayRead(node *yaml.Node, name string) bool {
	text, scalar := ownCIScalar(node)
	start, end := strings.Index(text, "${{"), strings.LastIndex(text, "}}")
	if !scalar || start < 0 {
		return !scalar || strings.TrimSpace(text) == name
	}
	prefix, suffix := strings.TrimLeftFunc(text[:start], unicode.IsSpace), ""
	if end > start {
		suffix = strings.TrimRightFunc(text[end+2:], unicode.IsSpace)
	}
	return len(prefix)+len(suffix) <= len(name) && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix)
}

// mayBeABuild is whether GitHub may list the step as Build and test: by its literal name, or by a
// name an expression may make that.
func (s ownCIWorkflowStep) mayBeABuild() bool {
	if s.Name.Kind == 0 {
		return false
	}
	if name, literal := ownCIText(&s.Name); literal {
		return name == runner.BazelBuildStep
	}
	return ownCIMayRead(&s.Name, runner.BazelBuildStep)
}

// key is what tells a step apart from the job's other steps: its literal name, else its id, else,
// for a step with neither, its place among the job's steps with neither, so that all of those
// share one key, and the parallel: groups with neither another; "" for a step named by an
// expression or by a value that is not text, which only the same YAML node is.
func (s ownCIWorkflowStep) key() string {
	switch {
	case s.Name.Kind != 0:
		if name, literal := ownCIText(&s.Name); literal {
			return "name:" + name
		}
		return ""
	case s.ID.Kind != 0:
		if id, scalar := ownCIScalar(&s.ID); scalar {
			return "id:" + id
		}
		return ""
	case len(s.Parallel) > 0:
		return "parallel"
	}
	return "unnamed"
}
