//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

func TestCommandReplyRecordsTerminalMetadata(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, version)
			refused := f.Send("/new", "steer", true)
			const refusal = "/new ran in this session and printed nothing."
			if reply := f.Body(refused.ID, refusal, "refused", false, http.StatusCreated); reply.Body != refusal {
				t.Fatalf("reply body was changed: %q", reply.Body)
			}
			stopped := f.Send("!echo hello", "steer", true)
			failure := f.Fail(stopped.ID, "Canceled before handoff.", "not_sent")
			f.Fail(stopped.ID, *failure.Error, "ran")

			deferred := f.Send("/cost", "steer", true)
			waiting := f.Body(deferred.ID, apitest.WaitingForCost, "", false, http.StatusCreated)
			f.Body(deferred.ID, "An attempted retry.", "refused", false, http.StatusOK)
			const ordinary = "I can explain the output later."
			f.Body(deferred.ID, ordinary, "", true, http.StatusCreated)
			f.Body(deferred.ID, ordinary, "refused", true, http.StatusOK)
			apitest.RequireCommandAnswer(t, f.Answers(), deferred, "not_known")

			const output = "123 tokens; 0 errors."
			terminal := f.Body(deferred.ID, output, "ran", true, http.StatusCreated)
			if terminal.Body != output || terminal.InReplyTo == nil || *terminal.InReplyTo != waiting.ID {
				t.Fatalf("terminal reply = %+v, want unchanged output under %s", terminal, waiting.ID)
			}
			f.Body(deferred.ID, output, "refused", true, http.StatusOK)
			f.Body(deferred.ID, "An ordinary follow-up.", "", true, http.StatusCreated)
			f.Body(deferred.ID, "A second claimed result.", "not_sent", true, http.StatusCreated)

			items := f.Answers()
			apitest.RequireCommandAnswer(t, items, refused, "refused")
			apitest.RequireCommandAnswer(t, items, stopped, "not_sent")
			apitest.RequireCommandAnswer(t, items, deferred, "ran")

			for _, mode := range []string{"steer", "aside"} {
				for _, tc := range []struct {
					name, body string
				}{
					{"bare slash", "/"},
					{"slash before words", "/ reply with one word"},
					{"slash before whitespace", "/ \t\r\n\u00a0\ufeff"},
					{"bare bang", "!"},
					{"bang before whitespace", "! \t\r\n\u00a0\ufeff"},
				} {
					t.Run("nameless/"+mode+"/"+tc.name, func(t *testing.T) {
						command := f.Send(tc.body, mode, true)
						const result = "A reported refusal."
						if reply := f.Body(command.ID, result, "refused", false, http.StatusCreated); reply.Body != result {
							t.Fatalf("reply body was changed: %q", reply.Body)
						}
						apitest.RequireCommandAnswer(t, f.Answers(), command, "refused")
					})
				}
			}
		})
	}
}

