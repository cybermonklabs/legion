//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandReviewAndReversalAreOwnerScopedAndReplaySafe(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	before := w.Issues(t)
	review := map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version,
		"rows": []apitest.CommandTick{{Row: 0, Tick: true}},
	}
	apitest.RequireCommandStatus(t, "another signed-in person cannot approve", apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", review, ""), http.StatusNotFound)
	review["version"] = "not-the-presented-version"
	apitest.RequireCommandStatus(t, "wrong plan version", apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", review, ""), http.StatusConflict)
	w.Unchanged(t, before)

	tick := apitest.CommandTick{Row: 0, Tick: true}
	apitest.RequireCommandStatus(t, "approve the presented version", w.Review(t, path, plan, tick), http.StatusOK)
	apitest.RequireCommandStatus(t, "the old approval cannot release the rows twice", w.Review(t, path, plan, tick), http.StatusConflict)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	first, err := client.Call(t.Context(), req)
	if err != nil || first.Status != http.StatusOK {
		t.Fatalf("approved call: %d %s (%v)", first.Status, first.Body, err)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
	after := w.Issues(t)
	replay, err := client.Call(t.Context(), req)
	if err != nil || replay.Status != first.Status || !bytes.Equal(replay.Body, first.Body) {
		t.Fatalf("same worker call did not replay its answer: %+v (%v)", replay, err)
	}
	req.Call++
	_, err = client.Call(t.Context(), req)
	apitest.RequireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	w.Unchanged(t, after)
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	undoable := func(want bool) {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read run", res, http.StatusOK)
		var got struct{ Undoable bool }
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Undoable != want {
			t.Fatalf("run undoable = %t, want %t: %s (%v)", got.Undoable, want, res.Body, err)
		}
	}
	undoable(true)
	apitest.RequireCommandStatus(t, "another signed-in person cannot undo", apitest.ReverseCommand(w.Bob, path), http.StatusNotFound)
	w.Unchanged(t, after)
	undo := apitest.ReverseCommand(w.Alice, path)
	apitest.RequireCommandStatus(t, "undo one's own command", undo, http.StatusOK)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
	reversed := w.Issues(t)
	undoable(false)
	again := apitest.ReverseCommand(w.Alice, path)
	apitest.RequireCommandStatus(t, "repeat reversal", again, http.StatusOK)
	if !bytes.Equal(undo.Body.Bytes(), again.Body.Bytes()) {
		t.Fatalf("repeated Undo changed its receipt: first %s; again %s", undo.Body, again.Body)
	}
	w.Unchanged(t, reversed)
}

func TestKeyedCommandReplayChecksProjectVisibility(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"plan-review", "reversal"} {
		t.Run(route, func(t *testing.T) {
			const (
				project = "VAULT"
				prior   = "Private chart marker before review"
				changed = "Private chart marker after review"
				key     = "private-command-replay"
			)
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Bob, project, prior)
			apitest.SeedExec(t, w.Db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				apitest.CommandWitnessBob, project)
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)

			path, client := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, changed))
			plan := w.ReadPlan(t, path)
			var body any = map[string]any{
				"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
			}
			if route == "reversal" {
				apitest.RequireCommandStatus(t, "approve the real edit", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
				apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
				apitest.E4IssueTitle(t, w.Bob, issue, "", changed)
				apitest.RequireCommandStatus(t, "edit the applied title", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
					"/api/v2/issues/"+issue, map[string]string{"title": "Private chart marker from later edit"}, ""), http.StatusOK)
				body = nil
			}
			send := func(t *testing.T, caller http.Handler) *httptest.ResponseRecorder {
				t.Helper()
				if body == nil {
					req := httptest.NewRequest(http.MethodPut, path+"/"+route, nil)
					req.Header.Set(contracts.IdempotencyKeyHeader, key)
					res := httptest.NewRecorder()
					caller.ServeHTTP(res, req)
					return res
				}
				return apitest.KeyedRequest(t, caller, http.MethodPut, path+"/"+route, body, "", key)
			}
			first := send(t, w.Alice)
			apitest.RequireCommandStatus(t, "first keyed write with live project access", first, http.StatusOK)
			if first.Header().Get(contracts.IdempotencyKeyHeader) != key || apitest.Replayed(first) {
				t.Fatal("first write must use the request key without replaying")
			}
			if route == "plan-review" {
				approved := apitest.DecodeBody[goingplan.Plan](t, first)
				if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].Item != issue ||
					!bytes.Contains(approved.Rows[0].Before, []byte(prior)) || !bytes.Contains(approved.Rows[0].After, []byte(changed)) {
					t.Fatalf("approval did not return the private target and both title markers: %s", first.Body)
				}
			} else {
				undo := apitest.DecodeBody[goingplan.Undo](t, first)
				if len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) != 1 {
					t.Fatalf("first reversal did not return a receipt for the landed row: %s", first.Body)
				}
				field := undo.Lines[0].Fields[0]
				if field.Field != "title" || field.OK || field.By == nil || field.By.ID != apitest.CommandWitnessBob {
					t.Fatalf("receipt did not name the later writer of the private title: %s", first.Body)
				}
			}

			snapshot := func(t *testing.T) string {
				t.Helper()
				var state string
				err := w.Db.Pool.QueryRow(t.Context(), `select jsonb_build_array(
					(select to_jsonb(i) from issues i where key=$2),
					(select count(*) from events where issue_key=$2),
					(select state from going_runs where id=$1::uuid),
					(select jsonb_agg(p order by p.plan) from going_plans p where run_id=$1::uuid),
					(select jsonb_agg(r order by r.plan, r.row) from going_plan_rows r where run_id=$1::uuid),
					(select count(*) from going_run_events where run_id=$1::uuid),
					(select jsonb_agg(l order by l.plan, l.row) from going_plan_landings l where run_id=$1::uuid)
				)::text`, plan.Run, issue).Scan(&state)
				if err != nil {
					t.Fatalf("read the issue, plan, effects and events: %v", err)
				}
				return state
			}
			before := snapshot(t)
			checkNoPrivateData := func(t *testing.T, res *httptest.ResponseRecorder) {
				t.Helper()
				for _, marker := range []string{issue, prior, changed, apitest.CommandWitnessBob} {
					if bytes.Contains(res.Body.Bytes(), []byte(marker)) {
						t.Errorf("response disclosed private data %q: HTTP %d (replayed=%t)", marker, res.Code, apitest.Replayed(res))
					}
				}
			}
			t.Run("forged_cookie", func(t *testing.T) {
				forged := *w.AliceCookie
				at := strings.LastIndexByte(forged.Value, '.') + 1
				digit := "0"
				if forged.Value[at] == '0' {
					digit = "1"
				}
				forged.Value = forged.Value[:at] + digit + forged.Value[at+1:]
				caller := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
					req.AddCookie(&forged)
					w.Handler.ServeHTTP(rw, req.WithContext(t.Context()))
				})
				res := send(t, caller)
				apitest.RequireCommandStatus(t, "forged cookie with unchanged project access", res, http.StatusUnauthorized)
				checkNoPrivateData(t, res)
				if apitest.Replayed(res) {
					t.Fatal("the forged cookie reached the kept answer")
				}
			})
			t.Run("unchanged_project_access", func(t *testing.T) {
				again := send(t, w.Alice)
				apitest.RequireCommandStatus(t, "same owner and key before revocation", again, http.StatusOK)
				if !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("the unrevoked owner did not replay the saved answer: %s", again.Body)
				}
			})
			t.Run("project_access_revoked", func(t *testing.T) {
				tag, err := w.Db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, apitest.CommandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove only the run owner's project access: %s (%v)", tag, err)
				}
				hidden := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
				apitest.RequireCommandStatus(t, "the canonical plan read hides the private target", hidden, http.StatusNotFound)
				checkNoPrivateData(t, hidden)
				if code, _ := testserver.RefusalOf(t, hidden); code != apicode.GoingPlanNotFound.Name() {
					t.Fatalf("the canonical plan read returned the wrong refusal: %s", hidden.Body)
				}
				run := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
				apitest.RequireCommandStatus(t, "the same cookie still reads its own run", run, http.StatusOK)
				checkNoPrivateData(t, run)
				owned := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, run)
				if owned.Run.ID != plan.Run || owned.Plan != nil {
					t.Fatalf("the signed-in owner must still see the run without its private plan: %s", run.Body)
				}
				if route == "reversal" {
					live := apitest.ReverseCommand(w.Alice, path)
					apitest.RequireCommandStatus(t, "the unkeyed reversal has no change to show", live, http.StatusConflict)
					checkNoPrivateData(t, live)
					if code, _ := testserver.RefusalOf(t, live); code != apicode.GoingPlanChanged.Name() {
						t.Fatalf("unkeyed reversal of a hidden change gave the wrong refusal: %s", live.Body)
					}
				}

				again := send(t, w.Alice)
				checkNoPrivateData(t, again)
				if apitest.Replayed(again) {
					t.Error("the refusal sent a stored replay header")
				}
				if route == "reversal" {
					apitest.RequireCommandStatus(t, "the keyed reversal refuses the private receipt", again, http.StatusNotFound)
					if code, _ := testserver.RefusalOf(t, again); code != apicode.GoingRunNotFound.Name() {
						t.Fatalf("reversal did not give the opaque run refusal: %s", again.Body)
					}
					req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
					req.Header.Set(contracts.IdempotencyKeyHeader, key+"-fresh")
					fresh := httptest.NewRecorder()
					w.Alice.ServeHTTP(fresh, req)
					apitest.RequireCommandStatus(t, "a fresh key has no change to show either", fresh, http.StatusConflict)
					checkNoPrivateData(t, fresh)
					if code, _ := testserver.RefusalOf(t, fresh); code != apicode.GoingPlanChanged.Name() {
						t.Fatalf("keyed reversal of a hidden change gave the wrong refusal: %s", fresh.Body)
					}
					repeat := httptest.NewRecorder()
					w.Alice.ServeHTTP(repeat, req.Clone(t.Context()))
					apitest.RequireCommandStatus(t, "replay the refusal without disclosing the hidden effect", repeat, http.StatusConflict)
					if !apitest.Replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), fresh.Body.Bytes()) {
						t.Fatalf("the refusal did not replay unchanged: %s", repeat.Body)
					}
					return
				}
				switch again.Code {
				case http.StatusForbidden, http.StatusNotFound:
				case http.StatusOK:
					t.Errorf("revoked plan review replay succeeded: HTTP %d (replayed=%t)", again.Code, apitest.Replayed(again))
				default:
					t.Errorf("revoked replay did not give an access refusal: HTTP %d %s", again.Code, again.Body)
				}
			})
			if after := snapshot(t); after != before {
				t.Errorf("replays changed the issue, plan, effects or events:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

func TestKeyedReversalChecksTheRelationshipsOfItsHeldRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		hideFirst   bool
		want        int
	}{
		{name: "unrelated_hidden_row", field: "title", hideFirst: true, want: http.StatusOK},
		{name: "visible_row_does_not_mask_hidden_row", field: "title", want: http.StatusNotFound},
		{name: "hidden_parent_on_visible_row", field: "parent", want: http.StatusNotFound},
		{name: "hidden_blocker_on_visible_row", field: "blocked_by", want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			w := testserver.NewCommandWitness(t)
			private := testserver.CreateTestIssue(t, w.Bob, project, "Private target")
			public := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Public target")
			apitest.SeedExec(t, w.Db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				apitest.CommandWitnessBob, project)
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{apitest.E4Rename(t, public, "New public title"), apitest.E4Rename(t, private, "New private title")}
			rows := []int{0, 1}
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}}
			switch tc.field {
			case "parent":
				changes = []agentwire.PlanChange{{Tool: "dispatch_issue_update",
					Arguments: apitest.CommandJSON(t, map[string]string{"issue": public, "parent": private})}}
				rows, ticks = rows[:1], ticks[:1]
			case "blocked_by":
				changes = []agentwire.PlanChange{{Tool: "dispatch_issue_blocker_add",
					Arguments: apitest.CommandJSON(t, map[string]any{"issue": public, "blocked_by": []string{private}})}}
				rows, ticks = rows[:1], ticks[:1]
			}
			path, client := w.Propose(t, "Change the targets", changes...)
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the real edits", w.Review(t, path, plan, ticks...), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, rows)

			revoke := func() {
				t.Helper()
				tag, err := w.Db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, apitest.CommandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("revoke the run owner's private project access: %s (%v)", tag, err)
				}
			}
			if tc.hideFirst {
				revoke()
			}
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-visible-row")
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			apitest.RequireCommandStatus(t, "first reversal", first, http.StatusOK)
			undone := apitest.DecodeBody[goingplan.Undo](t, first)
			wantRows, wantUnavailable := 1, 0
			if tc.field == "title" && !tc.hideFirst {
				wantRows = 2
			}
			if tc.hideFirst {
				wantUnavailable = 1
			}
			if undone.Run != plan.Run || len(undone.Lines) != wantRows || undone.Unavailable != wantUnavailable {
				t.Fatalf("first reversal did not return %d rows and count %d others: %s", wantRows, wantUnavailable, first.Body)
			}
			for i, line := range undone.Lines {
				if line.Row != wantRows-1-i || len(line.Fields) != 1 || line.Fields[0].Field != tc.field || !line.Fields[0].OK {
					t.Fatalf("first reversal did not return the succeeded rows newest first: %s", first.Body)
				}
			}
			if !tc.hideFirst {
				revoke()
			}
			apitest.RequireCommandStatus(t, "the source issue is still visible", apitest.DispatchRequest(
				t, w.Alice, http.MethodGet, "/api/v2/issues/"+public, nil, ""), http.StatusOK)
			hidden := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "the live plan refuses its hidden target", hidden, http.StatusNotFound)
			if code, _ := testserver.RefusalOf(t, hidden); code != apicode.GoingPlanNotFound.Name() ||
				bytes.Contains(hidden.Body.Bytes(), []byte(private)) {
				t.Fatalf("the live plan did not hide the private target: %s", hidden.Body)
			}
			repeat := send()
			apitest.RequireCommandStatus(t, "replay after the private target became hidden", repeat, tc.want)
			if tc.want == http.StatusNotFound {
				if apitest.Replayed(repeat) || bytes.Contains(repeat.Body.Bytes(), []byte(private)) {
					t.Fatalf("refusal exposed the stored receipt: %s", repeat.Body)
				}
			} else {
				if !apitest.Replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("the already-reversed public row did not replay unchanged: %s", repeat.Body)
				}
			}
		})
	}
}

