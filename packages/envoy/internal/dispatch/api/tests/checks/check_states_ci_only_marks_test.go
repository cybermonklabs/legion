//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestOnePassDropsTheCIMarksOfEveryIssueWhoseChecksDoNotRestOnCI(t *testing.T) {
	t.Parallel()
	issues := testserver.CheckStatesTestSchedule.Batch + 2
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	second := rig.FileIssue(t, "A second change")
	rig.Upload(t, second, apitest.CheckStatesTwoChecks)
	keys := []string{rig.Issue, second}
	for len(keys) < issues {
		keys = append(keys, rig.FileIssue(t, fmt.Sprintf("Change %d, with no Verification document", len(keys))))
	}
	resting := rig.FileIssue(t, "A change whose check rests on CI")
	rig.Upload(t, resting, apitest.CheckStatesWithCI)
	head := func(index int) string { return fmt.Sprintf("%040x", 0xa0+index) }
	for index, issue := range append(slices.Clone(keys), resting) {
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 100+index, head(index), "open", issue)
	}
	settler, statements := rig.CountedSettler(t, "a counted settler")
	testserver.SettleOwedBy(t, rig.Database, settler)
	facts := func(run int64) {
		for index, issue := range keys {
			rig.Ci.Webhook(apitest.CiJobRepository, head(index), "some-job", run+int64(index), "completed", "failure", apitest.CiRunCompletedAt)
			if marks := apitest.MarksOf(t, rig.Database, issue); marks == 0 {
				t.Fatalf("the CI fact at the head of %s left no mark", issue)
			}
		}
	}

	facts(700)
	after, since := apitest.LastEventID(t, rig.Database), statements.Mark()
	delivery.CheckStatesSettlerPassForTest(settler, poolguard.WithTransactionTracking(t.Context()))
	if left := apitest.DueCheckStateMarks(t, rig.Database); left != 0 {
		t.Errorf("one pass left %d marks due, want none", left)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Errorf("the pass published %v, want nothing", apitest.EventLines(events))
	}
	if sent := statements.Mark() - since; sent != 5 {
		t.Errorf("one pass over %d issues sent %d statements, want 5: the issues that CI facts alone owe, the versions of their checks, the delete, the issues owed and the next due mark", issues, sent)
	}

	facts(800)
	rig.Ci.Webhook(apitest.CiJobRepository, head(issues), apitest.CheckStatesJob, 900, "completed", "success", apitest.CiRunCompletedAt)
	after = apitest.LastEventID(t, rig.Database)
	delivery.CheckStatesSettlerPassForTest(settler, poolguard.WithTransactionTracking(t.Context()))
	apitest.WantEvents(t, "the pass behind more dropped issues than one pass settles", apitest.CheckStateEventsAfter(t, rig.Database, after),
		apitest.StateWant{Check: "k3", Head: head(issues), State: "yes"})
}

func TestACIFactStillSettlesAnIssue(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	fact := func(rig *testserver.CheckStatesRig) {
		rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
	}
	settled := func(t *testing.T, verification string) *testserver.CheckStatesRig {
		t.Helper()
		rig := testserver.NewCheckStatesRig(t, verification)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		return rig
	}
	passed := apitest.StateWant{Check: "k3", Head: head, State: "yes"}

	t.Run("whose check rests on CI", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesWithCI)
		fact(rig)
		apitest.WantEvents(t, "the run's pass", testserver.SettleOwed(t, rig), passed)
	})
	t.Run("whose new version another process settled", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)
		testserver.SettleOwedBy(t, rig.Database, rig.NewSettler(t, "the other process"))
		fact(rig)
		apitest.WantEvents(t, "the added check", testserver.SettleOwed(t, rig), passed)
	})
	t.Run("that another write owes too", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)
		fact(rig)
		if events := testserver.SettleOwed(t, rig); len(apitest.EventsOfCheck(events, "k1", eachHeadH2)) != 1 {
			t.Fatalf("the settle published %v, want k1's state at the new head", apitest.EventLines(events))
		}
	})
	t.Run("that a task workflow runs", func(t *testing.T) {
		t.Parallel()
		rig := settled(t, apitest.CheckStatesTwoChecks)
		rig.Exec(t, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default', 'default')`, rig.Issue)
		settler, statements := rig.CountedSettler(t, "a counted settler")
		rig.Owe(t, rig.Issue)
		testserver.SettleOwedBy(t, rig.Database, settler)
		fact(rig)
		since := statements.Mark()
		testserver.SettleOwedBy(t, rig.Database, settler)
		if reads := statements.Count(since, "linked_pulls", rig.Issue); reads == 0 {
			t.Fatal("the settle read no pull request head, want the settle that its joined merges and reviews wait for")
		}
	})
}

