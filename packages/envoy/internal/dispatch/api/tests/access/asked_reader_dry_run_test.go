//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestADryRunRefusesAQuestionAsItsWriteDoesWhereItWouldWaitOnAPersonWhoCannotReadItsProject: a dry run checks the
// write before any upload, so it refuses an ask, or a hand-on of an ask, that would wait on a person who can't read the
// project with the refusal of the write, 400 ASSIGNEE_NOT_ALLOWED, and stores nothing; where the request fails another
// check too, the dry run answers the refusal that the write gives first; the asks the write takes, a question to a
// person on the list and a person's question to agents, pass their dry runs.
func TestADryRunRefusesAQuestionAsItsWriteDoesWhereItWouldWaitOnAPersonWhoCannotReadItsProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	asks := "/api/v2/issues/" + f.Issue + "/asks"
	question := map[string]any{"question": "Where are the notes?"}
	asking := func(login string) map[string]any {
		return map[string]any{"question": "Where are the notes?", "asked_of": login}
	}
	opened := f.Send(t, http.MethodPost, asks, asking(apitest.NamedPersonSilent), apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "a question to a person on the list", opened, http.StatusCreated)
	handed := "/api/v2/asks/" + apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID
	answered := "/api/v2/asks/" + f.OpenAsk(t, f.Issue)
	apitest.NamedPersonStatus(t, "answer a question", f.Send(t, http.MethodPost, "/api/v1"+strings.TrimPrefix(answered, "/api/v2")+"/answer",
		map[string]any{"text": "The notes are ready.", "expected_edited_at": nil}, apitest.AccessRestricted), http.StatusOK)
	apitest.NamedPersonStatus(t, "assign the issue to a person off the list", f.Send(t, http.MethodPatch, "/api/v2/issues/"+f.Issue,
		map[string]string{"assignee": apitest.NamedPersonUnlisted}, apitest.AccessOwner), http.StatusOK)
	stored := func() string {
		t.Helper()
		var rows string
		if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(a) order by a.id), '[]')::text from asks a`).Scan(&rows); err != nil {
			t.Fatalf("read the asks: %v", err)
		}
		return rows
	}
	before := stored()
	for _, refused := range []struct {
		what, method, path string
		body               map[string]any
		by                 string
		status             int
		code               string
	}{
		{"a question that would wait on them as the assignee", http.MethodPost, asks, question, apitest.AccessOwner,
			http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"},
		{"a limited member's question to them", http.MethodPost, asks, asking(apitest.NamedPersonUnlisted), apitest.AccessRestricted,
			http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"},
		{"a hand-on to them", http.MethodPatch, handed, map[string]any{"asked_of": apitest.NamedPersonUnlisted}, apitest.AccessOwner,
			http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"},
		{"a question that would wait on them and quotes words no document holds", http.MethodPost, asks,
			map[string]any{"question": "Where are the notes?", "anchor": map[string]any{"artifact": "spec", "quote": "words no document holds"}},
			apitest.AccessOwner, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"},
		{"a hand-on of an answered question to them", http.MethodPatch, answered, map[string]any{"asked_of": apitest.NamedPersonUnlisted},
			apitest.AccessOwner, http.StatusConflict, "ASK_NOT_OPEN"},
	} {
		dry := f.Send(t, refused.method, refused.path+"?dry_run=true", refused.body, refused.by)
		apitest.NamedPersonError(t, "the dry run of "+refused.what, dry, refused.status, refused.code)
		write := f.Send(t, refused.method, refused.path, refused.body, refused.by)
		apitest.NamedPersonError(t, refused.what, write, refused.status, refused.code)
		if answer, written := apitest.GateRefusalOf(dry), apitest.GateRefusalOf(write); answer != written {
			t.Errorf("the dry run of %s answers %+v and the write %+v, want the write's answer", refused.what, answer, written)
		}
	}
	apitest.NamedPersonStatus(t, "the dry run of a question to a person on the list",
		f.Send(t, http.MethodPost, asks+"?dry_run=true", asking(apitest.NamedPersonSilent), apitest.AccessOwner), http.StatusNoContent)
	apitest.NamedPersonStatus(t, "the dry run of a person's question to agents", f.Send(t, http.MethodPost, asks+"?dry_run=true",
		map[string]any{"question": "Where are the notes?", "under": "dispatch://" + f.Issue}, apitest.AccessOwner), http.StatusNoContent)
	apitest.NamedPersonStatus(t, "the dry run of a hand-on to a person on the list", f.Send(t, http.MethodPatch, handed+"?dry_run=true",
		map[string]any{"asked_of": apitest.NamedPersonAuthor}, apitest.AccessOwner), http.StatusNoContent)
	if after := stored(); after != before {
		t.Errorf("the dry runs and the refused writes left the asks %s, want %s", after, before)
	}
}