// TestAnUndoNamesTheChangesItsAuthorCannotSee: an undo reverses the changes that its author can see and counts the others,
// and refuses where it can show none. A repeat under the same key gives the same answer.
func TestAnUndoNamesTheChangesItsAuthorCannotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		visible bool
	}{
		{name: "one_visible_and_one_hidden_row", visible: true},
		{name: "only_a_hidden_row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			w := testserver.NewCommandWitness(t)
			private := testserver.CreateTestIssue(t, w.Bob, project, "Private target")
			public := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Public target")
			apitest.SeedExec(t, w.Db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				apitest.CommandWitnessBob, project)
			testserver.SeedMember(t, w.Db, w.Server.Deps, apitest.CommandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{apitest.E4Rename(t, private, "New private title")}
			rows, ticks := []int{0}, []apitest.CommandTick{{Row: 0, Tick: true}}
			if tc.visible {
				changes = append(changes, apitest.E4Rename(t, public, "New public title"))
				rows, ticks = append(rows, 1), append(ticks, apitest.CommandTick{Row: 1, Tick: true})
			}
			path, client := w.Propose(t, "Rename the targets", changes...)
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the edits", w.Review(t, path, plan, ticks...), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, rows)
			tag, err := w.Db.Pool.Exec(t.Context(), `delete from project_access
				where project_key=$1 and principal_kind='person' and principal=$2`, project, apitest.CommandWitnessAlice)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("revoke the run owner's private project access: %s (%v)", tag, err)
			}

			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-what-is-visible")
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, req)
				return res
			}
			first, repeat := send(), send()
			if apitest.Replayed(first) || !apitest.Replayed(repeat) || repeat.Code != first.Code || !bytes.Equal(repeat.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("first and same-key Undo did not agree: first HTTP %d %s; repeat HTTP %d %s",
					first.Code, first.Body, repeat.Code, repeat.Body)
			}
			for _, marker := range []string{project, "Private target", "New private title"} {
				if bytes.Contains(first.Body.Bytes(), []byte(marker)) {
					t.Errorf("Undo disclosed %q of the hidden change: %s", marker, first.Body)
				}
			}
			apitest.E4IssueTitle(t, w.Bob, private, "", "New private title")
			if !tc.visible {
				apitest.RequireCommandStatus(t, "Undo with no change to show", first, http.StatusConflict)
				if code, _ := testserver.RefusalOf(t, first); code != apicode.GoingPlanChanged.Name() {
					t.Fatalf("Undo of a hidden change gave the wrong refusal: %s", first.Body)
				}
				return
			}
			apitest.RequireCommandStatus(t, "Undo with one visible change", first, http.StatusOK)
			undo := apitest.DecodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run || undo.Unavailable != 1 || len(undo.Lines) != 1 || undo.Lines[0].Row != 1 ||
				len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
				t.Fatalf("Undo did not reverse the visible change and count the hidden one: %s", first.Body)
			}
			apitest.E4IssueTitle(t, w.Alice, public, "", "Public target")
		})
	}
}

