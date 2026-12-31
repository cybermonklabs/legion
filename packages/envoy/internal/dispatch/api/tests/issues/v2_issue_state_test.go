//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireIssueStateAnswer(t *testing.T, response *httptest.ResponseRecorder, key, status string) core.StatusChangeAnswerForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("PUT issue state: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response)
	if answer.Issue.Key != key || answer.Issue.Status != status || answer.Changed == nil {
		t.Fatalf("state answer = %+v, want %s in %s and a changed list", answer, key, status)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, carries := body["message"]; carries {
		t.Fatalf("state answer exposes a message: %s", response.Body.String())
	}
	var issue map[string]json.RawMessage
	if err := json.Unmarshal(body["issue"], &issue); err != nil {
		t.Fatal(err)
	}
	if _, carries := issue["reason"]; carries {
		t.Fatalf("reason is an event field, not an issue field: %s", body["issue"])
	}
	return answer
}

func requireIssueStateReason(t *testing.T, database *store.Store, issue, reason, author string) {
	t.Helper()
	var count int
	var body, kind, id string
	var targeted bool
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(min(body), ''), coalesce(min(author->>'kind'), ''),
		       coalesce(min(author->>'id'), ''), coalesce(bool_or(target is not null or in_reply_to is not null), false)
		from messages where issue_key = $1
	`, issue).Scan(&count, &body, &kind, &id, &targeted); err != nil {
		t.Fatalf("read the reason messages of %s: %v", issue, err)
	}
	if count != 1 || body != reason || kind != "user" || id != author || targeted {
		t.Fatalf("reason messages of %s = count %d, %q by %s:%s, targeted %t; want one untargeted %q by user:%s",
			issue, count, body, kind, id, targeted, reason, author)
	}
}

func issueReasonAtTheEventLimit(t *testing.T) string {
	t.Helper()
	quarter := contracts.DispatchEventBodyMax / 4
	reason := strings.Repeat("𝄞", quarter-1) + "\n\n" + strings.Repeat("𝄞", quarter)
	if units := text.Units16(reason); units != contracts.DispatchEventBodyMax {
		t.Fatalf("the reason holds %d units, want %d", units, contracts.DispatchEventBodyMax)
	}
	return reason
}

func TestIssueStateReasonCommitsOnceAndReplays(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	for _, recovery := range []bool{false, true} {
		t.Run(fmt.Sprintf("plain retry recovery=%t", recovery), func(t *testing.T) {
			issue := rig.File(t, "One atomic state and reason", "in_progress", "")
			key := fmt.Sprintf("atomic-state-retry-%t", recovery)
			body := map[string]any{"state": "done", "reason": "Finished.\r\nThe check passed."}
			first := apitest.KeyedRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue), body, "alice", key)
			answer := requireIssueStateAnswer(t, first, issue, "done")
			if apitest.Replayed(first) || len(answer.Changed) != 1 || answer.Changed[0].Issue == nil {
				t.Fatalf("first state answer = %s, replayed %t; want one completed change", first.Body.String(), apitest.Replayed(first))
			}
			requireIssueStateReason(t, rig.Database, issue, "Finished.\nThe check passed.", "alice")
			if recovery {
				apitest.LoseAnswer(t, rig.Database, key)
				testserver.LapseRequestKeyLease(t, &testserver.KeyedRig{Database: rig.Database}, key)
			}
			for range 2 {
				repeat := apitest.KeyedRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue), body, "alice", key)
				got := requireIssueStateAnswer(t, repeat, issue, "done")
				if !apitest.Replayed(repeat) || !reflect.DeepEqual(got, answer) {
					t.Fatalf("repeat = %s, replayed %t; want the original completed answer %s", repeat.Body.String(), apitest.Replayed(repeat), first.Body.String())
				}
				if echo := repeat.Header().Get(contracts.IdempotencyKeyHeader); echo != key {
					t.Errorf("repeat echoes %q, want %q", echo, key)
				}
			}
			requireIssueStateReason(t, rig.Database, issue, "Finished.\nThe check passed.", "alice")
			if closes := apitest.IssueEventCount(t, rig.Database, issue, "issue.closed"); closes != 1 {
				t.Errorf("state retry closed %s %d times, want once", issue, closes)
			}
			if answer.Issue.LastSeq != apitest.IssueLastSeq(t, rig.Database, issue) || answer.Changed[0].Issue.LastSeq != answer.Issue.LastSeq {
				t.Errorf("completed answer sequences = %d/%d, final row = %d", answer.Issue.LastSeq, answer.Changed[0].Issue.LastSeq, apitest.IssueLastSeq(t, rig.Database, issue))
			}
		})
	}

	t.Run("only the latest status setter owns the whole request no-op", func(t *testing.T) {
		issue := rig.File(t, "The status setter is not the title editor", "in_progress", "")
		requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue),
			map[string]any{"state": "backlog", "reason": "Wait for the dependency."}, "alice"), issue, "backlog")
		apitest.RequireTaken(t, "another person edits only the title", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
			"/api/v2/issues/"+issue, map[string]any{"title": "A title by another person"}, "bob"), http.StatusOK)
		before := rig.Quiet(t)
		for _, dryRun := range []bool{false, true} {
			answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]any{
				"state": "backlog", "reason": "This different reason must not be posted.", "dry_run": dryRun,
				"expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue),
			}, "alice"), issue, "backlog")
			if len(answer.Changed) != 0 {
				t.Errorf("the setter's same-state request reports changes: %+v", answer.Changed)
			}
			apitest.AssertUnchanged(t, "the setter's same-state PUT", before, apitest.DatabaseFingerprint(t, rig.Database))
		}
		stale := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]any{
			"state": "backlog", "reason": "Still fenced.", "expected_sequence": -1,
		}, "alice")
		if code, _ := testserver.RefusalOf(t, stale); stale.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
			t.Fatalf("stale no-op: %d %s, want 409 ISSUE_CHANGED", stale.Code, stale.Body.String())
		}
		apitest.AssertUnchanged(t, "the stale same-state PUT", before, apitest.DatabaseFingerprint(t, rig.Database))
		other := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue),
			map[string]any{"state": "backlog"}, "bob"), issue, "backlog")
		if len(other.Changed) != 1 {
			t.Fatalf("a title editor who did not set the state got the setter's no-op: %+v", other)
		}
	})
}

func TestIssueClosureCommitsFieldsAndNamesItsReason(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	named := rig.File(t, "An open title", "in_progress", "")
	reason := issueReasonAtTheEventLimit(t) + "a"
	body := map[string]any{
		"reason": reason,
		"fields": map[string]any{"title": "A closed title", "labels": []string{"shipped"}},
	}
	requestKey := "close-with-fields-and-reason"
	path := "/api/v2/issues/" + named + "/closure"
	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPut, path, body, "alice", requestKey)
	apitest.RequireTaken(t, "close with fields and a reason", first, http.StatusOK)
	type closeAnswer struct {
		Issue           model.Issue `json:"issue"`
		ReasonMessageID string      `json:"reason_message_id"`
	}
	answer := apitest.DecodeBody[closeAnswer](t, first)
	if answer.Issue.Status != "done" || answer.Issue.Title != "A closed title" || !slices.Equal(answer.Issue.Labels, []string{"shipped"}) {
		t.Fatalf("close answer = %s; want closed with its title and labels saved", first.Body.String())
	}
	var storedID string
	if err := rig.Database.Pool.QueryRow(t.Context(), "select id::text from messages where issue_key = $1 and body = $2", named, reason).Scan(&storedID); err != nil {
		t.Fatal(err)
	}
	if answer.ReasonMessageID != storedID {
		t.Fatalf("reason_message_id = %q, want stored message %q", answer.ReasonMessageID, storedID)
	}
	var messageEvent int64
	if err := rig.Database.Pool.QueryRow(t.Context(), "select id from events where issue_key = $1 and type = 'message.created'", named).Scan(&messageEvent); err != nil {
		t.Fatal(err)
	}
	apitest.LoseAnswer(t, rig.Database, requestKey)
	testserver.LapseRequestKeyLease(t, &testserver.KeyedRig{Database: rig.Database}, requestKey)
	replayed := apitest.KeyedRequest(t, rig.Handler, http.MethodPut, path, body, "alice", requestKey)
	recovered := apitest.DecodeBody[closeAnswer](t, replayed)
	if replayed.Code != http.StatusOK || !apitest.Replayed(replayed) || !reflect.DeepEqual(recovered, answer) {
		t.Fatalf("recovered close = %d %s, want the original close %s", replayed.Code, replayed.Body.String(), first.Body.String())
	}
	for _, response := range []*httptest.ResponseRecorder{first, replayed} {
		audience := apitest.DecodeBody[struct {
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, response)
		if !slices.Contains(audience.Recipients.EventIDs, messageEvent) {
			t.Fatalf("closure recipients = %+v, want them to include message event %d", audience.Recipients, messageEvent)
		}
	}
	requireIssueStateReason(t, rig.Database, named, reason, "alice")
}

func TestIssueClosureLongReasonKeepsTheChildsCause(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	named := rig.File(t, "A parent to close", "in_progress", "")
	child := rig.File(t, "Its open child", "todo", named)
	reason := issueReasonAtTheEventLimit(t) + "a"
	body := map[string]any{"include_children": true, "reason": reason}
	reply := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/issues/"+named+"/closure", body, "alice")
	requireIssueStateAnswer(t, reply, named, "done")
	rig.RequireIssue(t, child, "done", named)
	var cause, eventReason *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select payload->'cause'->>'issue', payload->>'reason'
		from events where issue_key = $1 and type = 'issue.closed'`, child).Scan(&cause, &eventReason); err != nil {
		t.Fatal(err)
	}
	if cause == nil || *cause != named || eventReason != nil {
		t.Fatalf("the child's close event = cause %v, reason %v, want cause %s without the long reason", cause, eventReason, named)
	}
	requireIssueStateReason(t, rig.Database, named, reason, "alice")
}

