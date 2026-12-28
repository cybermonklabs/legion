package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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

func issueStatePath(key string) string {
	return "/api/v2/issues/" + key + "/state"
}

func requireIssueStateAnswer(t *testing.T, response *httptest.ResponseRecorder, key, status string) statusChangeAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("PUT issue state: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answer := decodeBody[statusChangeAnswer](t, response)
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
			issue := rig.file(t, "One atomic state and reason", "in_progress", "")
			key := fmt.Sprintf("atomic-state-retry-%t", recovery)
			body := map[string]any{"state": "done", "reason": "Finished.\r\nThe check passed."}
			first := keyedRequest(t, rig.handler, http.MethodPut, issueStatePath(issue), body, "alice", key)
			answer := requireIssueStateAnswer(t, first, issue, "done")
			if replayed(first) || len(answer.Changed) != 1 || answer.Changed[0].Issue == nil {
				t.Fatalf("first state answer = %s, replayed %t; want one completed change", first.Body.String(), replayed(first))
			}
			requireIssueStateReason(t, rig.database, issue, "Finished.\nThe check passed.", "alice")
			if recovery {
				loseAnswer(t, rig.database, key)
				lapseRequestKeyLease(t, &keyedRig{database: rig.database}, key)
			}
			for range 2 {
				repeat := keyedRequest(t, rig.handler, http.MethodPut, issueStatePath(issue), body, "alice", key)
				got := requireIssueStateAnswer(t, repeat, issue, "done")
				if !replayed(repeat) || !reflect.DeepEqual(got, answer) {
					t.Fatalf("repeat = %s, replayed %t; want the original completed answer %s", repeat.Body.String(), replayed(repeat), first.Body.String())
				}
				if echo := repeat.Header().Get(contracts.IdempotencyKeyHeader); echo != key {
					t.Errorf("repeat echoes %q, want %q", echo, key)
				}
			}
			requireIssueStateReason(t, rig.database, issue, "Finished.\nThe check passed.", "alice")
			if closes := issueEventCount(t, rig.database, issue, "issue.closed"); closes != 1 {
				t.Errorf("state retry closed %s %d times, want once", issue, closes)
			}
			if answer.Issue.LastSeq != issueLastSeq(t, rig.database, issue) || answer.Changed[0].Issue.LastSeq != answer.Issue.LastSeq {
				t.Errorf("completed answer sequences = %d/%d, final row = %d", answer.Issue.LastSeq, answer.Changed[0].Issue.LastSeq, issueLastSeq(t, rig.database, issue))
			}
		})
	}

	t.Run("only the latest status setter owns the whole request no-op", func(t *testing.T) {
		issue := rig.file(t, "The status setter is not the title editor", "in_progress", "")
		requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(issue),
			map[string]any{"state": "backlog", "reason": "Wait for the dependency."}, "alice"), issue, "backlog")
		requireTaken(t, "another person edits only the title", dispatchRequest(t, rig.handler, http.MethodPatch,
			"/api/v2/issues/"+issue, map[string]any{"title": "A title by another person"}, "bob"), http.StatusOK)
		before := rig.quiet(t)
		for _, dryRun := range []bool{false, true} {
			answer := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(issue), map[string]any{
				"state": "backlog", "reason": "This different reason must not be posted.", "dry_run": dryRun,
				"expected_sequence": issueLastSeq(t, rig.database, issue),
			}, "alice"), issue, "backlog")
			if len(answer.Changed) != 0 {
				t.Errorf("the setter's same-state request reports changes: %+v", answer.Changed)
			}
			assertUnchanged(t, "the setter's same-state PUT", before, databaseFingerprint(t, rig.database))
		}
		stale := dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(issue), map[string]any{
			"state": "backlog", "reason": "Still fenced.", "expected_sequence": -1,
		}, "alice")
		if code, _ := refusalOf(t, stale); stale.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
			t.Fatalf("stale no-op: %d %s, want 409 ISSUE_CHANGED", stale.Code, stale.Body.String())
		}
		assertUnchanged(t, "the stale same-state PUT", before, databaseFingerprint(t, rig.database))
		other := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(issue),
			map[string]any{"state": "backlog"}, "bob"), issue, "backlog")
		if len(other.Changed) != 1 {
			t.Fatalf("a title editor who did not set the state got the setter's no-op: %+v", other)
		}
	})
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
			named := rig.file(t, "A refused atomic close", "in_progress", "")
			child := rig.file(t, "A child the refusal must leave alone", "todo", named)
			createSessionAsk(t, rig.handler, named, "Keep this open on a refusal?")
			before := rig.quiet(t)
			body := withMembers(map[string]any{"state": "done", "reason": "Must not escape a refused close."}, row.fields)
			response := dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), body, "alice")
			if code, _ := refusalOf(t, response); response.Code != row.status || code != row.code {
				t.Fatalf("%s: %d %s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
			}
			assertUnchanged(t, row.name, before, databaseFingerprint(t, rig.database))
			rig.requireIssue(t, named, "in_progress", "")
			rig.requireIssue(t, child, "todo", named)
		})
	}

	t.Run("a real child authority refusal leaves the allowed named step untouched", func(t *testing.T) {
		rig := childStatusRig(t)
		root := rig.issue(t, []string{"legion"}, "", "triage")
		child := rig.issue(t, nil, root, "triage")
		rig.publishRoles(t, root, architectOf(childStatusArchitect))
		for _, row := range []struct{ state, session, reason string }{
			{"todo", "ses-not-the-managing-architect", "architect"},
			{"done", childStatusArchitect, "done"},
		} {
			t.Run(row.state, func(t *testing.T) {
				caller := rig.provenSession(t, row.session)
				requireTaken(t, "warm the refusing credential's identity", caller.send(t, http.MethodGet,
					"/api/v2/issues/"+root, nil), http.StatusOK)
				awaitBackgroundWrites(t, rig.served)
				before := databaseFingerprint(t, rig.database)
				response := caller.send(t, http.MethodPut, issueStatePath(root), map[string]any{
					"state": row.state, "include_children": true, "reason": "A refused authority plan.",
				})
				if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" {
					t.Fatalf("state authority refusal: %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", response.Code, response.Body.String())
				}
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", row.reason)
				awaitBackgroundWrites(t, rig.served)
				after := databaseFingerprint(t, rig.database)
				delete(before, "dpop_proofs")
				delete(after, "dpop_proofs")
				assertUnchanged(t, "a refused state authority plan", before, after)
				(ruleRig{database: rig.database}).requireIssue(t, root, "triage", "")
				(ruleRig{database: rig.database}).requireIssue(t, child, "triage", root)
			})
		}
	})

	t.Run("late write failure rolls back earlier children and comments", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.file(t, "The last close fails", "in_progress", "")
		child := rig.file(t, "An earlier close must roll back", "todo", named)
		createSessionAsk(t, rig.handler, child, "Withdraw only on a committed close?")
		seedExec(t, rig.database, "a late issue write failure", `
			create function refuse_atomic_named_close() returns trigger language plpgsql as $$
			begin
				if new.key = '`+named+`' and new.status = 'done' then
					raise exception 'the named close failed after its earlier steps';
				end if;
				return new;
			end $$;
			create trigger refuse_atomic_named_close before update on issues
			for each row execute function refuse_atomic_named_close();`)
		before := rig.quiet(t)
		response := dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), map[string]any{
			"state": "done", "reason": "A reason in the failed transaction.", "include_children": true,
		}, "alice")
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("late write failure: %d %s, want 500", response.Code, response.Body.String())
		}
		assertUnchanged(t, "the late failed close", before, databaseFingerprint(t, rig.database))
	})
}