func TestKeyedReversalAgreesWithFirstReceiptVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		revoke, mixed bool
	}{
		{name: "hidden_source_parent", revoke: true},
		{name: "visible_source_parent"},
		{name: "hidden_source_parent_with_visible_row", revoke: true, mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			const key = "reverse-cleared-parent"
			w := testserver.NewCommandWitness(t)
			parent := testserver.CreateTestIssue(t, w.Bob, project, "Private parent")
			child := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Public child")
			apitest.RequireCommandStatus(t, "seed the parent edge before restricting its project", apitest.DispatchRequest(
				t, w.Alice, http.MethodPatch, "/api/v2/issues/"+child, map[string]string{"parent": parent}, ""), http.StatusOK)
			apitest.SeedExec(t, w.Db, "make the parent private", `update projects set owner=$1, visibility='private' where key=$2`,
				apitest.CommandWitnessBob, project)
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{{
				Tool:      "dispatch_issue_update",
				Arguments: apitest.CommandJSON(t, map[string]any{"issue": child, "parent": nil}),
			}}
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}}
			rows := []int{0}
			var sibling string
			if tc.mixed {
				sibling = w.NewChild(t, "Public sibling", "")
				changes = append(changes, apitest.E4Rename(t, sibling, "Renamed sibling"))
				ticks = append(ticks, apitest.CommandTick{Row: 1, Tick: true})
				rows = append(rows, 1)
			}
			path, client := w.Propose(t, "Update the public child", changes...)
			plan := w.ReadPlan(t, path)
			if len(plan.Rows) != len(changes) || !bytes.Contains(plan.Rows[0].Observation.Before, []byte(parent)) {
				t.Fatalf("the approved row must start with the visible parent: %+v", plan.Rows)
			}
			apitest.RequireCommandStatus(t, "approve the edits", w.Review(t, path, plan, ticks...), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, rows)
			var original, applied *string
			if err := w.Db.Pool.QueryRow(t.Context(), `select effect->'before'->>'parent', effect->'after'->>'parent'
				from going_plan_landings where run_id=$1::uuid and plan=$2 and row=0`, plan.Run, plan.Number).
				Scan(&original, &applied); err != nil || original == nil || *original != parent || applied != nil {
				t.Fatalf("the landed row did not record clearing parent %s: before=%v, after=%v (%v)", parent, original, applied, err)
			}
			before := w.Issues(t)
			if len(before) != len(changes) || before[0].Key != child || before[0].Parent != "" {
				t.Fatalf("the landed edit did not clear the child's parent: %+v", before)
			}
			if tc.revoke {
				tag, err := w.Db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, apitest.CommandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("revoke only the run owner's private project access: %s (%v)", tag, err)
				}
				res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
				apitest.RequireCommandStatus(t, "the live plan still shows the public issue", res, http.StatusOK)
				shown := apitest.DecodeBody[goingplan.Plan](t, res)
				if len(shown.Rows) != len(changes) || shown.Rows[0].Observation.Issue != child ||
					!bytes.Contains(shown.Rows[0].Observation.Before, []byte(`"parent":null`)) ||
					bytes.Contains(res.Body.Bytes(), []byte(parent)) {
					t.Fatalf("the live plan did not redact the source-only parent: %s", res.Body)
				}
			}
			apitest.RequireCommandStatus(t, "the same signed-in owner can still read the run",
				apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""), http.StatusOK)

			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			afterFirst := w.Issues(t)
			repeat := send()
			wantStatus := http.StatusOK
			if tc.revoke && !tc.mixed {
				wantStatus = http.StatusConflict
			}
			if first.Code != wantStatus || repeat.Code != wantStatus ||
				!bytes.Equal(first.Body.Bytes(), repeat.Body.Bytes()) || apitest.Replayed(first) || !apitest.Replayed(repeat) ||
				first.Header().Get(contracts.IdempotencyKeyHeader) != key || repeat.Header().Get(contracts.IdempotencyKeyHeader) != key {
				t.Fatalf("first and same-key Undo did not agree: first HTTP %d %s; repeat HTTP %d %s",
					first.Code, first.Body, repeat.Code, repeat.Body)
			}
			if wantStatus == http.StatusConflict {
				if code, _ := testserver.RefusalOf(t, first); code != apicode.GoingPlanChanged.Name() || bytes.Contains(first.Body.Bytes(), []byte(parent)) {
					t.Fatalf("Undo of a row whose source-only parent is hidden gave the wrong refusal: %s", first.Body)
				}
				w.Unchanged(t, before)
				return
			}
			undo := apitest.DecodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run {
				t.Fatalf("Undo returned a receipt for the wrong run: %s", first.Body)
			}
			if tc.mixed {
				if len(undo.Lines) != 1 || undo.Unavailable != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 1 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not keep only the visible title reversal: %s", first.Body)
				}
				if len(afterFirst) != 2 || afterFirst[0].Key != child || afterFirst[0].Parent != "" {
					t.Fatalf("Undo did not restore the title without the hidden parent: %+v", afterFirst)
				}
				apitest.E4IssueTitle(t, w.Alice, sibling, "", "Public sibling")
			} else {
				if len(undo.Lines) != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 0 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "parent" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not report restoring the visible parent: %s", first.Body)
				}
				if len(afterFirst) != 1 || afterFirst[0].Key != child || afterFirst[0].Parent != parent {
					t.Fatalf("Undo did not restore the visible parent: %+v", afterFirst)
				}
			}
			w.Unchanged(t, afterFirst)
		})
	}
}

