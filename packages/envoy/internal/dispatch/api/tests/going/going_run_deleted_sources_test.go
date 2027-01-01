//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPostReadBeforeItsDeletionStaysASourceThoughTheHistoryTellsOfTheDeletion(t *testing.T) {
	t.Parallel()
	for _, post := range []struct{ kind, list string }{{"comments", "/comments"}, {"messages", "/messages"}} {
		for _, first := range []string{post.list, "/events"} {
			t.Run(post.kind+" read from "+first, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
				written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+post.kind, map[string]any{"body": "The harbour code is " + apitest.HarbourCode + "."}, "")
				apitest.RequireCommandStatus(t, "write the post", written, http.StatusCreated)
				id := apitest.DecodeBody[struct{ ID string }](t, written).ID

				run := w.Claimed(t, w.Bob, "what is the harbour code")
				run.Reads(t, "/api/v2/issues/"+issue+first, apitest.HarbourCode)
				apitest.RequireCommandStatus(t, "delete the post", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/"+post.kind+"/"+id, nil, ""), http.StatusOK)
				run.Reads(t, "/api/v2/issues/"+issue+"/events", ".deleted")
				run.Finishes(t, "The harbour code is "+apitest.HarbourCode+".")

				if reply := barRunReply(t, w.Bob, run.RunField.ID); strings.Contains(reply, apitest.HarbourCode) {
					t.Errorf("the answer made from a post that is deleted reads %q", reply)
				}
				c := w.Converse(t, w.Bob)
				c.Last = run.RunField.ID
				if input := c.File(t, "file an issue for that in "+apitest.CommandWitnessProject); strings.Contains(input, apitest.HarbourCode) {
					t.Error("the words of a deleted post reach the writer of a later change")
				}
			})
		}
	}
}

func TestAPostDeletedBeforeTheQuestionWithholdsNoAnswer(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	for _, kind := range []string{"comments", "messages"} {
		written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, map[string]any{"body": "The harbour code is " + apitest.HarbourCode + "."}, "")
		apitest.RequireCommandStatus(t, "write the post", written, http.StatusCreated)
		id := apitest.DecodeBody[struct{ ID string }](t, written).ID
		apitest.RequireCommandStatus(t, "delete the post", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/"+kind+"/"+id, nil, ""), http.StatusOK)
	}
	run := w.Claimed(t, w.Bob, "what happened on "+issue)
	run.Reads(t, "/api/v2/issues/"+issue+"/comments", "deleted_at")
	run.Reads(t, "/api/v2/issues/"+issue+"/messages", "deleted_at")
	run.Reads(t, "/api/v2/issues/"+issue+"/events?limit=2", ".created")
	run.Reads(t, "/api/v2/issues/"+issue+"/events", "message.deleted")
	run.Finishes(t, "Two posts were deleted.")
	if reply := barRunReply(t, w.Bob, run.RunField.ID); reply != "Two posts were deleted." {
		t.Errorf("an answer that read no word of the deleted posts reads %q", reply)
	}
}

func TestAnAnswerMadeFromTheListOfPeopleIsWithheldFromARestrictedMember(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), carol, "restricted", "VAULT")
	run := w.Claimed(t, w.Bob, "what is Carol's e-mail address")
	run.Reads(t, "/api/v2/users", carol)
	run.Finishes(t, "It is "+carol+".")
	if reply := barRunReply(t, w.Bob, run.RunField.ID); !strings.Contains(reply, carol) {
		t.Fatalf("a member who may read the list of people is answered %q", reply)
	}
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
	apitest.RequireCommandStatus(t, "the list of people as a restricted member", apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/users", nil, ""), http.StatusForbidden)
	if reply := barRunReply(t, w.Bob, run.RunField.ID); strings.Contains(reply, carol) {
		t.Errorf("a restricted member, who may not read the list of people, is answered %q", reply)
	}
}

