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

type splitState struct {
	Words      string            `json:"words"`
	Schema     *issueType        `json:"schema,omitempty"`
	Parent     *issueCandidate   `json:"parent,omitempty"`
	Children   []childCandidate  `json:"children,omitempty"`
	Slots      []createSlot      `json:"new_issues,omitempty"`
	Placements map[string]string `json:"placements,omitempty"`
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
	for _, name := range []string{"issue", "title", "parent"} {
		if !slices.Contains(schema.Fields, schemaField{Name: name, Type: string(toolspec.ToolFieldString)}) {
			return issueType{}, fmt.Errorf("installed issue schema does not describe %s", name)
		}
	}
	if schema.Type != issueKind || !slices.Contains(schema.Relations, schemaRelation{Kind: childOf, To: issueKind}) {
		return issueType{}, errors.New("installed issue schema does not describe issue children")
	}
	return schema, nil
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

func (p planningRun) splitCandidates(key string) (issueCandidate, []childCandidate, error) {
	var parent issueCandidate
	answer, err := p.ports.ReadCandidates(p.ctx, readIssue, selector("issue", key))
	if err := decodeEvidence(answer, err, &parent); err != nil {
		return issueCandidate{}, nil, fmt.Errorf("read issue to split: %w", err)
	}
	project, _, _ := strings.Cut(parent.Key, "-")
	if parent.Key != key || parent.Project != project || strings.TrimSpace(parent.Title) == "" {
		return issueCandidate{}, nil, errors.New("issue read did not return the requested issue and its project")
	}
	var detail struct {
		issueCandidate
		Children []childCandidate `json:"children"`
	}
	answer, complete, err := p.ports.ReadCompleteChildren(p.ctx, readIssue, selector("ref", "dispatch://"+key+"/children"))
	if err := decodeEvidence(answer, err, &detail); err != nil {
		return issueCandidate{}, nil, fmt.Errorf("read children for split: %w", err)
	}
	if !complete || detail.Children == nil || detail.issueCandidate != parent {
		return issueCandidate{}, nil, errors.New("cannot establish a complete current list of children for the split")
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

// The split binding only supplies strings. Validate those fields against the
// generated schema; other kinds are not accepted by this binding.
func change(tool goingtools.Tool, args map[string]string, needs []int) (agentwire.PlanChange, error) {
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
		if field.Kind != toolspec.ToolFieldString || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return agentwire.PlanChange{}, fmt.Errorf("%s has invalid %s text", tool.Spec.Name, field.Name)
		}
		units := len(value)
		if field.Min != nil || field.Max != nil {
			units = 0
			for _, r := range value {
				units += utf16.RuneLen(r)
			}
		}
		if field.Min != nil && float64(units) < *field.Min || field.Max != nil && float64(units) > *field.Max {
			return agentwire.PlanChange{}, fmt.Errorf("%s has out-of-range %s text", tool.Spec.Name, field.Name)
		}
	}
	if matched != len(args) {
		return agentwire.PlanChange{}, fmt.Errorf("%s does not offer all selected arguments", tool.Spec.Name)
	}
	raw, err := json.Marshal(args)
	return agentwire.PlanChange{Tool: tool.Spec.Name, Arguments: raw, Needs: needs}, err
}
