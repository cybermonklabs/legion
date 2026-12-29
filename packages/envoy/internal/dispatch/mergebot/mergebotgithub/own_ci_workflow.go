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

const ownCIContentNodesMost = 1 << 16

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

func ownCIWorkflowBroken(head *ownCIWorkflowFile, rules ownCIWorkflowFile, steps []delivery.FetchedStep, failed string) (string, error) {
	var kept []ownCIWorkflowJob
	for key, job := range rules.Jobs {
		if job.namedCI(key) {
			kept = append(kept, job)
		}
	}
	if len(kept) != 1 {
		return "", fmt.Errorf("%d jobs named %s, not one", len(kept), mergebot.CICheck)
	}
	rulesCI := kept[0]
	tolerated := ownCITolerated(rulesCI)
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
	named := false
	for _, key := range slices.Sorted(maps.Keys(head.Jobs)) {
		candidate := head.Jobs[key]
		if !candidate.mayBeNamedCI(key) {
			continue
		}
		named = true
		kin, allowed, jobAllowed := rulesCI, tolerated, ownCITolerates(rulesCI.ContinueOnError)
		if same, found := rules.Jobs[key]; found && ownCISameName(&same.Name, &candidate.Name) {
			kin = same
			jobAllowed = jobAllowed || ownCITolerates(same.ContinueOnError)
			allowed = maps.Clone(tolerated)
			for stepKey, steps := range ownCITolerated(same) {
				name, named := strings.CutPrefix(stepKey, "name:")
				if steps != nil && (!named || required[name] == nil) {
					allowed[stepKey] = slices.Concat(allowed[stepKey], steps)
				}
			}
		}
		if ownCITolerates(candidate.ContinueOnError) && !jobAllowed {
			return "tolerated_job", nil
		}
		for _, step := range ownCIToleratingSteps(&candidate.tree, map[*yaml.Node]bool{}, nil) {
			if !slices.ContainsFunc(allowed[step.key()], func(rule ownCIWorkflowStep) bool { return ownCISameContent(rule, step) }) {
				return "tolerated_step", nil
			}
		}
		if !ownCIKeepsSteps(kin, candidate) {
			return "required_step", nil
		}
	}
	if !named {
		return "workflow_job", nil
	}
	return "", nil
}

