package routing

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	jsonMediaType = "application/json"
	formMediaType = "multipart/form-data"
)

// Arm is the type of a union's body, which the member state or kind of data names, or the value {kind} of a pattern that
// has one. Its refusal is that of a request that Huma reads.
func (body RequestBody) Arm(pattern string, path PathValues, data []byte) (reflect.Type, error) {
	member, name := "state", ""
	if body.Kind == BodyKindUnion {
		member = "kind"
	}
	place := "body." + member
	if member == "kind" && PatternNames(pattern, member) {
		place, name = "path."+member, path.PathValue(member)
	} else {
		var members map[string]json.RawMessage
		if err := ReadJSON(data, &members); err != nil {
			return nil, RefuseBody(err)
		}
		if json.Unmarshal(members[member], &name) != nil {
			name = ""
		}
	}
	arm := body.Arms[name]
	if arm == nil {
		return nil, apicode.RefuseInput(member, apicode.InvalidInput, "%s: "+validation.MsgExpectedOneOf, place, strings.Join(slices.Sorted(maps.Keys(body.Arms)), ", "))
	}
	return arm, nil
}

// pickedBody is a body whose schema the request picks: an arm of a union, or the fields of an upload, whose file stands
// beside them in a form and among them in JSON. Huma is told of a body of any type, and read has Huma check the body
// against the schema that the request picked.
type pickedBody struct {
	body    RequestBody
	pattern string
	schemas huma.Registry
	arms    map[reflect.Type]*huma.Schema
	form    *huma.Schema
}

func picksBody(body RequestBody) bool {
	return body.Arms != nil || body.Kind == BodyUpload && body.Type != nil
}

// statesForm says that the operation describes by hand only the form of its upload, which no type gives.
func statesForm(facts OperationFacts) bool {
	stated := facts.Huma.RequestBody.Content
	return facts.Body.Kind == BodyUpload && len(stated) == 1 && stated[formMediaType] != nil
}

// pickedBodyOf registers the schemas of body on api, which a request reads and never adds to.
func pickedBodyOf(api huma.API, facts OperationFacts) *pickedBody {
	if facts.Reader != ReadByHuma || !picksBody(facts.Body) {
		return nil
	}
	picked := &pickedBody{body: facts.Body, pattern: facts.Huma.Path, schemas: api.OpenAPI().Components.Schemas, arms: map[reflect.Type]*huma.Schema{}}
	for _, arm := range facts.Body.Arms {
		picked.arms[arm] = picked.schemas.Schema(arm, true, "")
	}
	if facts.Body.Kind == BodyUpload {
		typ := reflect.TypeOf(facts.Body.Type)
		stated := picked.schemas.Schema(typ, true, "")
		picked.arms[typ] = stated
		if stated.Ref != "" {
			stated = picked.schemas.SchemaFromRef(stated.Ref)
		}
		picked.form = &huma.Schema{Type: stated.Type, Properties: stated.Properties, AdditionalProperties: stated.AdditionalProperties}
		picked.form.PrecomputeMessages()
	}
	return picked
}

// anyBody is the body that Huma is told of.
func anyBody(optional bool) *huma.RequestBody {
	return &huma.RequestBody{Required: !optional, Content: map[string]*huma.MediaType{jsonMediaType: {Schema: &huma.Schema{}}}}
}

// read fills body, the field Body of an operation's input, from request.
func (picked *pickedBody) read(body reflect.Value, request *Request) error {
	if len(request.Raw) == 0 {
		return nil
	}
	typ := reflect.TypeOf(picked.body.Type)
	if picked.body.Arms != nil {
		arm, err := picked.body.Arm(picked.pattern, pathOf(request.PathValue), request.Raw)
		if err != nil {
			return err
		}
		typ = arm
	}
	schema := picked.arms[typ]
	if request.MediaType == formMediaType {
		schema = picked.form
	}
	var given any
	if err := json.Unmarshal(request.Raw, &given); err != nil {
		return RefuseBody(err)
	}
	place, result := huma.NewPathBuffer([]byte{}, 0), &huma.ValidateResult{}
	place.Push("body")
	huma.Validate(picked.schemas, schema, place, huma.ModeWriteToServer, given, result)
	if len(result.Errors) > 0 {
		return readFault(errors.Join(result.Errors...), result.Errors)
	}
	if picked.body.Arms == nil {
		return nil
	}
	value := reflect.New(typ)
	if err := ReadJSON(request.Raw, value.Interface()); err != nil {
		return RefuseBody(err)
	}
	body.Set(value.Elem())
	return nil
}

type pathOf func(name string) string

func (path pathOf) PathValue(name string) string { return path(name) }