func TestAnAnswerMadeFromAListOpenToFullMembersIsWithheldFromARestrictedOne(t *testing.T) {
	t.Parallel()
	for path, reply := range map[string]string{
		"/api/v2/priorities": "VAULT has 1 issue under no priority.",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			apitest.SeedExec(t, w.Db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, "Harbour code "+apitest.HarbourCode)
			apitest.SeedExec(t, w.Db, "work in both projects", `update issues set status = 'in_progress'`)
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			apitest.RequireCommandStatus(t, "let bob see VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodPut,
				"/api/v2/projects/VAULT/access/persons/"+apitest.CommandWitnessBob, nil, ""), http.StatusOK)
			run := w.Claimed(t, w.Bob, "what does the vault hold")
			run.Reads(t, path, "VAULT")
			run.Finishes(t, reply)
			if got := barRunReply(t, w.Bob, run.RunField.ID); got != reply {
				t.Fatalf("a full member on the list of VAULT, whom %s answers, reads %q", path, got)
			}
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
			apitest.RequireCommandStatus(t, "the list as a restricted member", apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, ""), http.StatusForbidden)
			if got, said := barRunReply(t, w.Bob, run.RunField.ID), barRunSays(t, w.Bob, run.RunField.ID); got != apiMoveGoing.GoingWordsHiddenForTest || strings.Contains(said, reply) {
				t.Errorf("a restricted member, whom %s refuses, reads %q and the events:\n%s", path, got, said)
			}
		})
	}
}

func TestWhatAPersonLosesDuringAReadStaysASourceOfIt(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	for _, tc := range []struct {
		name, path, held string
		lose             func(*testing.T, testserver.CommandWitness)
		project          bool
	}{
		{"the list of people, as its reader is restricted", "/api/v2/users", carol, func(t *testing.T, w testserver.CommandWitness) {
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
		}, false},
		{"a count of every project's issues, as one turns private", "/api/v2/issues?limit=1&offset=2", `"total":2`, func(t *testing.T, w testserver.CommandWitness) {
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), carol, "restricted", "VAULT")
			run := w.Claimed(t, w.Bob, "what is there")
			path, _, _ := strings.Cut(tc.path, "?")
			w.DuringEachReadOf(path, func() { tc.lose(t, w) })
			run.Reads(t, tc.path, tc.held)
			run.Finishes(t, "It holds "+tc.held+".")
			if tc.project {
				requireRunNotFoundWithout(t, "after bob lost VAULT while the run read it, his read of the run", readRunAs(t, w.Bob, run.RunField.ID)(""), tc.held, "It holds")
			} else if reply := barRunReply(t, w.Bob, run.RunField.ID); reply != apiMoveGoing.GoingWordsHiddenForTest {
				t.Errorf("an answer from what bob lost while it was read is shown to him: %q", reply)
			}
		})
	}
}

type streamingWriter struct{ apitest.RecordedWriter }

func (w *streamingWriter) Run(context.Context, going.Request, func(going.Event) error) error {
	return nil
}

func (w *streamingWriter) Prose(ctx context.Context, bound going.Bound, system, input string, _ func(string) error) (going.Prosed, error) {
	written, err := w.Write(ctx, bound, system, input)
	return going.Prosed{Words: written.Words, Tokens: written.Tokens, Paced: written.Paced}, err
}

func TestAnAnswerThatNamesAProjectOfTheListIsWithheldOnceItsReaderLosesTheProject(t *testing.T) {
	t.Parallel()
	writesOfTheVault := func(t *testing.T, run testserver.ClaimedQuestion) error {
		_, err := run.Write(t.Context(), "rules", "Dispatch found no issue\nVAULT holds none.", nil)
		return err
	}
	for name, tc := range map[string]struct {
		before  func(*testing.T, testserver.ClaimedQuestion) error
		reply   string
		streams bool
	}{
		"by its key":  {reply: "It holds VAULT."},
		"by its name": {reply: "One is called Harbour code " + apitest.HarbourCode + "."},
		"in the title of a table": {reply: "There are none.", before: func(t *testing.T, run testserver.ClaimedQuestion) error {
			return run.Show(t.Context(), question.FrameBlock, going.BlockData{Kind: "table", Title: "Issues in VAULT"})
		}},
		"in what the writer was given":            {reply: "It has no issues.", before: writesOfTheVault},
		"in what a writer that streams was given": {reply: "It has no issues.", before: writesOfTheVault, streams: true},
		"not at all":                      {reply: "Only " + apitest.CommandWitnessProject + " moves goods."},
		"only as a part of a longer word": {reply: "The thief vaulted the gate."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			apitest.SeedExec(t, w.Db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, "Harbour code "+apitest.HarbourCode)
			api.ServerDepsForTest(w.Server).ChangeWriter = &apitest.RecordedWriter{Answer: tc.reply}
			if tc.streams {
				api.ServerDepsForTest(w.Server).Answerer = &streamingWriter{apitest.RecordedWriter{Answer: tc.reply}}
			}
			run := w.Claimed(t, w.Bob, "what does the vault hold")
			run.Reads(t, "/api/v2/projects?limit=200", "VAULT")
			if tc.before != nil {
				if err := tc.before(t, run); err != nil {
					t.Fatal(err)
				}
			}
			run.Finishes(t, tc.reply)
			if reply := barRunReply(t, w.Bob, run.RunField.ID); reply != tc.reply {
				t.Fatalf("while bob sees VAULT he reads %q", reply)
			}
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			requireRunNotFoundWithout(t, "after bob lost VAULT, in every case whatever its reply names, the read of the run that read the list naming VAULT",
				readRunAs(t, w.Bob, run.RunField.ID)(""), "VAULT", "Harbour", apitest.HarbourCode, tc.reply)
		})
	}
}