func TestCommandReversalKeepsCreatedIssueAfterAHiddenLaterWriter(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		name := "visible_later_writer"
		if hidden {
			name = "hidden_later_writer"
		}
		t.Run(name, func(t *testing.T) {
			w := testserver.NewCommandWitness(t)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Existing ferry work")
			path, client := w.Propose(t, "Create the dock schedule", agentwire.PlanChange{
				Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{
					"project": apitest.CommandWitnessProject, "parent": parent, "title": "New dock schedule",
				}),
			})
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the issue creation", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Kind != "create" {
				t.Fatalf("created issue effect = %+v, %v", landings, err)
			}
			issue := landings[0].Effect.Item
			const privateProject, agent, words = "VAULT", "an-agent-of-the-vault", "The vault has no rope left"
			post := testserver.CreatedID(t, apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A dock note"}, ""))
			later := "comment.created"
			if hidden {
				// An agent's own words for a failed delivery belong to its project, and with them the delivery's event.
				later = "comment.delivery"
				testserver.CreateTestIssue(t, w.Bob, privateProject, "Private dock work")
				apitest.SeedExec(t, w.Db, "make the agent's project private", `update projects set owner=$1, visibility='private' where key=$2`,
					apitest.CommandWitnessBob, privateProject)
				apitest.SeedExec(t, w.Db, "the agent", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agent, privateProject)
				apitest.SeedExec(t, w.Db, "the delivery that the agent reports as failed", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author)
					values ($1::uuid, 'session:' || $2::text, 1, 'steer', $2, 'failed', $3, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $4::text))`,
					post, agent, words, privateProject)
				apitest.SeedExec(t, w.Db, "the event of its report", `with bumped as (
					update issues set last_seq=last_seq+1 where key=$1 returning last_seq
				) insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, last_seq, 'comment.delivery', jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text),
					jsonb_build_object('comment_id', $2::text, 'target', 'session:' || $3::text, 'attempt', 1, 'state', 'failed'), false from bumped`,
					issue, post, agent, privateProject)
			}
			requests := storetest.Request(t, w.Db)
			for _, person := range []string{apitest.CommandWitnessAlice, apitest.CommandWitnessBob} {
				sees := []string{apitest.CommandWitnessProject}
				if hidden && person == apitest.CommandWitnessBob {
					sees = append(sees, privateProject)
				}
				ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: sees, Open: true})
				var role string
				var events int
				if err := requests.Pool.QueryRow(ctx, `select current_user::text,
					(select count(*) from events where issue_key=$1 and type=$3 and $2 in (payload->>'id', payload->>'comment_id'))`, issue, post, later).Scan(&role, &events); err != nil {
					t.Fatal(err)
				}
				want := 1
				if hidden && person == apitest.CommandWitnessAlice {
					want = 0
				}
				if role != store.RequestRole || events != want {
					t.Fatalf("%s reads role %q and %d later events; want dispatch_app and %d", person, role, events, want)
				}
			}
			before := w.Issues(t)
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "created-issue-later-writer")
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			apitest.RequireCommandStatus(t, "keep the later writer's created issue", first, http.StatusOK)
			undo := apitest.DecodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 {
				t.Fatalf("created issue reversal receipt = %+v", undo)
			}
			field := undo.Lines[0].Fields[0]
			if field.Field != "status" || field.OK {
				t.Fatalf("created issue was reversed despite its later writer: %+v", field)
			}
			if hidden {
				if field.By != nil {
					t.Fatalf("hidden later writer disclosed in receipt: %+v", field.By)
				}
				for _, marker := range []string{agent, words} {
					if bytes.Contains(first.Body.Bytes(), []byte(marker)) {
						t.Errorf("reversal disclosed hidden event data %q", marker)
					}
				}
			} else if field.By == nil || field.By.Kind != "user" || field.By.ID != apitest.CommandWitnessBob {
				t.Fatalf("visible later writer absent from receipt: %+v", field.By)
			}
			repeat := send()
			apitest.RequireCommandStatus(t, "replay the authorized redacted receipt", repeat, http.StatusOK)
			if !apitest.Replayed(repeat) || !bytes.Equal(first.Body.Bytes(), repeat.Body.Bytes()) {
				t.Fatalf("stored reversal receipt changed: first %s; replay %s", first.Body, repeat.Body)
			}
			unkeyed := apitest.ReverseCommand(w.Alice, path)
			apitest.RequireCommandStatus(t, "read the saved reversal without a key", unkeyed, http.StatusOK)
			if !bytes.Equal(first.Body.Bytes(), unkeyed.Body.Bytes()) {
				t.Fatalf("saved reversal receipt changed: first %s; unkeyed %s", first.Body, unkeyed.Body)
			}
			w.Unchanged(t, before)
		})
	}
}

// TestCommandReversalNamesNoLaterAgentOfAHiddenProject: a receipt names who changed the item after the run. It leaves
// out an agent of a project that the person does not see, also where the receipt was kept while they still saw it.
func TestCommandReversalNamesNoLaterAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	const project, writer = "VAULT", "a-later-agent-of-the-vault"
	for name, hiddenFirst := range map[string]bool{"hidden_before_the_reversal": true, "hidden_after_the_reversal": false} {
		t.Run(name, func(t *testing.T) {
			w := testserver.NewCommandWitness(t)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Existing ferry work")
			testserver.CreateTestIssue(t, w.Bob, project, "Private dock work")
			path, client := w.Propose(t, "Create the dock schedule", agentwire.PlanChange{
				Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{
					"project": apitest.CommandWitnessProject, "parent": parent, "title": "New dock schedule",
				}),
			})
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the issue creation", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil {
				t.Fatalf("created issue effect = %+v, %v", landings, err)
			}
			issue := landings[0].Effect.Item
			post := testserver.CreatedID(t, apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A later dock note"}, ""))
			apitest.SeedExec(t, w.Db, "the later agent", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, writer, project)
			apitest.SeedExec(t, w.Db, "the later agent as the author of the note's event", `update events set
				actor = jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text)
				where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2`, issue, post, writer, project)
			hide := func() {
				t.Helper()
				apitest.SeedExec(t, w.Db, "make the later agent's project private", `update projects set owner=$1, visibility='private' where key=$2`,
					apitest.CommandWitnessBob, project)
			}
			send := func() *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-later-agent")
				response := httptest.NewRecorder()
				w.Alice.ServeHTTP(response, request)
				return response
			}
			require := func(what string, response *httptest.ResponseRecorder, want *goingplan.UndoWriter) {
				t.Helper()
				apitest.RequireCommandStatus(t, what, response, http.StatusOK)
				body := response.Body.String()
				undo := apitest.DecodeBody[goingplan.Undo](t, response)
				if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].OK {
					t.Fatalf("%s: %s, want one field that a later write kept", what, body)
				}
				if by := undo.Lines[0].Fields[0].By; (by == nil) != (want == nil) || by != nil && *by != *want ||
					strings.Contains(body, writer) != (want != nil) {
					t.Errorf("%s: %s, want the later writer %+v", what, body, want)
				}
			}
			if hiddenFirst {
				hide()
				require("reverse the run", send(), nil)
				require("repeat the reversal under its key", send(), nil)
			} else {
				require("reverse the run", send(), &goingplan.UndoWriter{Kind: "session", ID: writer})
				hide()
				if repeat := send(); repeat.Code != http.StatusNotFound || strings.Contains(repeat.Body.String(), writer) {
					t.Errorf("the repeat of a receipt whose writer is hidden by now: %d %s, want 404 without the writer", repeat.Code, repeat.Body)
				}
			}
			require("read the saved reversal without a key", apitest.ReverseCommand(w.Alice, path), nil)
		})
	}
}

func TestAKeyedReversalWhoseCommitFailsLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		failedRow int
	}{
		{name: "before_any_row_is_reversed", failedRow: 1},
		{name: "after_one_row_is_reversed", failedRow: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := testserver.NewCommandWitness(t)
			first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "First chart")
			second := w.NewChild(t, "Second chart", first)
			path, client := w.Propose(t, "Publish both charts",
				apitest.E4Rename(t, first, "First public chart"), apitest.E4Rename(t, second, "Second public chart"))
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve both rows",
				w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
			applied := w.Issues(t)

			failed := false
			failTheRow := func(ctx context.Context, tx pgx.Tx) error {
				if failed {
					return nil
				}
				if err := tx.QueryRow(ctx, `select exists (select from going_plan_landings
					where run_id = $1::uuid and row = $2 and reversal is not null)`, plan.Run, tc.failedRow).Scan(&failed); err != nil {
					return err
				}
				if failed {
					return errors.New("the test fails the commit of the row's reversal")
				}
				return nil
			}
			send := func(ctx context.Context) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(ctx, http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-after-a-failed-commit")
				req.AddCookie(w.AliceCookie)
				res := httptest.NewRecorder()
				w.Handler.ServeHTTP(res, req)
				return res
			}

			broken := send(store.WithBeforeRequestWriteCommit(t.Context(), failTheRow))
			if !failed {
				t.Fatalf("no commit of row %d's reversal was failed: HTTP %d %s", tc.failedRow, broken.Code, broken.Body)
			}
			if broken.Code != http.StatusInternalServerError {
				t.Errorf("the reversal whose commit failed: HTTP %d %s, want 500", broken.Code, broken.Body)
			}
			again := send(t.Context())
			if again.Code != http.StatusOK || apitest.Replayed(again) {
				t.Fatalf("the same reversal sent again under its key: HTTP %d %s (replayed=%t), want 200 run",
					again.Code, again.Body, apitest.Replayed(again))
			}
			undo := apitest.DecodeBody[goingplan.Undo](t, again)
			if undo.Run != plan.Run || len(undo.Lines) != 2 {
				t.Fatalf("the retry did not answer both rows: %s", again.Body)
			}
			for i, line := range undo.Lines {
				if line.Row != 1-i || len(line.Fields) != 1 || line.Fields[0].Field != "title" || !line.Fields[0].OK {
					t.Fatalf("the retry did not answer the reversed rows newest first: %s", again.Body)
				}
			}
			apitest.E4IssueTitle(t, w.Alice, first, "", "First chart")
			apitest.E4IssueTitle(t, w.Alice, second, "", "Second chart")
			for _, issue := range applied {
				if got := apitest.CountRows(t, w.Db, `select count(*) from events where issue_key = $1 and seq > $2`, issue.Key, issue.Seq); got != 1 {
					t.Errorf("both tries left %d events on %s, want the one of its reversal", got, issue.Key)
				}
			}
		})
	}
}

func TestAKeyedReversalWhoseWriteAnswersNothingLandsThroughARetry(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})

	canonical := (*api.ServerGoingWritesForTest(w.Server))
	silent := http.NewServeMux()
	silent.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-after-no-answer")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}
	(*api.ServerGoingWritesForTest(w.Server)) = silent
	broken := send()
	(*api.ServerGoingWritesForTest(w.Server)) = canonical
	if broken.Code != http.StatusInternalServerError {
		t.Errorf("the reversal whose write answered nothing: HTTP %d %s, want 500", broken.Code, broken.Body)
	}
	again := send()
	if again.Code != http.StatusOK || apitest.Replayed(again) {
		t.Fatalf("the same reversal sent again under its key: HTTP %d %s (replayed=%t), want 200 run", again.Code, again.Body, apitest.Replayed(again))
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}

func TestAReversalWhoseKeyAnotherAttemptTookSaysSo(t *testing.T) {
	t.Parallel()
	const key = "reverse-under-a-lost-key"
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "First chart")
	second := w.NewChild(t, "Second chart", first)
	path, client := w.Propose(t, "Publish both charts",
		apitest.E4Rename(t, first, "First public chart"), apitest.E4Rename(t, second, "Second public chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both rows",
		w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
	reversed := func() int64 {
		t.Helper()
		return apitest.CountRows(t, w.Db, `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`, plan.Run)
	}

	canonical := (*api.ServerGoingWritesForTest(w.Server))
	taken := http.NewServeMux()
	taken.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		if reversed() == 1 {
			apitest.SeedExec(t, w.Db, "another attempt takes the key over, and stops", `update request_keys
				set attempt = attempt + 1, leased_at = now() - interval '2 minutes' where idempotency_key = $1`, key)
		}
		canonical.ServeHTTP(rw, r)
	})
	(*api.ServerGoingWritesForTest(w.Server)) = taken
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}
	lost := send()
	(*api.ServerGoingWritesForTest(w.Server)) = canonical
	if code, _ := testserver.RefusalOf(t, lost); lost.Code != http.StatusConflict || code != apicode.KeyInFlight.Name() {
		t.Fatalf("the reversal that lost its key: HTTP %d %s, want 409 %s", lost.Code, lost.Body, apicode.KeyInFlight.Name())
	}
	if got := reversed(); got != 1 {
		t.Fatalf("the reversal that lost its key after one row left %d rows reversed, want 1", got)
	}
	again := send()
	if again.Code != http.StatusOK || apitest.Replayed(again) {
		t.Fatalf("the same reversal sent again under its key: HTTP %d %s (replayed=%t), want 200 run", again.Code, again.Body, apitest.Replayed(again))
	}
	apitest.E4IssueTitle(t, w.Alice, first, "", "First chart")
	apitest.E4IssueTitle(t, w.Alice, second, "", "Second chart")
}

func TestAKeyedReversalOfAnItemThatKeepsChangingIsRefusedAndKept(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})

	canonical, edits := (*api.ServerGoingWritesForTest(w.Server)), 0
	edited := http.NewServeMux()
	edited.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		edits++
		apitest.RequireCommandStatus(t, "Bob edits the item as its reversal is written", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
			"/api/v2/issues/"+issue, map[string]any{"labels": []string{fmt.Sprintf("edit-%d", edits)}}, ""), http.StatusOK)
		canonical.ServeHTTP(rw, r)
	})
	(*api.ServerGoingWritesForTest(w.Server)) = edited
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}
	refused := send("reverse-a-changing-item")
	apitest.RequireCommandStatus(t, "reverse an item that changes at each try", refused, http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, refused); code != apicode.GoingPlanChanged.Name() || edits == 0 {
		t.Fatalf("after %d edits the reversal answered %s, want %s", edits, refused.Body, apicode.GoingPlanChanged.Name())
	}

	(*api.ServerGoingWritesForTest(w.Server)) = canonical
	before := w.Issues(t)
	again := send("reverse-a-changing-item")
	if again.Code != http.StatusConflict || !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), refused.Body.Bytes()) {
		t.Fatalf("the refused reversal sent again under its key: HTTP %d %s (replayed=%t), want its refusal replayed",
			again.Code, again.Body, apitest.Replayed(again))
	}
	w.Unchanged(t, before)
	apitest.RequireCommandStatus(t, "reverse the settled item under a new key", send("reverse-the-settled-item"), http.StatusOK)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}

func TestCommandRejectionDoesNotReleaseRows(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, _ := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	before := w.Issues(t)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "reject", "plan": plan.Number, "version": plan.Version,
	}, "")
	apitest.RequireCommandStatus(t, "reject review", res, http.StatusOK)
	if got := w.ReadPlan(t, path); got.State != "rejected" || got.Rows[0].State != "skipped" {
		t.Fatalf("rejected review did not settle the plan: %+v", got)
	}
	apitest.RequireCommandStatus(t, "rejected plan cannot later be approved", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusConflict)
	w.Unchanged(t, before)
}

func TestApprovedCommandResumesAfterLeaseLossBeforeSavingTheStep(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "First chart")
	second := w.NewChild(t, "Second chart", first)
	path, client := w.Propose(t, "Publish both charts",
		apitest.E4Rename(t, first, "First public chart"), apitest.E4Rename(t, second, "Second public chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both rows", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
	initial := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &initial.PlanRow, Tool: initial.Tool, Arguments: initial.Arguments}
	answer, err := client.Call(t.Context(), req)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("apply first row: %d %s (%v)", answer.Status, answer.Body, err)
	}
	after := w.Issues(t)
	if err := goingrun.ReleaseClaim(t.Context(), w.Db.Pool, run.ID, run.LeaseToken); err != nil {
		t.Fatal(err)
	}
	resumed, nextStep := apitest.ClaimCommandRows(t, client, plan.Run, []int{1})
	if resumed.LeaseToken == run.LeaseToken || nextStep <= step {
		t.Fatalf("takeover did not advance the lease and call key: old step %d, next %d", step, nextStep)
	}
	req.LeaseToken = resumed.LeaseToken
	if replay, err := client.Call(t.Context(), req); err != nil || replay.Status != http.StatusOK {
		t.Fatalf("replay after takeover: %d %s (%v)", replay.Status, replay.Body, err)
	}
	w.Unchanged(t, after)
	row := resumed.Rows[0]
	res, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: resumed.LeaseToken,
		Step: nextStep, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("apply remaining row: %d %s (%v)", res.Status, res.Body, err)
	}
	apitest.E4IssueTitle(t, w.Alice, first, "", "First public chart")
	apitest.E4IssueTitle(t, w.Alice, second, "", "Second public chart")
	var writes, effects int
	err = w.Db.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key in ($2, $3) and type = 'issue.updated'
		  and actor->>'id' = 'alice@d.example' and actor->'act'->>'run' = $1::text),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null)`,
		plan.Run, first, second).Scan(&writes, &effects)
	if err != nil || writes != 2 || effects != 2 {
		t.Fatalf("expected two canonical actor-marked writes and two committed effects: %d and %d (%v)", writes, effects, err)
	}
}

