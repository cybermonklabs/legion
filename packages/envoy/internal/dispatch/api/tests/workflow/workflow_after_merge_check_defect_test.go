//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lateCheck struct {
	testserver.TaskSettlementFixture
	work      map[string]any
	architect testserver.TourCaller
}

const lateCheckMerge = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func newLateCheck(t *testing.T, registered bool) lateCheck {
	t.Helper()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	fixture := testserver.NewTaskSettlementFixture(t, work)
	apitest.SeedExec(t, fixture.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := fixture.Worker(t, "session-architect")
	f := lateCheck{fixture, work, architect}
	if registered {
		f.register(t)
	}
	apitest.SeedExec(t, f.Database, "the pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	implementer := f.Worker(t, "session-implementer")
	attempt := f.Take(t, "work", f.Team)
	f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, implementer, apitest.TaskWorkflowHead), implementer, report.Facts{
		Summary: "Work published", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/" + f.Issue.Key,
		BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: lateCheckMerge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if !apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Delivered {
		t.Fatalf("UNKNOWN: setup wants the work delivered by its protected merge: %+v", f.Workflow(t).Attempts)
	}
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
		":::check{#late when=\"after_merge\"}\nThe merged build passes the end-to-end run.\n:::\n")
	return f
}

func (f lateCheck) register(t *testing.T) {
	t.Helper()
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: f.architect.Token}}}), http.StatusOK)
}

