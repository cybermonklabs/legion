//go:build testhooks

package documents_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEachRequestFieldDecoderReadsAbsentNullAndAValue(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), model.BrowserActor("alice"))

	type valueCase struct {
		raw  string
		want any
		code apicode.Code
	}
	for _, field := range []struct {
		name   string
		decode func(json.RawMessage) (any, bool, error)
		null   any
		values []valueCase
	}{
		{"priority", testDecoderValue(core.ParseIssuePriorityForTest), nil, []valueCase{
			{raw: `"null"`, code: apicode.InvalidPriority},
			{raw: `2`, want: 2},
			{raw: `0`, want: 0},
			{raw: `4`, code: apicode.InvalidPriority},
			{raw: `1.5`, code: apicode.InvalidPriority},
			{raw: `"P0"`, code: apicode.InvalidPriority},
		}},
		{"assignee", testDecoderValue(func(raw json.RawMessage) (*string, bool, error) {
			return core.ParseIssueAssigneeForTest(ctx, database.Pool, raw, "")
		}), nil, []valueCase{
			{raw: `"null"`, code: apicode.AssigneeNotAllowed},
			{raw: `" Alice "`, want: "alice"},
			{raw: `42`, code: apicode.InvalidIssue},
			{raw: `"unlisted@example.com"`, code: apicode.AssigneeNotAllowed},
		}},
		{"parent", testDecoderValue(core.ParseIssueParentForTest), nil, []valueCase{
			{raw: `"null"`, want: "null"},
			{raw: `"INFRA-1"`, want: "INFRA-1"},
			{raw: `"  "`, code: apicode.ParentInput},
			{raw: `7`, code: apicode.ParentInput},
		}},
		{"repo", testDecoderValue(func(raw json.RawMessage) (*string, bool, error) {
			return core.ParseIssueRepoForTest(raw, "default_repository", apicode.InvalidProject)
		}), nil, []valueCase{
			{raw: `"null"`, code: apicode.InvalidProject},
			{raw: `"owner/name"`, want: "owner/name"},
			{raw: `"nope"`, code: apicode.InvalidProject},
		}},
		{"answer precondition", testDecoderValue(func(raw json.RawMessage) (*string, bool, error) {
			return api.ParseAnswerPreconditionForTest("expected_answer_at", raw)
		}), nil, []valueCase{
			{raw: `"null"`, want: "null"},
			{raw: `"2026-12-02T00:00:00Z"`, want: "2026-12-02T00:00:00Z"},
			{raw: `5`, code: apicode.InvalidAnswer},
		}},
		{"components", testDecoderValue(core.ParseIssueComponentsForTest), core.ComponentsInputForTest{Mode: "inherit"}, []valueCase{
			{raw: `"null"`, code: apicode.ComponentsInput},
			{raw: `{"mode":"explicit","ids":["dispatch-server"]}`, want: core.ComponentsInputForTest{Mode: "explicit", IDs: []string{"dispatch-server"}}},
			{raw: `"not an object"`, code: apicode.ComponentsInput},
		}},
	} {
		t.Run(field.name, func(t *testing.T) {
			check := func(raw json.RawMessage, want any, wantProvided bool, wantCode apicode.Code) {
				t.Helper()
				got, provided, err := field.decode(raw)
				if !reflect.DeepEqual(got, want) || provided != wantProvided {
					t.Errorf("decode(%q) = (%#v, %t), want (%#v, %t)", raw, got, provided, want, wantProvided)
				}
				if wantCode.IsZero() {
					if err != nil {
						t.Errorf("decode(%q) error = %v, want nil", raw, err)
					}
					return
				}
				var refusal *core.ApiErrorForTest
				if !errors.As(err, &refusal) {
					t.Errorf("decode(%q) error = %v, want %s", raw, err, wantCode)
				} else if core.ApiErrorCodeForTest(refusal) != wantCode {
					t.Errorf("decode(%q) code = %s, want %s", raw, core.ApiErrorCodeForTest(refusal), wantCode)
				}
			}

			check(nil, nil, false, apicode.Code{})
			for _, raw := range []string{"null", " null\n", "\tnull "} {
				check(json.RawMessage(raw), field.null, true, apicode.Code{})
			}
			for _, row := range field.values {
				check(json.RawMessage(row.raw), row.want, true, row.code)
			}
		})
	}
}

func testDecoderValue[T any](decode func(json.RawMessage) (*T, bool, error)) func(json.RawMessage) (any, bool, error) {
	return func(raw json.RawMessage) (any, bool, error) {
		value, provided, err := decode(raw)
		if value == nil {
			return nil, provided, err
		}
		return *value, provided, err
	}
}

// If this test fails because it is brittle, delete it.
func TestDecodeTriStateReadsAbsentNullAndAValue(t *testing.T) {
	t.Parallel()
	refused := errors.New("not a JSON string")
	inherit, quotedNull := "inherit", "null"
	for _, row := range []struct {
		name         string
		raw          json.RawMessage
		customNull   bool
		want         *string
		wantProvided bool
		wantErr      error
		parses       int
		nulls        int
	}{
		{name: "absent", customNull: true},
		{name: "empty", raw: json.RawMessage(""), customNull: true},
		{name: "null without a factory", raw: json.RawMessage("null"), wantProvided: true},
		{name: "null with a factory", raw: json.RawMessage(" null\n"), customNull: true, want: &inherit, wantProvided: true, nulls: 1},
		{name: "quoted null", raw: json.RawMessage(` "null" `), customNull: true, want: &quotedNull, wantProvided: true, parses: 1},
		{name: "refused", raw: json.RawMessage(`5`), customNull: true, wantProvided: true, wantErr: refused, parses: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var parses, nulls int
			var onNull func() *string
			if row.customNull {
				onNull = func() *string {
					nulls++
					value := "inherit"
					return &value
				}
			}
			got, provided, err := core.DecodeTriStateForTest(row.raw, onNull, func(raw json.RawMessage) (*string, error) {
				parses++
				if string(raw) != string(row.raw) {
					t.Errorf("parser got %q, want the unchanged input %q", raw, row.raw)
				}
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return &value, refused
				}
				return &value, nil
			})
			if !reflect.DeepEqual(got, row.want) || provided != row.wantProvided || err != row.wantErr {
				t.Errorf("decodeTriState(%q) = (%v, %t, %v), want (%v, %t, %v)", row.raw, got, provided, err, row.want, row.wantProvided, row.wantErr)
			}
			if parses != row.parses || nulls != row.nulls {
				t.Errorf("called parser %d times and null factory %d times, want %d and %d", parses, nulls, row.parses, row.nulls)
			}
		})
	}
}