func ownCITolerated(job ownCIWorkflowJob) map[string][]ownCIWorkflowStep {
	tolerated := map[string][]ownCIWorkflowStep{}
	for _, step := range ownCIFlatSteps(job.Steps) {
		key := step.key()
		if key == "" {
			continue
		}
		if steps, seen := tolerated[key]; !seen || steps != nil {
			tolerated[key] = nil
			if ownCITolerates(step.ContinueOnError) {
				tolerated[key] = append(steps, step)
			}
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

func ownCIKeepsSteps(rules, head ownCIWorkflowJob) bool {
	held := ownCIFlatSteps(head.Steps)
	keys, conditions, used := make([]string, len(held)), make([]string, len(held)), make([]bool, len(held))
	for i, step := range held {
		keys[i], conditions[i] = step.key(), ownCICondition(step.If)
	}
	for _, step := range ownCIFlatSteps(rules.Steps) {
		key, condition, bound := step.key(), ownCICondition(step.If), !ownCIAlways(step.If)
		if !bound && !strings.HasPrefix(key, "name:") {
			continue
		}
		at := -1
		for i := range held {
			if !used[i] && keys[i] == key && conditions[i] == condition && (!bound || ownCISameContent(step, held[i])) {
				at = i
				break
			}
		}
		if at < 0 {
			return false
		}
		used[at] = true
	}
	return true
}

func ownCISameContent(rules, head ownCIWorkflowStep) bool {
	budget := ownCIContentNodesMost
	for _, field := range [][2]*yaml.Node{{&rules.Run, &head.Run}, {&rules.Uses, &head.Uses}, {&rules.With, &head.With}, {&rules.Shell, &head.Shell}} {
		if !ownCISameNode(field[0], field[1], &budget) {
			return false
		}
	}
	return true
}

func ownCISameNode(rules, head *yaml.Node, budget *int) bool {
	rules, head = ownCIResolved(rules), ownCIResolved(head)
	if *budget--; *budget < 0 || rules.Kind != head.Kind || rules.Value != head.Value || len(rules.Content) != len(head.Content) {
		return false
	}
	for i := range rules.Content {
		if !ownCISameNode(rules.Content[i], head.Content[i], budget) {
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
	Jobs map[string]ownCIWorkflowJob `yaml:"jobs"`
	text []byte
}

type ownCIWorkflowJob struct {
	Name            yaml.Node
	ContinueOnError yaml.Node
	Steps           []ownCIWorkflowStep
	tree            yaml.Node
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
	j.Name, j.ContinueOnError, j.tree = fields.Name, fields.ContinueOnError, fields.Steps
	if fields.Steps.Kind == 0 {
		return nil
	}
	return fields.Steps.Decode(&j.Steps)
}

type ownCIWorkflowStep struct {
	ownCIStepFields `yaml:",inline"`
	Parallel        []ownCIWorkflowStep `yaml:"parallel"`
}

type ownCIStepFields struct {
	Name            yaml.Node `yaml:"name"`
	ID              yaml.Node `yaml:"id"`
	Uses            yaml.Node `yaml:"uses"`
	Run             yaml.Node `yaml:"run"`
	With            yaml.Node `yaml:"with"`
	Shell           yaml.Node `yaml:"shell"`
	If              yaml.Node `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
}

func ownCIFlatSteps(steps []ownCIWorkflowStep) []ownCIWorkflowStep {
	var flat []ownCIWorkflowStep
	var walk func([]ownCIWorkflowStep)
	walk = func(steps []ownCIWorkflowStep) {
		for _, step := range steps {
			flat = append(flat, step)
			walk(step.Parallel)
		}
	}
	walk(steps)
	return flat
}

func ownCIToleratingSteps(node *yaml.Node, seen map[*yaml.Node]bool, found []ownCIWorkflowStep) []ownCIWorkflowStep {
	node = ownCIResolved(node)
	if seen[node] {
		return found
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode {
		tolerates := false
		for i := 0; i+1 < len(node.Content); i += 2 {
			switch key, _ := ownCIScalar(node.Content[i]); key {
			case "continue-on-error":
				tolerates = tolerates || ownCITolerates(*node.Content[i+1])
			case "<<":
				var merged ownCIStepFields
				tolerates = tolerates || node.Decode(&merged) != nil || ownCITolerates(merged.ContinueOnError)
			}
		}
		if tolerates {
			var fields ownCIStepFields
			if node.Decode(&fields) != nil {
				fields = ownCIStepFields{}
			}
			found = append(found, ownCIWorkflowStep{ownCIStepFields: fields})
		}
	}
	for _, child := range node.Content {
		found = ownCIToleratingSteps(child, seen, found)
	}
	return found
}

func ownCISameName(a, b *yaml.Node) bool {
	if a.Kind == 0 || b.Kind == 0 {
		return a.Kind == b.Kind
	}
	x, scalarX := ownCIScalar(a)
	y, scalarY := ownCIScalar(b)
	return scalarX && scalarY && x == y
}

func (r Reads) ownCIWorkflowAt(ctx context.Context, token, owner, name, ref, path string) (ownCIWorkflowFile, error) {
	text, err := r.client.File(ctx, token, owner, name, ref, path)
	if err != nil {
		return ownCIWorkflowFile{}, err
	}
	var file ownCIWorkflowFile
	documents := yaml.NewDecoder(bytes.NewReader(text))
	if err := documents.Decode(&file); err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s: %w", path, ref, err)
	}
	if err := documents.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return ownCIWorkflowFile{}, errors.New(path + " at " + ref + " holds more than one YAML document")
	}
	if len(file.Jobs) == 0 {
		return ownCIWorkflowFile{}, errors.New(path + " at " + ref + " holds no jobs")
	}
	file.text = text
	return file, nil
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