func TestIssueClosureRefusesFieldsAndReasonTogether(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	named := rig.File(t, "An open title", "in_progress", "")
	child := rig.File(t, "An open child", "todo", named)
	path := "/api/v2/issues/" + named + "/closure"
	for _, row := range []struct {
		name, code string
		status     int
		fields     map[string]any
	}{
		{"open child", "PARENT_STATUS_CONFLICT", http.StatusConflict, map[string]any{"title": "Must not change"}},
		{"unknown field", "INVALID_JSON", http.StatusBadRequest, map[string]any{"titel": "Must not change"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := rig.Quiet(t)
			body := map[string]any{"fields": row.fields, "reason": "Must not be posted."}
			reply := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path, body, "alice")
			if code, _ := testserver.RefusalOf(t, reply); reply.Code != row.status || code != row.code {
				t.Fatalf("closure = %d %s, want %d %s", reply.Code, reply.Body.String(), row.status, row.code)
			}
			problem := apitest.DecodeBody[struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
				Error  string `json:"error"`
			}](t, reply)
			if reply.Header().Get("Content-Type") != "application/problem+json" ||
				problem.Status != row.status || !strings.HasSuffix(problem.Type, "#"+strings.ToLower(row.code)) ||
				problem.Detail == "" || problem.Detail != problem.Error {
				t.Fatalf("closure did not return its refusal as a problem: %d %s", reply.Code, reply.Body.String())
			}
			apitest.AssertUnchanged(t, row.name, before, apitest.DatabaseFingerprint(t, rig.Database))
			rig.RequireIssue(t, named, "in_progress", "")
			rig.RequireIssue(t, child, "todo", named)
		})
	}
}

func TestIssueStateRefusalRollsBackItsWholePlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		status     int
		fields     map[string]any
	}{
		{"open child", "PARENT_STATUS_CONFLICT", http.StatusConflict, nil},
		{"stale sequence", "ISSUE_CHANGED", http.StatusConflict, map[string]any{"include_children": true, "expected_sequence": -1}},
		{"conflicting options", "STATUS_CHANGE_INPUT", http.StatusBadRequest, map[string]any{"include_children": true, "unlink_children": true}},
		{"invalid reason", "INVALID_MESSAGE", http.StatusBadRequest, map[string]any{"include_children": true, "reason": " \r\n "}},
		{"reason over the event limit", "CAP_EXCEEDED", http.StatusBadRequest, map[string]any{"include_children": true, "reason": issueReasonAtTheEventLimit(t) + "a"}},
		{"unknown state", "STATE_INVALID", http.StatusBadRequest, map[string]any{"state": "finished", "include_children": true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newStatusChangeRig(t, true)
			named := rig.File(t, "A refused atomic close", "in_progress", "")
			child := rig.File(t, "A child the refusal must leave alone", "todo", named)
			apitest.CreateSessionAsk(t, rig.Handler, named, "Keep this open on a refusal?")
			before := rig.Quiet(t)
			body := apitest.WithMembers(map[string]any{"state": "done", "reason": "Must not escape a refused close."}, row.fields)
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), body, "alice")
			if code, _ := testserver.RefusalOf(t, response); response.Code != row.status || code != row.code {
				t.Fatalf("%s: %d %s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
			}
			apitest.AssertUnchanged(t, row.name, before, apitest.DatabaseFingerprint(t, rig.Database))
			rig.RequireIssue(t, named, "in_progress", "")
			rig.RequireIssue(t, child, "todo", named)
		})
	}

	t.Run("a real child authority refusal leaves the allowed named step untouched", func(t *testing.T) {
		rig := childStatusRig(t)
		root := rig.Issue(t, []string{"legion"}, "", "triage")
		child := rig.Issue(t, nil, root, "triage")
		rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
		for _, row := range []struct{ state, session, reason string }{
			{"todo", "ses-not-the-managing-architect", "architect"},
			{"done", apitest.ChildStatusArchitect, "done"},
		} {
			t.Run(row.state, func(t *testing.T) {
				caller := rig.ProvenSession(t, row.session)
				apitest.RequireTaken(t, "warm the refusing credential's identity", caller.Send(t, http.MethodGet,
					"/api/v2/issues/"+root, nil), http.StatusOK)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				before := apitest.DatabaseFingerprint(t, rig.Database)
				response := caller.Send(t, http.MethodPut, apitest.IssueStatePath(root), map[string]any{
					"state": row.state, "include_children": true, "reason": "A refused authority plan.",
				})
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" {
					t.Fatalf("state authority refusal: %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", response.Code, response.Body.String())
				}
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", row.reason)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				after := apitest.DatabaseFingerprint(t, rig.Database)
				delete(before, "dpop_proofs")
				delete(after, "dpop_proofs")
				apitest.AssertUnchanged(t, "a refused state authority plan", before, after)
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, root, "triage", "")
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "triage", root)
			})
		}
	})

	t.Run("late write failure rolls back earlier children and comments", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.File(t, "The last close fails", "in_progress", "")
		child := rig.File(t, "An earlier close must roll back", "todo", named)
		apitest.CreateSessionAsk(t, rig.Handler, child, "Withdraw only on a committed close?")
		apitest.SeedExec(t, rig.Database, "a late issue write failure", `
			create function refuse_atomic_named_close() returns trigger language plpgsql as $$
			begin
				if new.key = '`+named+`' and new.status = 'done' then
					raise exception 'the named close failed after its earlier steps';
				end if;
				return new;
			end $$;
			create trigger refuse_atomic_named_close before update on issues
			for each row execute function refuse_atomic_named_close();`)
		before := rig.Quiet(t)
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), map[string]any{
			"state": "done", "reason": "A reason in the failed transaction.", "include_children": true,
		}, "alice")
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("late write failure: %d %s, want 500", response.Code, response.Body.String())
		}
		apitest.AssertUnchanged(t, "the late failed close", before, apitest.DatabaseFingerprint(t, rig.Database))
	})
}