func TestCommandReplyOnlyTheAcceptedOriginalSessionMayReportAnOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version       int
		mode, invalid string
	}{
		{1, "steer", "INVALID_MESSAGE"}, {1, "aside", "INVALID_MESSAGE"},
		{2, "steer", "INVALID_COMMENT"}, {2, "aside", "INVALID_COMMENT"},
	} {
		t.Run(fmt.Sprintf("v%d/%s", tc.version, tc.mode), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, tc.version)
			refuse := func(id string, attempt int, session, outcome string, followUp bool, status int, code string) {
				t.Helper()
				response := f.Reply(id, attempt, session, followUp, map[string]any{"body": "A reported result.", "command_outcome": outcome})
				if response.Code != status || apitest.ResponseCode(t, response) != code {
					t.Fatalf("reply from %s to attempt %d: status=%d body=%s, want %d %s", session, attempt, response.Code, response.Body.String(), status, code)
				}
			}
			for _, tc := range []struct {
				body, mode string
				accept     bool
			}{
				{"Please run /cost.", "steer", true},
				{" !\u00a0\t", "steer", true},
				{"/cost", "aside", false},
				{"/cost", "btw", false},
				{"/cost", "steer", false},
			} {
				message := f.Send(tc.body, tc.mode, tc.accept)
				refuse(message.ID, 1, "s1", "ran", false, http.StatusForbidden, "REPLY_FORBIDDEN")
				f.Body(message.ID, "Ordinary reply is still allowed.", "", false, http.StatusCreated)
			}

			command := f.Send("/cost", tc.mode, true)
			for _, invalid := range []string{"", "unknown", "not_known"} {
				refuse(command.ID, 1, "s1", invalid, false, http.StatusBadRequest, tc.invalid)
			}
			retry := apitest.RetryDelivery(t, f.Handler, command.ID, "steer", "alice")
			if retry.Code != http.StatusCreated || apitest.DecodeBody[model.MessageDelivery](t, retry).Attempt != 2 {
				t.Fatalf("retry: status=%d body=%s, want attempt 2", retry.Code, retry.Body.String())
			}
			refuse(command.ID, 2, "s1", "ran", false, http.StatusForbidden, "REPLY_FORBIDDEN")
			refuse(command.ID, 1, "s2", "ran", false, http.StatusForbidden, "REPLY_FORBIDDEN")
			if ordinary := f.Reply(command.ID, 1, "s2", false, map[string]any{"body": "A plain reply from the successor."}); ordinary.Code != http.StatusCreated {
				t.Fatalf("successor's plain reply: status=%d body=%s", ordinary.Code, ordinary.Body.String())
			}
			refuse(command.ID, 1, "s1", "ran", true, http.StatusForbidden, "REPLY_FORBIDDEN")
			apitest.RequireCommandAnswer(t, f.Answers(), command, "not_known")
		})
	}
}

func TestCommandReplyOutcomeAppearsAtItsSettlementCut(t *testing.T) {
	t.Parallel()
	f := testserver.NewCommandReplyFixture(t, 1)
	deferred := f.Send("/cost", "aside", true)
	stopped := f.Send("!echo hello", "aside", true)
	f.Body(deferred.ID, apitest.WaitingForCost, "", false, http.StatusCreated)
	cut := func() time.Time {
		t.Helper()
		var at time.Time
		if err := f.Db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := cut()
	f.Body(deferred.ID, "123 tokens; 0 errors.", "ran", true, http.StatusCreated)
	f.Fail(stopped.ID, "Canceled before handoff.", "not_sent")
	after := cut()

	for _, tc := range []struct {
		at                time.Time
		deferred, stopped model.SessionAnswerCommandOutcome
	}{
		{before, "not_known", "not_known"},
		{after, "ran", "not_sent"},
	} {
		items, err := sessionanswers.List(asof.WithCut(t.Context(), asof.CutAt(tc.at)), f.Db.Pool, *model.ServerViewer, "s1", before.Add(-time.Hour), true, false)
		if err != nil {
			t.Fatalf("answers at %s: %v", tc.at, err)
		}
		apitest.RequireCommandAnswer(t, displaymodel.SessionAnswersWithTrees(items), deferred, tc.deferred)
		apitest.RequireCommandAnswer(t, displaymodel.SessionAnswersWithTrees(items), stopped, tc.stopped)
		legacy, err := sessionanswers.List(asof.WithCut(t.Context(), asof.CutAt(tc.at)), f.Db.Pool, *model.ServerViewer, "s1", before.Add(-time.Hour), false, false)
		if err != nil {
			t.Fatalf("legacy answers at %s: %v", tc.at, err)
		}
		apitest.RequireCommandAnswer(t, displaymodel.SessionAnswersWithTrees(legacy), deferred, tc.deferred)
		if tc.stopped == "not_known" {
			apitest.RequireCommandAnswer(t, displaymodel.SessionAnswersWithTrees(legacy), stopped, tc.stopped)
		} else {
			for _, item := range legacy {
				if item.ID == stopped.ID {
					t.Fatalf("legacy answers at %s include a failed-only command: %+v", tc.at, item)
				}
			}
		}
	}
}

func TestCommandAnswersRequireCapabilityForFailedReceipts(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, version)
			ordinary := f.Send("Please wait.", "steer", true)
			sent := f.Send("/cost", "aside", true)
			failed := f.Send("/new", "aside", true)
			f.Fail(failed.ID, "Canceled before handoff.", "not_sent")
			stopped := f.Send("/compact", "steer", true)
			if response := f.Reply(stopped.ID, 1, "s1", false, map[string]any{
				"error": "The message was not sent: this session closed before the command ran.",
			}); response.Code != http.StatusOK {
				t.Fatalf("stopped command: status=%d body=%s", response.Code, response.Body.String())
			}
			read := func(query string) displaymodel.SessionAnswersResponse {
				t.Helper()
				response := apitest.DispatchRequest(t, f.Handler, http.MethodGet,
					fmt.Sprintf("/api/v%d/agents/s1/answers%s", version, query), nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("answers %s: status=%d body=%s", query, response.Code, response.Body.String())
				}
				return apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
			}
			for _, query := range []string{"", "?command_outcomes=false"} {
				legacy := read(query)
				if legacy.Total != 2 || len(legacy.Items) != 2 {
					t.Fatalf("legacy answers %s = %+v, want only the two taken messages", query, legacy)
				}
				apitest.RequireCommandAnswer(t, legacy.Items, ordinary, "")
				apitest.RequireCommandAnswer(t, legacy.Items, sent, "not_known")
			}
			capable := read("?command_outcomes=true")
			if capable.Total != 4 || len(capable.Items) != 4 {
				t.Fatalf("capable answers = %+v, want all four messages", capable)
			}
			apitest.RequireCommandAnswer(t, capable.Items, ordinary, "")
			apitest.RequireCommandAnswer(t, capable.Items, sent, "not_known")
			apitest.RequireCommandAnswer(t, capable.Items, failed, "not_sent")
			apitest.RequireCommandAnswer(t, capable.Items, stopped, "not_sent")
			capped := read("?command_outcomes=true&max_chars=1")
			if capped.Total != capable.Total || len(capped.Items) != 1 || capped.Items[0].ID != capable.Items[0].ID {
				t.Fatalf("capped answers = %+v, want the newest item and total %d", capped, capable.Total)
			}
			if version == 2 {
				paged := read("?command_outcomes=true&limit=1&offset=1")
				if paged.Total != capable.Total || len(paged.Items) != 1 || paged.Items[0].ID != capable.Items[1].ID {
					t.Fatalf("paged answers = %+v, want the second item and total %d", paged, capable.Total)
				}
			}
			for _, query := range []string{
				"?command_outcomes=", "?command_outcomes=yes", "?command_outcomes=true&command_outcomes=false",
			} {
				response := apitest.DispatchRequest(t, f.Handler, http.MethodGet,
					fmt.Sprintf("/api/v%d/agents/s1/answers%s", version, query), nil, "alice")
				if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
					t.Fatalf("invalid capability %s: status=%d body=%s", query, response.Code, response.Body.String())
				}
			}
		})
	}
}