func TestACIFactSettlesAnIssueWhoseLiveChecksAreNotTheStoredOnes(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	passed := apitest.StateWant{Check: "k3", Head: head, State: "yes"}
	type liveRig struct {
		*testserver.CheckStatesRig
		write func(t *testing.T, markdown string)
		fact  func(job string, id int64)
	}
	live := func(t *testing.T, verification string) liveRig {
		t.Helper()
		rig := testserver.NewCheckStatesRig(t, verification)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database, BrowserPeers: true, Settle: time.Hour})
		documents := deps.Docs.(*docs.Service)
		*delivery.CheckStatesSettlerDocsForTest(rig.Settler) = documents
		stored := func() (versions int) {
			t.Helper()
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, rig.Verification).Scan(&versions); err != nil {
				t.Fatal(err)
			}
			return versions
		}
		before := stored()
		return liveRig{
			CheckStatesRig: rig,
			write: func(t *testing.T, markdown string) {
				t.Helper()
				apitest.WriteBrowserDocument(t, documents, rig.Verification, markdown)
				if after := stored(); after != before {
					t.Fatalf("the browser's edit stored version %d, want it live alone", after)
				}
			},
			fact: func(job string, id int64) {
				rig.Ci.Webhook(apitest.CiJobRepository, head, job, id, "completed", "success", apitest.CiRunCompletedAt)
			},
		}
	}

	t.Run("a cut of the CI check, undone", func(t *testing.T) {
		t.Parallel()
		rig := live(t, apitest.CheckStatesWithCI)
		rig.write(t, apitest.CheckStatesTwoChecks)
		rig.fact("some-job", 700)
		testserver.SettleOwed(t, rig.CheckStatesRig)
		rig.write(t, apitest.CheckStatesWithCI)
		rig.fact(apitest.CheckStatesJob, 701)
		apitest.WantEvents(t, "the check that stands again", testserver.SettleOwed(t, rig.CheckStatesRig), passed)
	})
	t.Run("a cut of the CI check that the stored version still names", func(t *testing.T) {
		t.Parallel()
		rig := live(t, apitest.CheckStatesWithCI)
		rig.write(t, apitest.CheckStatesTwoChecks)
		settler, statements := rig.CountedSettler(t, "a counted settler")
		*delivery.CheckStatesSettlerDocsForTest(settler) = *delivery.CheckStatesSettlerDocsForTest(rig.Settler)
		rig.Owe(t, rig.Issue)
		testserver.SettleOwedBy(t, rig.Database, settler)
		rig.fact(apitest.CheckStatesJob, 701)
		since := statements.Mark()
		testserver.SettleOwedBy(t, rig.Database, settler)
		if reads := statements.Count(since, "linked_pulls", rig.Issue); reads == 0 {
			t.Fatal("the CI fact was dropped, want a settle: an undo that is not stored yet leaves no other mark")
		}
	})
	t.Run("a CI check added and not stored as a version", func(t *testing.T) {
		t.Parallel()
		rig := live(t, apitest.CheckStatesTwoChecks)
		rig.write(t, apitest.CheckStatesTwoChecks)
		rig.Owe(t, rig.Issue)
		testserver.SettleOwed(t, rig.CheckStatesRig)
		rig.write(t, apitest.CheckStatesWithCI)
		rig.fact(apitest.CheckStatesJob, 701)
		apitest.WantEvents(t, "the added check", testserver.SettleOwed(t, rig.CheckStatesRig), passed)
	})
}

func TestACIFactSettlesAnIssueOnceItsApprovedVersionRestsOnCI(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
	settler, statements := rig.CountedSettler(t, "a counted settler")
	testserver.SettleOwedBy(t, rig.Database, settler)

	run := int64(700)
	fact := func(step, job, result string, settles bool) {
		t.Helper()
		run++
		rig.Ci.Webhook(apitest.CiJobRepository, head, job, run, "completed", result, apitest.CiRunCompletedAt)
		if apitest.MarksOf(t, rig.Database, rig.Issue) == 0 {
			t.Fatalf("%s: the CI fact left no mark", step)
		}
		since := statements.Mark()
		testserver.SettleOwedBy(t, rig.Database, settler)
		if reads := statements.Count(since, "linked_pulls", rig.Issue); (reads > 0) != settles {
			t.Errorf("%s: the settler read the issue's pull requests %d times, want a whole settle: %v", step, reads, settles)
		}
	}
	published := func(step, want string) {
		t.Helper()
		row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, head, "k3")
		if got := string(row.State); held != (want != "") || got != want {
			t.Errorf("%s: the check on CI is published as %q (held: %v), want %q", step, got, held, want)
		}
	}

	fact("version 1 is approved", "some-job", "failure", false)
	rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)
	testserver.SettleOwedBy(t, rig.Database, settler)
	fact("version 2 waits for its approval", "some-job", "success", false)
	published("version 2 waits for its approval", "")
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
	fact("version 2 is approved", apitest.CheckStatesJob, "success", true)
	published("version 2 is approved", "yes")
	apitest.ReviewDocument(t, rig.Handler, rig.Verification, "alice", "changes_requested", "Take the check out.")
	testserver.SettleOwedBy(t, rig.Database, settler)
	published("the approval of version 2 is taken back", "")
	fact("version 1 stands again", "some-job", "failure", false)
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{})
	fact("no approval is asked any more", apitest.CheckStatesJob, "failure", true)
	published("no approval is asked any more", "no")
}

