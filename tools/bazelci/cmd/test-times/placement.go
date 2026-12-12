package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// startHeadHeldBackPath is the hold policy of the work before the cut. It is read at the start head
// alone (readStartHead, through show), where the file exists; the cut's tree holds no such file.
const startHeadHeldBackPath = ".github/ci/pull-request-held-back.json"

// placementCaller is the start head's caller of the two dispatch-two-builds jobs. They ran in the
// merge group, and their work stays there as a placement, not a hold: its targets carry the tag
// merge-group-placement, which needs no hold, so none of its owners is held.
const placementCaller = "dispatch-two-builds"

// owner is one entry of the start head's configured plan that ran a target, and whether a hold kept
// pull requests from running it (a placement is no hold).
type owner struct {
	Caller string `json:"caller"`
	Unit   string `json:"unit"`
	Leg    int    `json:"leg"`
	Held   bool   `json:"held"`
	Why    string `json:"why"`
}

type planEntry struct {
	Caller   string         `json:"caller"`
	Unit     string         `json:"unit"`
	Leg      int            `json:"leg"`
	Workflow string         `json:"workflow"`
	Job      string         `json:"job"`
	Matrix   map[string]any `json:"matrix"`
	Selected bool           `json:"selected"`
	Groups   []struct {
		LabelsFile string `json:"labels_file"`
	} `json:"groups"`
}

type configuredPlan struct {
	Head    string      `json:"head"`
	Entries []planEntry `json:"entries"`
}

// startHead is the placement every target's work had at the cut's start head.
type startHead struct {
	// owners holds each target's owners; entries holds every owner, for --replaces.
	owners  map[string][]owner
	entries []owner
}

type workflowFile struct {
	Jobs map[string]struct {
		If any `yaml:"if"`
	} `yaml:"jobs"`
}

// readStartHead reads the configured plan the start head's bazel-shards wrote, and the start
// head's own hold policy and workflows through show.
func readStartHead(planPath, sha string, show func(path string) ([]byte, error)) (*startHead, error) {
	data, err := os.ReadFile(planPath)
	if err != nil {
		return nil, err
	}
	var plan configuredPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("%s: %w", planPath, err)
	}
	if plan.Head != sha {
		return nil, fmt.Errorf("%s is the configured plan of %q, not of the start head %s", planPath, plan.Head, sha)
	}
	raw, err := show(startHeadHeldBackPath)
	if err != nil {
		return nil, err
	}
	var policy map[string]json.RawMessage
	if err := json.Unmarshal(raw, &policy); err != nil {
		return nil, fmt.Errorf("%s at %s: %w", startHeadHeldBackPath, sha, err)
	}
	workflows := map[string]*workflowFile{}
	workflow := func(path string) (*workflowFile, error) {
		if w, ok := workflows[path]; ok {
			return w, nil
		}
		text, err := show(path)
		if err != nil {
			return nil, err
		}
		w := &workflowFile{}
		if err := yaml.Unmarshal(text, w); err != nil {
			return nil, fmt.Errorf("%s at %s: %w", path, sha, err)
		}
		workflows[path] = w
		return w, nil
	}
	head := &startHead{owners: map[string][]owner{}}
	for _, e := range plan.Entries {
		if !e.Selected {
			continue
		}
		held, why, err := entryHeld(e, policy, workflow)
		if err != nil {
			return nil, err
		}
		o := owner{Caller: e.Caller, Unit: e.Unit, Leg: e.Leg, Held: held, Why: why}
		head.entries = append(head.entries, o)
		for _, g := range e.Groups {
			text, err := os.ReadFile(filepath.Join(filepath.Dir(planPath), filepath.FromSlash(g.LabelsFile)))
			if err != nil {
				return nil, err
			}
			for _, label := range strings.Fields(string(text)) {
				if !slices.Contains(head.owners[label], o) {
					head.owners[label] = append(head.owners[label], o)
				}
			}
		}
	}
	return head, nil
}