func TestIssueStateOptionsAndPendingEditsAreAtomic(t *testing.T) {
	t.Parallel()
	t.Run("a legal close cascade is judged after every planned move", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.File(t, "Close the whole tree", "in_progress", "")
		child := rig.File(t, "Close the middle", "todo", named)
		leaf := rig.File(t, "Close the leaf", "testing", child)
		done := rig.File(t, "Leave the closed child alone", "done", named)
		closedSeq := apitest.IssueLastSeq(t, rig.Database, done)
		before := rig.Quiet(t)
		body := map[string]any{"state": "done", "reason": "The whole tree is finished.", "include_children": true, "include_parent": true, "dry_run": true}
		dry := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), body, "alice"), named, "in_progress")
		apitest.AssertUnchanged(t, "the atomic cascade dry run", before, apitest.DatabaseFingerprint(t, rig.Database))
		if got := testserver.ChangedKeys(dry.Changed); !slices.Equal(got, []string{leaf, child, named}) {
			t.Fatalf("dry-run order = %v, want deepest first %v", got, []string{leaf, child, named})
		}
		body["dry_run"] = false
		answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), body, "alice"), named, "done")
		if !slices.Equal(testserver.ChangedKeys(answer.Changed), []string{leaf, child, named}) {
			t.Fatalf("cascade changes = %+v, want leaf, child, named", answer.Changed)
		}
		for _, key := range []string{named, child, leaf} {
			var reasons int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed' and payload->>'reason' = $2`, key, body["reason"]).Scan(&reasons); err != nil || reasons != 1 {
				t.Errorf("%s close carries the reason %d times (%v), want once", key, reasons, err)
			}
		}
		if got := apitest.IssueLastSeq(t, rig.Database, done); got != closedSeq {
			t.Errorf("the already closed child changed sequence from %d to %d", closedSeq, got)
		}
		requireIssueStateReason(t, rig.Database, named, "The whole tree is finished.", "alice")
		if comments := storedComments(t, rig.Database, named, child, leaf); len(comments) != 3 {
			t.Errorf("cascade comments = %v, want one per option move and the named summary", comments)
		}
	})

	t.Run("unlink recalculates inheriting descendants without reason events", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.File(t, "A priority root", "in_progress", "")
		apitest.RequireTaken(t, "set the inherited priority", rig.Send(t, apitest.PatchOf(named, map[string]any{"priority": 1})), http.StatusOK)
		child := rig.File(t, "An inheriting child", "todo", named)
		leaf := rig.File(t, "An inheriting grandchild", "todo", child)
		for _, key := range []string{child, leaf} {
			read := apitest.ReadResolved(t, rig.Handler, key)
			if read.ResolvedPriority == nil || *read.ResolvedPriority != 1 {
				t.Fatalf("fixture %s did not inherit priority 1: %+v", key, read)
			}
		}
		seq := apitest.IssueLastSeq(t, rig.Database, leaf)
		answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), map[string]any{
			"state": "done", "unlink_children": true, "reason": "Finish the parent, not its children.",
		}, "alice"), named, "done")
		if !slices.Equal(testserver.ChangedKeys(answer.Changed), []string{child, named}) {
			t.Fatalf("unlink changes = %+v, want child then parent", answer.Changed)
		}
		rig.RequireIssue(t, child, "todo", "")
		rig.RequireIssue(t, leaf, "todo", child)
		for _, key := range []string{child, leaf} {
			read := apitest.ReadResolved(t, rig.Handler, key)
			if read.ResolvedPriority != nil || read.PriorityFrom != nil {
				t.Errorf("detached %s still inherits priority: %+v", key, read)
			}
			if count := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and payload ? 'reason'`, key); count != 0 {
				t.Errorf("pure unlink/priority events of %s carry %d reasons, want none", key, count)
			}
		}
		if apitest.IssueLastSeq(t, rig.Database, leaf) <= seq {
			t.Error("the grandchild's changed inherited priority has no event")
		}
	})

	t.Run("a same-state request that moves a relative is not a whole-request no-op", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.File(t, "Keep the parent's state", "in_progress", "")
		child := rig.File(t, "Move only the child", "backlog", named)
		answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), map[string]any{
			"state": "in_progress", "include_children": true, "reason": "Start the child too.",
		}, "alice"), named, "in_progress")
		if !slices.Contains(testserver.ChangedKeys(answer.Changed), child) {
			t.Fatalf("same-state relative plan reports no child change: %+v", answer)
		}
		rig.RequireIssue(t, child, "in_progress", named)
		requireIssueStateReason(t, rig.Database, named, "Start the child too.", "alice")
	})

	t.Run("reopen restores withdrawn asks and closed ancestors", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		parent := rig.File(t, "Closed ancestor", "in_progress", "")
		child := rig.File(t, "Reopened child", "todo", parent)
		ask := apitest.CreateSessionAsk(t, rig.Handler, parent, "Restore this when the ancestor opens?")
		apitest.RequireTaken(t, "close the tree", rig.Send(t, apitest.StatusChangeOf(parent, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
		answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(child), map[string]any{
			"state": "todo", "reason": "There is more work.", "include_parent": true,
		}, "alice"), child, "todo")
		rig.RequireIssue(t, parent, "in_progress", "")
		if got := testserver.ReadBlockAsk(t, rig.Handler, ask); got.State != "open" {
			t.Fatalf("reopened ancestor ask = %+v, want open", got)
		}
		if !slices.Contains(testserver.ChangedKeys(answer.Changed), parent) {
			t.Errorf("reopen answer omits the ancestor: %+v", answer.Changed)
		}
	})

	t.Run("one request reopens the named issue alone, and each closed ancestor once", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		top := rig.File(t, "Closed top", "in_progress", "")
		parent := rig.File(t, "Closed parent", "in_progress", top)
		named := rig.File(t, "Reopened issue", "todo", parent)
		child := rig.File(t, "Closed child", "todo", named)
		apitest.RequireTaken(t, "close the tree", rig.Send(t, apitest.StatusChangeOf(top, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
		before := issueLastSeqs(t, rig.Database, top, parent, named, child)
		requireIssueStateAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), map[string]any{
			"state": "todo", "reason": "There is more work.", "include_children": true, "include_parent": true,
		}, "alice"), named, "todo")
		for _, row := range []struct {
			key, status, parent string
			moves               int64
		}{{top, "in_progress", "", 1}, {parent, "in_progress", top, 1}, {named, "todo", parent, 1}, {child, "done", named, 0}} {
			rig.RequireIssue(t, row.key, row.status, row.parent)
			if moves := apitest.CountRows(t, rig.Database, `
				select count(*) from events where issue_key = $1 and seq > $2 and type = 'issue.updated' and payload->'changed' ? 'status'
			`, row.key, before[row.key]); moves != row.moves {
				t.Errorf("%s moved %d times, want %d", row.key, moves, row.moves)
			}
		}
	})

	t.Run("pending block opening and withdrawal keep the original author", func(t *testing.T) {
		var documents *docs.Service
		handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
			documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
			return documents
		})
		issue := apitest.CreateInteractionIssue(t, handler, "STAT", "A pending decision in the atomic close", "Context\n")
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#state-pending urgency=\"high\" multiple=\"false\"}\nShip the atomic change?\n:::\n"}},
		})
		apitest.RequireTaken(t, "insert the pending decision", response, http.StatusOK)
		if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "state-pending"); id != "" {
			t.Fatalf("pending block already has ask %s before close", id)
		}
		requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key), map[string]any{
			"state": "done", "reason": "The pending decision is no longer needed.",
		}, "alice"), issue.Key, "done")
		id := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "state-pending")
		ask := testserver.ReadBlockAsk(t, handler, id)
		if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
			t.Fatalf("pending ask author = %+v, want its original session", ask.Author)
		}
		testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
		opened := apitest.LatestAskEventActor(t, database, id, "ask.opened")
		if opened.Kind != "session" || opened.ID != apitest.SessionActor()["id"] {
			t.Errorf("ask.opened actor = %+v, want its original session", opened)
		}
		if count := apitest.AskEventCount(t, database, id, "ask.opened"); count != 1 {
			t.Errorf("pending ask opened %d times, want once", count)
		}
		if count := apitest.AskEventCount(t, database, id, "ask.resolved"); count != 1 {
			t.Errorf("pending ask resolved %d times, want once", count)
		}
		apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#state-pending state="resolved"`)
	})

	t.Run("hidden descendants keep the existing visibility policy", func(t *testing.T) {
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		parent := rig.Issue(t, apitest.BrokerTestProject, "Public atomic parent", nil)
		local := rig.Issue(t, apitest.BrokerTestProject, "Public atomic child", map[string]any{"parent": parent})
		hidden := rig.Issue(t, apitest.PrivateTestProject, "Private atomic child", map[string]any{"parent": parent})
		apitest.RequireTaken(t, "start the visible child", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+local,
			map[string]any{"status": "in_progress"}), http.StatusOK)
		rig.MakePrivate(t)
		response := rig.Send(t, apitest.ScopedToken, http.MethodPut, apitest.IssueStatePath(parent), map[string]any{
			"state": "backlog", "include_children": true, "reason": "Pause visible work.",
		})
		requireIssueStateAnswer(t, response, parent, "backlog")
		if strings.Contains(response.Body.String(), hidden) {
			t.Fatalf("state answer exposes hidden relative %s: %s", hidden, response.Body.String())
		}
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, local, "backlog", parent)
		(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, hidden, model.IssueStatusTriage, parent)
	})
}