// TestAnAfterMergeCheckFailureOnTheOpenIssueTellsTheArchitectOnce records a failed result of an
// after_merge check at the commit of the issue's protected merge while the issue stays open.
// Dispatch keeps the result as a defect of the issue and sends the issue architect one message that
// names the check, the result and the commit. Where a child of the issue holds the result, the
// message names the check and the result alone. A later task settlement, a later pass of the check
// and the architect's plan of a task whose fixes_defect is the result send nothing more, and the
// defect holds the close while that task is undelivered.
// With no architect registered, the failure at the merge sends nothing and is still a defect. Once
// an architect is registered, the next close request sends the message. A close that then meets
// another write runs again, and no second message goes out.
// The control records the failure at the pull's head, which the merge does not hold: the results
// comparison does not place it at the issue's subject merge, so it sends nothing and holds no
// defect open. A failure recorded on a child that the reader does not see holds the close, and the
// close state names no result for it.
func TestAnAfterMergeCheckFailureOnTheOpenIssueTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                     string
		atMerge, architect, onChild, hiddenChild bool
	}{
		{"at the protected merge", true, true, false, false},
		{"at the protected merge, in a child's result", true, true, true, false},
		{"at the protected merge with no architect", true, false, false, false},
		{"at the protected merge, recorded on a child that the daemon does not see", true, false, false, true},
		{"control: at the pull's head, which the merge does not hold", false, true, false, false},
	} {
		atMerge := row.atMerge
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newLateCheck(t, row.architect)
			work, architect, register := f.work, f.architect, f.register
			const hidden = "HIDDEN"
			recording := f.Issue.Key
			if row.onChild {
				recording = apitest.CreateChildIssue(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), f.Issue.Key, "Part of the work.").Key
			}
			if row.hiddenChild {
				apitest.WantStatus(t, "create the child's project", apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects",
					map[string]string{"key": hidden, "name": "Hidden"}, "alice"), http.StatusCreated)
				recording = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the child that records on the issue's check",
					apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": hidden, "title": "Child records the inherited check", "parent": f.Issue.Key}, "alice"), http.StatusCreated)).Key
			}
			tells := row.atMerge && row.architect
			record := func(t *testing.T, verdict, commit string, fields map[string]any) string {
				t.Helper()
				body := apitest.ResultBody("late", verdict, commit, fields)
				key := uuid.NewString()
				send := func(what string) (answer struct {
					Result struct {
						ID string `json:"id"`
					} `json:"result"`
					Recipients model.WriteRecipients `json:"write_recipients"`
				}) {
					answered := apitest.KeyedRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+recording+"/results", body, "alice", key)
					if err := json.Unmarshal(apitest.WantStatus(t, what, answered, http.StatusCreated).Body.Bytes(), &answer); err != nil {
						t.Fatal(err)
					}
					return answer
				}
				recorded, repeated := send("record a "+verdict+" of late at "+commit), send("repeat the result")
				if events := recorded.Recipients.EventIDs; len(events) == 0 || (len(events) > 1) != (verdict == "fail" && tells) {
					t.Fatalf("the %s names the events %v, want the event of the result, and that of a message to the architect: %v", verdict, events, tells)
				}
				if !slices.Equal(repeated.Recipients.EventIDs, recorded.Recipients.EventIDs) {
					t.Fatalf("the repeat names the events %v, want those of the first answer, %v", repeated.Recipients.EventIDs, recorded.Recipients.EventIDs)
				}
				return recorded.Result.ID
			}
			failedAt := lateCheckMerge
			if !atMerge {
				failedAt = apitest.TaskWorkflowHead
			}
			failed := record(t, "fail", failedAt, map[string]any{"failed": 1})
			late := apitest.ReadAfterMerge(t, f.Handler, f.Issue.Key)["late"]
			if !slices.ContainsFunc(late.ComparedWith, func(basis apitest.AfterMergeBasis) bool { return basis.MergeCommit == lateCheckMerge }) ||
				(late.Result(t, failed).CommitStands.Answer == model.CommitAtBasis) != atMerge {
				t.Fatalf("UNKNOWN: setup wants the check compared with the merge %s and the failure at %s at that basis only when it is the merge: compared with %+v, the failure stands %+v",
					lateCheckMerge, failedAt, late.ComparedWith, *late.Result(t, failed).CommitStands)
			}
			naming := func(t *testing.T) []taskNoticeDelivery {
				t.Helper()
				var messages []taskNoticeDelivery
				for _, notice := range taskNoticeDeliveries(t, f.TaskSettlementFixture) {
					if strings.Contains(notice.Body, failed) {
						messages = append(messages, notice)
					}
				}
				return messages
			}
			defects := func(t *testing.T, reader testserver.TourCaller) []issuekit.IssueCloseBlockerForTest {
				t.Helper()
				state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close state",
					f.Call(t, http.MethodGet, "/close", reader, nil), http.StatusOK))
				return slices.DeleteFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
					return blocker.Rule != apicode.CloseDefectOpen.Name()
				})
			}
			openDefect := func(t *testing.T) bool {
				t.Helper()
				open := defects(t, f.Daemon)
				return len(open) == 1 && slices.Equal(open[0].Keys, []string{failed})
			}
			if row.hiddenChild {
				testserver.MakeProjectPrivate(t, f.Database, *api.ServerDepsForTest(f.Served), hidden)
				if open := defects(t, f.Daemon); len(open) != 1 || len(open[0].Keys) != 0 || open[0].Count != 0 {
					t.Errorf("the daemon, which does not see the child, reads the defects %+v, want one that names no result", open)
				}
				if open := defects(t, testserver.TourPerson("alice")); len(open) != 1 || !slices.Equal(open[0].Keys, []string{failed}) {
					t.Errorf("a person who sees the child reads the defects %+v, want the result %s", open, failed)
				}
				return
			}
			if !atMerge {
				if messages := naming(t); len(messages) != 0 || openDefect(t) {
					t.Fatalf("a failure at the pull's head sent %+v and holds a defect open %t, want neither", messages, openDefect(t))
				}
				return
			}
			if !row.architect {
				if messages := naming(t); len(messages) != 0 || !openDefect(t) {
					t.Fatalf("with no architect, a failure at the merge sent %+v and holds the defect open %t, want no message and the defect open", messages, openDefect(t))
				}
				register(t)
				path := "/api/v2/issues/" + f.Issue.Key + "/close"
				apitest.ArmConflict(t, f.Handler, http.MethodPost, path, 1, store.BeforeStatement, "insert into issue_close_requests")
				refused := apitest.DispatchRequest(t, f.Handler, http.MethodPost, path, map[string]any{
					"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.Database, f.Issue.Key),
				}, "alice")
				if attempts := testserver.AttemptsOf(t, f.Handler, http.MethodPost, path); refused.Code != http.StatusConflict || len(attempts) != 2 {
					t.Fatalf("a close that met a conflict after it told the defect answered %d %s after %+v, want 409 from its second attempt",
						refused.Code, refused.Body.String(), attempts)
				}
				if messages := naming(t); len(messages) != 1 || messages[0].Target != "session:"+architect.Token {
					t.Fatalf("the two attempts of the close sent %+v, want one message to the architect %s", messages, architect.Token)
				}
				return
			}
			told := func(t *testing.T, what string) {
				t.Helper()
				messages := naming(t)
				if len(messages) != 1 || messages[0].Target != "session:"+architect.Token || messages[0].Type != "comment.created" ||
					!strings.Contains(messages[0].Body, "`late`") || strings.Contains(messages[0].Body, lateCheckMerge) == row.onChild ||
					row.onChild && strings.Contains(messages[0].Body, recording) {
					t.Fatalf("%s: messages naming the failed result %s of %s are %+v, want one to the architect %s naming `late`, and commit %s only for a result of the issue itself",
						what, failed, recording, messages, architect.Token, lateCheckMerge)
				}
			}
			told(t, "after the failure")

			f.PublishAt(t, apitest.TaskWorkflowHead, nil)
			told(t, "after a later task settlement")
			record(t, "pass", lateCheckMerge, nil)
			told(t, "after a later pass")
			f.SetPlan(t, work, map[string]any{"id": "fix", "role": "implementer", "fixes_defect": failed})
			told(t, "after the plan of its fix")
			if !openDefect(t) {
				t.Fatalf("the close state does not hold the defect %s open while its fix is undelivered", failed)
			}

			// A retry keeps the notice's event and goes under a key of its own, since it asks for one more delivery.
			notice := naming(t)[0]
			first, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `post_kind = 'comment' and post_id = $1 and attempt = 1`, notice.ID)
			if err != nil || len(first) != 1 || first[0].DedupeID != core.CheckDefectNoticeKeyPrefix+failed {
				t.Fatalf("UNKNOWN: the notice's first intent is %+v (%v), want one keyed %s", first, err, core.CheckDefectNoticeKeyPrefix+failed)
			}
			retried := apitest.WantStatus(t, "retry the notice in another mode", apitest.DispatchRequest(t, f.Handler, http.MethodPost,
				"/api/v2/messages/"+notice.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"), http.StatusCreated)
			if attempt := apitest.DecodeBody[model.MessageDelivery](t, retried); attempt.Attempt != 2 {
				t.Fatalf("UNKNOWN: the retry made attempt %+v, want attempt 2", attempt)
			}
			second, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `post_kind = 'comment' and post_id = $1 and attempt = 2`, notice.ID)
			if err != nil || len(second) != 1 || second[0].DedupeID != retryKeyOf(first[0]) || second[0].EventID == nil || first[0].EventID == nil ||
				*second[0].EventID != *first[0].EventID || second[0].EventSeq != first[0].EventSeq {
				t.Fatalf("the notice's retry wrote the intents %+v (%v), want one with the first intent's event and the key %s", second, err, retryKeyOf(first[0]))
			}
		})
	}
}

