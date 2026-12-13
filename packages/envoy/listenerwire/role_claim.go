package listenerwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// DecodeRoleClaimRequest reads raw as a role claim's request (RoleClaimRequest) with every
// refusal of RoleClaimRequestSchema in packages/contracts: a required key that is absent, a key
// the request does not name, a null, a value of another type, and a value the schema bounds out.
// A request without client_instance_id is refused, never read as the session's connections that
// name no process, which the empty string is.
func DecodeRoleClaimRequest(raw []byte) (RoleClaimRequest, error) {
	var request RoleClaimRequest
	if err := decodeRoleClaim(raw, &request); err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	if err := request.validate(); err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	return request, nil
}

// DecodeRoleClaimAnswer reads raw as the answer to a granted role claim (RoleClaimAnswer) with
// every refusal of RoleClaimAnswerSchema in packages/contracts, at every depth: a project without
// handled_position or expiry_floor is refused, never read as position 0, and a holder without
// client_instance_id is refused, never read as the session's connections that name no process.
func DecodeRoleClaimAnswer(raw []byte) (RoleClaimAnswer, error) {
	var answer RoleClaimAnswer
	if err := decodeRoleClaim(raw, &answer); err != nil {
		return RoleClaimAnswer{}, fmt.Errorf("role claim answer: %w", err)
	}
	if err := answer.validate(); err != nil {
		return RoleClaimAnswer{}, fmt.Errorf("role claim answer: %w", err)
	}
	return answer, nil
}

// decodeRoleClaim decodes raw into value, a pointer to one of the generated role claim types,
// after refusing what encoding/json takes without a word and the zod schema the type was
// generated from refuses: an absent required key, which encoding/json leaves at its zero value; a
// null, which it reads as the zero value too; and a key the type does not name, which it drops,
// or takes for a field whose name differs only in case. A field whose tag has no omitempty is
// required, which is how gen-go.ts writes the schema's required keys.
func decodeRoleClaim(raw []byte, value any) error {
	if err := roleClaimKeys(raw, reflect.TypeOf(value).Elem(), ""); err != nil {
		return err
	}
	return json.Unmarshal(raw, value)
}

// roleClaimKeys refuses raw, the JSON of a value of typ at path, where a struct's object or a
// map's lacks a required key, holds a null, or, for a struct, holds a key no field's tag names
// exactly. It reads the keys alone; json.Unmarshal reads the values.
func roleClaimKeys(raw json.RawMessage, typ reflect.Type, path string) error {
	switch typ.Kind() {
	case reflect.Struct:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil || members == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		named := make(map[string]bool, typ.NumField())
		for field := range typ.Fields() {
			key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			named[key] = true
			member, present := members[key]
			if !present {
				if options != "omitempty" {
					return fmt.Errorf("%s is required", roleClaimPath(path, key))
				}
				continue
			}
			if err := roleClaimMember(member, field.Type, roleClaimPath(path, key)); err != nil {
				return err
			}
		}
		for key := range members {
			if !named[key] {
				return fmt.Errorf("%s is not a field of %s", roleClaimPath(path, key), typ.Name())
			}
		}
	case reflect.Map:
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		for key, entry := range entries {
			if err := roleClaimMember(entry, typ.Elem(), roleClaimPath(path, key)); err != nil {
				return err
			}
		}
	}
	return nil
}

// roleClaimMember refuses a null member at path and reads the keys of a present one.
func roleClaimMember(raw json.RawMessage, typ reflect.Type, path string) error {
	if bytes.Equal(raw, []byte("null")) {
		return fmt.Errorf("%s is null", path)
	}
	return roleClaimKeys(raw, typ, path)
}

// roleClaimPath is the dotted path of key below path, as a refusal names it; the whole body is
// "the body".
func roleClaimPath(path, key string) string {
	switch {
	case path == "" && key == "":
		return "the body"
	case path == "":
		return key
	case key == "":
		return path
	}
	return path + "." + key
}