func TestIssueStateReasonReachesOnlyReadersOfTheIssueItWasGivenOn(t *testing.T) {
	t.Parallel()
	const reason = "The words of this reason belong to one issue."
	for _, row := range []struct {
		name          string
		parent, child string
		body          map[string]any
		namesChild    bool
		events        int
	}{
		{"a private child reopens its public parent", apitest.BrokerTestProject, apitest.PrivateTestProject,
			map[string]any{"state": "todo", "reason": reason}, true, 1},
		{"a private child reopens its public parent without a reason", apitest.BrokerTestProject, apitest.PrivateTestProject,
			map[string]any{"state": "todo"}, true, 1},
		{"a private parent closes its public child", apitest.PrivateTestProject, apitest.BrokerTestProject,
			map[string]any{"state": "done", "reason": reason, "include_children": true}, false, 2},
		{"a public parent closes its public child", apitest.BrokerTestProject, apitest.BrokerTestProject,
			map[string]any{"state": "done", "reason": reason, "include_children": true}, false, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := clocktest.Held()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Lifetime: t.Context(), Clock: held, LiveSocketClock: held, ParentStatusRuleProjects: []string{apitest.BrokerTestProject},
			})
			parent := rig.Issue(t, row.parent, "Parent of the move", nil)
			child := rig.Issue(t, row.child, "Child of the move", map[string]any{"parent": parent})
			named, relative, visible := parent, child, row.parent == apitest.BrokerTestProject
			if row.namesChild {
				named, relative, visible = child, parent, row.child == apitest.BrokerTestProject
				for _, key := range []string{child, parent} {
					apitest.RequireTaken(t, "close "+key, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
				}
			}
			rig.MakePrivate(t)
			server := httptest.NewServer(rig.Handler)
			testcleanup.Add(t, server.Close)
			header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
			client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
				ServedBy(rig.Database).Read()
			testserver.SubscribeEvents(t, client, "events", nil)
			since := apitest.EventHead(t, rig.Database)
			requireIssueStateAnswer(t, rig.AsPerson(t, http.MethodPut, apitest.IssueStatePath(named), row.body), named, row.body["state"].(string))

			moved := func(event apitest.FeedEvent) bool {
				return event.ID > since && event.IssueKey != nil && *event.IssueKey == relative &&
					(event.Type == "issue.updated" || event.Type == "issue.closed")
			}
			check := func(reader string, events []apitest.FeedEvent, sees bool) {
				t.Helper()
				sees = sees && row.body["reason"] != nil
				if len(events) != row.events {
					t.Errorf("%s reads %d events of the relative's move, want %d: %+v", reader, len(events), row.events, events)
				}
				for _, event := range events {
					var payload model.IssueEventPayload
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					reasoned := payload.Reason != nil && *payload.Reason == reason
					caused := payload.Cause != nil && *payload.Cause == model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: named}
					if reasoned != sees || caused != sees || !sees && strings.Contains(string(event.Payload), named) {
						t.Errorf("%s reads %s with the reason %t and its issue %t, want both %t: %s", reader, event.Type, reasoned, caused, sees, event.Payload)
					}
				}
			}
			var live []apitest.FeedEvent
			for len(live) < row.events {
				if _, event := testserver.NextEvent(t, client, "events"); moved(event) {
					live = append(live, event)
				}
			}
			check("the live socket", live, visible)
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/issues/" + relative + "/events"
				read := func(response *httptest.ResponseRecorder) []apitest.FeedEvent {
					t.Helper()
					apitest.RequireTaken(t, "the relative's events", response, http.StatusOK)
					var rows []apitest.FeedEvent
					if version == "v1" {
						rows = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
					} else {
						rows = apitest.DecodeBody[struct{ Items []apitest.FeedEvent }](t, response).Items
					}
					return slices.DeleteFunc(rows, func(event apitest.FeedEvent) bool { return !moved(event) })
				}
				check("a reader of both issues on "+version, read(rig.AsPerson(t, http.MethodGet, path, nil)), true)
				check("a reader of the relative on "+version, read(rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)), visible)
			}
		})
	}
}

func TestIssueStateWaitsForTheDependencyLockToUnlinkCloseReopenOrPark(t *testing.T) {
	t.Parallel()
	const free = "FREE"
	rig := testserver.NewRuleRig(t, true)
	apitest.CreateTestProject(t, rig.Handler, free)
	closed := rig.File(t, "Closed parent", "in_progress", "")
	reopened := rig.File(t, "Closed child", "todo", closed)
	apitest.RequireTaken(t, "close the tree", rig.Send(t, apitest.StatusChangeOf(closed, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
	unlinking := func() string {
		parent := rig.FileIn(t, free, "Parent that lets its child go", "in_progress", "")
		rig.FileIn(t, free, "Child let go", "todo", parent)
		return parent
	}
	type write struct {
		name, issue string
		body        map[string]any
	}
	unlink := map[string]any{"state": "done", "unlink_children": true}
	apart := []write{
		{"a move", rig.File(t, "Moved", "todo", ""), map[string]any{"state": "in_progress"}},
		{"a move between parked statuses", rig.File(t, "Parked before", "backlog", ""), map[string]any{"state": "icebox"}},
		{"a dry run of a close under the rule", rig.File(t, "Close tried", "todo", ""), map[string]any{"state": "done", "dry_run": true}},
		{"a dry run of an unlink", unlinking(), map[string]any{"state": "done", "unlink_children": true, "dry_run": true}},
	}
	waiting := []write{
		{"a close under the rule", rig.File(t, "Closed under the rule", "todo", ""), map[string]any{"state": "done"}},
		{"an unlink", unlinking(), unlink},
		{"a close outside the rule", rig.FileIn(t, free, "Closed freely", "todo", ""), map[string]any{"state": "done"}},
		{"a reopen with its parent", reopened, map[string]any{"state": "todo"}},
		{"a park", rig.File(t, "Parked", "in_progress", ""), map[string]any{"state": "backlog"}},
	}
	hold := func() pgx.Tx {
		t.Helper()
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if err := core.LockDeploymentIssueDependenciesForTest(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	send := func(put write) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(put.issue), put.body, "alice")
		}()
		return answered
	}
	held := hold()
	for _, put := range apart {
		apitest.RequireTaken(t, put.name, apitest.AwaitAnswer(t, send(put), put.name+" beside another write's dependency lock"), http.StatusOK)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, put := range waiting {
		held := hold()
		answered := send(put)
		apitest.AwaitLockWaiters(t, rig.Database, 1)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		apitest.RequireTaken(t, put.name, apitest.AwaitAnswer(t, answered, put.name), http.StatusOK)
	}
}

func TestIssueStateIsJudgedByTheProvenSessionsSettingItWaitsFor(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"backlog", "done"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			serving := testserver.UnlistedProject.Serving
			serving.Settle = time.Hour
			rig := testserver.NewLegionStatusRigOn(t, serving)
			tree := rig.ManagedTree(t, apitest.WorkingChild)
			architect := testserver.UnprovenArchitect(rig).As
			before := childStatusSnapshotOf(t, rig, tree.Keys()...)
			setting, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = setting.Rollback(context.Background()) })
			if err := access.LockProvenSessionsForTest(t.Context(), setting, apitest.BrokerTestProject); err != nil {
				t.Fatal(err)
			}
			if _, err := setting.Exec(t.Context(), `update projects set proven_sessions = true where key = $1`, apitest.BrokerTestProject); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- architect.Send(t, http.MethodPut, apitest.IssueStatePath(tree.Child), map[string]any{"state": state})
			}()
			apitest.AwaitLockWaiters(t, rig.Database, 1)
			if err := setting.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireChildStatusRefusal(t, apitest.AwaitAnswer(t, answered, "the "+state+" once the setting is on"),
				"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
			requireChildStatusUnchanged(t, rig, before, tree.Keys()...)
		})
	}
}

func TestIssueStateCloseTakesTheDeploymentLockOnce(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock: clocktest.Held(), ParentStatusRuleProjects: []string{apitest.RuleProject}, Tracer: statements,
	})
	apitest.CreateTestProject(t, handler, apitest.RuleProject)
	rig := testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
	blocked := rig.File(t, "Parent of open work", "in_progress", "")
	rig.File(t, "Open work", "todo", blocked)
	for _, put := range []struct {
		name, issue string
		status      int
	}{
		{"a close", rig.File(t, "Finished work", "in_progress", ""), http.StatusOK},
		{"a close that an open child refuses", blocked, http.StatusConflict},
	} {
		since := statements.Mark()
		apitest.RequireTaken(t, put.name, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(put.issue),
			map[string]any{"state": "done"}, "alice"), put.status)
		if taken := statements.Containing(since, "dispatch-issue-dependencies-deployment"); taken != 1 {
			t.Errorf("%s took the deployment's dependency lock %d times, want once", put.name, taken)
		}
	}
}