func TestApprovedCommandChecksTheIssueAgainAfterReview(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	apitest.RequireCommandStatus(t, "Bob edits after approval", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]string{"title": "Bob's corrected chart"}, ""), http.StatusOK)
	before := w.Issues(t)
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
	w.Unchanged(t, before)
	fresh := w.ReadPlan(t, path)
	if fresh.Run != run.ID || fresh.Number != plan.Number || fresh.State != "waiting" ||
		fresh.Version == plan.Version || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" ||
		!bytes.Contains(fresh.Rows[0].Before, []byte("Bob's corrected chart")) {
		t.Fatalf("the row must show the intervening edit without applying: %+v", fresh)
	}
	var state string
	var leaseCleared bool
	if err := w.Db.Pool.QueryRow(t.Context(), `select state,
		lease_owner is null and lease_token is null and lease_ends_at is null
		from going_runs where id = $1::uuid`, run.ID).Scan(&state, &leaseCleared); err != nil {
		t.Fatal(err)
	}
	if state != "waiting" || !leaseCleared {
		t.Errorf("refreshed run state = %q, lease cleared = %t; want waiting with no lease", state, leaseCleared)
	}
	claim, err := goingrun.Claim(t.Context(), w.Db.Pool, "command-refresh-before-review", 1)
	if err != nil || claim != nil {
		t.Fatalf("worker claimed the run before its fresh review: %+v (%v)", claim, err)
	}
	err = client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone})
	apitest.RequireAgentCode(t, err, agentwire.CodeStaleLease)
	w.Unchanged(t, before)

	tick := apitest.CommandTick{Row: 0, Tick: true}
	apitest.RequireCommandStatus(t, "owner cannot approve the superseded version", w.Review(t, path, plan, tick), http.StatusConflict)
	apitest.RequireCommandStatus(t, "owner approves the refreshed version", w.Review(t, path, fresh, tick), http.StatusOK)
	resumed, resumedStep := apitest.ClaimCommandRows(t, client, run.ID, []int{0})
	if resumed.LeaseToken == run.LeaseToken {
		t.Fatal("the reviewed run resumed under the superseded lease")
	}
	reviewed := resumed.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: resumed.ID, LeaseToken: resumed.LeaseToken,
		Step: resumedStep, Call: 1, Kind: agentwire.KindRoute, Row: &reviewed.PlanRow, Tool: reviewed.Tool, Arguments: reviewed.Arguments})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("apply the refreshed row: HTTP %d %s (%v)", answer.Status, answer.Body, err)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
	if err := client.End(t.Context(), agentwire.EndRequest{Run: resumed.ID, LeaseToken: resumed.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func TestCommandReviewReleasesOnlyExplicitlyTickedRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ticks []apitest.CommandTick
	}{
		{name: "only_first_row_released", ticks: []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 2, Tick: true}}},
		{name: "no_rows_sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "First chart")
			second := w.NewChild(t, "Second chart", first)
			change0 := apitest.E4Rename(t, first, "First public chart")
			change1 := apitest.E4Rename(t, second, "Second public chart")
			third := w.NewChild(t, "Third chart", first)
			change2 := apitest.E4Rename(t, third, "Third public chart", 1)
			path, client := w.Propose(t, "Publish the three charts", change0, change1, change2)
			plan := w.ReadPlan(t, path)
			before := w.Issues(t)
			res := w.Review(t, path, plan, tc.ticks...)
			w.Unchanged(t, before)

			if len(tc.ticks) == 0 {
				if res.Code == http.StatusBadRequest {
					if got := apitest.DecodeBody[struct{ Code string }](t, res).Code; got != apicode.GoingPlanReviewInput.Name() {
						t.Fatalf("empty review refused for the wrong reason: %s", res.Body)
					}
				} else {
					apitest.RequireCommandStatus(t, "review with no rows", res, http.StatusOK)
				}
				kept := w.ReadPlan(t, path)
				for _, row := range kept.Rows {
					if row.State == "approved" || row.State == "done" {
						t.Errorf("empty review released row %d: %+v", row.Number, row)
					}
				}
				claim, err := goingrun.Claim(t.Context(), w.Db.Pool, "command-empty-review", 1)
				if err != nil || claim != nil {
					t.Fatalf("empty review released a claimable run: %+v (%v)", claim, err)
				}
				w.Unchanged(t, before)
				return
			}

			apitest.RequireCommandStatus(t, "review with an explicitly ticked dependent of an omitted row", res, http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("apply the selected row: HTTP %d %s (%v)", answer.Status, answer.Body, err)
			}
			apitest.E4IssueTitle(t, w.Alice, first, "", "First public chart")
			afterFirst := w.Issues(t)
			_, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step + 1, Call: 1, Kind: agentwire.KindRoute,
				Row: &agentwire.PlanRow{Plan: plan.Number, Row: 1}, Tool: change1.Tool, Arguments: change1.Arguments})
			apitest.RequireAgentCode(t, err, agentwire.CodeWriteNotApproved)
			apitest.E4IssueTitle(t, w.Alice, second, "", "Second chart")
			apitest.E4IssueTitle(t, w.Alice, third, "", "Third chart")
			w.Unchanged(t, afterFirst)
		})
	}
}

