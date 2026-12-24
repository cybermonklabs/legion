package listenerwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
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

func decodeRoleClaim(raw []byte, value any) error {
	return roleClaimValue(raw, reflect.ValueOf(value).Elem(), "")
}

func roleClaimValue(raw json.RawMessage, value reflect.Value, path string) error {
	switch {
	case value.Kind() == reflect.Struct:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil || members == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		named := make(map[string]bool, value.NumField())
		for field, slot := range value.Fields() {
			key, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			named[key] = true
			member, present := members[key]
			if !present {
				if options != "omitempty" {
					return fmt.Errorf("%s is required", roleClaimPath(path, key))
				}
				continue
			}
			if err := roleClaimMember(member, slot, roleClaimPath(path, key)); err != nil {
				return err
			}
		}
		for key := range members {
			if !named[key] {
				return fmt.Errorf("%s is not a field of %s", roleClaimPath(path, key), value.Type().Name())
			}
		}
	case value.Kind() == reflect.Map:
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return fmt.Errorf("%s is not a JSON object", roleClaimPath(path, ""))
		}
		read := reflect.MakeMapWithSize(value.Type(), len(entries))
		for key, entry := range entries {
			item := reflect.New(value.Type().Elem()).Elem()
			if err := roleClaimMember(entry, item, roleClaimPath(path, key)); err != nil {
				return err
			}
			read.SetMapIndex(reflect.ValueOf(key), item)
		}
		value.Set(read)
	case value.CanInt() || value.CanUint():
		return roleClaimInteger(raw, value, path)
	default:
		if err := json.Unmarshal(raw, value.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func roleClaimMember(raw json.RawMessage, value reflect.Value, path string) error {
	if bytes.Equal(raw, []byte("null")) {
		return fmt.Errorf("%s is null", path)
	}
	return roleClaimValue(raw, value, path)
}

func roleClaimInteger(raw json.RawMessage, value reflect.Value, path string) error {
	var number float64
	if err := json.Unmarshal(raw, &number); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case number != math.Trunc(number):
		return fmt.Errorf("%s is not an integer", path)
	case value.CanInt() && number >= -0x1p63 && number < 0x1p63 && !value.OverflowInt(int64(number)):
		value.SetInt(int64(number))
	case value.CanUint() && number >= 0 && number < 0x1p64 && !value.OverflowUint(uint64(number)):
		value.SetUint(uint64(number))
	default:
		return fmt.Errorf("%s is out of the range of %s", path, value.Type())
	}
	return nil
}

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