// entryHeld says whether a hold at the start head kept pull requests from the entry's work, and why.
func entryHeld(e planEntry, policy map[string]json.RawMessage, workflow func(string) (*workflowFile, error)) (bool, string, error) {
	if e.Caller == placementCaller {
		return false, fmt.Sprintf("%s's jobs ran in the merge group, a placement its targets keep through the tag merge-group-placement, not a hold", placementCaller), nil
	}
	if why, held, err := heldBy(policy, e); err != nil || held {
		return held, why, err
	}
	ci, err := workflow(workflowPath)
	if err != nil {
		return false, "", err
	}
	caller, ok := ci.Jobs[e.Caller]
	if !ok {
		return false, "", fmt.Errorf("%s at the start head has no job %s, which its configured plan names as a caller", workflowPath, e.Caller)
	}
	if refusesPullRequest(fmt.Sprint(caller.If)) {
		return true, fmt.Sprintf("%s's job %s refuses pull_request", workflowPath, e.Caller), nil
	}
	if e.Workflow != "" && e.Workflow != workflowPath {
		w, err := workflow(e.Workflow)
		if err != nil {
			return false, "", err
		}
		if j, ok := w.Jobs[e.Job]; ok && refusesPullRequest(fmt.Sprint(j.If)) {
			return true, fmt.Sprintf("%s's job %s refuses pull_request", e.Workflow, e.Job), nil
		}
	}
	return false, "pull requests ran it", nil
}

// heldBy reads the hold policy: a caller held whole (null), one of its jobs held whole (null), or
// the legs of a job named by their matrix values.
func heldBy(policy map[string]json.RawMessage, e planEntry) (string, bool, error) {
	raw, ok := policy[e.Caller]
	if !ok {
		return "", false, nil
	}
	if isNull(raw) {
		return fmt.Sprintf("%s holds %s", startHeadHeldBackPath, e.Caller), true, nil
	}
	var jobs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &jobs); err != nil {
		return "", false, fmt.Errorf("%s: %s: %w", startHeadHeldBackPath, e.Caller, err)
	}
	rawJob, ok := jobs[e.Job]
	if !ok {
		return "", false, nil
	}
	if isNull(rawJob) {
		return fmt.Sprintf("%s holds %s's job %s", startHeadHeldBackPath, e.Caller, e.Job), true, nil
	}
	var legs []json.RawMessage
	if err := json.Unmarshal(rawJob, &legs); err != nil {
		return "", false, fmt.Errorf("%s: %s: %s: %w", startHeadHeldBackPath, e.Caller, e.Job, err)
	}
	for _, value := range e.Matrix {
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", false, err
		}
		for _, leg := range legs {
			var compact bytes.Buffer
			if err := json.Compact(&compact, leg); err != nil {
				return "", false, err
			}
			if bytes.Equal(compact.Bytes(), encoded) {
				return fmt.Sprintf("%s holds %s's job %s at %s", startHeadHeldBackPath, e.Caller, e.Job, encoded), true, nil
			}
		}
	}
	return "", false, nil
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

var (
	eventIsNot = regexp.MustCompile(`^github\.event_name\s*!=\s*['"]pull_request['"]$`)
	eventIs    = regexp.MustCompile(`^github\.event_name\s*==\s*['"]([\w-]+)['"]$`)
)

// refusesPullRequest says an `if:` is false on every pull_request event by one of its top-level
// `&&` terms alone: `github.event_name != 'pull_request'`, or a `||` of `github.event_name ==
// '<event>'` terms none of which names pull_request. Any other condition is not read as refusing.
func refusesPullRequest(condition string) bool {
	text := strings.TrimSpace(condition)
	if strings.HasPrefix(text, "${{") && strings.HasSuffix(text, "}}") {
		text = strings.TrimSpace(text[3 : len(text)-2])
	}
	for _, term := range splitTop(text, "&&") {
		term = unwrap(term)
		if eventIsNot.MatchString(term) {
			return true
		}
		events := splitTop(term, "||")
		refuses := true
		for _, event := range events {
			match := eventIs.FindStringSubmatch(unwrap(event))
			if match == nil || match[1] == "pull_request" {
				refuses = false
				break
			}
		}
		if refuses {
			return true
		}
	}
	return false
}

// splitTop splits an expression at each operator outside parentheses and quotes.
func splitTop(text, operator string) []string {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(text[i:], operator):
			parts = append(parts, strings.TrimSpace(text[start:i]))
			start = i + len(operator)
			i += len(operator) - 1
		}
	}
	return append(parts, strings.TrimSpace(text[start:]))
}

// unwrap takes away parentheses that enclose the whole term.
func unwrap(term string) string {
	term = strings.TrimSpace(term)
	for strings.HasPrefix(term, "(") && strings.HasSuffix(term, ")") && closes(term) {
		term = strings.TrimSpace(term[1 : len(term)-1])
	}
	return term
}

// closes says the first parenthesis of term closes at its last character.
func closes(term string) bool {
	depth := 0
	var quote byte
	for i := range len(term) {
		c := term[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return i == len(term)-1
			}
		}
	}
	return false
}