func TestSignedCookieCommandApproval(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	before := w.Issues(t)
	res := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
	apitest.RequireCommandStatus(t, "approve with a current signed cookie", res, http.StatusOK)
	w.Unchanged(t, before)
	var sessionRecorded bool
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(p.approver_kind = 'sign_in'
		and p.approver_generation = s.generation and p.approver_expires_at > statement_timestamp(), false)
		from going_plans p cross join user_sessions s
		where p.run_id = $1::uuid and p.plan = $2 and s.login = $3`,
		plan.Run, plan.Number, apitest.CommandWitnessAlice).Scan(&sessionRecorded); err != nil || !sessionRecorded {
		t.Fatalf("approval did not record the owner's live signed session: %t (%v)", sessionRecorded, err)
	}
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
}

func TestSignedCookieCommandApprovalRechecksAfterThePlanFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, revoke string
	}{
		{name: "unchanged"},
		{name: "generation_revoked", revoke: `update user_sessions set generation = generation + 1 where login = $1`},
		{name: "membership_ended", revoke: `update people set refresh_token = null, confirmed_at = null where email = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
			path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
			plan := w.ReadPlan(t, path)
			before := w.Issues(t)
			ctx := t.Context()
			holder, err := w.Db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `lock table going_run_events in share mode`); err != nil {
				t.Fatal(err)
			}
			req := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
				"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
			}, "")
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, req)
				responses <- res
			}()
			testwait.Until(t, "the signed-in review to reach its plan frame", func() (int, bool) {
				select {
				case early := <-responses:
					t.Fatalf("review answered before reaching its frame: HTTP %d %s", early.Code, early.Body)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			if tc.revoke != "" {
				if tag, err := holder.Exec(ctx, tc.revoke, apitest.CommandWitnessAlice); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reviewer's sign-in: %s (%v)", tag, err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			res := apitest.AwaitResponse(t, responses)
			w.Unchanged(t, before)
			if tc.revoke == "" {
				apitest.RequireCommandStatus(t, "review with unchanged sign-in", res, http.StatusOK)
				apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
				apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
				return
			}
			apitest.RequireCommandStatus(t, "review after its sign-in ended", res, http.StatusConflict)
			var state, version string
			var keptApproval bool
			if err := w.Db.Pool.QueryRow(ctx, `select state, version, approver_kind is not null
				from going_plans where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number).
				Scan(&state, &version, &keptApproval); err != nil {
				t.Fatal(err)
			}
			if state != "waiting" || version != plan.Version || keptApproval {
				t.Fatalf("refused review left a plan change: %s %s approval=%t", state, version, keptApproval)
			}
		})
	}
}

func requestKeyStatements(sent []apitest.SentStatement) []string {
	var found []string
	for _, statement := range sent {
		if strings.Contains(statement.Sql, "request_keys") || strings.Contains(statement.Sql, "request_key_steps") {
			found = append(found, statement.Sql)
		}
	}
	return found
}

func TestReversalRefusesASuppliedBodyBeforeAnyKeyRead(t *testing.T) {
	t.Parallel()
	reads := &apitest.AccessCaseReads{}
	f := testserver.SeedCommandDocument(t, testserver.NewCookieCommandWitness(t, storetest.TracedStore(t, storetest.Open(t), reads), false))
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	path := apitest.CommandBarRuns + "/" + plan.Run + "/reversal"
	headerRun := func(author, words string) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(f.Server, store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: author}, "", words)
		if err != nil {
			t.Fatal(err)
		}
		apitest.RunWindowAhead(t, f.Db, run.ID)
		return run.ID
	}
	live := headerRun(apitest.CommandWitnessAlice, "A live header run.")
	expired := headerRun(apitest.CommandWitnessAlice, "An expired header run.")
	apitest.SeedExec(t, f.Db, "expire the header run", `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, expired)
	other := headerRun(apitest.CommandWitnessBob, "Another person's header run.")

	send := func(signIn func(*http.Request), key, run string, body io.ReadCloser) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, path, nil)
		request.Body = body
		signIn(request)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		if run != "" {
			request.Header.Set(contracts.GoingRunHeader, run)
		}
		reads.Take()
		answer := httptest.NewRecorder()
		f.Handler.ServeHTTP(answer, request.WithContext(context.WithValue(t.Context(), apitest.AccessCaseHandlerStatements{}, true)))
		return answer, requestKeyStatements(reads.Take())
	}
	bySignIn := func(request *http.Request) { request.AddCookie(f.AliceCookie) }
	state := func() map[string]string {
		t.Helper()
		tables := apitest.DatabaseFingerprint(t, f.Db)
		delete(tables, "agent_tokens")
		return tables
	}

	const unused, inFlight, kept = "reversal-body-unused", "reversal-body-in-flight", "reversal-body-kept"
	first, read := send(bySignIn, kept, "", http.NoBody)
	apitest.RequireCommandStatus(t, "reverse the stored suggestion", first, http.StatusOK)
	if len(read) == 0 {
		t.Fatal("the admitted reversal sent no statement on its request key, so the observer proves nothing")
	}
	held := httptest.NewRequest(http.MethodPut, path, nil)
	held.SetPathValue("id", plan.Run)
	testserver.HoldRequestKey(t, f.Db, apitest.HeldKey{Login: apitest.CommandWitnessAlice, Key: inFlight, Request: held, Pattern: "/api/v2/going-runs/{id}/reversal"})
	token := apitest.MintPersonalToken(t, f.Alice, "", "reversal by token", []string{model.ScopePerson})
	byToken := func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token.Token) }
	testserver.AwaitSettledDocuments(t, f.Db)
	before := state()

	bodies := map[string]func() io.ReadCloser{
		"a null":    func() io.ReadCloser { return io.NopCloser(strings.NewReader("null")) },
		"an empty":  func() io.ReadCloser { return io.NopCloser(strings.NewReader("")) },
		"an absent": func() io.ReadCloser { return http.NoBody },
	}
	for _, caller := range []struct {
		name   string
		signIn func(*http.Request)
		bodies []string
		status int
		code   apicode.Code
	}{
		{"a signed-in person", bySignIn, []string{"a null", "an empty"}, http.StatusBadRequest, apicode.GoingPlanReviewInput},
		{"a personal token", byToken, []string{"a null", "an empty", "an absent"}, http.StatusForbidden, apicode.OAuthScopeRequired},
	} {
		for _, header := range []struct{ name, run string }{
			{"no run", ""}, {"a live run", live}, {"a malformed run", "not-a-run"}, {"a missing run", uuid.NewString()},
			{"an expired run", expired}, {"another person's run", other},
		} {
			t.Run(caller.name+" naming "+header.name, func(t *testing.T) {
				for _, key := range []string{unused, inFlight, kept} {
					for _, body := range caller.bodies {
						answer, read := send(caller.signIn, key, header.run, bodies[body]())
						if code, _ := testserver.RefusalOf(t, answer); answer.Code != caller.status || code != caller.code.Name() ||
							apitest.Replayed(answer) || answer.Header().Get(contracts.IdempotencyKeyHeader) != "" {
							t.Errorf("%s body under the key %s: HTTP %d %s replayed=%t, want a fresh %d %s that echoes no key",
								body, key, answer.Code, answer.Body, apitest.Replayed(answer), caller.status, caller.code.Name())
						}
						if len(read) != 0 {
							t.Errorf("%s body under the key %s read the request keys before its refusal: %v", body, key, read)
						}
					}
				}
			})
		}
	}

	unkeyed, read := send(bySignIn, "", expired, bodies["a null"]())
	if code, _ := testserver.RefusalOf(t, unkeyed); unkeyed.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.Name() || len(read) != 0 {
		t.Errorf("a body without a key, naming an expired run: HTTP %d %s, statements on the request keys %v; want 404 %s and none",
			unkeyed.Code, unkeyed.Body, read, apicode.GoingRequestNotFound.Name())
	}
	waiting, read := send(bySignIn, inFlight, "", http.NoBody)
	if code, _ := testserver.RefusalOf(t, waiting); waiting.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight || len(read) == 0 {
		t.Errorf("no body under the key in flight: HTTP %d %s after %d statements on the request keys, want 409 %s from its key",
			waiting.Code, waiting.Body, len(read), contracts.IdempotencyKeyInFlight)
	}
	repeat, read := send(bySignIn, kept, "", http.NoBody)
	if repeat.Code != first.Code || !apitest.Replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), first.Body.Bytes()) || len(read) == 0 {
		t.Errorf("no body under the kept key: HTTP %d %s replayed=%t after %d statements on the request keys, want the first answer %s from its key",
			repeat.Code, repeat.Body, apitest.Replayed(repeat), len(read), first.Body)
	}
	apitest.AssertUnchanged(t, "the refused and repeated reversals", before, state())
}