func TestARepeatOfAFailedResultTellsTheArchitectWhereItsServerEndedBeforeIt(t *testing.T) {
	t.Parallel()
	for name, with := range map[string]struct {
		registered bool
		observed   string
	}{
		"with an architect":    {registered: true},
		"with no architect":    {},
		"with too long a body": {registered: true, observed: strings.Repeat("<", core.KeyedAnswerKept/5)},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(name+" on /api/"+version, func(t *testing.T) {
				t.Parallel()
				registered, kept := with.registered, with.observed == ""
				f := newLateCheck(t, registered)
				(*api.ServerRequestKeyRenewalForTest(f.Served)) = apitest.PastTheRun
				deps := api.ServerDepsForTest(f.Served)
				deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
					destinations, err := outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Database}, ids)
					for at := range destinations {
						destinations[at].Subjects = nil
					}
					return destinations, err
				}
				hook, committed, release := apitest.HoldRoom(t, "before the notice")
				*api.ServerBeforeDefectNoticeForTest(f.Served) = func() { hook("before the notice") }

				key, body := uuid.NewString(), apitest.ResultBody("late", "fail", lateCheckMerge, map[string]any{"failed": 1})
				if !kept {
					body["observed"] = with.observed
				}
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatalf("encode the result: %v", err)
				}
				unescaped := strings.ReplaceAll(string(encoded), `\u003c`, "<")
				send := func() *httptest.ResponseRecorder {
					request := apitest.RawDispatchRequest(http.MethodPost, "/api/"+version+"/issues/"+f.Issue.Key+"/results", unescaped, "alice")
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					response := httptest.NewRecorder()
					f.Handler.ServeHTTP(response, request)
					return response
				}
				requireNotices := func(when string) {
					t.Helper()
					sent := slices.DeleteFunc(taskNoticeDeliveries(t, f.TaskSettlementFixture), func(notice taskNoticeDelivery) bool {
						return !strings.Contains(notice.Body, "`late`")
					})
					if (len(sent) == 1) != registered || len(sent) > 1 {
						t.Fatalf("%s the notices of the defect are %+v, want one where the issue has an architect: %v", when, sent, registered)
					}
				}
				first := make(chan *httptest.ResponseRecorder, 1)
				go func() { first <- send() }()
				testwait.Receive(t, "the result to commit", committed)
				if sent := taskNoticeDeliveries(t, f.TaskSettlementFixture); len(sent) != 0 {
					t.Fatalf("UNKNOWN: setup wants no notice before the first server goes on: %+v", sent)
				}
				apitest.SeedExec(t, f.Database, "the lease of the first server lapses",
					`update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = $1`, key)

				repeat := apitest.WantStatus(t, "the repeat of a server that ended before the notice", send(), http.StatusCreated)
				requireNotices("after the repeat")
				again := apitest.WantStatus(t, "the repeat of a server that ended after the notice", send(), http.StatusCreated)
				requireNotices("after the second repeat")
				release()
				late := apitest.WantStatus(t, "the first server, which was only cut off", apitest.AwaitResponse(t, first), http.StatusCreated)
				requireNotices("after the first server went on")
				last := apitest.WantStatus(t, "the repeat after the first server's answer", send(), http.StatusCreated)
				repeats := map[string]*httptest.ResponseRecorder{"the repeat": repeat, "the second repeat": again, "the last repeat": last}
				if !kept {
					for what, answer := range repeats {
						if code := apitest.RefusalCode(answer.Body.Bytes()); code != apicode.AnswerNotKept.Name() {
							t.Errorf("%s answers the code %q, want %s", what, code, apicode.AnswerNotKept.Name())
						}
					}
					return
				}

				recipients := apitest.DecodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, late).Recipients
				told := slices.ContainsFunc(recipients.Items, func(item model.WriteRecipient) bool {
					return item.Kind == "session" && item.ID == f.architect.Token
				})
				events := 1
				if registered {
					events = 2
				}
				if !recipients.Known || told != registered || len(recipients.EventIDs) != events {
					t.Fatalf("the first answer names %+v, want known recipients, %d events and the architect %s where the issue has one: %v",
						recipients, events, f.architect.Token, registered)
				}
				for what, answer := range repeats {
					if !apitest.Replayed(answer) || answer.Body.String() != late.Body.String() {
						t.Errorf("%s answers %s replayed=%v, want the first answer, %s", what, answer.Body, apitest.Replayed(answer), late.Body)
					}
				}
			})
		}
	}
}
