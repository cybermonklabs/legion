package goingplan

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

const (
	issueCreate = "dispatch_issue"
	issueUpdate = "dispatch_issue_update"
)

func checkArguments(tool goingtools.Tool, args goingtools.Arguments) error {
	if why := objectProblem(tool.Spec.Arguments, args); why != "" {
		return refusal("%s", why)
	}
	if tool.Class == goingtools.DocumentEdit {
		if _, named := args["project"]; named {
			return refusal("document plan rows need an issue document")
		}
		if _, named := args["ref"]; named {
			return refusal("name the issue document with issue and artifact, not ref")
		}
		if !hasText(args.Text("artifact")) && !hasText(args.Text("issue")) {
			return refusal("name an issue or a document artifact")
		}
		if tool.Spec.Name == "dispatch_doc_edit" {
			if _, fenced := args["precondition"]; !fenced || string(args["ops"]) == "[]" {
				return refusal("a direct edit needs operations and a document precondition")
			}
		} else if !hasText(args.Text("quote")) {
			return refusal("a suggestion needs a non-blank quote")
		}
		return nil
	}
	// E1 has one route shape for each of these actions, except the guarded
	// claim/release pair. Every bound path argument names an existing item.
	for _, route := range tool.Routes {
		for _, name := range route.Path {
			if name != goingtools.CallerSession && !hasText(args.Text(name)) {
				return refusal("argument %q must name the target", name)
			}
		}
	}
	switch tool.Spec.Name {
	case issueCreate:
		for _, name := range []string{"spec", "external"} {
			if _, named := args[name]; named {
				return refusal("argument %q is not allowed when planning a plain issue create", name)
			}
		}
		if !hasText(args.Text("title")) || !hasText(args.Text("project")) {
			return refusal("a plain issue create needs a non-blank project and title")
		}
	case issueUpdate:
		return issueUpdateProblem(args)
	case "dispatch_follow", "dispatch_unfollow":
		if _, named := args["comment"]; named {
			return refusal("argument %q has no registered thread operation", "comment")
		}
	}
	return nil
}

var replacedLabels = toolspec.ToolField{
	Kind: toolspec.ToolFieldArray,
	Max:  new(float64(contracts.MaxIssueLabels)),
	Item: &toolspec.ToolField{Kind: toolspec.ToolFieldString, Max: new(float64(contracts.IssueLabelMax))},
}

func issueUpdateProblem(args goingtools.Arguments) error {
	for _, name := range []string{"remove_external_link", "reason", "ended"} {
		if _, named := args[name]; named {
			return refusal("argument %q is a separate CLI operation and cannot be part of this field row", name)
		}
	}
	if labels, named := args["labels"]; named {
		if _, add := args["labels_add"]; add {
			return refusal("labels_add cannot be combined with labels")
		}
		if why := valueProblem(replacedLabels, labels); why != "" {
			return refusal("argument %q %s", "labels", why)
		}
	}
	for _, name := range []string{"before", "after", "title"} {
		if _, named := args[name]; named && !hasText(args.Text(name)) {
			return refusal("argument %q must not be blank", name)
		}
	}
	if options := statusOptionsOf(args); options.active() {
		if options.IncludeChildren && options.UnlinkChildren {
			return refusal("include_children cannot be combined with unlink_children")
		}
		if options.Status == "" {
			return refusal("status is required with status options")
		}
		if _, fenced := args["expected_sequence"]; fenced {
			return refusal("expected_sequence cannot fence separate rows created by status options")
		}
		for name := range args {
			switch name {
			case "issue", "status", "include_children", "unlink_children":
			default:
				return refusal("status options cannot be combined with other field changes")
			}
		}
	}
	for name := range args {
		switch name {
		case "issue", "expected_sequence", "advances_revision", "include_children", "unlink_children":
		default:
			return nil
		}
	}
	return refusal("issue update must name a field to change")
}

// Check the generated fields in declaration order, using their actual bounds.
func objectProblem(fields []toolspec.ToolField, args goingtools.Arguments) string {
	remaining := len(args)
	for _, field := range fields {
		value, exists := args[field.Name]
		if !exists {
			if field.Required {
				return fmt.Sprintf("argument %q is required", field.Name)
			}
			continue
		}
		remaining--
		if why := valueProblem(field, value); why != "" {
			return fmt.Sprintf("argument %q %s", field.Name, why)
		}
	}
	if remaining > 0 {
		var unknown string
		found := false
		for name := range args {
			if (!found || name < unknown) && !slices.ContainsFunc(fields, func(field toolspec.ToolField) bool { return field.Name == name }) {
				unknown, found = name, true
			}
		}
		return fmt.Sprintf("unknown argument %q", unknown)
	}
	return ""
}