func TestIssueStateReasonEventsDescribeOneMove(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	reason := issueReasonAtTheEventLimit(t)
	for _, status := range []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done"} {
		for _, reasoned := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s reason=%t", status, reasoned), func(t *testing.T) {
				beforeStatus := "in_progress"
				if status == beforeStatus {
					beforeStatus = "todo"
				}
				issue := rig.File(t, "One status move in the event stream", beforeStatus, "")
				beforeSeq := apitest.IssueLastSeq(t, rig.Database, issue)
				published, unsubscribe := rig.Deps.Events.Subscribe()
				defer unsubscribe()
				body := map[string]any{"state": status}
				if reasoned {
					body["reason"] = reason
				}
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(issue), body, "alice")
				answer := requireIssueStateAnswer(t, response, issue, status)
				rows, err := rig.Database.Pool.Query(t.Context(), `
					select type, seq, payload from events where issue_key = $1 and seq > $2
					and type in ('issue.closed', 'issue.updated') order by seq
				`, issue, beforeSeq)
				if err != nil {
					t.Fatal(err)
				}
				type stateEvent struct {
					kind    string
					seq     int
					payload map[string]json.RawMessage
				}
				var events []stateEvent
				for rows.Next() {
					var event stateEvent
					var raw []byte
					if err := rows.Scan(&event.kind, &event.seq, &raw); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(raw, &event.payload); err != nil {
						t.Fatal(err)
					}
					events = append(events, event)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				rows.Close()
				wantCount := 1
				if status == "done" && reasoned {
					wantCount = 2
				}
				if len(events) != wantCount {
					t.Fatalf("status events = %+v, want %d", events, wantCount)
				}
				moves := 0
				for index, event := range events {
					var sequence int
					if err := json.Unmarshal(event.payload["last_seq"], &sequence); err != nil || sequence != event.seq {
						t.Errorf("%s payload sequence = %d (%v), own event sequence = %d", event.kind, sequence, err, event.seq)
					}
					var gotReason string
					_, carriesReason := event.payload["reason"]
					if carriesReason {
						if err := json.Unmarshal(event.payload["reason"], &gotReason); err != nil {
							t.Fatal(err)
						}
					}
					if carriesReason != reasoned || reasoned && gotReason != reason {
						t.Errorf("%s reason = %d units, present %t; want the whole reason, present %t", event.kind, text.Units16(gotReason), carriesReason, reasoned)
					}
					var changed []string
					if raw, present := event.payload["changed"]; present {
						if err := json.Unmarshal(raw, &changed); err != nil {
							t.Fatal(err)
						}
					}
					if event.kind == "issue.closed" || slices.Contains(changed, "status") {
						moves++
					}
					if index == 1 {
						if event.kind != "issue.updated" || string(event.payload["changed"]) != "[]" {
							t.Errorf("supplemental event = %s changed %s, want issue.updated with explicit []", event.kind, event.payload["changed"])
						}
						if _, marked := event.payload["write_id"]; marked {
							t.Error("supplemental event has a second marked-write identity")
						}
					}
					if status == "done" {
						if index == 0 && event.kind != "issue.closed" {
							t.Errorf("the close's first event = %s, want issue.closed", event.kind)
						}
						var closedAt time.Time
						if err := json.Unmarshal(event.payload["closed_at"], &closedAt); err != nil || answer.Issue.ClosedAt == nil || !closedAt.Equal(*answer.Issue.ClosedAt) {
							t.Errorf("%s closed_at = %s (%v), final answer = %v", event.kind, closedAt, err, answer.Issue.ClosedAt)
						}
					}
					for {
						live := testwait.Receive(t, "the atomic state's published event", published)
						if live.IssueKey == nil || *live.IssueKey != issue || live.Seq != event.seq {
							continue
						}
						raw, err := json.Marshal(live.Payload)
						if err != nil {
							t.Fatal(err)
						}
						stored, err := json.Marshal(event.payload)
						if err != nil {
							t.Fatal(err)
						}
						if !apitest.SameJSON(t, raw, stored) {
							t.Errorf("published event %d differs from its stored payload: %s", event.seq, raw)
						}
						break
					}
				}
				if moves != 1 {
					t.Errorf("event pair reports %d status moves, want one", moves)
				}
				if final := apitest.IssueLastSeq(t, rig.Database, issue); answer.Issue.LastSeq != final || len(answer.Changed) != 1 || answer.Changed[0].Issue == nil || answer.Changed[0].Issue.LastSeq != final {
					t.Errorf("response did not retain the final per-issue sequence %d: %+v", final, answer)
				}
			})
		}
	}
}

func TestIssueStateJudgesPendingVerificationWithoutSavingARefusedClose(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stamped bool
		refused string
	}{
		{"a check with its id", true, "k2 (no, no_result)"},
		{"a check with no id yet", false, " (no, no_result)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judgePendingVerification(t, row.stamped, row.refused)
		})
	}
}

func judgePendingVerification(t *testing.T, stamped bool, refused string) {
	t.Helper()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Settle, options.BrowserPeers = time.Hour, true
	rig := testserver.NewLegionStatusRigOn(t, options)
	documents := rig.Deps.Docs.(*docs.Service)
	parent := rig.Issue(t, []string{core.RepoLabelPrefixForTest + apitest.CloseCheckRepo}, "", "in_progress")
	child := rig.Issue(t, nil, parent, "todo")
	sibling := rig.Issue(t, nil, parent, "todo")
	initial := apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)
	apitest.CloseCheckDocument(t, rig.Handler, child, initial)
	head := apitest.CloseCheckStoredMerge(t, rig.Database, child)
	testserver.CloseCheckResult(t, rig.Handler, child, "k1", "pass", head)
	apitest.SettleIssue(t, documents, child)
	read := apitest.ReadResults(t, rig.Handler, child)
	if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("the saved check does not pass before the pending edit: %+v", stands)
	}
	artifact := read.VerificationArtifactID
	versions := versionHashes(t, rig.Database, artifact)
	stored := apitest.StoredUpdateCount(t, rig.Database, artifact)
	typeBlocks(t, documents, artifact, apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary), stamped)
	apitest.AwaitStoredUpdates(t, rig.Database, artifact, stored+1)
	reading := func() string {
		markdown, _, err := documents.TextWithToken(t.Context(), artifact)
		return fmt.Sprintf("%s (%v)", markdown, err)
	}
	live := reading()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	response := rig.AsPerson(t, http.MethodPut, apitest.IssueStatePath(parent), map[string]any{
		"state": "done", "include_children": true, "reason": "This must wait for the new check.",
	})
	apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing,
		refused, "dispatch results --issue "+child)
	apitest.AssertUnchanged(t, "the pending Verification's refused atomic close", before, apitest.DatabaseFingerprint(t, rig.Database))
	if after := versionHashes(t, rig.Database, artifact); !slices.Equal(after, versions) {
		t.Errorf("a refused atomic close saved the pending Verification: before %v, after %v", versions, after)
	}
	if after := reading(); after != live {
		t.Errorf("a refused atomic close changed the pending Verification from %q to %q", live, after)
	}
	apitest.CloseCheckStatus(t, rig.Database, parent, "in_progress", false)
	apitest.CloseCheckStatus(t, rig.Database, child, "todo", false)
	apitest.CloseCheckStatus(t, rig.Database, sibling, "todo", false)
	apitest.SettleIssue(t, documents, child)
	if checks := strings.Count(apitest.LiveTree(t, documents, artifact), ":::check{#"); checks != 2 {
		t.Errorf("the Verification settles with %d checks after the refused close, want 2", checks)
	}
}

type readMoveKey struct{}

type readMove struct {
	armed         atomic.Bool
	sql           string
	before, after func(subject any)
}

func (m *readMove) Arm(sql string, before, after func(subject any)) {
	m.sql, m.before, m.after = sql, before, after
	m.armed.Store(true)
}

func (m *readMove) Move(move func(any), subject any) {
	if move == nil || !m.armed.CompareAndSwap(true, false) {
		return
	}
	defer m.armed.Store(true)
	move(subject)
}

func (m *readMove) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !m.armed.Load() || conn.PgConn().TxStatus() != 'I' || !strings.HasPrefix(strings.TrimSpace(data.SQL), m.sql) {
		return ctx
	}
	m.Move(m.before, data.Args[0])
	return context.WithValue(ctx, readMoveKey{}, data.Args[0])
}

func (m *readMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if subject := ctx.Value(readMoveKey{}); subject != nil {
		m.Move(m.after, subject)
	}
}