func TestIssueStateOptionsAndPendingEditsAreAtomic(t *testing.T) {
	t.Parallel()
	t.Run("a legal close cascade is judged after every planned move", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.file(t, "Close the whole tree", "in_progress", "")
		child := rig.file(t, "Close the middle", "todo", named)
		leaf := rig.file(t, "Close the leaf", "testing", child)
		done := rig.file(t, "Leave the closed child alone", "done", named)
		closedSeq := issueLastSeq(t, rig.database, done)
		before := rig.quiet(t)
		body := map[string]any{"state": "done", "reason": "The whole tree is finished.", "include_children": true, "include_parent": true, "dry_run": true}
		dry := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), body, "alice"), named, "in_progress")
		assertUnchanged(t, "the atomic cascade dry run", before, databaseFingerprint(t, rig.database))
		if got := changedKeys(dry.Changed); !slices.Equal(got, []string{leaf, child, named}) {
			t.Fatalf("dry-run order = %v, want deepest first %v", got, []string{leaf, child, named})
		}
		body["dry_run"] = false
		answer := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), body, "alice"), named, "done")
		if !slices.Equal(changedKeys(answer.Changed), []string{leaf, child, named}) {
			t.Fatalf("cascade changes = %+v, want leaf, child, named", answer.Changed)
		}
		for _, key := range []string{named, child, leaf} {
			var reasons int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed' and payload->>'reason' = $2`, key, body["reason"]).Scan(&reasons); err != nil || reasons != 1 {
				t.Errorf("%s close carries the reason %d times (%v), want once", key, reasons, err)
			}
		}
		if got := issueLastSeq(t, rig.database, done); got != closedSeq {
			t.Errorf("the already closed child changed sequence from %d to %d", closedSeq, got)
		}
		requireIssueStateReason(t, rig.database, named, "The whole tree is finished.", "alice")
		if comments := storedComments(t, rig.database, named, child, leaf); len(comments) != 3 {
			t.Errorf("cascade comments = %v, want one per option move and the named summary", comments)
		}
	})

	t.Run("unlink recalculates inheriting descendants without reason events", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.file(t, "A priority root", "in_progress", "")
		requireTaken(t, "set the inherited priority", rig.send(t, patchOf(named, map[string]any{"priority": 1})), http.StatusOK)
		child := rig.file(t, "An inheriting child", "todo", named)
		leaf := rig.file(t, "An inheriting grandchild", "todo", child)
		for _, key := range []string{child, leaf} {
			read := readResolved(t, rig.handler, key)
			if read.ResolvedPriority == nil || *read.ResolvedPriority != 1 {
				t.Fatalf("fixture %s did not inherit priority 1: %+v", key, read)
			}
		}
		seq := issueLastSeq(t, rig.database, leaf)
		answer := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), map[string]any{
			"state": "done", "unlink_children": true, "reason": "Finish the parent, not its children.",
		}, "alice"), named, "done")
		if !slices.Equal(changedKeys(answer.Changed), []string{child, named}) {
			t.Fatalf("unlink changes = %+v, want child then parent", answer.Changed)
		}
		rig.requireIssue(t, child, "todo", "")
		rig.requireIssue(t, leaf, "todo", child)
		for _, key := range []string{child, leaf} {
			read := readResolved(t, rig.handler, key)
			if read.ResolvedPriority != nil || read.PriorityFrom != nil {
				t.Errorf("detached %s still inherits priority: %+v", key, read)
			}
			if count := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and payload ? 'reason'`, key); count != 0 {
				t.Errorf("pure unlink/priority events of %s carry %d reasons, want none", key, count)
			}
		}
		if issueLastSeq(t, rig.database, leaf) <= seq {
			t.Error("the grandchild's changed inherited priority has no event")
		}
	})

	t.Run("a same-state request that moves a relative is not a whole-request no-op", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		named := rig.file(t, "Keep the parent's state", "in_progress", "")
		child := rig.file(t, "Move only the child", "backlog", named)
		answer := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), map[string]any{
			"state": "in_progress", "include_children": true, "reason": "Start the child too.",
		}, "alice"), named, "in_progress")
		if !slices.Contains(changedKeys(answer.Changed), child) {
			t.Fatalf("same-state relative plan reports no child change: %+v", answer)
		}
		rig.requireIssue(t, child, "in_progress", named)
		requireIssueStateReason(t, rig.database, named, "Start the child too.", "alice")
	})

	t.Run("reopen restores withdrawn asks and closed ancestors", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		parent := rig.file(t, "Closed ancestor", "in_progress", "")
		child := rig.file(t, "Reopened child", "todo", parent)
		ask := createSessionAsk(t, rig.handler, parent, "Restore this when the ancestor opens?")
		requireTaken(t, "close the tree", rig.send(t, statusChangeOf(parent, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
		answer := requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(child), map[string]any{
			"state": "todo", "reason": "There is more work.", "include_parent": true,
		}, "alice"), child, "todo")
		rig.requireIssue(t, parent, "in_progress", "")
		if got := readBlockAsk(t, rig.handler, ask); got.State != "open" {
			t.Fatalf("reopened ancestor ask = %+v, want open", got)
		}
		if !slices.Contains(changedKeys(answer.Changed), parent) {
			t.Errorf("reopen answer omits the ancestor: %+v", answer.Changed)
		}
	})

	t.Run("one request reopens the named issue alone, and each closed ancestor once", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		top := rig.file(t, "Closed top", "in_progress", "")
		parent := rig.file(t, "Closed parent", "in_progress", top)
		named := rig.file(t, "Reopened issue", "todo", parent)
		child := rig.file(t, "Closed child", "todo", named)
		requireTaken(t, "close the tree", rig.send(t, statusChangeOf(top, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
		before := issueLastSeqs(t, rig.database, top, parent, named, child)
		requireIssueStateAnswer(t, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(named), map[string]any{
			"state": "todo", "reason": "There is more work.", "include_children": true, "include_parent": true,
		}, "alice"), named, "todo")
		for _, row := range []struct {
			key, status, parent string
			moves               int64
		}{{top, "in_progress", "", 1}, {parent, "in_progress", top, 1}, {named, "todo", parent, 1}, {child, "done", named, 0}} {
			rig.requireIssue(t, row.key, row.status, row.parent)
			if moves := countRows(t, rig.database, `
				select count(*) from events where issue_key = $1 and seq > $2 and type = 'issue.updated' and payload->'changed' ? 'status'
			`, row.key, before[row.key]); moves != row.moves {
				t.Errorf("%s moved %d times, want %d", row.key, moves, row.moves)
			}
		}
	})

	t.Run("pending block opening and withdrawal keep the original author", func(t *testing.T) {
		var documents *docs.Service
		handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
			documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
			return documents
		})
		issue := createInteractionIssue(t, handler, "STAT", "A pending decision in the atomic close", "Context\n")
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#state-pending urgency=\"high\" multiple=\"false\"}\nShip the atomic change?\n:::\n"}},
		})
		requireTaken(t, "insert the pending decision", response, http.StatusOK)
		if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "state-pending"); id != "" {
			t.Fatalf("pending block already has ask %s before close", id)
		}
		requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key), map[string]any{
			"state": "done", "reason": "The pending decision is no longer needed.",
		}, "alice"), issue.Key, "done")
		id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "state-pending")
		ask := readBlockAsk(t, handler, id)
		if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
			t.Fatalf("pending ask author = %+v, want its original session", ask.Author)
		}
		requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
		opened := latestAskEventActor(t, database, id, "ask.opened")
		if opened.Kind != "session" || opened.ID != sessionActor()["id"] {
			t.Errorf("ask.opened actor = %+v, want its original session", opened)
		}
		if count := askEventCount(t, database, id, "ask.opened"); count != 1 {
			t.Errorf("pending ask opened %d times, want once", count)
		}
		if count := askEventCount(t, database, id, "ask.resolved"); count != 1 {
			t.Errorf("pending ask resolved %d times, want once", count)
		}
		requireLiveText(t, handler, issue.PrimaryArtifactID, `#state-pending state="resolved"`)
	})

	t.Run("hidden descendants keep the existing visibility policy", func(t *testing.T) {
		rig := newPrivateProjectRig(t, testServerOptions{})
		parent := rig.issue(t, brokerTestProject, "Public atomic parent", nil)
		local := rig.issue(t, brokerTestProject, "Public atomic child", map[string]any{"parent": parent})
		hidden := rig.issue(t, privateTestProject, "Private atomic child", map[string]any{"parent": parent})
		requireTaken(t, "start the visible child", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+local,
			map[string]any{"status": "in_progress"}), http.StatusOK)
		rig.makePrivate(t)
		response := rig.send(t, scopedToken, http.MethodPut, issueStatePath(parent), map[string]any{
			"state": "backlog", "include_children": true, "reason": "Pause visible work.",
		})
		requireIssueStateAnswer(t, response, parent, "backlog")
		if strings.Contains(response.Body.String(), hidden) {
			t.Fatalf("state answer exposes hidden relative %s: %s", hidden, response.Body.String())
		}
		(ruleRig{database: rig.database}).requireIssue(t, local, "backlog", parent)
		(ruleRig{database: rig.database}).requireIssue(t, hidden, model.IssueStatusTriage, parent)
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
		{"a private child reopens its public parent", brokerTestProject, privateTestProject,
			map[string]any{"state": "todo", "reason": reason}, true, 1},
		{"a private child reopens its public parent without a reason", brokerTestProject, privateTestProject,
			map[string]any{"state": "todo"}, true, 1},
		{"a private parent closes its public child", privateTestProject, brokerTestProject,
			map[string]any{"state": "done", "reason": reason, "include_children": true}, false, 2},
		{"a public parent closes its public child", brokerTestProject, brokerTestProject,
			map[string]any{"state": "done", "reason": reason, "include_children": true}, false, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := clocktest.Held()
			rig := newPrivateProjectRig(t, testServerOptions{
				lifetime: t.Context(), clock: held, liveSocketClock: held, parentStatusRuleProjects: []string{brokerTestProject},
			})
			parent := rig.issue(t, row.parent, "Parent of the move", nil)
			child := rig.issue(t, row.child, "Child of the move", map[string]any{"parent": parent})
			named, relative, visible := parent, child, row.parent == brokerTestProject
			if row.namesChild {
				named, relative, visible = child, parent, row.child == brokerTestProject
				for _, key := range []string{child, parent} {
					requireTaken(t, "close "+key, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
				}
			}
			rig.makePrivate(t)
			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
			client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
				servedBy(rig.database).read()
			subscribeEvents(t, client, "events", nil)
			since := eventHead(t, rig.database)
			requireIssueStateAnswer(t, rig.asPerson(t, http.MethodPut, issueStatePath(named), row.body), named, row.body["state"].(string))

			moved := func(event feedEvent) bool {
				return event.ID > since && event.IssueKey != nil && *event.IssueKey == relative &&
					(event.Type == "issue.updated" || event.Type == "issue.closed")
			}
			check := func(reader string, events []feedEvent, sees bool) {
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
			var live []feedEvent
			for len(live) < row.events {
				if _, event := nextEvent(t, client, "events"); moved(event) {
					live = append(live, event)
				}
			}
			check("the live socket", live, visible)
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/issues/" + relative + "/events"
				read := func(response *httptest.ResponseRecorder) []feedEvent {
					t.Helper()
					requireTaken(t, "the relative's events", response, http.StatusOK)
					var rows []feedEvent
					if version == "v1" {
						rows = decodeBody[[]feedEvent](t, response)
					} else {
						rows = decodeBody[struct{ Items []feedEvent }](t, response).Items
					}
					return slices.DeleteFunc(rows, func(event feedEvent) bool { return !moved(event) })
				}
				check("a reader of both issues on "+version, read(rig.asPerson(t, http.MethodGet, path, nil)), true)
				check("a reader of the relative on "+version, read(rig.send(t, scopedToken, http.MethodGet, path, nil)), visible)
			}
		})
	}
}

