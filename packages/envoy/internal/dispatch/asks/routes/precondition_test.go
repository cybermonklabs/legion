package routes

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func TestAPreconditionIsAbsentNullOrText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw      string
		want     *string
		provided bool
		refused  bool
	}{
		{raw: ""},
		{raw: "null", provided: true},
		{raw: " null\n", provided: true},
		{raw: "\tnull ", provided: true},
		{raw: `"null"`, want: new("null"), provided: true},
		{raw: `"2026-12-02T00:00:00Z"`, want: new("2026-12-02T00:00:00Z"), provided: true},
		{raw: "5", provided: true, refused: true},
	} {
		got, provided, err := precondition("expected_answer_at", json.RawMessage(row.raw))
		if (got == nil) != (row.want == nil) || got != nil && *got != *row.want || provided != row.provided {
			t.Errorf("precondition(%q) = %v, %t, want %v, %t", row.raw, got, provided, row.want, row.provided)
		}
		var refusal *apicode.Refused
		if errors.As(err, &refusal) != row.refused || refusal != nil && refusal.Code != apicode.InvalidAnswer {
			t.Errorf("precondition(%q) error = %v, want a refusal: %t", row.raw, err, row.refused)
		}
	}
}
