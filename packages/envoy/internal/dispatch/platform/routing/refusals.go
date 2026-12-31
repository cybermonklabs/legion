package routing

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

// RecipientsMember is the member of a write's answer that names who the write reaches, which the
// server adds to what the handler answers.
const RecipientsMember = "write_recipients"

// DefaultAnswer is the key under which a document states each answer that it does not state by its
// status.
const DefaultAnswer = "default"

// SchemaComponents are the named schemas of a document that is being built.
type SchemaComponents interface {
	// Component is a copy of the schema that the document states under name.
	Component(name string) (map[string]any, error)
	// Declare states the schema that derive makes under name, where the document has none there yet. It
	// refuses a name that a Go type of the document takes.
	Declare(name string, derive func() (map[string]any, error)) error
}

// RefusalSchemas states the refusals of one operation in the form that it answers them in.
type RefusalSchemas struct {
	Components SchemaComponents
	Form       refusalform.Form
	// Plain is the schema of the plain refusal body, and Problem that of a problem, which a document of
	// /api/v2 alone holds.
	Plain, Problem map[string]any
	// Step is the schema of one step of an invocation, for a keyed /api/v2 write, whose refusals have
	// room for the steps of the request's invocation. It is nil for every other operation.
	Step map[string]any
}

// Answers are the operation's response objects by their status, with its other refusals under
// DefaultAnswer. bodies gives the schemas of an entry's bodies, and schema that of a body of kept,
// the refusals below 400 by their status: an operation that answers in the problem form serves such a
// refusal in that form's media type beside its success.
func (s RefusalSchemas) Answers(
	entries []ResponseEntry, kept map[int][]any, schema func(any) (map[string]any, error), bodies func(ResponseEntry) ([]map[string]any, error),
) (map[string]map[string]any, error) {
	plain, err := s.refusal(s.Plain)
	if err != nil {
		return nil, err
	}
	answers := map[string]map[string]any{DefaultAnswer: s.defaultRefusal(plain)}
	kept = maps.Clone(kept)
	for _, entry := range entries {
		stated, err := bodies(entry)
		if err != nil {
			return nil, fmt.Errorf("its answer %d: %w", entry.Status, err)
		}
		switch {
		case entry.Status >= http.StatusBadRequest:
			for index, body := range stated {
				if stated[index], err = s.refusal(body); err != nil {
					return nil, fmt.Errorf("its refusal %d: %w", entry.Status, err)
				}
			}
			if s.Form == refusalform.V2Problem {
				entry.MediaType = refusalform.ProblemContentType
			}
		case s.Form == refusalform.V2Problem && s.Step != nil && entry.Status/100 == 2 && entry.Status != http.StatusNoContent:
			if entry.Problem, err = s.keptProblem(kept[entry.Status], schema); err != nil {
				return nil, fmt.Errorf("its refusal %d: %w", entry.Status, err)
			}
			delete(kept, entry.Status)
		}
		if answers[strconv.Itoa(entry.Status)], err = statusResponse(entry, stated, plain); err != nil {
			return nil, err
		}
	}
	if len(kept) > 0 {
		return nil, fmt.Errorf("it declares a refusal at %d, a status below 400 at which only the ANSWER_NOT_KEPT of a keyed write in the problem form is a refusal",
			slices.Sorted(maps.Keys(kept))[0])
	}
	return answers, nil
}

func (s RefusalSchemas) defaultRefusal(plain map[string]any) map[string]any {
	body := "its code and its message, which every refusal this route does not give a richer body writes (writeError)."
	if s.Form == refusalform.V2Problem {
		body = "an RFC 9457 problem of " + body
	}
	return map[string]any{
		"description": "A refusal: " + body,
		"headers":     answerHeaders(nil),
		"content":     map[string]any{s.Form.ContentType(): map[string]any{"schema": plain}},
	}
}

