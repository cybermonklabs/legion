package goingjudge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

type planningState struct {
	Words      string            `json:"words"`
	Schema     *issueType        `json:"schema,omitempty"`
	Parent     *issueCandidate   `json:"parent,omitempty"`
	Children   []childCandidate  `json:"children,omitempty"`
	Slots      []createSlot      `json:"new_issues,omitempty"`
	Placements map[string]string `json:"placements,omitempty"`
	Targets    []issueCandidate  `json:"targets,omitempty"`
	Fields     map[string]any    `json:"selected_fields,omitempty"`
}

type issueType struct {
	Type      string           `json:"type"`
	Fields    []schemaField    `json:"fields"`
	Relations []schemaRelation `json:"relations"`
}

type schemaField struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type schemaRelation struct {
	Kind string `json:"kind"`
	To   string `json:"to"`
}

func (p planningRun) issueSchema() (issueType, error) {
	answer, err := p.ports.ReadType(p.ctx, issueKind)
	var schema issueType
	if err := decodeEvidence(answer, err, &schema); err != nil {
		return issueType{}, fmt.Errorf("read installed issue type: %w", err)
	}
	if schema.Type != issueKind || !schema.hasField("issue", toolspec.ToolFieldString) {
		return issueType{}, errors.New("installed issue schema does not describe the issue key")
	}
	return schema, nil
}

func (s issueType) hasField(name string, kind toolspec.ToolFieldKind) bool {
	return slices.Contains(s.Fields, schemaField{Name: name, Type: string(kind)})
}

func (s issueType) validateSplit() error {
	for _, name := range []string{"title", "parent"} {
		if !s.hasField(name, toolspec.ToolFieldString) {
			return fmt.Errorf("installed issue schema does not describe %s", name)
		}
	}
	if !slices.Contains(s.Relations, schemaRelation{Kind: childOf, To: issueKind}) {
		return errors.New("installed issue schema does not describe issue children")
	}
	return nil
}

type issueCandidate struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Project string `json:"project"`
}

type childCandidate struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

var errNoIssueEvidence = errors.New("issue read did not return usable current evidence")

// ErrIncompleteChildren means the read could not attest the entire current set.
var ErrIncompleteChildren = errors.New("cannot establish a complete current list of children for the split")

// candidateError keeps the transport or lease cause for the worker without
// putting a route error's record data in the diagnostic.
type candidateError struct {
	message string
	cause   error
}

func (e candidateError) Error() string { return e.message }
func (e candidateError) Unwrap() error { return e.cause }

func (p planningRun) issueByKey(key string) (issueCandidate, error) {
	answer, err := p.ports.ReadCandidates(p.ctx, readIssue, selector("issue", key))
	if err != nil {
		if canceled := p.ctx.Err(); canceled != nil {
			return issueCandidate{}, canceled
		}
		return issueCandidate{}, candidateError{"issue candidate adapter failed", err}
	}
	// The person-bound read uses 404 for both missing and hidden issues.
	switch answer.Status {
	case http.StatusNotFound:
		return issueCandidate{}, errNoIssueEvidence
	case http.StatusOK:
	default:
		return issueCandidate{}, fmt.Errorf("issue candidate read failed (HTTP %d)", answer.Status)
	}
	var issue issueCandidate
	if err := decodeEvidence(answer, nil, &issue); err != nil {
		return issueCandidate{}, errNoIssueEvidence
	}
	project, _, _ := strings.Cut(key, "-")
	if issue.Key != key || issue.Project != project || strings.TrimSpace(issue.Title) == "" {
		return issueCandidate{}, errNoIssueEvidence
	}
	return issue, nil
}