func TestIssueStateRefusesACloseByWhatKeptMoving(t *testing.T) {
	t.Parallel()
	moveTo := func(t *testing.T, rig *testserver.LegionStatusRig, issue, status string) {
		t.Helper()
		apitest.RequireTaken(t, "move "+issue+" to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}), http.StatusOK)
	}
	t.Run("an issue joins the close during each lookup", func(t *testing.T) {
		t.Parallel()
		reads := &readMove{}
		rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{Tracer: reads})
		parent := rig.Issue(t, nil, "", "in_progress")
		children := []string{rig.Issue(t, nil, parent, "todo")}
		for range core.CloseCheckAttempts {
			children = append(children, rig.Issue(t, nil, parent, "done"))
		}
		var held map[string]int
		joined := 0
		reads.Arm(core.IssueStatusReadForTest, func(issue any) {
			if joined < core.CloseCheckAttempts && issue == children[joined] {
				joined++
				moveTo(t, rig, children[joined], "todo")
				held = issueLastSeqs(t, rig.Database, append(children, parent)...)
			}
		}, nil)
		requireMovingCloseRefused(t, rig, reads, parent, children, &held, http.StatusConflict, "PARENT_CONTENDED")
		if joined != core.CloseCheckAttempts {
			t.Errorf("%d issues joined the refused close, want one in each of its %d lookups", joined, core.CloseCheckAttempts)
		}
	})
	t.Run("an issue is closed only while each lookup reads it", func(t *testing.T) {
		t.Parallel()
		reads := &readMove{}
		rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{Tracer: reads})
		parent := rig.Issue(t, nil, "", "in_progress")
		child := rig.Issue(t, nil, parent, "todo")
		var held map[string]int
		lookups := 0
		reads.Arm(core.IssueStatusReadForTest, func(issue any) {
			if issue == child {
				lookups++
				moveTo(t, rig, child, "done")
			}
		}, func(issue any) {
			if issue == child {
				moveTo(t, rig, child, "todo")
				held = issueLastSeqs(t, rig.Database, parent, child)
			}
		})
		requireMovingCloseRefused(t, rig, reads, parent, []string{child}, &held, http.StatusConflict, "PARENT_CONTENDED")
		if lookups != core.CloseCheckAttempts {
			t.Errorf("the refused close looked the issue up %d times, want %d", lookups, core.CloseCheckAttempts)
		}
	})
	t.Run("a result is recorded during each lookup", func(t *testing.T) {
		t.Parallel()
		reads := &readMove{}
		options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
			func(string, string) (int, string) { return http.StatusOK, "diverged" })
		options.Tracer = reads
		rig := testserver.NewLegionStatusRigOn(t, options)
		issue := rig.Issue(t, []string{core.RepoLabelPrefixForTest + apitest.CloseCheckRepo}, "", "in_progress")
		apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		head := apitest.CloseCheckStoredMerge(t, rig.Database, issue)
		testserver.CloseCheckResult(t, rig.Handler, issue, "k1", "pass", head)
		apitest.SettleIssue(t, rig.Deps.Docs.(*docs.Service), issue)
		var held map[string]int
		lookups := 0
		reads.Arm("select case when $2 then coalesce(", nil, func(any) {
			lookups++
			testserver.CloseCheckResult(t, rig.Handler, issue, "k1", "pass", head)
			held = issueLastSeqs(t, rig.Database, issue)
		})
		requireMovingCloseRefused(t, rig, reads, issue, nil, &held, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED")
		if lookups != core.CloseCheckAttempts {
			t.Errorf("the refused close read its check inputs %d times, want %d", lookups, core.CloseCheckAttempts)
		}
	})
}

func requireMovingCloseRefused(
	t *testing.T, rig *testserver.LegionStatusRig, reads *readMove, named string, children []string, held *map[string]int, status int, code string,
) {
	t.Helper()
	const reason = "Everything below is finished."
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(named), map[string]any{
			"state": "done", "include_children": true, "reason": reason,
		}, "alice", "close-what-keeps-moving")
	}
	refused := send()
	reads.armed.Store(false)
	apitest.CloseCheckRefusal(t, refused, status, code, named)
	for issue, seq := range *held {
		if now := apitest.IssueLastSeq(t, rig.Database, issue); now != seq {
			t.Errorf("the refused close moved the last event of %s from %d to %d", issue, seq, now)
		}
	}
	apitest.CloseCheckStatus(t, rig.Database, named, "in_progress", false)
	for _, child := range children {
		apitest.CloseCheckStatus(t, rig.Database, child, "todo", false)
	}
	if messages := apitest.CountRows(t, rig.Database, `select count(*) from messages where issue_key = $1`, named); messages != 0 {
		t.Errorf("the refused close stored %d reason messages, want none", messages)
	}
	requireIssueStateAnswer(t, send(), named, "done")
	for _, issue := range append(children, named) {
		apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
	}
	requireIssueStateReason(t, rig.Database, named, reason, "alice")
}

func TestIssueStateReasonedCloseRemainsTheHistoricalFinalSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	settle := func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	}
	apitest.CreateTestProject(t, handler, "HIST")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "HIST", "title": "A reasoned close at a cut"})
	settle()
	answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Keep the final closed snapshot."}, "alice"), issue.Key, "done")
	settle()
	cut := apitest.DatabaseCut(t, database)
	apitest.RequireTaken(t, "reopen after the cut", apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "todo"}, "alice"), http.StatusOK)
	settle()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, "alice")
	apitest.RequireTaken(t, "read the reasoned close at its cut", read, http.StatusOK)
	historical := apitest.DecodeBody[model.Issue](t, read)
	if historical.Status != "done" || historical.ClosedAt == nil || answer.Issue.ClosedAt == nil ||
		!historical.ClosedAt.Equal(*answer.Issue.ClosedAt) || historical.LastSeq != answer.Issue.LastSeq {
		t.Fatalf("historical snapshot = %+v, want the final closed answer %+v", historical, answer.Issue)
	}
}

func TestIssueStateCloseDefersARealUnloadableDocument(t *testing.T) {
	t.Parallel()
	fixture := newRepairFixtureSettlingAfter(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, fixture.Handler, "TEST", "Atomic close beside unreadable history", "Context\n")
	uploaded := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.md", "content": "Notes\n"}, "alice")
	apitest.RequireTaken(t, "upload the document whose history will not load", uploaded, http.StatusCreated)
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	ask := apitest.CreateSessionAsk(t, fixture.Handler, issue.Key, "Withdraw this stored ask beside the failed document?")
	if corrupted := testserver.MakeDocumentUnloadable(t, fixture, document); corrupted != 1 {
		t.Fatalf("the uploaded document holds %d updates, want one genuinely corrupted update", corrupted)
	}
	answer := requireIssueStateAnswer(t, apitest.DispatchRequest(t, fixture.Handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "The unreadable document is left to the close sweep."}, "alice"), issue.Key, "done")
	if len(answer.Changed) != 1 {
		t.Fatalf("close with real fallback answered changes %+v, want the named close", answer.Changed)
	}
	testserver.RequireWithdrawn(t, fixture.Handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	requireIssueStateReason(t, fixture.Database, issue.Key, "The unreadable document is left to the close sweep.", "alice")
}

func TestIssueStateCloseWithdrawsPendingBlocksFromAnotherProcess(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	other := otherProcessHandler(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "PEER", "Pending edits made on two processes", "Context\n")
	for _, edit := range []struct {
		through http.Handler
		text    string
	}{
		{handler, ":::ask{#peer-state urgency=\"high\" multiple=\"false\"}\nMay the other process close this?\n:::\n"},
		{other, "A second process wrote this paragraph.\n"},
	} {
		apitest.RequireTaken(t, "write through the document's process", apitest.SessionRequest(t, edit.through, http.MethodPost,
			"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": edit.text}},
			}), http.StatusOK)
	}
	if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-state"); id != "" {
		t.Fatalf("the unsettled two-process block already has ask %s", id)
	}
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Close both processes' pending edits together."}, "alice"), issue.Key, "done")
	id := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-state")
	if ask := testserver.ReadBlockAsk(t, handler, id); ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("two-process pending ask credited %+v, want its original session", ask.Author)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#peer-state state="resolved"`,
		"A second process wrote this paragraph.")
}