func TestIssueStateWaitsForTheDependencyLockOnlyToUnlinkOrCloseUnderTheRule(t *testing.T) {
	t.Parallel()
	const free = "FREE"
	rig := newRuleRig(t, true)
	createTestProject(t, rig.handler, free)
	closed := rig.file(t, "Closed parent", "in_progress", "")
	reopened := rig.file(t, "Closed child", "todo", closed)
	requireTaken(t, "close the tree", rig.send(t, statusChangeOf(closed, map[string]any{"status": "done", "include_children": true})), http.StatusOK)
	unlinking := func() string {
		parent := rig.fileIn(t, free, "Parent that lets its child go", "in_progress", "")
		rig.fileIn(t, free, "Child let go", "todo", parent)
		return parent
	}
	type write struct {
		name, issue string
		body        map[string]any
	}
	unlink := map[string]any{"state": "done", "unlink_children": true}
	apart := []write{
		{"a move", rig.file(t, "Moved", "todo", ""), map[string]any{"state": "in_progress"}},
		{"a reopen with its parent", reopened, map[string]any{"state": "todo"}},
		{"a close outside the rule", rig.fileIn(t, free, "Closed freely", "todo", ""), map[string]any{"state": "done"}},
		{"a dry run of a close under the rule", rig.file(t, "Close tried", "todo", ""), map[string]any{"state": "done", "dry_run": true}},
		{"a dry run of an unlink", unlinking(), map[string]any{"state": "done", "unlink_children": true, "dry_run": true}},
	}
	waiting := []write{
		{"a close under the rule", rig.file(t, "Closed under the rule", "todo", ""), map[string]any{"state": "done"}},
		{"an unlink", unlinking(), unlink},
	}
	hold := func() pgx.Tx {
		t.Helper()
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if err := lockDeploymentIssueDependencies(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	send := func(put write) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(put.issue), put.body, "alice")
		}()
		return answered
	}
	held := hold()
	for _, put := range apart {
		requireTaken(t, put.name, awaitAnswer(t, send(put), put.name+" beside another write's dependency lock"), http.StatusOK)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, put := range waiting {
		held := hold()
		answered := send(put)
		awaitLockWaiters(t, rig.database, 1)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireTaken(t, put.name, awaitAnswer(t, answered, put.name), http.StatusOK)
	}
}