func TestAShownTableNamedAfterAListedProjectIsWithheldThoughNoReplyFollows(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	run := w.Claimed(t, w.Bob, "what does the vault hold")
	run.Reads(t, "/api/v2/projects?limit=200", "VAULT")
	if err := run.Show(t.Context(), question.FrameBlock, going.BlockData{Kind: "table", Title: "Issues in VAULT"}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := apiMoveGoing.AgentListenerEndForTest(run.Listener, t.Context(), agentwire.EndRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, State: agentwire.StateFailed}); refusal != nil {
		t.Fatal(refusal)
	}
	if says := barRunSays(t, w.Bob, run.RunField.ID); !strings.Contains(says, "Issues in VAULT") {
		t.Fatalf("while bob sees VAULT the run's events do not show its table:\n%s", says)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	requireRunNotFoundWithout(t, "after bob lost VAULT, the events of a run that showed a table named after it and ended with no reply",
		readRunAs(t, w.Bob, run.RunField.ID)("/events"), "Issues in VAULT")
}

func TestAListedProjectThatItsReaderNeverSawStopsNoRunOfTheirs(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	const reply = "Dispatch holds nothing of VAULT that you can see."
	api.ServerDepsForTest(w.Server).ChangeWriter = &apitest.RecordedWriter{Answer: reply}
	run := w.Claimed(t, w.Bob, "what does VAULT hold")
	run.Reads(t, "/api/v2/projects?limit=200", apitest.CommandWitnessProject)
	if _, err := run.Write(t.Context(), "rules", "The question: what does VAULT hold", nil); err != nil {
		t.Fatalf("the writer of bob's answer is refused: %v", err)
	}
	run.Finishes(t, reply)
	if got := barRunReply(t, w.Bob, run.RunField.ID); got != reply {
		t.Errorf("bob reads %q", got)
	}
}

func TestAReaderWhomNoListOfProjectsNamesLosesWhatTheyReadOfEach(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/priorities"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			w := testserver.NewCookieCommandWitness(t, db, false, func(options *testserver.TestServerOptions) {
				options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(db.Pool)}
			})
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			apitest.SeedExec(t, w.Db, "work in both projects", `update issues set status = 'in_progress'`)
			apitest.SeedExec(t, w.Db, "forget bob", `delete from people where email = $1`, apitest.CommandWitnessBob)
			run := w.Claimed(t, w.Bob, "what is there")
			run.Reads(t, path, "VAULT")
			run.Finishes(t, "It holds VAULT.")
			if reply := barRunReply(t, w.Bob, run.RunField.ID); reply != "It holds VAULT." {
				t.Fatalf("while every project is open bob reads %q", reply)
			}
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			apitest.RequireCommandStatus(t, "an issue of the project that bob lost", apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/VAULT-1", nil, ""), http.StatusNotFound)
			if reply := barRunReply(t, w.Bob, run.RunField.ID); reply != apiMoveGoing.GoingWordsHiddenForTest {
				t.Errorf("an answer from what bob lost is shown to him: %q", reply)
			}
		})
	}
}