func valueProblem(field toolspec.ToolField, value json.RawMessage) string {
	kind := goingtools.ArgumentKind(value)
	if kind == jsontext.KindNull {
		if field.Nullable {
			return ""
		}
		return "must not be null"
	}
	var size float64
	switch field.Kind {
	case toolspec.ToolFieldString:
		if kind != jsontext.KindString {
			return "must be a string"
		}
		if field.Min != nil || field.Max != nil {
			size = float64(text.Units16(goingtools.ArgumentText(value)))
		}
	case toolspec.ToolFieldNumber:
		if kind != jsontext.KindNumber {
			return "must be a number"
		}
		number := json.Number(value)
		var err error
		if size, err = number.Float64(); err != nil {
			return "is outside the numeric range"
		}
		if _, err := number.Int64(); err != nil {
			return "must be an integer"
		}
	case toolspec.ToolFieldBoolean:
		if kind != jsontext.KindTrue && kind != jsontext.KindFalse {
			return "must be true or false"
		}
	case toolspec.ToolFieldEnum:
		if kind != jsontext.KindString || !slices.Contains(field.Values, goingtools.ArgumentText(value)) {
			return "must be one of " + strings.Join(field.Values, ", ")
		}
	case toolspec.ToolFieldArray:
		items, ok := goingtools.ArgumentList[json.RawMessage](value)
		if !ok || field.Item == nil {
			return "must be an array of declared values"
		}
		size = float64(len(items))
		for i, item := range items {
			if why := valueProblem(*field.Item, item); why != "" {
				return fmt.Sprintf("item %d %s", i, why)
			}
		}
	case toolspec.ToolFieldObject:
		object, ok := goingtools.ArgumentObject(value)
		if !ok {
			return "must be an object"
		}
		return objectProblem(field.Fields, object)
	case toolspec.ToolFieldAny:
		return ""
	default:
		return "has no supported argument type"
	}
	if field.Min != nil && size < *field.Min {
		return fmt.Sprintf("must be at least %g", *field.Min)
	}
	if field.Max != nil && size > *field.Max {
		return fmt.Sprintf("must be at most %g", *field.Max)
	}
	return ""
}

func hasText(text string) bool {
	return strings.TrimSpace(text) != ""
}

// Only value positions that take issue keys may refer to a create in this plan.
func issueRefArguments(tool string) []string {
	switch tool {
	case issueCreate:
		return []string{"parent", "blocked_by"}
	case issueUpdate:
		return []string{"parent", "before", "after"}
	case "dispatch_issue_blocker_add":
		return []string{"blocked_by"}
	default:
		return nil
	}
}

func issueRef(text string) (int, bool) {
	digits, prefixed := strings.CutPrefix(text, "$")
	if !prefixed || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	if err != nil {
		return -1, true
	}
	return index, true
}

func checkIssueRefs(tool goingtools.Tool, args goingtools.Arguments, needs []int, earlier []agentwire.PlanChange) error {
	for _, route := range tool.Routes {
		for _, name := range route.Path {
			if _, ref := issueRef(args.Text(name)); ref {
				return refusal("argument %q is the target and cannot name a new issue", name)
			}
		}
	}
	for _, name := range issueRefArguments(tool.Spec.Name) {
		check := func(value json.RawMessage) error {
			text := goingtools.ArgumentText(value)
			index, ref := issueRef(text)
			switch {
			case !ref:
				return nil
			case index < 0 || index >= len(earlier):
				return refusal("argument %q refers to %q, not an earlier change", name, text)
			case registeredWrites[earlier[index].Tool].Class != goingtools.CreatePlain:
				return refusal("argument %q refers to change %d, which does not create an issue", name, index)
			case !slices.Contains(needs, index):
				return refusal("argument %q refers to change %d; list that create in needs", name, index)
			default:
				return nil
			}
		}
		if list, ok := goingtools.ArgumentList[json.RawMessage](args[name]); ok {
			for _, item := range list {
				if err := check(item); err != nil {
					return err
				}
			}
		} else if err := check(args[name]); err != nil {
			return err
		}
	}
	return nil
}