func TestIssueStateIsJudgedByTheProvenSessionsSettingItWaitsFor(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"backlog", "done"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			serving := unlistedProject.serving
			serving.settle = time.Hour
			rig := newLegionStatusRigOn(t, serving)
			tree := rig.managedTree(t, workingChild)
			architect := unprovenArchitect(rig).as
			before := childStatusSnapshotOf(t, rig, tree.keys()...)
			setting, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = setting.Rollback(context.Background()) })
			if err := lockProvenSessions(t.Context(), setting, brokerTestProject); err != nil {
				t.Fatal(err)
			}
			if _, err := setting.Exec(t.Context(), `update projects set proven_sessions = true where key = $1`, brokerTestProject); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- architect.send(t, http.MethodPut, issueStatePath(tree.child), map[string]any{"state": state})
			}()
			awaitLockWaiters(t, rig.database, 1)
			if err := setting.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireChildStatusRefusal(t, awaitAnswer(t, answered, "the "+state+" once the setting is on"),
				"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
			requireChildStatusUnchanged(t, rig, before, tree.keys()...)
		})
	}
}

func TestIssueStateCloseTakesTheDeploymentLockOnce(t *testing.T) {
	t.Parallel()
	statements := &statementCounter{}
	handler, database, deps := newTestServer(t, testServerOptions{
		documentClock: clocktest.Held(), parentStatusRuleProjects: []string{ruleProject}, tracer: statements,
	})
	createTestProject(t, handler, ruleProject)
	rig := ruleRig{handler: handler, database: database, deps: deps}
	blocked := rig.file(t, "Parent of open work", "in_progress", "")
	rig.file(t, "Open work", "todo", blocked)
	for _, put := range []struct {
		name, issue string
		status      int
	}{
		{"a close", rig.file(t, "Finished work", "in_progress", ""), http.StatusOK},
		{"a close that an open child refuses", blocked, http.StatusConflict},
	} {
		since := statements.mark()
		requireTaken(t, put.name, dispatchRequest(t, handler, http.MethodPut, issueStatePath(put.issue),
			map[string]any{"state": "done"}, "alice"), put.status)
		if taken := statements.containing(since, "dispatch-issue-dependencies-deployment"); taken != 1 {
			t.Errorf("%s took the lock that closes of every project wait on %d times, want once", put.name, taken)
		}
	}
}