func TestNoModelIsGivenWordsWhoseSourceTheirPersonLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, held, given string }{
		{"/api/v2/issues/VAULT-1", apitest.HarbourCode, apitest.HarbourCode},
		{"/api/v2/projects?limit=200", "VAULT", "It names no project."},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			requireNoModelIsGivenWhatIsLost(t, tc.path, tc.held, tc.given)
		})
	}
}

func requireNoModelIsGivenWhatIsLost(t *testing.T, path, held, given string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode)
	run, decided, writer := w.Claimed(t, w.Bob, "what is the harbour code"), 0, &apitest.RecordedWriter{Answer: apitest.HarbourAnswer}
	provider := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		decided++
		_, _ = out.Write([]byte(`{"model":"jev-test","answers":{"asks":{"type":"noul","noul":1}},"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	testcleanup.Add(t, provider.Close)
	run.Agent.Writer, run.Agent.Proser = writer, nil
	api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	run.Reads(t, path, held)
	calls := map[string]func() error{
		"the writer of a change": func() error {
			_, err := run.Work.Write(t.Context(), "rules", given)
			return err
		},
		"the writer of an answer": func() error { _, err := run.Write(t.Context(), "rules", given, nil); return err },
		"the decision model": func() error {
			_, err := run.Decide(t.Context(), json.RawMessage(`{"request":"`+given+`"}`), question.AsksQuestions())
			return err
		},
	}
	for name, call := range calls {
		if err := call(); err != nil {
			t.Fatalf("while bob sees VAULT %s is refused: %v", name, err)
		}
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	written, judged := writer.Count(), decided
	for name, call := range calls {
		var refusal *agentwire.Error
		if err := call(); !errors.As(err, &refusal) || refusal.Reason != apiMoveGoing.GoingGrantSourceLostForTest {
			t.Errorf("after bob lost VAULT %s answers %v, want %s", name, err, apiMoveGoing.GoingGrantSourceLostForTest)
		}
	}
	if written != 2 || judged != 1 || writer.Count() != written || decided != judged {
		t.Errorf("the writers were asked %d times and then %d, the decision model %d and then %d", written, writer.Count(), judged, decided)
	}
}

func TestAModelIsTriedAgainOnlyWhileThePersonSeesTheSources(t *testing.T) {
	t.Parallel()
	for sender, send := range map[string]func(context.Context, testserver.ClaimedQuestion) error{
		"a decision": func(ctx context.Context, run testserver.ClaimedQuestion) error {
			_, err := run.Decide(ctx, json.RawMessage(`{"request":"`+apitest.HarbourCode+`"}`), question.AsksQuestions())
			return err
		},
		"the words of a change": func(ctx context.Context, run testserver.ClaimedQuestion) error {
			_, err := run.Work.Write(ctx, "Write a title.", apitest.HarbourCode)
			return err
		},
		"the words of an answer": func(ctx context.Context, run testserver.ClaimedQuestion) error {
			_, err := run.Write(ctx, "Answer the question.", apitest.HarbourCode, func(string) error { return nil })
			return err
		},
	} {
		for _, lost := range []bool{false, true} {
			t.Run(sender+map[bool]string{true: " after a source is lost", false: " while the sources are seen"}[lost], func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
				testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode)
				run := w.Claimed(t, w.Bob, "what is the harbour code")
				run.Reads(t, "/api/v2/issues/VAULT-1", apitest.HarbourCode)
				var asked atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
					if asked.Add(1) == 1 && lost {
						w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
					}
					out.Header().Set("Retry-After", "0")
					out.WriteHeader(http.StatusTooManyRequests)
				}))
				testcleanup.Add(t, provider.Close)
				served := func(kind agentloop.Kind) agentloop.Model {
					return agentloop.Model{ID: "going-test-deployment", Endpoint: agentloop.Endpoint{
						Kind: kind, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return goingModelBearer, nil },
					}}
				}
				answerer, err := going.NewAnswerer(going.AnswererConfig{Model: served(agentloop.OpenAIChat)})
				if err != nil {
					t.Fatal(err)
				}
				api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: 5 * time.Second, Model: served(agentloop.SystemOne)})
				run.Agent.Writer = &changeplan.Writer{Model: served(agentloop.OpenAIChat)}
				run.Agent.Proser = answerer
				ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
				defer stop()
				err = send(ctx, run)
				var refusal *agentwire.Error
				gone := errors.As(err, &refusal) && refusal.Reason == apiMoveGoing.GoingGrantSourceLostForTest
				if got := asked.Load(); gone != lost || (lost && got != 1) || (!lost && got < 2) {
					t.Errorf("the model is asked %d times and the run is told %v", got, err)
				}
			})
		}
	}
}

func TestAnEarlierAnswerLostDuringARunReachesNoWriter(t *testing.T) {
	t.Parallel()
	for line, words := range map[string]string{"do": "file an issue for that in " + apitest.CommandWitnessProject, "ask": "and who wrote it"} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode)
			first := w.Claimed(t, w.Bob, "what is the harbour code")
			first.Reads(t, "/api/v2/issues/VAULT-1", apitest.HarbourCode)
			first.Finishes(t, apitest.HarbourAnswer)
			w.DuringEachReadOf("/api/v2/projects", func() { w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice) })
			c := w.Converse(t, w.Bob)
			c.Script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
			c.Writer.Say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
			run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: words, Line: line, Continues: first.RunField.ID})
			ended := testwait.Until(t, "the run to stop or to make something", func() (string, bool) {
				read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
				apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
				got := apitest.DecodeBody[struct {
					State  string `json:"state"`
					Reason string `json:"stop_reason"`
				}](t, read)
				return got.State + " " + got.Reason, slices.Contains([]string{"waiting", "done", "failed", "stopped"}, got.State)
			})
			lost, _ := apiMoveGoing.GoingEndReason(apiMoveGoing.GoingGrantSourceLostForTest, "")
			if given := c.Writer.Since(0); strings.Contains(given, apitest.HarbourCode) || ended != "stopped "+lost {
				t.Errorf("the run is %q, and its writer was given:\n%s", ended, given)
			}
		})
	}
}

func TestAPlansSummaryIsWithheldWithTheWordsItWasMadeFrom(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path := w.PlanFromTheVault(t, "Harbour code "+apitest.HarbourCode, "Ferry work rewritten")
	if before := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""); !strings.Contains(before.Body.String(), apitest.HarbourCode) {
		t.Fatalf("the plan does not show its summary: %s", before.Body)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	requireRunNotFoundWithout(t, "after bob lost VAULT, the plan made from an issue of it", apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""), apitest.HarbourCode)
}

func TestAChangeIsNotWrittenWhenItsWordsAreLostBetweenItsCheckAndItsWrite(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"kept": false, "lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			path := w.PlanFromTheVault(t, "Changes 1 issue", "Harbour code "+apitest.HarbourCode)
			read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "read the plan", read, http.StatusOK)
			apitest.RequireCommandStatus(t, "approve the plan", w.ApproveEveryRow(t, w.Bob, path, apitest.DecodeBody[goingplan.Plan](t, read)), http.StatusOK)
			writes, called := testserver.GoingWritesOf(w.Server).Handler(), false
			between := http.NewServeMux()
			between.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				called = true
				if lost {
					w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
				}
				writes.ServeHTTP(out, r)
			})
			testserver.GoingWritesOf(w.Server).Put(between)
			w.PlannerCarriesOut(t, 0)
			var title string
			if err := w.Db.Pool.QueryRow(t.Context(), `select title from issues where key = 'FERRY-1'`).Scan(&title); err != nil {
				t.Fatal(err)
			}
			if !called || strings.Contains(title, apitest.HarbourCode) == lost {
				t.Fatalf("the write was reached: %v, and the title is %q", called, title)
			}
			if lost {
				requireRunNotFoundWithout(t, "after bob lost VAULT between the check and the write, his read of the plan", apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""), apitest.HarbourCode)
				w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			}
			done := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "read the plan once bob sees VAULT", done, http.StatusOK)
			if state, want := apitest.DecodeBody[goingplan.Plan](t, done).Rows[0].State, map[bool]string{false: "done", true: "skipped"}[lost]; state != want {
				t.Errorf("the change is %s, want %s", state, want)
			}
		})
	}
}
