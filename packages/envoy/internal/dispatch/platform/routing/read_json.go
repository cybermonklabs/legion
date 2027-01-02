package routing

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

// ReadJSON is the one read of a JSON body where Huma reads the request, which Huma and the chain's own
// look at the body both make. A member matches its name in the same case alone. A member given twice,
// of which encoding/json takes the last, and text that Dispatch cannot store are refused.
func ReadJSON(data []byte, into any) error {
	err := jsonv2.Unmarshal(data, into, json.DefaultOptionsV1(),
		jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false), jsonv2.MatchCaseInsensitiveNames(false),
		json.ReportErrorsWithLegacySemantics(false))
	if err != nil {
		return err
	}
	if member, _, found := nuljson.NulInJSON("", data); found {
		return unstorableMember(member)
	}
	return nil
}

type unstorableMember string

func (member unstorableMember) Error() string { return string(member) + " holds " + unstorable }

// RefuseBody is the refusal of a body that ReadJSON refused with err, for Huma's read of it and for the
// chain, which reads the body before Huma does. It names the member by its path and the type that it takes
// as Huma's own check would. What the reader of a member's own type says does not go out, since it can
// name a Go type: the refusal's Cause holds the type of that error.
func RefuseBody(err error) error {
	if member, ok := errors.AsType[unstorableMember](err); ok {
		return apicode.RefuseInput(string(member), apicode.InvalidInput, "%s", member.Error())
	}
	mistyped, ok := errors.AsType[*jsonv2.SemanticError](err)
	if !ok {
		twice := ""
		if written, ok := errors.AsType[*jsontext.SyntacticError](err); ok && errors.Is(err, jsontext.ErrDuplicateName) {
			twice = memberAt(written.JSONPointer)
		}
		return apicode.RefuseInput(twice, apicode.InvalidInput, "invalid JSON body: %s", strings.TrimPrefix(err.Error(), "jsontext: "))
	}
	member := memberAt(mistyped.JSONPointer)
	if words := wantedWords(mistyped); words != "" {
		return inWords(words, member)
	}
	return unnamedRefusal(member, err)
}

// RefusedMember is the path, such as operations[2].title, of the member of body that does not decode into a
// value of the type into, and empty where no member is at fault. encoding/json names the member of a
// wrong kind of value alone, and none that a type's own reader refused, as time.Time's does.
func RefusedMember(body []byte, into reflect.Type) string {
	fault := jsonv2.Unmarshal(body, reflect.New(into).Interface(), json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
	refused, ok := errors.AsType[*jsonv2.SemanticError](fault)
	if !ok {
		return ""
	}
	return memberAt(refused.JSONPointer)
}

func memberAt(pointer jsontext.Pointer) string {
	path := ""
	for name := range pointer.Tokens() {
		if _, err := strconv.Atoi(name); err == nil {
			path += "[" + name + "]"
			continue
		}
		path = memberPath(path, name)
	}
	return path
}

func wantedWords(mistyped *jsonv2.SemanticError) string {
	typ := mistyped.GoType
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	ownReader := mistyped.Err != nil && !errors.Is(mistyped.Err, strconv.ErrSyntax) && !errors.Is(mistyped.Err, strconv.ErrRange)
	switch {
	case typ == nil:
		return ""
	case typ == TimeType():
		return timeWords
	case typ == reflect.TypeFor[[]byte]():
		return base64Words
	case mistyped.JSONKind != '"' && reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()):
		return "%s: " + validation.MsgExpectedString
	case ownReader:
		return ""
	}
	switch typ.Kind() {
	case reflect.String:
		return "%s: " + validation.MsgExpectedString
	case reflect.Bool:
		return boolWords
	case reflect.Float32, reflect.Float64:
		return "%s: " + validation.MsgExpectedNumber
	case reflect.Slice, reflect.Array:
		return "%s: " + validation.MsgExpectedArray
	case reflect.Struct, reflect.Map:
		return "%s: " + validation.MsgExpectedObject
	}
	if mistyped.JSONKind == '0' {
		return "%s: " + validation.MsgExpectedInteger + " in its range, with no fraction and no exponent"
	}
	return "%s: " + validation.MsgExpectedInteger
}