func changedKeys(changed []statusChangeEntry) []string {
	keys := make([]string, 0, len(changed))
	for _, entry := range changed {
		keys = append(keys, entry.Key)
	}
	return keys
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
				issue := rig.file(t, "One status move in the event stream", beforeStatus, "")
				beforeSeq := issueLastSeq(t, rig.database, issue)
				published, unsubscribe := rig.deps.Events.Subscribe()
				defer unsubscribe()
				body := map[string]any{"state": status}
				if reasoned {
					body["reason"] = reason
				}
				response := dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(issue), body, "alice")
				answer := requireIssueStateAnswer(t, response, issue, status)
				rows, err := rig.database.Pool.Query(t.Context(), `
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
						if !sameJSON(t, raw, stored) {
							t.Errorf("published event %d differs from its stored payload: %s", event.seq, raw)
						}
						break
					}
				}
				if moves != 1 {
					t.Errorf("event pair reports %d status moves, want one", moves)
				}
				if final := issueLastSeq(t, rig.database, issue); answer.Issue.LastSeq != final || len(answer.Changed) != 1 || answer.Changed[0].Issue == nil || answer.Changed[0].Issue.LastSeq != final {
					t.Errorf("response did not retain the final per-issue sequence %d: %+v", final, answer)
				}
			})
		}
	}
}

func TestIssueStatePendingPreparationRollsBackOnWriteAndReadbackFailure(t *testing.T) {
	t.Parallel()
	for _, readback := range []bool{false, true} {
		t.Run(fmt.Sprintf("readback=%t", readback), func(t *testing.T) {
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			documents := deps.Docs.(*docs.Service)
			issue := createInteractionIssue(t, handler, "ROLL", "A pending close that must roll back", "Context\n")
			requireTaken(t, "insert the pending block", sessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"actor": sessionActor(),
					"ops": []map[string]string{{"op": "insert", "after": "end",
						"markdown": ":::ask{#rollback-state urgency=\"med\" multiple=\"false\"}\nMay the pending close commit?\n:::\n"}},
				}), http.StatusOK)
			if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state"); id != "" {
				t.Fatalf("pending block already has ask %s before the close", id)
			}
			live := liveTree(t, documents, issue.PrimaryArtifactID)
			versions := versionHashes(t, database, issue.PrimaryArtifactID)
			author, recorded := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state")
			if !recorded || author.Kind != "session" || author.ID != sessionActor()["id"] {
				t.Fatalf("pending author = %+v, recorded %t; want the original editing session", author, recorded)
			}
			trigger := "atomic_state_write_failure"
			if readback {
				trigger = "atomic_state_readback_failure"
				seedExec(t, database, "a trigger leaving the closed issue unreadable", `
					create function atomic_state_readback_failure() returns trigger language plpgsql as $$
					begin
						if new.status = 'done' and new.created_by <> '[]'::jsonb then
							update issues set created_by = '[]'::jsonb where key = new.key;
						end if;
						return null;
					end $$;
					create trigger atomic_state_readback_failure after update on issues
					for each row execute function atomic_state_readback_failure();`)
			} else {
				seedExec(t, database, "a trigger refusing the reason message", `
					create function atomic_state_write_failure() returns trigger language plpgsql as $$
					begin raise exception 'the reason cannot be inserted'; end $$;
					create trigger atomic_state_write_failure before insert on messages
					for each row execute function atomic_state_write_failure();`)
			}
			awaitBackgroundWrites(t, served)
			before := databaseFingerprint(t, database)
			body := map[string]any{"state": "done", "reason": "Commit this only with its pending decision."}
			response := dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key), body, "alice")
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("the close with readback=%t: %d %s, want 500", readback, response.Code, response.Body.String())
			}
			assertUnchanged(t, "the pending close's failed transaction", before, databaseFingerprint(t, database))
			if after := liveTree(t, documents, issue.PrimaryArtifactID); after != live {
				t.Errorf("the refused close changed the live document from %q to %q", live, after)
			}
			if after := versionHashes(t, database, issue.PrimaryArtifactID); !slices.Equal(after, versions) {
				t.Errorf("the refused close changed versions from %v to %v", versions, after)
			}
			if after, kept := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state"); !kept || !reflect.DeepEqual(after, author) {
				t.Errorf("the refused close consumed the original author: %+v, recorded %t", after, kept)
			}
			table := "messages"
			if readback {
				table = "issues"
			}
			seedExec(t, database, "remove the failure trigger", "drop trigger "+trigger+" on "+table)
			requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key), body, "alice"), issue.Key, "done")
			id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state")
			if ask := readBlockAsk(t, handler, id); !ask.Author.SameAs(author) {
				t.Errorf("the retry's ask author = %+v, want %+v", ask.Author, author)
			}
			requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
			requireIssueStateReason(t, database, issue.Key, body["reason"].(string), "alice")
		})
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
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.settle, options.browserPeers = time.Hour, true
	rig := newLegionStatusRigOn(t, options)
	documents := rig.deps.Docs.(*docs.Service)
	parent := rig.issue(t, []string{repoLabelPrefix + closeCheckRepo}, "", "in_progress")
	child := rig.issue(t, nil, parent, "todo")
	sibling := rig.issue(t, nil, parent, "todo")
	initial := ciCheckBlock("k1", ciCheckOrdinary)
	closeCheckDocument(t, rig.handler, child, initial)
	head := closeCheckStoredMerge(t, rig.database, child)
	closeCheckResult(t, rig.handler, child, "k1", "pass", head)
	settleIssue(t, documents, child)
	read := readResults(t, rig.handler, child)
	if stands := checkOf(t, read, "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("the saved check does not pass before the pending edit: %+v", stands)
	}
	artifact := read.VerificationArtifactID
	versions := versionHashes(t, rig.database, artifact)
	stored := storedUpdateCount(t, rig.database, artifact)
	typeBlocks(t, documents, artifact, ciCheckBlock("k2", ciCheckOrdinary), stamped)
	awaitStoredUpdates(t, rig.database, artifact, stored+1)
	reading := func() string {
		markdown, _, err := documents.TextWithToken(t.Context(), artifact)
		return fmt.Sprintf("%s (%v)", markdown, err)
	}
	live := reading()
	awaitBackgroundWrites(t, rig.served)
	before := databaseFingerprint(t, rig.database)
	response := rig.asPerson(t, http.MethodPut, issueStatePath(parent), map[string]any{
		"state": "done", "include_children": true, "reason": "This must wait for the new check.",
	})
	closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing,
		refused, "dispatch results --issue "+child)
	assertUnchanged(t, "the pending Verification's refused atomic close", before, databaseFingerprint(t, rig.database))
	if after := versionHashes(t, rig.database, artifact); !slices.Equal(after, versions) {
		t.Errorf("a refused atomic close saved the pending Verification: before %v, after %v", versions, after)
	}
	if after := reading(); after != live {
		t.Errorf("a refused atomic close changed the pending Verification from %q to %q", live, after)
	}
	closeCheckStatus(t, rig.database, parent, "in_progress", false)
	closeCheckStatus(t, rig.database, child, "todo", false)
	closeCheckStatus(t, rig.database, sibling, "todo", false)
	settleIssue(t, documents, child)
	if checks := strings.Count(liveTree(t, documents, artifact), ":::check{#"); checks != 2 {
		t.Errorf("the Verification settles with %d checks after the refused close, want 2", checks)
	}
}

func TestIssueStateReasonedCloseRemainsTheHistoricalFinalSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	createTestProject(t, handler, "HIST")
	issue := asOfIssue(t, handler, map[string]any{"project": "HIST", "title": "A reasoned close at a cut"})
	settle()
	answer := requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Keep the final closed snapshot."}, "alice"), issue.Key, "done")
	settle()
	cut := databaseCut(t, database)
	requireTaken(t, "reopen after the cut", dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "todo"}, "alice"), http.StatusOK)
	settle()
	read := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, "alice")
	requireTaken(t, "read the reasoned close at its cut", read, http.StatusOK)
	historical := decodeBody[model.Issue](t, read)
	if historical.Status != "done" || historical.ClosedAt == nil || answer.Issue.ClosedAt == nil ||
		!historical.ClosedAt.Equal(*answer.Issue.ClosedAt) || historical.LastSeq != answer.Issue.LastSeq {
		t.Fatalf("historical snapshot = %+v, want the final closed answer %+v", historical, answer.Issue)
	}
}

func TestIssueStateCloseDefersARealUnloadableDocument(t *testing.T) {
	t.Parallel()
	fixture := newRepairFixtureSettlingAfter(t, pastTheRun)
	issue := createInteractionIssue(t, fixture.handler, "TEST", "Atomic close beside unreadable history", "Context\n")
	uploaded := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.md", "content": "Notes\n"}, "alice")
	requireTaken(t, "upload the document whose history will not load", uploaded, http.StatusCreated)
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	ask := createSessionAsk(t, fixture.handler, issue.Key, "Withdraw this stored ask beside the failed document?")
	if corrupted := makeDocumentUnloadable(t, fixture, document); corrupted != 1 {
		t.Fatalf("the uploaded document holds %d updates, want one genuinely corrupted update", corrupted)
	}
	answer := requireIssueStateAnswer(t, dispatchRequest(t, fixture.handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "The unreadable document is left to the close sweep."}, "alice"), issue.Key, "done")
	if len(answer.Changed) != 1 {
		t.Fatalf("close with real fallback answered changes %+v, want the named close", answer.Changed)
	}
	requireWithdrawn(t, fixture.handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	requireIssueStateReason(t, fixture.database, issue.Key, "The unreadable document is left to the close sweep.", "alice")
}

func TestIssueStateCloseWithdrawsPendingBlocksFromAnotherProcess(t *testing.T) {
	t.Parallel()
	handler, database, _ := closedSettlementHandlerSettlingAfter(t, time.Hour)
	other := otherProcessHandler(t, database)
	issue := createInteractionIssue(t, handler, "PEER", "Pending edits made on two processes", "Context\n")
	for _, edit := range []struct {
		through http.Handler
		text    string
	}{
		{handler, ":::ask{#peer-state urgency=\"high\" multiple=\"false\"}\nMay the other process close this?\n:::\n"},
		{other, "A second process wrote this paragraph.\n"},
	} {
		requireTaken(t, "write through the document's process", sessionRequest(t, edit.through, http.MethodPost,
			"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": edit.text}},
			}), http.StatusOK)
	}
	if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-state"); id != "" {
		t.Fatalf("the unsettled two-process block already has ask %s", id)
	}
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Close both processes' pending edits together."}, "alice"), issue.Key, "done")
	id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-state")
	if ask := readBlockAsk(t, handler, id); ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Fatalf("two-process pending ask credited %+v, want its original session", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	requireLiveText(t, handler, issue.PrimaryArtifactID, `#peer-state state="resolved"`,
		"A second process wrote this paragraph.")
}