func TestAnIssueIsSettledWhereItsStoredChecksCannotBeRead(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks+"\n"+
		apitest.CheckStatesBlock("k"+strings.Repeat("x", 299), apitest.CiCheckOrdinary, "A check whose id the block index leaves out."))
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
	settler, statements := rig.CountedSettler(t, "a counted settler")
	if events := testserver.SettleOwedBy(t, rig.Database, settler); len(events) == 0 {
		t.Error("the settle published nothing, want the states of the issue's checks")
	}
	rig.Ci.Webhook(apitest.CiJobRepository, head, "some-job", 700, "completed", "success", apitest.CiRunCompletedAt)
	since := statements.Mark()
	testserver.SettleOwedBy(t, rig.Database, settler)
	if reads := statements.Count(since, "linked_pulls", rig.Issue); reads == 0 {
		t.Error("the CI fact was dropped, want a settle: whether the issue's checks rest on CI is not known")
	}
}

func TestACIFactSettlesAnIssueWhoseApprovalMovedWhileItsChecksWereRead(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	for name, tc := range map[string]struct {
		first   string
		prepare func(*testing.T, *testserver.CheckStatesRig, *docs.Service)
		passing int
	}{
		"back to an approved version that names a CI check": {
			first: apitest.CheckStatesWithCI,
			prepare: func(t *testing.T, rig *testserver.CheckStatesRig, _ *docs.Service) {
				apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
				rig.Upload(t, rig.Issue, apitest.CheckStatesTwoChecks)
			},
			passing: 2,
		},
		"back to a live text that names a CI check": {
			first: apitest.CheckStatesTwoChecks,
			prepare: func(t *testing.T, rig *testserver.CheckStatesRig, documents *docs.Service) {
				apitest.WriteBrowserDocument(t, documents, rig.Verification, apitest.CheckStatesWithCI)
			},
			passing: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, tc.first)
			apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
			_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database, BrowserPeers: true, Settle: time.Hour})
			documents := deps.Docs.(*docs.Service)
			tc.prepare(t, rig, documents)

			gate := storetest.NewStatementGate()
			served, _ := testserver.NewSettlerServerWith(t, storetest.TracedStore(t, rig.Database, gate), apitest.SettlerServerOptions{})
			leases, err := rig.Callers.For("this process")
			if err != nil {
				t.Fatal(err)
			}
			once := testserver.CheckStatesTestSchedule
			once.Rounds = 1
			approved, versionRead := false, false
			withdraw := sync.OnceFunc(func() {
				apitest.ReviewDocument(t, rig.Handler, rig.Verification, "alice", "changes_requested", "Keep the check.")
			})
			settler := delivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(served), leases, once, *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{
				AfterCompute: func(string) {
					if approved {
						withdraw()
					}
				},
			}))
			other := rig.NewSettler(t, "the other process")
			for _, process := range []*delivery.CheckStatesSettlerForTest{settler, other} {
				*delivery.CheckStatesSettlerDocsForTest(process) = documents
			}
			testserver.SettleOwedBy(t, rig.Database, other)

			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				if versionRead {
					return true
				}
				versionRead = strings.Contains(query.SQL, "select coalesce(approved.version")
				return false
			}, func(context.Context, *pgx.Conn) {
				apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", tc.passing)
				approved = true
			})
			rig.Owe(t, rig.Issue)
			delivery.CheckStatesSettlerPassForTest(settler, poolguard.WithTransactionTracking(t.Context()))
			if !approved {
				t.Fatal("no approval came between the settle's read of the version and its read of the checks")
			}
			testserver.SettleOwedBy(t, rig.Database, other)

			rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
			apitest.WantEvents(t, "the check that stands again", testserver.SettleOwedBy(t, rig.Database, settler),
				apitest.StateWant{Check: "k3", Head: head, State: "yes"})
		})
	}
}

func TestACIFactThatMeetsTheSettleOfANewVersionIsPublished(t *testing.T) {
	t.Parallel()
	const head = apitest.EachHeadH1
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, head, "open", rig.Issue)
	other := rig.NewSettler(t, "the other process")
	testserver.SettleOwedBy(t, rig.Database, other)
	rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)

	met := false
	settler := rig.SettlerOf(t, *api.ServerDepsForTest(rig.Served), "this process", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{
		AfterCompute: func(string) {
			if met {
				return
			}
			met = true
			rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
			delivery.CheckStatesSettlerPassForTest(other, poolguard.WithTransactionTracking(t.Context()))
		},
	}))
	events := testserver.SettleOwedBy(t, rig.Database, settler)
	if !met {
		t.Fatal("no settle computed the new version")
	}
	published := apitest.EventsOfCheck(events, "k3", head)
	if len(published) == 0 || published[len(published)-1].State() != "yes" {
		t.Fatalf("the settles published %v for k3, want its pass last", apitest.EventLines(published))
	}
}
