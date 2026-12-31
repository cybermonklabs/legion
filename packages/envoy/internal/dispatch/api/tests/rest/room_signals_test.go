//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const issueOpenNotifyChannel = "dispatch_issue_open_changed"

// Postgres folds repeated notifications of one key within a transaction, even when a close writes
// closed_at twice. The subtest's server must stop before the recorder is read because stopping it
// flushes the bus.
func TestEachCloseAndReopenWakesTheTriggerAndTheBus(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	names, want := map[string]string{}, map[string]int{}
	if !t.Run("the writes", func(t *testing.T) {
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
			DocumentClock: clocktest.Held(), ParentStatusRuleProjects: []string{apitest.RuleProject}, Rooms: rooms,
		})
		apitest.CreateTestProject(t, handler, apitest.RuleProject)
		rig := testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
		notices := listenDocChannels(t, database)
		if _, err := notices.conn.Exec(testwait.Context(t), "listen "+issueOpenNotifyChannel); err != nil {
			t.Fatalf("listen %s: %v", issueOpenNotifyChannel, err)
		}
		file := func(title, status, parent string, signals int) string {
			key := rig.File(t, title, status, parent)
			names[key] = title
			if signals > 0 {
				want[key] = signals
			}
			return key
		}

		file("closed", "done", "", 1)
		apitest.SetIssueStatus(t, handler, file("closed and reopened", "done", "", 2), "backlog")
		again := file("closed timestamp changed", "done", "", 1)
		apitest.AssertRefusedOnClosedIssue(t, "a repeated close", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+again, map[string]string{"status": "done"}, "alice"))
		apitest.SeedExec(t, database, "a closed timestamp change without an application bus publish", `
			update issues set closed_at = closed_at + interval '1 second' where key = $1
		`, again)

		upper := file("closed upper", "in_progress", file("open top", "in_progress", "", 0), 2)
		lower := file("closed lower", "in_progress", upper, 2)
		leaf := file("closed leaf", "done", lower, 2)
		apitest.SetIssueStatus(t, handler, lower, "done")
		apitest.SetIssueStatus(t, handler, upper, "done")
		apitest.SetIssueStatus(t, handler, leaf, "backlog")

		refused := file("refused at its commit", "in_progress", "", 0)
		apitest.SeedExec(t, database, "the refusal of a close at its commit", `
			create function refuse_close() returns trigger language plpgsql as $$
			begin
				if new.issue_key = '`+refused+`' then
					raise exception 'the test refuses this close at its commit';
				end if;
				return new;
			end $$;
			create constraint trigger refuse_close after insert on events
				deferrable initially deferred for each row execute function refuse_close();
		`)
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+refused, map[string]string{"status": "done"}, "alice"); response.Code < http.StatusInternalServerError {
			t.Fatalf("the close refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
		}
		rig.RequireIssue(t, refused, "in_progress", "")

		noticed := map[string]int{}
		for _, notice := range notices.collect(t) {
			if notice.channel == issueOpenNotifyChannel {
				noticed[notice.payload]++
			}
		}
		wantNotices := maps.Clone(want)
		wantNotices[again] = 2
		if !maps.Equal(noticed, wantNotices) {
			t.Fatalf("the trigger named %v, want %v; the issues are %v", noticed, wantNotices, names)
		}
	}) {
		return
	}

	signalled := map[string]int{}
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeIssue {
			signalled[signal.Issue]++
		}
	}
	if !maps.Equal(signalled, want) {
		t.Errorf("the bus named %v, want %v; the issues are %v", signalled, want, names)
	}
}

func TestACommittedRemovalOrRetirementHasOneSignal(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	want := map[string][]roombus.Change{}
	removals := t.Run("removals", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Rooms: rooms})
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Removed documents", "# Spec\n")
		removed := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
		refused := apitest.EmptyDocument(t, handler, issue.Key, "Refused notes")
		apitest.SeedExec(t, database, "the refusal of the second removal at its commit", `
			create function refuse_removal() returns trigger language plpgsql as $$
			begin
				if new.type = 'artifact.removed' and strpos(new.payload::text, '`+refused.ID+`') > 0 then
					raise exception 'the test refuses this removal at its commit';
				end if;
				return new;
			end $$;
			create constraint trigger refuse_removal after insert on events
				deferrable initially deferred for each row execute function refuse_removal();
		`)
		apitest.RemovedDocument(t, handler, removed.ID)
		if response := apitest.RemoveDocument(t, handler, refused.ID); response.Code < http.StatusInternalServerError {
			t.Fatalf("the removal refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
		}
		want[removed.ID] = []roombus.Change{roombus.ChangeRemoved}
	})
	retirement := t.Run("a retirement", func(t *testing.T) {
		rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{Rooms: rooms})
		testserver.AwaitSettledDocuments(t, rig.Database)
		for _, dryRun := range []bool{true, false} {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/issues/"+rig.Issue+"/artifacts/"+rig.Slug+"/premortem-convert",
				map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": dryRun}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the conversion with dry_run %t: status=%d body=%s", dryRun, response.Code, response.Body.String())
			}
		}
		want[rig.DocumentID] = []roombus.Change{roombus.ChangeRetired}
	})
	if !removals || !retirement {
		return
	}

	got := map[string][]roombus.Change{}
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeRemoved || signal.Change == roombus.ChangeRetired {
			got[signal.Room] = append(got[signal.Room], signal.Change)
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal[[]roombus.Change]) {
		t.Errorf("the bus carried the removals and retirements %v, want %v", got, want)
	}
}
