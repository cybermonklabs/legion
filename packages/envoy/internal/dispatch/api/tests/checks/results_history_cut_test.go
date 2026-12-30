//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newHistoryCutRig(t *testing.T, verification string) (*discoveryRig, *clocktest.Fake, string) {
	t.Helper()
	rig := newDiscoveryRig(t, apitest.FixtureAppPEM(t), "HCX")
	fake := clocktest.New(time.Now())
	rig.served.Deps.Clock = fake
	rig.Upload(t, verification)
	other := testserver.IssueInRepository(t, rig.stack.rig.Handler, "HCY", parityRepo, "The issue the complete history credits").Key
	return rig, fake, other
}

func historyCredit(head, issue string) string {
	return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, head, "A step\n\nDispatch: "+issue)
}

func historyCutHead(t *testing.T, rig *discoveryRig, number int, head, issue string) {
	t.Helper()
	apitest.WriteHead(t, rig.stack.rig.Database, parityRepo, number, head, "open", issue)
	if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), `
		update pull_request_heads set event_at = null, checked_at = $3, attribution_complete = true
		where repo = $1 and number = $2
	`, parityRepo, number, rig.clock.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func wantStoredHistoryCredit(t *testing.T, rig *discoveryRig, number int, head, issue string) {
	t.Helper()
	var credited *string
	var complete bool
	var storedHead, source string
	var repositoryID, pullID int64
	if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
		select issue_key, attribution_complete, head_sha, attribution_source,
			coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from pull_request_heads where repo = $1 and number = $2
	`, parityRepo, number).Scan(&credited, &complete, &storedHead, &source, &repositoryID, &pullID); err != nil {
		t.Fatal(err)
	}
	wantRepositoryID, wantPullID := apitest.TestPullIDs(parityRepo, number)
	if credited == nil || *credited != issue || !complete || storedHead != head || source != "commit_message" ||
		repositoryID != wantRepositoryID || pullID != wantPullID {
		t.Fatalf("complete history stored issue %v, complete %t, head %s, source %s, repository ID %d, pull ID %d; want %s, true, %s, commit_message, %d, %d",
			credited, complete, storedHead, source, repositoryID, pullID, issue, head, wantRepositoryID, wantPullID)
	}
}

func holdHistory(t *testing.T, rig *discoveryRig, number int) (<-chan struct{}, func()) {
	t.Helper()
	arrived := make(chan struct{}, 8)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	rig.github.Holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key != messagesKey(parityRepo, number) {
			return false
		}
		select {
		case <-release:
			return false
		default:
		}
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
			return true
		case <-release:
			return false
		}
	})
	return arrived, letGo
}

func endHistoryAtFortySeconds(t *testing.T, fake *clocktest.Fake, arrived <-chan struct{}, answers <-chan *httptest.ResponseRecorder, release func()) *httptest.ResponseRecorder {
	t.Helper()
	testwait.Receive(t, "the history page to reach GitHub", arrived)
	armed := false
	for _, at := range fake.Armed() {
		armed = armed || at.Equal(fake.Now().Add(40*time.Second))
	}
	if !armed {
		release()
		testwait.Receive(t, "the request with no history timer to finish after release", answers)
		t.Fatal("the history read armed no deadline at forty seconds")
	}
	fake.Advance(39 * time.Second)
	select {
	case answer := <-answers:
		t.Fatalf("the history read answered before forty seconds: %d %s", answer.Code, answer.Body.String())
	default:
	}
	fake.Advance(time.Second)
	return testwait.Receive(t, "the history cut to finish the request", answers)
}

func wantUncertifiedHistory(t *testing.T, rig *discoveryRig, sha string) {
	t.Helper()
	if hold := rig.served.CommitPulls.Held(parityRepo, sha, rig.clock.Now()); hold != delivery.CommitPullUnheld {
		t.Errorf("the cut left the commit claim %s, want unheld", hold)
	}
	var rows int
	if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from commit_pull_reads where repo = $1 and sha = $2
	`, parityRepo, sha).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("the cut certified %d answered holds, want none", rows)
	}
}

