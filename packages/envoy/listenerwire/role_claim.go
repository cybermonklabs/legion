package listenerwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// DecodeRoleClaimRequest reads raw as a role claim's request (RoleClaimRequest) with every
// refusal of RoleClaimRequestSchema in packages/contracts: a required key that is absent, a key
// the request does not name, a null, a value of another type, and a value the schema bounds out.
// A request without client_instance_id is refused, never read as the session's connections that
// name no process, which the empty string is. A byte that is no UTF-8 and an escaped lone surrogate
// are refused, never read as U+FFFD, which would take two control ids for one.
func DecodeRoleClaimRequest(raw []byte) (RoleClaimRequest, error) {
	if err := native.CheckJSONText(raw); err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	request, err := readRoleClaim[RoleClaimRequest](raw)
	if err != nil {
		return RoleClaimRequest{}, fmt.Errorf("role claim request: %w", err)
	}
	return request, nil
}

// EncodeRoleClaimRequest writes request as JSON, and refuses one that DecodeRoleClaimRequest does
// not read back as it is, such as a control id that is no UTF-8.
func EncodeRoleClaimRequest(request RoleClaimRequest) ([]byte, error) {
	return writeRoleClaim(request, DecodeRoleClaimRequest)
}

// DecodeRoleClaimAnswer reads raw as the answer to a role claim (RoleClaimAnswer) with every
// refusal of RoleClaimAnswerSchema in packages/contracts, at every depth: a project without
// handled_position or expiry_floor is refused, never read as position 0, a holder without
// client_instance_id is refused, never read as the session's connections that name no process, and
// an unavailable answer without retry_after_ms or effect_unknown is refused, never read as 0 or
// false. It refuses the text that DecodeRoleClaimRequest refuses. An answer whose outcome is a word
// of no form reads as a RoleClaimRefusal whose Reason is RoleClaimUnknownOutcome and that word,
// whatever else the body holds.
func DecodeRoleClaimAnswer(raw []byte) (RoleClaimAnswer, error) {
	answer, err := decodeRoleClaimAnswer(raw)
	if err != nil {
		return nil, fmt.Errorf("role claim answer: %w", err)
	}
	return answer, nil
}

// EncodeRoleClaimAnswer writes answer as JSON, and refuses one that DecodeRoleClaimAnswer does not
// read back as it is, such as a grant whose Projects is nil or an answer whose Outcome is not its
// form's.
func EncodeRoleClaimAnswer(answer RoleClaimAnswer) ([]byte, error) {
	return writeRoleClaim(answer, DecodeRoleClaimAnswer)
}

func decodeRoleClaimAnswer(raw []byte) (RoleClaimAnswer, error) {
	if err := native.CheckJSONText(raw); err != nil {
		return nil, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return nil, fmt.Errorf("%s is not a JSON object", roleClaimPath("", ""))
	}
	var outcome string
	if err := roleClaimRequired(members, "outcome", &outcome); err != nil {
		return nil, err
	}
	if outcome == "" {
		return nil, fmt.Errorf("outcome must not be empty")
	}
	if answer, known, err := decodeRoleClaimForm(outcome, raw); known {
		return answer, err
	}
	var protocol int
	if err := roleClaimRequired(members, "protocol", &protocol); err != nil {
		return nil, err
	}
	refusal := RoleClaimRefusal{
		Protocol: protocol,
		Outcome:  RoleClaimOutcomeRefused,
		Reason:   RoleClaimUnknownOutcome + outcome,
	}
	return refusal, refusal.validate()
}

type roleClaimBody interface{ validate() error }

func readRoleClaim[T roleClaimBody](raw []byte) (T, error) {
	var read T
	if err := roleClaimValue(raw, reflect.ValueOf(&read).Elem(), ""); err != nil {
		return read, err
	}
	return read, read.validate()
}

func writeRoleClaim[T roleClaimBody](body T, decode func([]byte) (T, error)) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode a role claim: %w", err)
	}
	read, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("encode a role claim: %w", err)
	}
	if !reflect.DeepEqual(any(read), reflect.Indirect(reflect.ValueOf(body)).Interface()) {
		return nil, fmt.Errorf("encode a role claim: %+v reads back as %+v", body, read)
	}
	return raw, nil
}

func roleClaimRequired(members map[string]json.RawMessage, key string, value any) error {
	member, present := members[key]
	if !present {
		return fmt.Errorf("%s is required", key)
	}
	return roleClaimMember(member, reflect.ValueOf(value).Elem(), key)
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