func TestIssueStateCloseRepairsRepeatedBlockIDsBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, database)
	issue := createInteractionIssue(t, handler, "REPT", "A pending repeated decision", closeDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	original := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	originalAuthor := readBlockAsk(t, handler, original).Author
	pasted, err := pmdoc.Parse(pastedCloseDecision)
	if err != nil {
		t.Fatal(err)
	}
	peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, pasted.Children...)
		return nil
	})
	peer.barrier(t)
	if got := strings.Count(liveTree(t, documents, issue.PrimaryArtifactID), "#close-decision "); got != 2 {
		t.Fatalf("pending document has %d repeated block IDs, want two", got)
	}
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Both decisions are withdrawn together."}, "bob"), issue.Key, "done")
	copied := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
	for _, id := range []string{original, copied.ID} {
		requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	}
	if ask := readBlockAsk(t, handler, original); !ask.Author.SameAs(originalAuthor) {
		t.Errorf("original ask author = %+v, want %+v", ask.Author, originalAuthor)
	}
	if copied.Author.Kind != "user" || copied.Author.ID != "alice" {
		t.Errorf("pasted ask author = %+v, want the browser's alice", copied.Author)
	}
	if actor := latestAskEventActor(t, database, copied.ID, "ask.opened"); !actor.SameAs(copied.Author) {
		t.Errorf("pasted opening actor = %+v, want %+v", actor, copied.Author)
	}
	if opens, resolutions := askEventCount(t, database, copied.ID, "ask.opened"), askEventCount(t, database, copied.ID, "ask.resolved"); opens != 1 || resolutions != 1 {
		t.Errorf("pasted ask has %d openings/%d resolutions, want 1/1", opens, resolutions)
	}
	live := liveTree(t, documents, issue.PrimaryArtifactID)
	if strings.Count(live, `state="resolved"`) != 2 || strings.Contains(live, `state="open"`) {
		t.Fatalf("closed repeated blocks read:\n%s", live)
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
	peer := connectBrowserPeer(t, documents, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, typed.Children...)
		return nil
	})
	peer.barrier(t)
}

