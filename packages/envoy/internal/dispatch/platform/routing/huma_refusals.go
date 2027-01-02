package routing

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const wholeBody = "the request body"

type humaRead struct {
	operation *huma.Operation
	schemas   huma.Registry
	body      reflect.Type
}

func (read *humaRead) refusal(raw []byte, said error, errs []error) error {
	var faults []humaFault
	for _, err := range errs {
		if detail, ok := errors.AsType[*huma.ErrorDetail](err); ok {
			faults = append(faults, read.fault(raw, detail))
		}
	}
	switch {
	case len(faults) > 0:
		first := slices.MinFunc(faults, humaFault.compare).refusal
		if unnamed, ok := errors.AsType[unnamedFault](first); ok {
			slog.Warn("dispatch: a request holds a value that its operation's decoder refused in words of its own",
				"operation", read.operation.OperationID, "input", unnamed.input, "error_type", unnamed.errorType)
		}
		return first
	case len(errs) > 0:
		return errs[0]
	}
	return apicode.Refuse(apicode.InvalidInput, "%s", said.Error())
}

type humaFault struct {
	path    []step
	refusal error
}

func (fault humaFault) compare(other humaFault) int {
	return slices.CompareFunc(fault.path, other.path, step.compare)
}

type step struct {
	name  string
	index int
}

func (s step) compare(other step) int {
	return cmp.Or(cmp.Compare(s.name, other.name), cmp.Compare(s.index, other.index))
}

func stepsOf(path string) []step {
	var steps []step
	for name := range strings.FieldsFuncSeq(strings.ReplaceAll(path, "[", ".["), func(r rune) bool { return r == '.' }) {
		if index, err := strconv.Atoi(strings.Trim(name, "[]")); err == nil && name[0] == '[' {
			steps = append(steps, step{index: index})
			continue
		}
		steps = append(steps, step{name: name})
	}
	return steps
}

func memberPath(object, name string) string {
	if object == "" {
		return name
	}
	return object + "." + name
}

func (read *humaRead) fault(raw []byte, detail *huma.ErrorDetail) humaFault {
	if path, ofBody := strings.CutPrefix(detail.Location, "body"); ofBody {
		return read.bodyFault(raw, strings.TrimPrefix(path, "."), detail)
	}
	in, name, _ := strings.Cut(detail.Location, ".")
	for _, parameter := range read.operation.Parameters {
		inner, ok := strings.CutPrefix(name, parameter.Name)
		switch {
		case parameter.In != in || !ok || inner != "" && inner[0] != '[':
			continue
		case inner == "" && parameter.Required && detail.Value == "":
			return humaFault{refusal: missingRefusal(name)}
		}
		return humaFault{refusal: read.valueRefusal(read.schemaAt(parameter.Schema, stepsOf(inner)), parameter.Name, detail)}
	}
	return humaFault{refusal: read.valueRefusal(nil, name, detail)}
}

func (read *humaRead) bodyFault(raw []byte, path string, detail *huma.ErrorDetail) humaFault {
	if _, isText := detail.Value.(string); isText && path == "" {
		if err := ReadJSON(raw, reflect.New(read.body).Interface()); err != nil {
			return humaFault{refusal: RefuseBody(err)}
		}
	}
	steps := stepsOf(path)
	schema := read.schemaAt(read.operation.RequestBody.Content["application/json"].Schema, steps)
	if name, missing := missingMember(schema, detail.Value); missing {
		return humaFault{path: append(steps, step{name: name}), refusal: missingRefusal(memberPath(path, name))}
	}
	return humaFault{path: steps, refusal: read.valueRefusal(schema, path, detail)}
}

func missingRefusal(input string) *apicode.Refused {
	return apicode.RefuseInput(input, apicode.InvalidInput, "%s is missing", input)
}

func (read *humaRead) valueRefusal(schema *huma.Schema, input string, detail *huma.ErrorDetail) *apicode.Refused {
	if schema == nil {
		return unnamedRefusal(input, detail)
	}
	if past := pastLimit(schema, input, detail.Value); past != nil {
		return past
	}
	switch {
	case schema.Type == huma.TypeBoolean:
		return inWords(boolWords, input)
	case schema.Format == "date-time":
		return inWords(timeWords, input)
	case schema.ContentEncoding == "base64":
		return inWords(base64Words, input)
	}
	if rule := read.brokenRule(schema, detail.Value); rule != "" {
		return apicode.RefuseInput(input, apicode.InvalidInput, "%s: %s", cmp.Or(input, wholeBody), rule)
	}
	return unnamedRefusal(input, detail)
}

func inWords(words, input string) *apicode.Refused {
	return apicode.RefuseInput(input, apicode.InvalidInput, words, cmp.Or(input, wholeBody))
}

func (read *humaRead) brokenRule(schema *huma.Schema, value any) string {
	var broken huma.ValidateResult
	huma.Validate(read.schemas, schema, huma.NewPathBuffer([]byte{}, 0), huma.ModeWriteToServer, value, &broken)
	for _, err := range broken.Errors {
		if detail, ok := errors.AsType[*huma.ErrorDetail](err); ok && detail.Location == "" {
			return detail.Message
		}
	}
	return ""
}

type unnamedFault struct{ input, errorType string }

func (fault unnamedFault) Error() string {
	return fault.input + " was refused with a " + fault.errorType
}

func unnamedRefusal(input string, said error) *apicode.Refused {
	for cause := said; cause != nil; cause = errors.Unwrap(cause) {
		said = cause
	}
	refusal := inWords("%s does not fit its type", input)
	refusal.Cause = unnamedFault{input: input, errorType: fmt.Sprintf("%T", said)}
	return refusal
}

func pastLimit(schema *huma.Schema, input string, value any) *apicode.Refused {
	if written, isText := value.(string); isText {
		if length := utf8.RuneCountInString(written); schema.MaxLength != nil && length > *schema.MaxLength {
			return apicode.PastLength(input, length, *schema.MaxLength)
		}
		return nil
	}
	var most *int
	held := reflect.ValueOf(value)
	switch held.Kind() {
	case reflect.Slice:
		most = schema.MaxItems
	case reflect.Map:
		most = schema.MaxProperties
	}
	if most != nil && held.Len() > *most {
		return apicode.PastCount(apicode.CapExceeded, input, held.Len(), *most)
	}
	return nil
}

func missingMember(schema *huma.Schema, value any) (string, bool) {
	members, isObject := value.(map[string]any)
	if schema == nil || !isObject ||
		schema.MinProperties != nil && len(members) < *schema.MinProperties ||
		schema.MaxProperties != nil && len(members) > *schema.MaxProperties {
		return "", false
	}
	for _, name := range slices.Sorted(slices.Values(schema.Required)) {
		property := schema.Properties[name]
		if _, holds := members[name]; !holds && (property == nil || !property.ReadOnly) {
			return name, true
		}
	}
	return "", false
}

func (read *humaRead) schemaAt(schema *huma.Schema, steps []step) *huma.Schema {
	schema = read.resolved(schema)
	for _, at := range steps {
		if schema == nil {
			return nil
		}
		next := schema.Items
		if at.name != "" {
			if next = schema.Properties[at.name]; next == nil {
				next, _ = schema.AdditionalProperties.(*huma.Schema)
			}
		}
		schema = read.resolved(next)
	}
	return schema
}

func (read *humaRead) resolved(schema *huma.Schema) *huma.Schema {
	for schema != nil && schema.Ref != "" {
		schema = read.schemas.SchemaFromRef(schema.Ref)
	}
	return schema
}