// A person's command that the session took and never accepted is listed as a command with no
// known outcome whoever asked for the attempt it took: another person's retry or a session's
// bearer retry marks it too, though the accept route refuses to make either the session's turn.
// The command is a post of s1's direct conversation, which a session retries only as s1, the
// conversation's own session (retryCommentMention).
func TestARetryOfAPersonsCommandByAnyoneElseIsListedAsACommand(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, version)
			for _, tc := range []struct {
				name  string
				retry func(t *testing.T, handler http.Handler, messageID, delivery, by string) *httptest.ResponseRecorder
				by    string
				code  string
			}{
				{"another person's retry", apitest.RetryDelivery, "bob", "ACCEPT_NOT_REQUESTED_BY_AUTHOR"},
				{"a session's bearer retry", bearerRetryDelivery, "s1", "ACCEPT_NOT_REQUESTED_BY_PERSON"},
			} {
				message := f.Send("/cost", "steer", false)
				retry := tc.retry(t, f.Handler, message.ID, "steer", tc.by)
				if retry.Code != http.StatusCreated {
					t.Fatalf("%s: status=%d body=%s", tc.name, retry.Code, retry.Body.String())
				}
				if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 || attempt.SessionID != "s1" || !model.DeliveryTaken(attempt.State) {
					t.Fatalf("%s = %+v, want attempt 2 taken by s1", tc.name, attempt)
				}
				refused := apitest.AcceptDelivery(t, f.Handler, message.ID, 2, "s1")
				if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != tc.code {
					t.Fatalf("accept of %s: status=%d body=%s, want 409 %s", tc.name, refused.Code, refused.Body.String(), tc.code)
				}
				apitest.RequireCommandAnswer(t, f.Answers(), message, "not_known")
			}
		})
	}
}
