package routing

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
		// A map declares no name, so ReadJSON passes over a choice in another letter case.
		for _, sent := range slices.Sorted(maps.Keys(members)) {
			if sent != member && strings.EqualFold(sent, member) {
				return nil, RefuseBody(otherLetterCase(jsontext.Pointer("").AppendToken(sent), member))
			}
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

// armsFault says what an arm states that no reader of a union does, or nil.
func armsFault(arms map[string]reflect.Type) error {
	for _, name := range slices.Sorted(maps.Keys(arms)) {
		if member := defaulted(arms[name]); member != "" {
			return fmt.Errorf("the arm %s of its body holds the member %s with a default tag, which no reader gives: the handler gives a default", name, member)
		}
		var resolver reflect.Type
		within(arms[name], func(typ reflect.Type) {
			if resolves(typ) {
				resolver = typ
			}
		})
		if resolver != nil {
			return fmt.Errorf("the arm %s of its body has the Resolve of %s, which would never run: check the body in the arm's ValidateJSONBody", name, resolver)
		}
	}
	return nil
}

// pickedBody is a union, whose arm the request picks. Huma is told of a body of any type, and read has Huma check the
// body against the schema of the arm.
type pickedBody struct {
	body    RequestBody
	pattern string
	schemas huma.Registry
	arms    map[reflect.Type]*huma.Schema
}

// pickedBodyOf registers the schemas of body on api, which a request reads and never adds to.
func pickedBodyOf(api huma.API, facts OperationFacts) *pickedBody {
	if facts.Reader != ReadByHuma || facts.Body.Arms == nil {
		return nil
	}
	picked := &pickedBody{body: facts.Body, pattern: facts.Huma.Path, schemas: api.OpenAPI().Components.Schemas, arms: map[reflect.Type]*huma.Schema{}}
	for _, arm := range facts.Body.Arms {
		picked.arms[arm] = picked.schemas.Schema(arm, true, "")
	}
	return picked
}

// anyBody is the body that Huma is told of.
func anyBody(optional bool) *huma.RequestBody {
	return &huma.RequestBody{Required: !optional, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}}}
}

// read fills body, the field Body of an operation's input, from request.
func (picked *pickedBody) read(body reflect.Value, request *Request) error {
	if len(request.Raw) == 0 {
		return nil
	}
	arm, err := picked.body.Arm(picked.pattern, pathOf(request.PathValue), request.Raw)
	if err != nil {
		return err
	}
	var given any
	if err := json.Unmarshal(request.Raw, &given); err != nil {
		return RefuseBody(err)
	}
	place, result := huma.NewPathBuffer([]byte{}, 0), &huma.ValidateResult{}
	place.Push("body")
	huma.Validate(picked.schemas, picked.arms[arm], place, huma.ModeWriteToServer, given, result)
	if len(result.Errors) > 0 {
		return readFault(errors.Join(result.Errors...), result.Errors)
	}
	value := reflect.New(arm)
	if err := ReadJSON(request.Raw, value.Interface()); err != nil {
		return RefuseBody(err)
	}
	body.Set(value.Elem())
	return nil
}

type pathOf func(name string) string

func (path pathOf) PathValue(name string) string { return path(name) }