func (s RefusalSchemas) refusal(body map[string]any) (map[string]any, error) {
	if s.Form == refusalform.V2Problem {
		problem, err := s.problemOf(body)
		if err != nil {
			return nil, err
		}
		body = problem
	}
	if s.Step == nil {
		return body, nil
	}
	return s.stepped(body)
}

func (s RefusalSchemas) keptProblem(bodies []any, schema func(any) (map[string]any, error)) (map[string]any, error) {
	if len(bodies) == 0 {
		return s.Problem, nil
	}
	shapes := make([]any, 0, len(bodies)+1)
	for _, body := range bodies {
		stated, err := schema(body)
		if err != nil {
			return nil, err
		}
		problem, err := s.problemOf(stated)
		if err != nil {
			return nil, err
		}
		shapes = append(shapes, problem)
	}
	return map[string]any{"anyOf": append(shapes, s.Problem)}, nil
}

func (s RefusalSchemas) problemOf(body map[string]any) (map[string]any, error) {
	name, named := ComponentName(body)
	if !named {
		return nil, fmt.Errorf("the refusal body %v is no named struct: a problem's body is a schema of its own", body)
	}
	if plain, _ := ComponentName(s.Plain); name == plain {
		return s.Problem, nil
	}
	return s.derived(name, "Problem", s.withHeader)
}

func (s RefusalSchemas) withHeader(body map[string]any) (map[string]any, error) {
	name, _ := ComponentName(s.Problem)
	problem, err := s.Components.Component(name)
	if err != nil {
		return nil, err
	}
	header, _ := problem["properties"].(map[string]any)
	own, isObject := body["properties"].(map[string]any)
	if !isObject || header == nil {
		return nil, errors.New("it is no object with members a problem's header can stand beside")
	}
	properties := maps.Clone(own)
	var required []any
	for _, member := range refusalform.ProblemHeaderMembers() {
		if _, clash := own[member]; clash {
			return nil, fmt.Errorf("it holds %s, a member of a problem's header", member)
		}
		properties[member] = header[member]
		required = append(required, member)
	}
	of, _ := body["required"].([]any)
	stated := maps.Clone(body)
	stated["properties"], stated["required"] = properties, append(required, of...)
	return stated, nil
}

func (s RefusalSchemas) stepped(schema map[string]any) (map[string]any, error) {
	if name, named := ComponentName(schema); named {
		return s.derived(name, "WithInvocationSteps", s.stepped)
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		choices, held := schema[union].([]any)
		if !held {
			continue
		}
		extended := make([]any, 0, len(choices))
		for _, choice := range choices {
			branch, isSchema := choice.(map[string]any)
			if !isSchema {
				return nil, fmt.Errorf("a refusal's %s has a branch that is no schema", union)
			}
			stepped, err := s.stepped(branch)
			if err != nil {
				return nil, err
			}
			extended = append(extended, stepped)
		}
		copied := maps.Clone(schema)
		copied[union] = extended
		return copied, nil
	}
	own, isObject := schema["properties"].(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("a refusal of a keyed /api/v2 write is no object with room for its invocation steps: %v", schema)
	}
	member := refusalform.InvocationStepsMember(s.Form)
	if _, clash := own[member]; clash {
		return schema, nil
	}
	copied, properties := maps.Clone(schema), maps.Clone(own)
	properties[member] = map[string]any{"type": "array", "items": s.Step}
	copied["properties"] = properties
	return copied, nil
}

func (s RefusalSchemas) derived(name, suffix string, derive func(map[string]any) (map[string]any, error)) (map[string]any, error) {
	err := s.Components.Declare(name+suffix, func() (map[string]any, error) {
		of, err := s.Components.Component(name)
		if err != nil {
			return nil, err
		}
		schema, err := derive(of)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return schema, nil
	})
	return map[string]any{"$ref": SchemaPrefix + name + suffix}, err
}

// ComponentName is the name of the component schema that schema refers to, and false for a schema that
// states its shape itself.
func ComponentName(schema map[string]any) (string, bool) {
	reference, _ := schema["$ref"].(string)
	return strings.CutPrefix(reference, SchemaPrefix)
}
