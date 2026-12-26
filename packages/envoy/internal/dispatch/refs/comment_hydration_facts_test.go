package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCommentScopeStoredAuthorAndStatusProjectsMatchTheirGoOwners(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := context.Background()
	for _, actor := range []string{
		`{}`, `{"kind":"user","id":" ALIce "}`, `{"kind":"person","id":" ALIce "}`,
		`{"kind":"session","id":"typed"}`, `{"kind":"session","id":"proved","proven":true}`,
		`{"kind":"session","id":"typed","owner":" ALIce "}`,
		`{"kind":"session","id":"typed","service":"workload"}`,
		`{"kind":"session","id":"proved","proven":true,"service":"workload"}`,
		`{"service":"workload"}`, `{"kind":"system","id":"parent-status-rule"}`,
		`{"kind":"","id":"named"}`, `{"kind":"user","id":""}`,
	} {
		var equal bool
		if err := db.Pool.QueryRow(ctx, `select comment_scope_author($1::jsonb) is not distinct from `+graphstore.AuthorKeySQL("($1::jsonb)"), actor).Scan(&equal); err != nil || !equal {
			t.Errorf("stored author %s matches graphstore.AuthorKeySQL = %v, %v", actor, equal, err)
		}
	}
	for _, body := range []string{
		"", "A person wrote about AA-1.", "- AA-1 moved from `BB-2`", "- ZZ-02 removed from something",
		"Dispatch's parent status rule (R24): AA-1, because BB-2.",
		"Dispatch removed this issue from AA-1 with BB-2, reopened CC-3 because DD-4.",
		"Dispatch AA-1's status change of BB-2 with CC-3.\n- DD-4 changed\n- DD-4 moved from `AA-1`",
		"- A-1 changed\n- TOOLONGKEY11-2 changed\n- lower-3 changed\n- AB-foo changed",
		"Dispatch because AA-1 because ZZ-2.\n- AB-001 changed",
	} {
		var stored []string
		if err := db.Pool.QueryRow(ctx, `select comment_scope_status_projects($1)`, body).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		want := contracts.DispatchStatusCommentProjects(body)
		if len(stored) != len(want) || len(want) > 0 && !reflect.DeepEqual(stored, want) {
			t.Errorf("projects of %q = %v, want %v", body, stored, want)
		}
	}
}
