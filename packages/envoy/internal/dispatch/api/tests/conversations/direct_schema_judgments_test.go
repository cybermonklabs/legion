//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const newlyWaitingAsk = ":::ask{#q-install}\nA newly waiting question.\n:::\n"

//nolint:paralleltest // it installs a process-wide block schema.
func TestANoticeCommentAnInstallOvertakesIsJudgedAgain(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	rig := newNoticeReceiverRig(t)
	before := rig.fingerprint()
	checks := apitest.InstallAtDirectCommit(t, waiting)
	response := rig.Send("notice-daemon", "", rig.input(newlyWaitingAsk+"\n<!-- legion-outbox:7 -->"))
	requireNoticeAnswer(t, response, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	if *checks == 0 {
		t.Fatal("the notice reached no commit, so no install overtook it")
	}
	if after := rig.fingerprint(); after != before {
		t.Fatalf("the refused notice changed the stored rows from %s to %s", before, after)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAMessageRefusalAnInstallOvertakesIsJudgedAgain(t *testing.T) {
	for _, route := range []string{"issue", "agent"} {
		t.Run(route, func(t *testing.T) {
			ordinary, waiting := pmdoctest.WaitingCopySchema("poll"), pmdoctest.BothWaitingSchema("poll")
			pmdoctest.UseBlockSchema(t, waiting)
			tour := testserver.NewRouteTour(t)
			path, input := "/api/v1/agents/"+apitest.TourRecipient+"/messages", map[string]any{"body": newlyWaitingAsk, "delivery": "btw"}
			if route == "issue" {
				path, input = "/api/v1/issues/"+tour.Issue(t).Key+"/messages", map[string]any{"body": newlyWaitingAsk}
			}
			attempts := 0
			(*api.ServerDecodedWriteSteppedForTest(tour.Served)) = func() {
				attempts++
				if attempts == 1 {
					if err := pmdoc.Install(ordinary); err != nil {
						t.Errorf("install the schema whose ask waits on nobody: %v", err)
					}
				}
			}
			logged := apitest.CaptureLog(t)
			response := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, path, input, "alice")
			(*api.ServerDecodedWriteSteppedForTest(tour.Served)) = nil
			if response.Code != http.StatusCreated {
				t.Fatalf("the message = %d %s, want 201 under the installed schema", response.Code, response.Body.String())
			}
			if line := apitest.OneAccessLogLine(t, logged, 0); len(apitest.MembersNamed(line, "code")) != 0 {
				t.Errorf("the line of the stored message names the refusal of its overtaken attempt: %s", line)
			}
			if attempts != 2 {
				t.Fatalf("the message was judged %d times, want 2", attempts)
			}
			var stored int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from messages where body like '%A newly waiting question.%'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 1 {
				t.Fatalf("%d messages are stored, want 1", stored)
			}
			if err := pmdoc.Install(waiting); err != nil {
				t.Fatal(err)
			}
			refused := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, path, input, "alice")
			requireNoticeAnswer(t, refused, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
			apitest.Carries(t, apitest.OneAccessLogLine(t, logged, 1), "status=400", "code=DECISION_BLOCK_IN_BODY")
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedWriteAnswersOnlyThePeopleItsLastAttemptReached(t *testing.T) {
	link := "For [@Reader](dispatch://person/" + apitest.NamedPersonSilent + ")."
	for _, kind := range []string{"message", "ask", "answer"} {
		t.Run(kind, func(t *testing.T) {
			apitest.UseServedBlockSchema(t)
			f := testserver.NewNamedPersonFixture(t)
			apitest.NamedPersonStatus(t, "the owner names the person", f.Send(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
				"body": "The notes are here.", "mentions": []map[string]string{{"target": "person:" + apitest.NamedPersonSilent}},
			}, apitest.AccessOwner), http.StatusCreated)
			path, input, status := "/api/v1/issues/"+f.Issue+"/messages", map[string]any{"body": link}, http.StatusCreated
			switch kind {
			case "ask":
				path, input = "/api/v1/issues/"+f.Issue+"/asks", map[string]any{"question": "Can you review the notes? " + link}
			case "answer":
				path, input, status = "/api/v1/asks/"+f.OpenAsk(t, f.Issue)+"/answer", map[string]any{"text": link, "expected_edited_at": nil}, http.StatusOK
			}
			installed := pmdoctest.CalloutKindCreatableSince(t, 2)
			attempts := 0
			docs.OnTransactionSchemaCheckForTest(func() {
				attempts++
				if attempts > 1 {
					return
				}
				if err := pmdoc.Install(installed); err != nil {
					t.Errorf("install a schema at the first commit: %v", err)
				}
				if _, err := f.Database.Pool.Exec(context.Background(), `delete from item_person_mentions where login = $1`, apitest.NamedPersonSilent); err != nil {
					t.Errorf("remove the one row that shows the person to the writer: %v", err)
				}
			})
			testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
			response := f.Send(t, http.MethodPost, path, input, apitest.AccessRestricted)
			docs.OnTransactionSchemaCheckForTest(nil)
			apitest.NamedPersonStatus(t, "the write that an install overtook", response, status)
			if attempts < 2 {
				t.Fatalf("the write reached %d commits, want a repeat after the first", attempts)
			}
			apitest.RequireMentionPeople(t, response)
			var recorded int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from item_person_mentions where login = $1`, apitest.NamedPersonSilent).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded != 0 {
				t.Fatalf("%d mentions of the person are stored, want none", recorded)
			}
		})
	}
}

//nolint:paralleltest // it sets a process-wide commit hook and swaps the default logger.
func TestAnUnkeyedWriteItsClientClosedIsLoggedAs499(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A closed client", "Plain spec.")
	logged := apitest.CaptureDebugLog(t)
	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	docs.OnTransactionSchemaCheckForTest(closeClient)
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "A message whose client leaves."}, "alice")
	handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(ctx))
	if lines := apitest.RouteLines(t, logged, http.MethodPost, "/api/v1/issues/{key}/messages"); !apitest.OneLineReads(lines, accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status %d", lines, accesslog.StatusClientClosed)
	}
	if faults := apitest.ErrorLines(logged); len(faults) != 0 {
		t.Errorf("a write its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, issue.Key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("%d messages are stored after the client closed before the commit, want none", stored)
	}
}
