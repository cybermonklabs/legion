//go:build testhooks

package closes_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type closeAddress struct {
	name, method, below string
	states              map[string]any
	renames             map[string]string
}

var (
	changeThatCloses = closeAddress{
		name: "a change of the issue", method: http.MethodPatch,
		states: map[string]any{"state": "done"}, renames: map[string]string{"comment": "reason", "reason": "cancel_reason"},
	}
	closeAddresses = []closeAddress{{name: "the close of the issue", method: http.MethodPost, below: "/close"}, changeThatCloses}
)

func (at closeAddress) send(t *testing.T, as apitest.LegionCredential, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	sent := map[string]any{}
	maps.Copy(sent, at.states)
	for member, value := range body {
		sent[cmp.Or(at.renames[member], member)] = value
	}
	return as.Send(t, at.method, "/api/v2/issues/"+key+at.below, sent)
}

func writtenWithTheClose(t *testing.T, rig *testserver.LegionStatusRig, key string) string {
	t.Helper()
	var written string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(concat_ws(' ', said.type, said.actor->>'kind', said.actor->>'id', said.notify::text), '; ' order by said.type, said.seq), '')
		from events closed join events said on said.issue_key = closed.issue_key and said.created_at = closed.created_at
		where closed.issue_key = $1 and closed.type = 'issue.closed'`, key).Scan(&written); err != nil {
		t.Fatalf("read the events of the close of %s: %v", key, err)
	}
	return written
}

// TestAnArchitectsVerifiedCloseIsTheSameAtEachAddress: the issue's own architect closes it, and its words are posted
// in the transaction of the close. A close that is refused or fails, a repeat and a close of a closed issue post nothing.
func TestAnArchitectsVerifiedCloseIsTheSameAtEachAddress(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	const words = "Every check passed; the work is on main."
	stranger := rig.ProvenSession(t, "ses-without-a-role")
	written := make([]string, len(closeAddresses))
	for at, address := range closeAddresses {
		session := fmt.Sprintf("ses-architect-of-issue-%d", at)
		issue := rig.Issue(t, []string{"legion"}, "", "in_progress")
		rig.PublishRoles(t, issue, testserver.ArchitectOf(session))
		architect := rig.ProvenSession(t, session)
		closing := func() map[string]any { return verifiedCloseBody(t, rig, issue, map[string]any{"comment": words}) }
		requireRefused := func(why string, response *httptest.ResponseRecorder, status int, says string) {
			t.Helper()
			if response.Code != status || !strings.Contains(response.Body.String(), says) {
				t.Fatalf("%s: %s answered %d %s, want %d %s", address.name, why, response.Code, response.Body, status, says)
			}
			if held, posted := rig.IssueStatus(t, issue), commentsOn(t, rig, issue); held != "in_progress" || len(posted) != 0 {
				t.Fatalf("%s: %s left the issue %s with the comments %+v, want in_progress and none", address.name, why, held, posted)
			}
		}
		requireRefused("a close of undelivered work", address.send(t, architect, issue, closing()), http.StatusConflict, apicode.CloseDeliveryMissing.Name())
		proof := deliver(t, rig, issue, 120+at)
		requireRefused("a close by a session with no role", address.send(t, stranger, issue, closing()), http.StatusForbidden, apicode.CloseCallerForbidden.Name())

		body := closing()
		apitest.SeedExec(t, rig.Database, "a trigger that refuses the closer's comment", `
			create function refuse_close_words() returns trigger language plpgsql as $$
			begin raise exception 'the words cannot be stored'; end $$;
			create trigger refuse_close_words before insert on comments for each row execute function refuse_close_words()`)
		requireRefused("a close whose words cannot be stored", address.send(t, architect, issue, body), http.StatusInternalServerError, "")
		apitest.SeedExec(t, rig.Database, "the trigger's end", `drop trigger refuse_close_words on comments; drop function refuse_close_words()`)

		for _, sent := range []struct {
			why  string
			body map[string]any
		}{{"the close", body}, {"its repeat", body}, {"another close of the closed issue", closing()}} {
			apitest.WantStatus(t, address.name+": "+sent.why, address.send(t, architect, issue, sent.body), http.StatusOK)
			if posted := commentsOn(t, rig, issue); fmt.Sprint(posted) != fmt.Sprint([]postedComment{{Author: session, Body: words}}) {
				t.Fatalf("%s: %s left the comments %+v, want the architect's words once", address.name, sent.why, posted)
			}
		}
		if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified || mark.Actor.ID != session {
			t.Errorf("%s: the close event holds the mark %+v, want verified by %s", address.name, mark, session)
		}
		written[at] = strings.NewReplacer(issue, "ISSUE", session, "ARCHITECT").Replace(writtenWithTheClose(t, rig, issue))
	}
	if written[0] != written[1] || !strings.Contains(written[0], "issue.closed session ARCHITECT") {
		t.Errorf("the close wrote the events %q, and the change that closes wrote %q, want the same", written[0], written[1])
	}
}

func TestAChangeThatClosesRefusesWordsThatItCannotPost(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	issue := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, issue, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	deliver(t, rig, issue, 130)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, issue)
	for _, refused := range []struct {
		why  string
		more map[string]any
		code apicode.Code
		says string
	}{
		{"no visible character", map[string]any{"comment": " \u200b\n"}, apicode.CloseInput, "reason must hold"},
		{"the reason of a cancellation too", map[string]any{"comment": "It is delivered.", "reason": "The work ended."}, apicode.CloseInput, "a cancel_reason takes no reason"},
		{"one character past the bound", map[string]any{"comment": strings.Repeat("a", contracts.DispatchEventBodyMax+1)}, apicode.CapExceeded, "reason"},
		{"an ask block", map[string]any{"comment": ":::ask{#close-it urgency=\"med\" multiple=\"false\"}\nMay this close?\n\n- Yes\n- No\n:::\n"}, apicode.DecisionBlockInBody, "reason"},
	} {
		response := changeThatCloses.send(t, architect, issue, verifiedCloseBody(t, rig, issue, refused.more))
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code.Name() || !strings.Contains(text, refused.says) {
			t.Errorf("a close with %s answered %d %s, want 400 %s that says %q", refused.why, response.Code, response.Body, refused.code.Name(), refused.says)
		}
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, issue)
}