func TestACutMovedHeadCannotMakeAStoredPassStand(t *testing.T) {
	for _, requested := range []string{unheadedCommit, secondUnheadedCommit} {
		t.Run(requested[:7], func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				fixture := func(t *testing.T) (*discoveryRig, string) {
					rig, _, other := newHistoryCutRig(t, parityBeforeMergeCheck)
					rig.Record(t, passAtUnheaded, "k1", "pass", requested)
					historyCutHead(t, rig, 87, apitest.HeadCommit, rig.issue)
					rig.github.Answer(pullsKey(parityRepo, requested), discoveryAnswered("["+parityOpenPullTitled(87, unheadedCommit, "Tidy the build")+"]"))
					rig.github.Answer(messagesKey(parityRepo, 87), discoveryAnswered(historyCredit(unheadedCommit, other)))
					return rig, other
				}
				oracle, other := fixture(t)
				complete, _ := oracle.Read(t, caller, "the complete moved-head history")
				if caller == discoveryWriter {
					wantStoredHistoryCredit(t, oracle, 87, unheadedCommit, other)
				}
				wantPass(t, complete, "k1", model.PassStandsNo)

				rig, _ := fixture(t)
				fake := clocktest.New(time.Now())
				rig.served.Deps.Clock = fake
				before := parityRows(t, rig.stack.rig.Database)
				arrived, release := holdHistory(t, rig, 87)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, ctx, caller), release)
				cut := rig.Finish(t, response, caller, "the cut moved-head history")
				wantPass(t, cut, "k1", notKnownPass, fmt.Sprintf("pull request 87 at %.7s: no (no_result)", apitest.HeadCommit))
				rig.wantStands(t, cut, "k1", passAtUnheaded, notKnownResult)
				if bases := apitest.CheckOf(t, cut, "k1").ComparedWith; len(bases) != 1 || bases[0].Commit != apitest.HeadCommit {
					t.Errorf("the cut replaced the stored comparison: %+v; want the old head %s", bases, apitest.HeadCommit)
				}
				if after := parityRows(t, rig.stack.rig.Database); !maps.Equal(after, before) {
					t.Errorf("the cut changed stored heads: before %v; after %v", before, after)
				}
				wantUncertifiedHistory(t, rig, requested)
				release()
				healthy, asked := rig.Read(t, caller, "the immediate healthy read after the cut")
				wantAsked(t, asked, pullsKey(parityRepo, requested), 1)
				if got, want := rig.summary(healthy), oracle.summary(complete); got != want {
					t.Errorf("healthy recovery answered\n%s\nwant the complete history's answer\n%s", got, want)
				}
				if caller == discoveryWriter {
					wantStoredHistoryCredit(t, rig, 87, unheadedCommit, other)
				}
			})
		})
	}
}

func TestAHistoryServerErrorKeepsMainAttributionSemantics(t *testing.T) {
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _, _ := newHistoryCutRig(t, parityBeforeMergeCheck)
		rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		historyCutHead(t, rig, 87, apitest.HeadCommit, rig.issue)
		rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(87, unheadedCommit, "Tidy the build")+"]"))
		rig.github.Answer(messagesKey(parityRepo, 87), discoveryServerError)
		read, asked := rig.Read(t, caller, "the ordinary 500 history failure")
		wantAsked(t, asked, messagesKey(parityRepo, 87), 1)
		wantPass(t, read, "k1", model.PassStandsYes, fmt.Sprintf("pull request 87 at %.7s: yes", unheadedCommit))
	})
}