func TestIssueStateCloseRepairsRepeatedBlockIDsBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "REPT", "A pending repeated decision", apitest.CloseDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	original := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	originalAuthor := testserver.ReadBlockAsk(t, handler, original).Author
	pasted, err := pmdoc.Parse(pastedCloseDecision)
	if err != nil {
		t.Fatal(err)
	}
	peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, pasted.Children...)
		return nil
	})
	peer.Barrier(t)
	if got := strings.Count(apitest.LiveTree(t, documents, issue.PrimaryArtifactID), "#close-decision "); got != 2 {
		t.Fatalf("pending document has %d repeated block IDs, want two", got)
	}
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Both decisions are withdrawn together."}, "bob"), issue.Key, "done")
	copied := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
	for _, id := range []string{original, copied.ID} {
		testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	}
	if ask := testserver.ReadBlockAsk(t, handler, original); !ask.Author.SameAs(originalAuthor) {
		t.Errorf("original ask author = %+v, want %+v", ask.Author, originalAuthor)
	}
	if copied.Author.Kind != "user" || copied.Author.ID != "alice" {
		t.Errorf("pasted ask author = %+v, want the browser's alice", copied.Author)
	}
	if actor := apitest.LatestAskEventActor(t, database, copied.ID, "ask.opened"); !actor.SameAs(copied.Author) {
		t.Errorf("pasted opening actor = %+v, want %+v", actor, copied.Author)
	}
	if opens, resolutions := apitest.AskEventCount(t, database, copied.ID, "ask.opened"), apitest.AskEventCount(t, database, copied.ID, "ask.resolved"); opens != 1 || resolutions != 1 {
		t.Errorf("pasted ask has %d openings/%d resolutions, want 1/1", opens, resolutions)
	}
	live := apitest.LiveTree(t, documents, issue.PrimaryArtifactID)
	_, version := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID)
	for where, text := range map[string]string{"live tree": live, "newest version": version} {
		if got := strings.Count(text, ":::ask{"); got != 2 {
			t.Errorf("the %s of the closed document holds %d ask blocks, want the original and the pasted one:\n%s", where, got, text)
		}
	}
	for _, block := range []string{"close-decision", *copied.BlockID} {
		apitest.AskDirective(t, version, block)
		if line := apitest.AskDirective(t, live, block); !strings.Contains(line, `state="resolved"`) {
			t.Errorf("block %s in the live tree of the closed document reads %s, want it resolved", block, line)
		}
	}
}

func typeBlocks(t *testing.T, documents *docs.Service, artifactID, markdown string, stamped bool) {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !stamped {
		for _, block := range typed.Children {
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}
	}
	peer := apitest.ConnectBrowserPeer(t, documents, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, typed.Children...)
		return nil
	})
	peer.Barrier(t)
}

func TestIssueStateCloseSettlesTypedBlocksThatHaveNoIDYet(t *testing.T) {
	t.Parallel()
	const decision = ":::ask{urgency=\"med\" multiple=\"false\"}\nIs this decision kept?\n:::\n"
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	parent := apitest.CreateInteractionIssue(t, handler, "BARE", "Blocks typed just before the close", "Context\n")
	filed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "BARE", "title": "A child closed with it", "spec": "Context\n", "parent": parent.Key, "force": true}, "alice")
	apitest.RequireTaken(t, "file the child", filed, http.StatusCreated)
	child := apitest.DecodeBody[model.Issue](t, filed)
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent.Key+"/artifacts",
		map[string]string{"name": "plan.md", "content": "# Plan\n"}, "alice")
	apitest.RequireTaken(t, "upload the plan", uploaded, http.StatusCreated)
	plan := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	typeBlocks(t, documents, parent.PrimaryArtifactID, decision, false)
	typeBlocks(t, documents, plan, ":::plan_task{steps=\"implementer\"}\nBuild it.\n:::\n", false)
	typeBlocks(t, documents, child.PrimaryArtifactID, decision, false)

	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(parent.Key), map[string]any{
		"state": "done", "include_children": true, "reason": "The typed decisions are withdrawn with the close.",
	}, "bob"), parent.Key, "done")

	apitest.RequireLiveText(t, handler, plan, ":::plan_task{#", "Build it.")
	for key, document := range map[string]string{parent.Key: parent.PrimaryArtifactID, child.Key: child.PrimaryArtifactID} {
		apitest.RequireLiveText(t, handler, document, "Is this decision kept?", `state="resolved"`)
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1 and block_id is not null`, key).Scan(&id); err != nil {
			t.Fatalf("read the decision typed in %s: %v", key, err)
		}
		if ask := testserver.ReadBlockAsk(t, handler, id); ask.Author.Kind != "user" || ask.Author.ID != "alice" {
			t.Errorf("the author of %s's typed decision = %+v, want the browser's alice", key, ask.Author)
		}
		testserver.RequireWithdrawn(t, handler, key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
		requireAskEventsNameDocument(t, database, id, document)
	}
}

func requireAskEventsNameDocument(t *testing.T, database *store.Store, ask, document string) {
	t.Helper()
	var resolved, unnamed int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where type = 'ask.resolved'),
			count(*) filter (where payload->'block_artifact'->>'id' is distinct from $2)
		from events where type like 'ask.%' and payload->>'id' = $1`, ask, document).Scan(&resolved, &unnamed); err != nil {
		t.Fatalf("read the events of ask %s: %v", ask, err)
	}
	if resolved != 1 || unnamed != 0 {
		t.Errorf("ask %s has %d ask.resolved events, and %d of its events do not name its document %s", ask, resolved, unnamed, document)
	}
}

func TestIssueStateCloseSharesMatchingPendingSiblingAsks(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "SIB", "Two pending matching blocks", "Context\n")
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "sibling.md", "content": "Sibling context\n", "actor": apitest.SessionActor()})
	apitest.RequireTaken(t, "create the sibling document", uploaded, http.StatusCreated)
	sibling := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	const block = ":::ask{#same-pending urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	for _, document := range []string{issue.PrimaryArtifactID, sibling} {
		apitest.RequireTaken(t, "append the matching pending block", apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+document+"/edits", map[string]any{
				"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": block}},
			}), http.StatusOK)
	}
	if count := apitest.IssueAskCount(t, database, issue.Key); count != 0 {
		t.Fatalf("pending siblings already have %d asks, want none", count)
	}
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "One pending question, two copies."}, "alice"), issue.Key, "done")
	if count := apitest.IssueAskCount(t, database, issue.Key); count != 1 {
		t.Fatalf("matching siblings opened %d asks, want one", count)
	}
	var id, source string
	if err := database.Pool.QueryRow(t.Context(), `select id::text, block_artifact_id::text from asks where issue_key = $1`, issue.Key).Scan(&id, &source); err != nil {
		t.Fatal(err)
	}
	ask := testserver.ReadBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Errorf("shared question author = %+v, want the original session", ask.Author)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	for _, document := range []string{issue.PrimaryArtifactID, sibling} {
		line := apitest.AskDirective(t, apitest.LiveTree(t, documents, document), "same-pending")
		if !strings.Contains(line, `state="resolved"`) || document != source && !strings.Contains(line, `copied_from="`+id+`"`) {
			t.Errorf("sibling %s live tree: %s, want a withdrawn block sharing %s", document, line, id)
		}
		wantAgent := `#same-pending state="resolved"`
		if document != source {
			wantAgent += ` copied_from="` + id + `"`
		}
		if text := apitest.AgentText(t, handler, document); !strings.Contains(text, wantAgent) {
			t.Errorf("sibling %s agent text:\n%s\nwant %s", document, text, wantAgent)
		}
	}
	if opens, resolutions := apitest.AskEventCount(t, database, id, "ask.opened"), apitest.AskEventCount(t, database, id, "ask.resolved"); opens != 1 || resolutions != 1 {
		t.Errorf("shared question has %d openings/%d resolutions, want 1/1", opens, resolutions)
	}
}

func TestIssueStateCloseMergesRewordingAndRetractionBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	const kept = ":::ask{#kept urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"
	const gone = ":::ask{#gone urgency=\"med\" multiple=\"false\"}\nKeep this?\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "WORD", "Pending reword and removal", kept+"\n"+gone)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	keptID := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "kept")
	goneID := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "gone")
	originalAuthor := testserver.ReadBlockAsk(t, handler, keptID).Author
	apitest.ReplaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "Ship it?", "Ship it tomorrow?")
	apitest.RemoveBlockAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "gone")
	if ask := testserver.ReadBlockAsk(t, handler, keptID); ask.Question != "Ship it?" {
		t.Fatalf("pending reword is already indexed: %+v", ask)
	}
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Withdraw only the question still present."}, "bob"), issue.Key, "done")
	ask := testserver.ReadBlockAsk(t, handler, keptID)
	if ask.Question != "Ship it tomorrow?" || !ask.Author.SameAs(originalAuthor) {
		t.Errorf("withdrawn reword = %+v, want the reworded original ask by %+v", ask, originalAuthor)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, keptID, model.Actor{Kind: "user", ID: "bob", Proven: true})
	requireAskEventsNameDocument(t, database, keptID, issue.PrimaryArtifactID)
	if actor := apitest.LatestAskEventActor(t, database, keptID, "ask.edited"); actor.Kind != "user" || actor.ID != "alice" {
		t.Errorf("pending reword credited %+v, want the browser editor", actor)
	}
	removed := testserver.ReadBlockAsk(t, handler, goneID)
	if removed.State != "resolved" || removed.Resolution == nil || removed.Resolution.Kind != "retracted" ||
		removed.Resolution.Actor.Kind != "system" || removed.Resolution.Actor.ID != "document-settlement" {
		t.Fatalf("removed question = %+v, want settlement retraction, not close withdrawal", removed)
	}
	if count := apitest.AskEventCount(t, database, goneID, "ask.resolved"); count != 1 {
		t.Errorf("removed question resolved %d times, want its retraction alone", count)
	}
}