func TestReversalRechecksSignInAfterTheRunHeaderRead(t *testing.T) {
	t.Parallel()
	gate, reads := storetest.NewStatementGate(), &apitest.AccessCaseReads{}
	f := testserver.SeedCommandDocument(t, testserver.NewCookieCommandWitness(t, storetest.TracedStore(t, storetest.Open(t), multitracer.New(storetest.CallersStatement(gate), reads)), false))
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	header, err := api.ServerRecordGoingRequestForTest(f.Server, store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice}, "", "A live header run.")
	if err != nil {
		t.Fatal(err)
	}
	apitest.RunWindowAhead(t, f.Db, header.ID)
	const key = "reversal-sign-in-ends-during-the-header-read"
	send := func(cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, apitest.CommandBarRuns+"/"+plan.Run+"/reversal", nil)
		request.AddCookie(cookie)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set(contracts.GoingRunHeader, header.ID)
		answer := httptest.NewRecorder()
		f.Handler.ServeHTTP(answer, request.WithContext(context.WithValue(t.Context(), apitest.AccessCaseHandlerStatements{}, true)))
		return answer
	}
	testserver.AwaitSettledDocuments(t, f.Db)
	before := apitest.DatabaseFingerprint(t, f.Db)

	parts := strings.Split(f.AliceCookie.Value, ".")
	if len(parts) != 5 {
		t.Fatalf("the session cookie has %d parts, want 5", len(parts))
	}
	expiry := time.Now().Add(3 * time.Second).Truncate(time.Millisecond)
	parts[3] = strconv.FormatInt(expiry.UnixMilli(), 10)
	payload := strings.Join(parts[:4], ".")
	signature := hmac.New(sha256.New, []byte("signing-key"))
	signature.Write([]byte(payload))
	ending := *f.AliceCookie
	ending.Value = payload + "." + hex.EncodeToString(signature.Sum(nil))
	verifies := func() bool {
		_, valid := auth.VerifySession(ending.Value, apitest.TestSigningKey)
		return valid
	}
	reached := false
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select author, now() < ends_at from going_requests")
	}, func(context.Context, *pgx.Conn) {
		reached = true
		if !verifies() {
			t.Fatal("the cookie expired before the request read its run header")
		}
		testwait.Span(t, time.Until(expiry), "the cookie's own expiry is a time on the server's clock, and nothing else ends it")
		if verifies() {
			t.Fatal("the cookie still verifies at its expiry")
		}
	})
	reads.Take()
	ended := send(&ending)
	if !reached {
		t.Fatalf("the reversal answered HTTP %d %s before it read its run header", ended.Code, ended.Body)
	}
	if code, _ := testserver.RefusalOf(t, ended); ended.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() ||
		ended.Header().Get(contracts.IdempotencyKeyHeader) != "" {
		t.Errorf("a sign-in that ended during the header read: HTTP %d %s, want 403 %s that echoes no key", ended.Code, ended.Body, apicode.OAuthScopeRequired.Name())
	}
	if read := requestKeyStatements(reads.Take()); len(read) != 0 {
		t.Errorf("a sign-in that ended during the header read reached the request keys: %v", read)
	}
	apitest.AssertUnchanged(t, "a sign-in that ended during the header read", before, apitest.DatabaseFingerprint(t, f.Db))

	again := send(f.AliceCookie)
	apitest.RequireCommandStatus(t, "the same key under a sign-in that stands", again, http.StatusOK)
	if apitest.Replayed(again) {
		t.Errorf("the reversal under a sign-in that stands replayed an answer: %s", again.Body)
	}
}