func TestIssueStateCloseSettlesTypedBlocksThatHaveNoIDYet(t *testing.T) {
	t.Parallel()
	const decision = ":::ask{urgency=\"med\" multiple=\"false\"}\nIs this decision kept?\n:::\n"
	handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
	parent := createInteractionIssue(t, handler, "BARE", "Blocks typed just before the close", "Context\n")
	filed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "BARE", "title": "A child closed with it", "spec": "Context\n", "parent": parent.Key, "force": true}, "alice")
	requireTaken(t, "file the child", filed, http.StatusCreated)
	child := decodeBody[model.Issue](t, filed)
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent.Key+"/artifacts",
		map[string]string{"name": "plan.md", "content": "# Plan\n"}, "alice")
	requireTaken(t, "upload the plan", uploaded, http.StatusCreated)
	plan := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	typeBlocks(t, documents, parent.PrimaryArtifactID, decision, false)
	typeBlocks(t, documents, plan, ":::plan_task{steps=\"implementer\"}\nBuild it.\n:::\n", false)
	typeBlocks(t, documents, child.PrimaryArtifactID, decision, false)

	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(parent.Key), map[string]any{
		"state": "done", "include_children": true, "reason": "The typed decisions are withdrawn with the close.",
	}, "bob"), parent.Key, "done")

	requireLiveText(t, handler, plan, ":::plan_task{#", "Build it.")
	for key, document := range map[string]string{parent.Key: parent.PrimaryArtifactID, child.Key: child.PrimaryArtifactID} {
		requireLiveText(t, handler, document, "Is this decision kept?", `state="resolved"`)
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1 and block_id is not null`, key).Scan(&id); err != nil {
			t.Fatalf("read the decision typed in %s: %v", key, err)
		}
		if ask := readBlockAsk(t, handler, id); ask.Author.Kind != "user" || ask.Author.ID != "alice" {
			t.Errorf("the author of %s's typed decision = %+v, want the browser's alice", key, ask.Author)
		}
		requireWithdrawn(t, handler, key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	}
}

func TestIssueStateCloseSharesMatchingPendingSiblingAsks(t *testing.T) {
	t.Parallel()
	handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, handler, "SIB", "Two pending matching blocks", "Context\n")
	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "sibling.md", "content": "Sibling context\n", "actor": sessionActor()})
	requireTaken(t, "create the sibling document", uploaded, http.StatusCreated)
	sibling := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	const block = ":::ask{#same-pending urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	for _, document := range []string{issue.PrimaryArtifactID, sibling} {
		requireTaken(t, "append the matching pending block", sessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+document+"/edits", map[string]any{
				"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": block}},
			}), http.StatusOK)
	}
	if count := issueAskCount(t, database, issue.Key); count != 0 {
		t.Fatalf("pending siblings already have %d asks, want none", count)
	}
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "One pending question, two copies."}, "alice"), issue.Key, "done")
	if count := issueAskCount(t, database, issue.Key); count != 1 {
		t.Fatalf("matching siblings opened %d asks, want one", count)
	}
	var id, source string
	if err := database.Pool.QueryRow(t.Context(), `select id::text, block_artifact_id::text from asks where issue_key = $1`, issue.Key).Scan(&id, &source); err != nil {
		t.Fatal(err)
	}
	ask := readBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Errorf("shared question author = %+v, want the original session", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	for _, document := range []string{issue.PrimaryArtifactID, sibling} {
		line := askDirective(t, liveTree(t, documents, document), "same-pending")
		if !strings.Contains(line, `state="resolved"`) || document != source && !strings.Contains(line, `copied_from="`+id+`"`) {
			t.Errorf("sibling %s live tree: %s, want a withdrawn block sharing %s", document, line, id)
		}
		wantAgent := `#same-pending state="resolved"`
		if document != source {
			wantAgent += ` copied_from="` + id + `"`
		}
		if text := agentText(t, handler, document); !strings.Contains(text, wantAgent) {
			t.Errorf("sibling %s agent text:\n%s\nwant %s", document, text, wantAgent)
		}
	}
	if opens, resolutions := askEventCount(t, database, id, "ask.opened"), askEventCount(t, database, id, "ask.resolved"); opens != 1 || resolutions != 1 {
		t.Errorf("shared question has %d openings/%d resolutions, want 1/1", opens, resolutions)
	}
}

func TestIssueStateCloseMergesRewordingAndRetractionBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
	const kept = ":::ask{#kept urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"
	const gone = ":::ask{#gone urgency=\"med\" multiple=\"false\"}\nKeep this?\n:::\n"
	issue := createInteractionIssue(t, handler, "WORD", "Pending reword and removal", kept+"\n"+gone)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	keptID := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "kept")
	goneID := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "gone")
	originalAuthor := readBlockAsk(t, handler, keptID).Author
	replaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "Ship it?", "Ship it tomorrow?")
	removeBlockAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "gone")
	if ask := readBlockAsk(t, handler, keptID); ask.Question != "Ship it?" {
		t.Fatalf("pending reword is already indexed: %+v", ask)
	}
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Withdraw only the question still present."}, "bob"), issue.Key, "done")
	ask := readBlockAsk(t, handler, keptID)
	if ask.Question != "Ship it tomorrow?" || !ask.Author.SameAs(originalAuthor) {
		t.Errorf("withdrawn reword = %+v, want the reworded original ask by %+v", ask, originalAuthor)
	}
	requireWithdrawn(t, handler, issue.Key, keptID, model.Actor{Kind: "user", ID: "bob", Proven: true})
	if actor := latestAskEventActor(t, database, keptID, "ask.edited"); actor.Kind != "user" || actor.ID != "alice" {
		t.Errorf("pending reword credited %+v, want the browser editor", actor)
	}
	removed := readBlockAsk(t, handler, goneID)
	if removed.State != "resolved" || removed.Resolution == nil || removed.Resolution.Kind != "retracted" ||
		removed.Resolution.Actor.Kind != "system" || removed.Resolution.Actor.ID != "document-settlement" {
		t.Fatalf("removed question = %+v, want settlement retraction, not close withdrawal", removed)
	}
	if count := askEventCount(t, database, goneID, "ask.resolved"); count != 1 {
		t.Errorf("removed question resolved %d times, want its retraction alone", count)
	}
}

func TestIssueStateCloseKeepsAnUnchangedLatestEditorsCredit(t *testing.T) {
	t.Parallel()
	handler, database, _ := closedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, handler, "CRED", "An unchanged latest version with a pending ask", "Context\n")
	edited := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end",
				"markdown": ":::ask{#unchanged-credit urgency=\"med\" multiple=\"false\"}\nWho wrote this?\n:::\n"}},
		})
	requireTaken(t, "append and snapshot the ask without settling it", edited, http.StatusOK)
	snapshot := decodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if snapshot == nil || len(snapshot.Authors) != 1 || snapshot.Authors[0].Kind != "session" ||
		snapshot.Authors[0].ID != sessionActor()["id"] || findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit") != "" {
		t.Fatalf("fixture needs the original editor's saved version with no indexed ask: %+v", snapshot)
	}
	versions := documentVersions(t, handler, issue.PrimaryArtifactID)
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Closing is not authorship of the pending question."}, "bob"), issue.Key, "done")
	id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit")
	ask := readBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Errorf("unchanged pending ask author = %+v, want its original session", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	after := documentVersions(t, handler, issue.PrimaryArtifactID)
	if !reflect.DeepEqual(after, versions) {
		t.Errorf("unchanged preparation rewrote versions or authors:\nbefore %+v\nafter %+v", versions, after)
	}
	if _, recorded := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "unchanged-credit"); recorded {
		t.Error("committed close left the consumed original ask author pending")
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
			handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
			issue := createInteractionIssue(t, handler, "TEST", "Close over an approval request", restoreSpec)
			settleIssue(t, documents, issue.Key)
			reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
			replaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "behind a flag.", "behind a flag and a canary.")
			settleIssue(t, documents, issue.Key)
			request := requestApproval(t, handler, issue.PrimaryArtifactID)
			replaceTextAsABrowserDoes(t, documents, issue.PrimaryArtifactID, "behind a flag and a canary.", row.text)
			if open := readBlockAsk(t, handler, request.ID); open.State != "open" || open.Approval.Version != 2 {
				t.Fatalf("the request before the close = %+v, want it open at version 2", open)
			}
			requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
				map[string]any{"state": "done", "reason": "Closed over an unsettled edit."}, "bob"), issue.Key, "done")
			ask := readBlockAsk(t, handler, request.ID)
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

