package goingplan

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	issueCreate = "dispatch_issue"
	issueUpdate = "dispatch_issue_update"
)

func decodeArguments(raw json.RawMessage) (map[string]any, error) {
	var args map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // Do not round a sequence fence before giving it to the person.
	if err := decoder.Decode(&args); err != nil || args == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, refusal("arguments must be one JSON object")
	}
	return args, nil
}

func checkArguments(tool goingtools.Tool, args map[string]any) error {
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
		if !hasText(args["artifact"]) && !hasText(args["issue"]) {
			return refusal("name an issue or a document artifact")
		}
		if tool.Spec.Name == "dispatch_doc_edit" {
			if _, fenced := args["precondition"]; !fenced || len(args["ops"].([]any)) == 0 {
				return refusal("a direct edit needs operations and a document precondition")
			}
		} else if !hasText(args["quote"]) {
			return refusal("a suggestion needs a non-blank quote")
		}
		return nil
	}
	if _, missing, found := routeOf(tool, args); !found {
		return refusal("argument %q must name the target", missing)
	}
	switch tool.Spec.Name {
	case issueCreate:
		for _, name := range []string{"spec", "external"} {
			if _, named := args[name]; named {
				return refusal("argument %q is not allowed when planning a plain issue create", name)
			}
		}
		if !hasText(args["title"]) || !hasText(args["project"]) {
			return refusal("a plain issue create needs a non-blank project and title")
		}
	case issueUpdate:
		return issueUpdateProblem(args)
	case "dispatch_follow", "dispatch_unfollow":
		if _, named := args["comment"]; named {
			return refusal("argument %q has no registered thread operation", "comment")
		}
	case projectCreate, projectUpdate, projectAccess, projectMember, memberKind:
		return settingArgumentProblem(tool.Spec.Name, args)
	case documentRename, documentDelete, documentApproval, documentReview, documentPlanReview,
		documentRebuild, documentVersion, threadResolve, threadReopen, threadAccept, threadReject,
		threadEdit, threadDelete, threadDeliver, askOpen, askEdit, askResolve, askDecline:
		return recordArgumentProblem(tool.Spec.Name, args)
	}
	return nil
}

func issueUpdateProblem(args map[string]any) error {
	for _, name := range []string{"remove_external_link", "reason"} {
		if _, named := args[name]; named {
			return refusal("argument %q is a separate CLI operation and cannot be part of this field row", name)
		}
	}
	if _, labels := args["labels"]; labels {
		if _, add := args["labels_add"]; add {
			return refusal("labels_add cannot be combined with labels")
		}
	}
	for _, name := range []string{"before", "after", "title"} {
		if value, named := args[name]; named && !hasText(value) {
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
func objectProblem(fields []toolspec.ToolField, args map[string]any) string {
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

func valueProblem(field toolspec.ToolField, value any) string {
	if value == nil {
		if field.Nullable {
			return ""
		}
		return "must not be null"
	}
	var size float64
	switch field.Kind {
	case toolspec.ToolFieldString:
		text, ok := value.(string)
		if !ok {
			return "must be a string"
		}
		if field.Min != nil || field.Max != nil {
			units := 0
			for _, r := range text {
				units += utf16.RuneLen(r)
			}
			size = float64(units)
		}
	case toolspec.ToolFieldNumber:
		number, ok := value.(json.Number)
		if !ok {
			return "must be a number"
		}
		var err error
		if size, err = number.Float64(); err != nil {
			return "is outside the numeric range"
		}
		// The registered issue operations take integer values for their numeric fields.
		if _, err := number.Int64(); err != nil {
			return "must be an integer"
		}
	case toolspec.ToolFieldBoolean:
		if _, ok := value.(bool); !ok {
			return "must be true or false"
		}
	case toolspec.ToolFieldEnum:
		if text, ok := value.(string); !ok || !slices.Contains(field.Values, text) {
			return "must be one of " + strings.Join(field.Values, ", ")
		}
	case toolspec.ToolFieldArray:
		items, ok := value.([]any)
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
		object, ok := value.(map[string]any)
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

func hasText(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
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

// routeOf is the route a tool's arguments take: the first whose condition they meet and whose
// path arguments they all name, such as the claim or the release of an issue, or a message on an
// issue or straight to the agent. Without one, it names the first path argument left out.
func routeOf(tool goingtools.Tool, args map[string]any) (route goingtools.Route, missing string, found bool) {
	for _, route := range tool.Routes {
		if route.WhenArgument != "" && args[route.WhenArgument] != route.WhenValue {
			continue
		}
		named := true
		for _, name := range slices.Sorted(maps.Values(route.Path)) {
			if name != goingtools.CallerSession && !hasText(args[name]) {
				missing, named = cmp.Or(missing, name), false
				break
			}
		}
		if named {
			return route, "", true
		}
	}
	return goingtools.Route{}, missing, false
}

func issueRef(value any) (int, bool) {
	text, ok := value.(string)
	digits, prefixed := strings.CutPrefix(text, "$")
	if !ok || !prefixed || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	if err != nil {
		return -1, true
	}
	return index, true
}

func checkIssueRefs(tool goingtools.Tool, args map[string]any, needs []int, earlier []agentwire.PlanChange) error {
	for _, route := range tool.Routes {
		for _, name := range route.Path {
			if _, ref := issueRef(args[name]); ref {
				return refusal("argument %q is the target and cannot name a new issue", name)
			}
		}
	}
	for _, name := range issueRefArguments(tool.Spec.Name) {
		check := func(value any) error {
			index, ref := issueRef(value)
			switch {
			case !ref:
				return nil
			case index < 0 || index >= len(earlier):
				return refusal("argument %q refers to %q, not an earlier change", name, value)
			case registeredWrites[earlier[index].Tool].Class != goingtools.CreatePlain:
				return refusal("argument %q refers to change %d, which does not create an issue", name, index)
			case !slices.Contains(needs, index):
				return refusal("argument %q refers to change %d; list that create in needs", name, index)
			default:
				return nil
			}
		}
		if list, ok := args[name].([]any); ok {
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