func TestIssueStateCloseCarriesTheApprovalRequestThatItsSettlementMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, text, state, last string }{
		{"the approved text comes back", "behind a flag.", "answered", "ask.answered 3"},
		{"another text", "behind a flag and a switch.", "resolved", "ask.resolved 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Close over an approval request", apitest.RestoreSpec)
			apitest.SettleIssue(t, documents, issue.Key)
			apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
			apitest.ReplaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "behind a flag.", "behind a flag and a canary.")
			apitest.SettleIssue(t, documents, issue.Key)
			request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
			apitest.ReplaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "behind a flag and a canary.", row.text)
			if open := testserver.ReadBlockAsk(t, handler, request.ID); open.State != "open" || open.Approval.Version != 2 {
				t.Fatalf("the request before the close = %+v, want it open at version 2", open)
			}
			requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
				map[string]any{"state": "done", "reason": "Closed over an unsettled edit."}, "bob"), issue.Key, "done")
			ask := testserver.ReadBlockAsk(t, handler, request.ID)
			if ask.State != row.state || ask.Approval.Version != 3 || (ask.Answer != nil) == (ask.Resolution != nil) {
				t.Errorf("the request after the close = %+v, want it %s at version 3", ask, row.state)
			}
			var last string
			if err := database.Pool.QueryRow(t.Context(), `
				select type || ' ' || (payload #>> '{approval,version}') from events
				where payload->>'id' = $1 and type like 'ask.%' order by seq desc limit 1
			`, request.ID).Scan(&last); err != nil {
				t.Fatal(err)
			}
			if last != row.last {
				t.Errorf("the request's last event is %q, want %q", last, row.last)
			}
		})
	}
}

func TestIssueStateCloseWithholdsAnswerWordsFromCopies(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "MIX", "Copies of a long answer", apitest.CloseDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	source := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	block := strings.TrimPrefix(apitest.CloseDecision, "Context\n\n")
	var copies []string
	for _, upload := range []struct{ name, content string }{
		{"roomy.md", "Notes\n\n" + block},
		{"crowded.md", strings.Repeat("word ", (pmdoc.MaxDocumentBytes-apitest.AnswerRoomHeadroom)/len("word ")) + "\n\n" + block},
	} {
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": upload.name, "content": upload.content, "actor": apitest.SessionActor()})
		apitest.RequireTaken(t, "upload the matching copy", uploaded, http.StatusCreated)
		copies = append(copies, apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, uploaded).Artifact.ID)
	}
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	for _, document := range copies {
		if line := apitest.AskDirective(t, apitest.LiveTree(t, documents, document), "close-decision"); !strings.Contains(line, `copied_from="`+source+`"`) {
			t.Fatalf("fixture copy on %s does not share source %s: %s", document, source, line)
		}
	}
	words := apitest.BoundedAnswer()
	apitest.RequireTaken(t, "answer the shared question", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/asks/"+source+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": words, "expected_edited_at": nil,
		}, "alice"), http.StatusOK)
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Keep the answered copies within their document limits."}, "bob"), issue.Key, "done")
	for _, document := range copies {
		_, version := testserver.DocumentTexts(t, handler, document)
		for where, text := range map[string]string{"live tree": apitest.LiveTree(t, documents, document), "newest version": version} {
			line := apitest.AskDirective(t, text, "close-decision")
			if !strings.Contains(line, `state="answered" answered_by="alice" answered_at="`) ||
				strings.Contains(line, "answer=") || strings.Contains(line, "selected=") {
				t.Errorf("the %s of the copy on %s reads %.300s after the close, want who answered and when, without words or choices", where, document, line)
			}
			if len(text) > pmdoc.MaxDocumentBytes {
				t.Errorf("the %s of the closed copy on %s has %d bytes, past the %d document bound", where, document, len(text), pmdoc.MaxDocumentBytes)
			}
		}
	}
	if ask := testserver.ReadBlockAsk(t, handler, source); ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != words {
		t.Fatalf("closing changed the source answer: %+v", ask)
	}
	if count := apitest.AskEventCount(t, database, source, "ask.resolved"); count != 0 {
		t.Errorf("closing withdrew the answered source %d times", count)
	}
}

func TestIssueStateCloseSweepsABrowserBlockWrittenAfterPreparation(t *testing.T) {
	t.Parallel()
	wrapper := &peerInsertDocs{}
	var documents *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: apitest.PastTheRun})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	issue := apitest.CreateInteractionIssue(t, handler, "LATE", "A browser writes after the private fork", apitest.CloseDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	original := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	author := testserver.ReadBlockAsk(t, handler, original).Author
	peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	wrapper.insert = func() {
		peer.AppendParagraph(t, ":::ask{#late-state urgency=\"low\" multiple=\"false\" state=\"open\"}\nWritten during the atomic close?\n:::\n")
		apitest.WaitForLiveText(t, documents, issue.PrimaryArtifactID, `#late-state urgency="low" multiple="false" state="open"}`)
	}
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "The browser's later block belongs to the close sweep."}, "bob"), issue.Key, "done")
	testserver.RequireWithdrawn(t, handler, issue.Key, original, model.Actor{Kind: "user", ID: "bob", Proven: true})
	if ask := testserver.ReadBlockAsk(t, handler, original); !ask.Author.SameAs(author) {
		t.Errorf("close replaced original author %+v with %+v", author, ask.Author)
	}
	requireLiveTree(t, documents, issue.PrimaryArtifactID,
		`#close-decision urgency="med" multiple="false" state="resolved"`, `#late-state urgency="low" multiple="false"}`)
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`, `#late-state state="resolved"`)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-state"); id != "" {
		t.Fatalf("the browser's after-fork block opened ask %s on a closed issue", id)
	}
	if _, version := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID); !apitest.Contains(
		`#close-decision urgency="med" multiple="false" state="resolved"`,
		`#late-state urgency="low" multiple="false"}`,
	)(version) {
		t.Fatalf("the closed issue's newest version reads:\n%s\nwant the spec's ask block resolved and the browser's with no state", version)
	}
}

func TestIssueStateLocksInheritedDescendantsAndReopenedAncestorsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopen=%t", reopen), func(t *testing.T) {
			rig := newStatusChangeRig(t, true)
			root := rig.File(t, "The event owner held by another writer", "in_progress", "")
			child := rig.File(t, "The named or detached child", "todo", root)
			leaf := rig.File(t, "The inheriting descendant", "todo", child)
			target, held := root, leaf
			body := map[string]any{"state": "done", "unlink_children": true, "reason": "Lock the whole plan first."}
			if reopen {
				apitest.RequireTaken(t, "close the tree", rig.Send(t, apitest.StatusChangeOf(root,
					map[string]any{"status": "done", "include_children": true})), http.StatusOK)
				target, held = leaf, root
				body = map[string]any{"state": "todo", "reason": "Reopen with every ancestor event owner held."}
			} else {
				apitest.RequireTaken(t, "set inherited priority", rig.Send(t, apitest.PatchOf(root, map[string]any{"priority": 1})), http.StatusOK)
			}
			rig.Quiet(t)
			handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
			holder, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(held)); err != nil {
				t.Fatal(err)
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer <- apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(target), body, "alice")
			}()
			if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, answer); answered {
				t.Fatalf("state request answered while the plan's owner was held: %d %s", early.Code, early.Body)
			}
			if apitest.HoldsTransactionID(t, holder, pid) {
				t.Fatal("the atomic state request wrote before acquiring its complete owner-lock union")
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			status := "done"
			if reopen {
				status = "todo"
			}
			requireIssueStateAnswer(t, testwait.Receive(t, "the atomic request after releasing the plan's owner", answer), target, status)
		})
	}
}