func TestACutClosedUnmergedHistoryKeepsItsVerdictWithoutCertification(t *testing.T) {
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, fake, other := newHistoryCutRig(t, parityBeforeMergeCheck)
		rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		open := parityOpenPullTitled(87, unheadedCommit, rig.issue+" the complete head")
		closed := strings.Replace(parityOpenPullTitled(89, unheadedCommit, "Tidy the build"), `"state":"open"`, `"state":"closed"`, 1)
		rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+open+","+closed+"]"))
		rig.github.Answer(messagesKey(parityRepo, 89), discoveryAnswered(historyCredit(unheadedCommit, other)))
		arrived, release := holdHistory(t, rig, 89)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, ctx, caller), release)
		cut := rig.Finish(t, response, caller, "the closed-unmerged history cut")
		wantPass(t, cut, "k1", model.PassStandsYes, fmt.Sprintf("pull request 87 at %.7s: yes", unheadedCommit))
		wantUncertifiedHistory(t, rig, unheadedCommit)
		var rows int
		if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where repo = $1 and number in (87, 89)`, parityRepo).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Errorf("the closed-unmerged cut stored %d heads, want none", rows)
		}
		release()
	})
}

func TestAClosedHistoryCutKeepsAnIndependentSameHeadFailureUnknown(t *testing.T) {
	for _, row := range []struct {
		name   string
		caller discoveryCaller
		held   bool
	}{
		{name: "a read-only caller", caller: discoveryReadOnly},
		{name: "a claim-losing writer", caller: discoveryWriter, held: true},
		{name: "a claiming writer", caller: discoveryWriter},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, fake, _ := newHistoryCutRig(t, parityBeforeMergeCheck)
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			open := parityOpenPullTitled(87, unheadedCommit, rig.issue+" the complete head")
			failed := parityOpenPullTitled(88, unheadedCommit, "Tidy the build")
			closed := strings.Replace(parityOpenPullTitled(89, unheadedCommit, "Tidy the build"), `"state":"open"`, `"state":"closed"`, 1)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+open+","+failed+","+closed+"]"))
			rig.github.Answer(messagesKey(parityRepo, 88), discoveryServerError)
			if row.held {
				claimed := rig.clock.Now()
				if !rig.served.CommitPulls.Claim(parityRepo, unheadedCommit, claimed) {
					t.Fatal("the other writer could not claim the result commit")
				}
				defer rig.served.CommitPulls.Release(parityRepo, unheadedCommit, claimed)
			}
			before := rig.github.Snapshot()
			arrived, release := holdHistory(t, rig, 89)
			response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, t.Context(), row.caller), release)
			read := rig.Finish(t, response, row.caller, "the closed history cut beside an open same-head 500")
			wantAsked(t, rig.github.Since(before), messagesKey(parityRepo, 88), 1)
			wantPass(t, read, "k1", notKnownPass, fmt.Sprintf("pull request 87 at %.7s: yes", unheadedCommit))
			var heads, answered int
			if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
				select (select count(*) from pull_request_heads where repo = $1 and number in (87, 88, 89)),
					(select count(*) from commit_pull_reads where repo = $1 and sha = $2)
			`, parityRepo, unheadedCommit).Scan(&heads, &answered); err != nil {
				t.Fatal(err)
			}
			if heads != 0 || answered != 0 {
				t.Errorf("the mixed same-head cut stored %d heads and %d answered holds, want none", heads, answered)
			}
			release()
		})
	}
}

func TestACutDuringResultRecordingLeavesHistoryRetryable(t *testing.T) {
	rig, fake, other := newHistoryCutRig(t, parityBeforeMergeCheck)
	historyCutHead(t, rig, 87, apitest.HeadCommit, rig.issue)
	rig.github.Answer(pullsKey(parityRepo, secondUnheadedCommit), discoveryAnswered("["+parityOpenPullTitled(87, unheadedCommit, "Tidy the build")+"]"))
	rig.github.Answer(messagesKey(parityRepo, 87), discoveryAnswered(historyCredit(unheadedCommit, other)))
	before := parityRows(t, rig.stack.rig.Database)
	arrived, release := holdHistory(t, rig, 87)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- testserver.RecordResult(t, rig.stack.rig.Handler, rig.issue, apitest.ResultBody("k1", "pass", secondUnheadedCommit, nil))
	}()
	response := endHistoryAtFortySeconds(t, fake, arrived, answers, release)
	if response.Code != http.StatusCreated {
		t.Fatalf("record through the cut: %d %s", response.Code, response.Body.String())
	}
	rig.ids[passAtUnheaded] = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	rig.names[rig.ids[passAtUnheaded]] = passAtUnheaded
	if after := parityRows(t, rig.stack.rig.Database); !maps.Equal(after, before) {
		t.Errorf("the cut POST changed stored heads: before %v; after %v", before, after)
	}
	wantUncertifiedHistory(t, rig, secondUnheadedCommit)
	release()
	read, asked := rig.Read(t, discoveryWriter, "the healthy read after recording through a cut")
	wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
	wantPass(t, read, "k1", model.PassStandsNo)
	wantStoredHistoryCredit(t, rig, 87, unheadedCommit, other)
}