func TestSignedCookieCommandUndo(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the setup row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")

	browser := testserver.NewCookieCommandWitness(t, w.Db, false)
	res := apitest.ReverseCommand(browser.Alice, path)
	apitest.RequireCommandStatus(t, "reverse a landed issue edit with a current signed cookie", res, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, res)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 ||
		len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
		t.Fatalf("Undo did not reverse the landed title: %s", res.Body)
	}
	apitest.E4IssueTitle(t, browser.Alice, issue, "", "Unpublished chart")
}

func TestConcurrentSignedCookieCommandUndoRecordsOneEffect(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the setup row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
	before := w.Issues(t)
	apitest.RequireCommandStatus(t, "JSON null is not a bodyless reversal", apitest.DispatchRequest(t, w.Alice,
		http.MethodPut, path+"/reversal", json.RawMessage("null"), ""), http.StatusBadRequest)
	w.Unchanged(t, before)

	ctx := t.Context()
	holder, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- apitest.ReverseCommand(w.Alice, path) }()
	}
	testwait.Until(t, "both reversals to queue behind the issue lock", func() (int, bool) {
		select {
		case early := <-responses:
			t.Fatalf("reversal answered before reaching its lock: HTTP %d %s", early.Code, early.Body)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 2
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := apitest.AwaitResponse(t, responses), apitest.AwaitResponse(t, responses)
	apitest.RequireCommandStatus(t, "first concurrent reversal", first, http.StatusOK)
	apitest.RequireCommandStatus(t, "second concurrent reversal", second, http.StatusOK)
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) {
		t.Fatalf("concurrent reversals returned different receipts: %s vs %s", first.Body, second.Body)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
	var edits int
	if err := w.Db.Pool.QueryRow(ctx, `select count(*) from events
		where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run).
		Scan(&edits); err != nil || edits != 2 {
		t.Fatalf("want one original edit and one reversal, got %d command edits (%v)", edits, err)
	}
}