func (p planningRun) splitCandidates(key string) (issueCandidate, []childCandidate, error) {
	parent, err := p.issueByKey(key)
	if err != nil {
		return issueCandidate{}, nil, err
	}
	var detail struct {
		issueCandidate
		Children []childCandidate `json:"children"`
	}
	answer, complete, err := p.ports.ReadCompleteChildren(p.ctx, readIssue, selector("ref", "dispatch://"+key+"/children"))
	if err := decodeEvidence(answer, err, &detail); err != nil {
		return issueCandidate{}, nil, candidateError{"could not read children for the split", err}
	}
	if !complete || detail.Children == nil || detail.issueCandidate != parent {
		return issueCandidate{}, nil, ErrIncompleteChildren
	}
	slices.SortFunc(detail.Children, func(a, b childCandidate) int { return strings.Compare(a.Key, b.Key) })
	for i, child := range detail.Children {
		if !nativeIssueKey(child.Key) || child.Key == key || strings.TrimSpace(child.Title) == "" || child.Status == "" || i > 0 && detail.Children[i-1].Key == child.Key {
			return issueCandidate{}, nil, errors.New("child list contains an invalid or repeated issue")
		}
	}
	return parent, detail.Children, nil
}

func selector(field, value string) json.RawMessage {
	encoded, _ := json.Marshal(map[string]string{field: value})
	return encoded
}

func decodeEvidence(answer agentwire.CallAnswer, err error, into any) error {
	if err != nil {
		return err
	}
	media, _, _ := strings.Cut(answer.ContentType, ";")
	if answer.Status != http.StatusOK || answer.Cut || answer.Replayed || media != "application/json" || !utf8.Valid(answer.Body) || len(answer.Body) > agentwire.CallBodyLimit {
		return errors.New("the read did not return usable current JSON evidence")
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return fmt.Errorf("invalid read response: %w", err)
	}
	return nil
}

func splitTool(name string) (goingtools.Tool, bool) {
	tool, found := goingtools.Lookup(name)
	if !found || tool.Class == "" {
		return goingtools.Tool{}, false
	}
	method := http.MethodPost
	if name == updateIssue {
		method = http.MethodPatch
	}
	available := slices.ContainsFunc(tool.Routes, func(route goingtools.Route) bool {
		return route.Method == method && route.Pattern != "" && route.WhenArgument == "" && slices.Contains(route.Relations, childOf)
	})
	return tool, available
}

func change(tool goingtools.Tool, args map[string]any, needs []int) (agentwire.PlanChange, error) {
	matched := 0
	for _, field := range tool.Spec.Arguments {
		value, present := args[field.Name]
		if !present {
			if field.Required {
				return agentwire.PlanChange{}, fmt.Errorf("%s needs %s", tool.Spec.Name, field.Name)
			}
			continue
		}
		matched++
		switch field.Kind {
		case toolspec.ToolFieldString:
			text, ok := value.(string)
			if !ok || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
				return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s text", tool.Spec.Name, field.Name)
			}
			if field.Min != nil || field.Max != nil {
				units := 0
				for _, r := range text {
					units += utf16.RuneLen(r)
				}
				if !withinBounds(field, float64(units)) {
					return agentwire.PlanChange{}, fmt.Errorf("%s has out-of-range %s text", tool.Spec.Name, field.Name)
				}
			}
		case toolspec.ToolFieldEnum:
			text, ok := value.(string)
			if !ok || !slices.Contains(field.Values, text) {
				return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s option", tool.Spec.Name, field.Name)
			}
		case toolspec.ToolFieldNumber:
			number, ok := value.(int64)
			if !ok || !withinBounds(field, float64(number)) {
				return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s integer", tool.Spec.Name, field.Name)
			}
		case toolspec.ToolFieldArray:
			items, ok := value.([]string)
			if !ok || field.Item == nil || field.Item.Kind != toolspec.ToolFieldString || !withinBounds(field, float64(len(items))) {
				return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s values", tool.Spec.Name, field.Name)
			}
			for _, text := range items {
				if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.TrimSpace(text) == "" {
					return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s option text", tool.Spec.Name, field.Name)
				}
			}
		default:
			return agentwire.PlanChange{}, fmt.Errorf("%s has unsupported argument %s", tool.Spec.Name, field.Name)
		}
	}
	if matched != len(args) {
		return agentwire.PlanChange{}, fmt.Errorf("%s does not offer all selected arguments", tool.Spec.Name)
	}
	raw, err := json.Marshal(args)
	return agentwire.PlanChange{Tool: tool.Spec.Name, Arguments: raw, Needs: needs}, err
}

func withinBounds(field toolspec.ToolField, value float64) bool {
	return (field.Min == nil || value >= *field.Min) && (field.Max == nil || value <= *field.Max)
}