func TestACutWriterEndsOnlyTheReturnedHeadsAnsweredHolds(t *testing.T) {
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, fake, _ := newHistoryCutRig(t, parityBeforeMergeCheck)
		rig.Record(t, passAtUnheaded, "k1", "pass", secondUnheadedCommit)
		rig.github.Answer(pullsKey(parityRepo, secondUnheadedCommit), discoveryAnswered("["+
			parityOpenPullTitled(87, unheadedCommit, rig.issue+" the complete head")+","+
			parityOpenPullTitled(88, secondUnheadedCommit, "Tidy the build")+"]"))
		rig.github.Answer(messagesKey(parityRepo, 88), discoveryAnswered(historyCredit(secondUnheadedCommit, rig.issue)))
		for _, sha := range []string{unheadedCommit, strayCommit} {
			if err := delivery.RecordCommitPullAnswered(t.Context(), rig.stack.rig.Database.Pool, parityRepo, sha, rig.clock.Now().Add(48*time.Hour), rig.clock.Now(), false); err != nil {
				t.Fatal(err)
			}
		}
		arrived, release := holdHistory(t, rig, 88)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, ctx, caller), release)
		rig.Finish(t, response, caller, "the cut with a held returned head")
		var ended, unrelated, heads int
		if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
			select (select count(*) from commit_pull_reads where sha = $1),
			       (select count(*) from commit_pull_reads where sha = $2),
			       (select count(*) from pull_request_heads)
		`, unheadedCommit, strayCommit).Scan(&ended, &unrelated, &heads); err != nil {
			t.Fatal(err)
		}
		want := 0
		if caller == discoveryReadOnly {
			want = 1
		}
		if ended != want || unrelated != 1 || heads != 0 {
			t.Errorf("cut holds: returned head %d, unrelated %d, stored heads %d; want %d, 1, 0", ended, unrelated, heads, want)
		}
		wantUncertifiedHistory(t, rig, secondUnheadedCommit)
		release()
	})
}

func TestACutMergeRefreshCannotStoreOrOverlayAMerge(t *testing.T) {
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, fake, other := newHistoryCutRig(t, parityAfterMergeCheck)
		rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
		rig.Record(t, passAtUnheaded, "m1", "pass", apitest.MergeCommit)
		apitest.WriteHead(t, rig.stack.rig.Database, parityRepo, 91, apitest.HeadCommit, "merged", rig.issue)
		if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), `
			update pull_request_heads set event_at = null, merged_at = null, merge_commit_sha = '',
				attribution_rule = 0, attribution_complete = true where repo = $1 and number = 91
		`, parityRepo); err != nil {
			t.Fatal(err)
		}
		repoID, pullID := apitest.TestPullIDs(parityRepo, 91)
		detail := fmt.Sprintf(`{"id":%d,"number":91,"title":"Tidy the build","body":"","state":"closed","merged":true,
			"updated_at":%q,"merged_at":%q,"merge_commit_sha":%q,
			"head":{"ref":"legion/work","sha":%q,"repo":{"id":%d,"full_name":%q}},
			"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
			pullID, parityPullUpdatedAt, parityPullUpdatedAt, apitest.MergeCommit, apitest.HeadCommit, repoID, parityRepo, repoID, parityRepo)
		rig.github.Answer(parityPull+" of "+parityRepo, discoveryAnswered(detail))
		rig.github.Answer(messagesKey(parityRepo, 91), discoveryAnswered(historyCredit(apitest.HeadCommit, other)))
		arrived, release := holdHistory(t, rig, 91)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, ctx, caller), release)
		cut := rig.Finish(t, response, caller, "the cut merge refresh")
		wantPass(t, cut, "m1", notKnownPass)
		var merge *string
		var issue *string
		var seeded int
		if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
			select merge_commit_sha, issue_key, (select count(*) from branch_commits where sha = $2 and on_branch)
			from pull_request_heads where repo = $1 and number = 91
		`, parityRepo, apitest.MergeCommit).Scan(&merge, &issue, &seeded); err != nil {
			t.Fatal(err)
		}
		if merge != nil && *merge != "" || issue == nil || *issue != rig.issue || seeded != 0 {
			t.Errorf("the cut refresh changed the merge: merge %v, issue %v, branch seeds %d", merge, issue, seeded)
		}
		release()
		healthy, asked := rig.Read(t, caller, "the immediate healthy merge refresh")
		wantAsked(t, asked, messagesKey(parityRepo, 91), 1)
		wantPass(t, healthy, "m1", model.PassStandsNo+" (no_result)")
		if caller == discoveryWriter {
			wantStoredHistoryCredit(t, rig, 91, apitest.HeadCommit, other)
		}
	})
}

func TestAHistoryCutBesideAnotherFailureKeepsOnlyRelevantFailureSuppression(t *testing.T) {
	for _, row := range []struct {
		name         string
		failingFirst string
		cutSecond    string
		failingRepo  string
		failing      int
		cutting      int
		hold         delivery.CommitPullHold
		asks         int
	}{
		{
			name:         "a closed history failure does not suppress retry of an open history cut",
			failingFirst: strings.Replace(parityOpenPullTitled(63, unheadedCommit, "Tidy the build"), `"state":"open"`, `"state":"closed"`, 1),
			cutSecond:    parityOpenPullTitled(62, pastHeadCommit, "Tidy the build"),
			failingRepo:  parityRepo,
			failing:      63, cutting: 62, hold: delivery.CommitPullUnheld, asks: 1,
		},
		{
			name:         "an open history failure suppresses retry beside a closed history cut",
			failingFirst: parityOpenPullTitled(62, pastHeadCommit, "Tidy the build"),
			cutSecond:    strings.Replace(parityOpenPullTitled(63, unheadedCommit, "Tidy the build"), `"state":"open"`, `"state":"closed"`, 1),
			failingRepo:  parityRepo,
			failing:      62, cutting: 63, hold: delivery.CommitPullFailed, asks: 0,
		},
		{
			name:         "an installed parent's same-number failure at the result commit does not suppress retry",
			failingFirst: strings.TrimSuffix(strings.TrimPrefix(parityParentPull(62, unheadedCommit, "work"), "["), "]"),
			cutSecond:    parityOpenPullTitled(62, pastHeadCommit, "Tidy the build"),
			failingRepo:  parityParentRepo,
			failing:      62, cutting: 62, hold: delivery.CommitPullUnheld, asks: 1,
		},
		{
			name:         "an installed parent's same-number past-head failure suppresses retry",
			failingFirst: strings.TrimSuffix(strings.TrimPrefix(parityParentPull(62, pastHeadCommit, "work"), "["), "]"),
			cutSecond:    parityOpenPullTitled(62, unheadedCommit, "Tidy the build"),
			failingRepo:  parityParentRepo,
			failing:      62, cutting: 62, hold: delivery.CommitPullFailed, asks: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, fake, _ := newHistoryCutRig(t, parityBeforeMergeCheck)
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			pulls := pullsKey(parityRepo, unheadedCommit)
			rig.github.Answer(pulls, discoveryAnswered("["+row.failingFirst+","+row.cutSecond+"]"))
			rig.github.Answer(messagesKey(row.failingRepo, row.failing), discoveryBadGateway)
			if row.failingRepo == parityParentRepo {
				rig.github.Answer(parityInstallation+" of "+parityParentRepo,
					discoveryAnswered(`{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`))
			}
			arrived, release := holdHistory(t, rig, row.cutting)
			before := rig.github.Snapshot()
			response := endHistoryAtFortySeconds(t, fake, arrived, rig.start(t, t.Context(), discoveryWriter), release)
			cut := rig.Finish(t, response, discoveryWriter, "the history cut beside an earlier 502")
			made := rig.github.Since(before)
			wantAsked(t, made, pulls, 1)
			wantAsked(t, made, messagesKey(row.failingRepo, row.failing), pageAttempts)
			wantAsked(t, made, messagesKey(parityRepo, row.cutting), 1)
			if row.failingRepo == parityParentRepo {
				wantPass(t, cut, "k1", notKnownPass)
				wantComparedWith(t, cut, "k1")
			}
			rig.wantStands(t, cut, "k1", passAtUnheaded, notKnownResult)
			if held := rig.served.CommitPulls.Held(parityRepo, unheadedCommit, rig.clock.Now()); held != row.hold {
				t.Errorf("the mixed history read left its claim %s, want %s", held, row.hold)
			}
			var heads, answered int
			if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
				select (select count(*) from pull_request_heads where repo in ($1, $3) and number in (62, 63)),
					(select count(*) from commit_pull_reads where repo in ($1, $3) and sha = $2)
			`, parityRepo, unheadedCommit, row.failingRepo).Scan(&heads, &answered); err != nil {
				t.Fatal(err)
			}
			if heads != 0 || answered != 0 {
				t.Errorf("the mixed history cut stored %d heads and %d answered records, want none", heads, answered)
			}
			release()
			if row.failingRepo == parityParentRepo {
				rig.github.Answer(pulls, discoveryAnswered(parityOpenPull(62, unheadedCommit, rig.issue)))
			}
			healthy, asked := rig.Read(t, discoveryWriter, "the read immediately after the mixed history failure")
			wantAsked(t, asked, pulls, row.asks)
			if row.failingRepo == parityParentRepo && row.asks == 1 {
				wantPass(t, healthy, "k1", model.PassStandsYes, fmt.Sprintf("pull request 62 at %.7s: yes", unheadedCommit))
				rig.wantStands(t, healthy, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 62 at %.7s", model.CommitAtBasis, unheadedCommit))
			}
		})
	}
}