func TestIssueStateCloseWithholdsAnswerWordsFromMixedBuildCopies(t *testing.T) {
	t.Parallel()
	handler, database, documents := closedSettlementHandlerSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, database)
	issue := createInteractionIssue(t, handler, "MIX", "Mixed-build copies of an answer", closeDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	source := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	block := strings.TrimPrefix(closeDecision, "Context\n\n")
	var copies []string
	for _, upload := range []struct{ name, content string }{
		{"roomy.md", "Notes\n\n" + block},
		{"crowded.md", strings.Repeat("word ", (pmdoc.MaxDocumentBytes-answerRoomHeadroom)/len("word ")) + "\n\n" + block},
	} {
		uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": upload.name, "content": upload.content, "actor": sessionActor()})
		requireTaken(t, "upload the matching copy", uploaded, http.StatusCreated)
		copies = append(copies, decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, uploaded).Artifact.ID)
	}
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	for _, document := range copies {
		if line := askDirective(t, liveTree(t, documents, document), "close-decision"); !strings.Contains(line, `copied_from="`+source+`"`) {
			t.Fatalf("fixture copy on %s does not share source %s: %s", document, source, line)
		}
	}
	words := boundedAnswer()
	requireTaken(t, "answer the shared question", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/asks/"+source+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": words, "expected_edited_at": nil,
		}, "alice"), http.StatusOK)
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Keep the answered copies within their document limits."}, "bob"), issue.Key, "done")
	roomy := askDirective(t, liveTree(t, documents, copies[0]), "close-decision")
	if !strings.Contains(roomy, `answer="`+words) || !strings.Contains(roomy, `selected="[&#x22;Yes&#x22;]"`) {
		t.Errorf("prepared roomy copy: %.300s, want the answer's words and choice", roomy)
	}
	crowded := liveTree(t, documents, copies[1])
	line := askDirective(t, crowded, "close-decision")
	if !strings.Contains(line, `state="answered" answered_by="alice" answered_at="`) ||
		strings.Contains(line, "answer=") || strings.Contains(line, "selected=") {
		t.Errorf("mixed-build full copy: %.300s, want answer attribution without words or choices", line)
	}
	if len(crowded) > pmdoc.MaxDocumentBytes {
		t.Errorf("closed full copy has %d bytes, past the %d document bound", len(crowded), pmdoc.MaxDocumentBytes)
	}
	if ask := readBlockAsk(t, handler, source); ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != words {
		t.Fatalf("closing changed the source answer: %+v", ask)
	}
	if count := askEventCount(t, database, source, "ask.resolved"); count != 0 {
		t.Errorf("closing withdrew the answered source %d times", count)
	}
}

func TestIssueStateCloseSweepsABrowserBlockWrittenAfterPreparation(t *testing.T) {
	t.Parallel()
	wrapper := &peerInsertDocs{}
	var documents *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	registerTwoBuilds(t, database)
	issue := createInteractionIssue(t, handler, "LATE", "A browser writes after the private fork", closeDecision)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	original := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	author := readBlockAsk(t, handler, original).Author
	peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	wrapper.insert = func() {
		peer.appendParagraph(t, ":::ask{#late-state urgency=\"low\" multiple=\"false\"}\nWritten during the atomic close?\n:::\n")
		waitForLiveText(t, documents, issue.PrimaryArtifactID, "Written during the atomic close?")
	}
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "The browser's later block belongs to the close sweep."}, "bob"), issue.Key, "done")
	requireWithdrawn(t, handler, issue.Key, original, model.Actor{Kind: "user", ID: "bob", Proven: true})
	if ask := readBlockAsk(t, handler, original); !ask.Author.SameAs(author) {
		t.Errorf("close replaced original author %+v with %+v", author, ask.Author)
	}
	requireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`, `#late-state state="resolved"`)
	awaitSettled(t, database, issue.PrimaryArtifactID)
	if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-state"); id != "" {
		t.Fatalf("the browser's after-fork block opened ask %s on a closed issue", id)
	}
}

func TestIssueStateLocksInheritedDescendantsAndReopenedAncestorsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopen=%t", reopen), func(t *testing.T) {
			rig := newStatusChangeRig(t, true)
			root := rig.file(t, "The event owner held by another writer", "in_progress", "")
			child := rig.file(t, "The named or detached child", "todo", root)
			leaf := rig.file(t, "The inheriting descendant", "todo", child)
			target, held := root, leaf
			body := map[string]any{"state": "done", "unlink_children": true, "reason": "Lock the whole plan first."}
			if reopen {
				requireTaken(t, "close the tree", rig.send(t, statusChangeOf(root,
					map[string]any{"status": "done", "include_children": true})), http.StatusOK)
				target, held = leaf, root
				body = map[string]any{"state": "todo", "reason": "Reopen with every ancestor event owner held."}
			} else {
				requireTaken(t, "set inherited priority", rig.send(t, patchOf(root, map[string]any{"priority": 1})), http.StatusOK)
			}
			rig.quiet(t)
			handler, pid := oneConnectionHandler(t, rig.deps)
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(held)); err != nil {
				t.Fatal(err)
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- dispatchRequest(t, handler, http.MethodPut, issueStatePath(target), body, "alice") }()
			if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, answer); answered {
				t.Fatalf("state request answered while the plan's owner was held: %d %s", early.Code, early.Body)
			}
			if holdsTransactionID(t, holder, pid) {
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
