//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// heldRigInstallation is the installation the read-through stand-in's App answers for every
// repository (newReadThroughStandInWithChecks).
const heldRigInstallation = 77

func execHeld(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// spendTheBudget leaves the stand-in's installation no commit-pulls read in the database's minute.
func spendTheBudget(t *testing.T, database *store.Store) {
	t.Helper()
	leaveTheBudget(t, database, 0)
}

// leaveTheBudget leaves the stand-in's installation left commit-pulls reads in the database's
// minute. The rig's process holds acme/widgets' installation from the read its recorded result made
// (newHeldRig), so its reads of acme/widgets ask that installation's budget.
func leaveTheBudget(t *testing.T, database *store.Store, left int) {
	t.Helper()
	execHeld(t, database, "forget the permits taken", `delete from github_send_allowances`)
	execHeld(t, database, "spend the commit-pulls budget",
		`insert into github_send_allowances values ($1, date_trunc('minute', now()), $2)`,
		delivery.CommitPullShare(heldRigInstallation).Key, delivery.CommitPullReadsPerHour-left)
}

// permitsTaken is every commit-pulls permit the budget holds.
func permitsTaken(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var used int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(used), 0) from github_send_allowances where share like 'commit-pulls:%'`).Scan(&used); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return used
}

func commitStandingOf(t *testing.T, read apitest.IssueResults, resultID, what string) model.ResultCommitStands {
	t.Helper()
	result := apitest.ResultRead(t, read, "k1", resultID)
	if result.CommitStands == nil {
		t.Fatalf("%s carries no commit_stands", what)
	}
	return *result.CommitStands
}

// A read past the installation's budget of commit-pulls reads asks GitHub nothing and stores no
// answer. It has not discovered the commit's pull requests, so its result stands unknown for
// read_failed, while a read of a commit whose answer another process holds stands from the stored
// facts with no failed read of its own. The first read once the budget has room asks (INFRA-3663).
func TestAPacedReadAsksNothingUntilTheBudgetHasRoom(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "PACE", true)
	spendTheBudget(t, rig.database)
	paced := commitStandingOf(t, rig.requireAsks(t, rig.handler, "a read with the budget spent", 0), rig.recorded.Result.ID,
		"the read with the budget spent")
	if got := standsText(&paced); got != notKnownResult {
		t.Fatalf("the result at a paced commit stands %q, want %q: the read did not discover the commit's pull requests", got, notKnownResult)
	}
	if until, held := heldUntil(t, rig.database, apitest.HeadCommit); held {
		t.Fatalf("a paced read stored an answer held until %s, want none", until)
	}
	now := rig.stamps.Now()
	if err := delivery.RecordCommitPullAnswered(t.Context(), rig.database.Pool, "acme/widgets", apitest.HeadCommit,
		delivery.CommitPullHeldUntil(apitest.HeadCommit, now), now, false); err != nil {
		t.Fatal(err)
	}
	held := commitStandingOf(t, rig.requireAsks(t, rig.handler, "a read of a commit whose answer another process holds", 0),
		rig.recorded.Result.ID, "the read of a commit whose answer another process holds")
	if held.Reason == model.ReasonReadFailed {
		t.Fatalf("the result at a commit whose answer another process holds stands %q, want it from the stored facts, not read_failed", standsText(&held))
	}
	execHeld(t, rig.database, "forget the other process's answer", `delete from commit_pull_reads`)
	execHeld(t, rig.database, "age the spent minute past the budget's 63 minutes", `update github_send_allowances set minute = minute - interval '63 minutes'`)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the first read once the budget has room", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the read that asked",
		delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now()))
}

// A paced read does not judge a check from the heads it holds where a head it could not discover
// could change the answer (review 6578433885). #97 is stored at the passing result's commit; #98,
// which no read has found, holds a pass and a fail at its head. With the budget spent, the read
// sends no request of a commit-pulls read, stores no answer and takes no permit, and k1 answers
// unknown for read_failed, not yes from #97 alone. The first read once the budget has room asks
// once, finds #98 and answers unknown for pass_and_fail (INFRA-3663).
func TestAPacedReadDoesNotAnswerFromTheHeadsItHolds(t *testing.T) {
	t.Parallel()
	const undiscovered = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
	rig := newHeldRig(t, "PINC", true)
	rig.writeHeadAt(t, 97, apitest.HeadCommit, "open", &rig.issue.Key)
	rig.standIn.Fake.Answers(func(repo, sha string) string {
		if sha != undiscovered {
			return "[]"
		}
		return behindPullAt(98, rig.issue.Key, undiscovered, "")(repo, sha)
	})
	spendTheBudget(t, rig.database)
	for _, verdict := range []string{"pass", "fail"} {
		spent := rig.standIn.Fake.Asks("acme/widgets")
		if response := testserver.RecordResult(t, rig.handler, rig.issue.Key, apitest.ResultBody("k1", verdict, undiscovered, nil)); response.Code != http.StatusCreated {
			t.Fatalf("record a %s at #98's head with the budget spent: status=%d body=%s", verdict, response.Code, response.Body.String())
		}
		if asked := rig.standIn.Fake.Asks("acme/widgets") - spent; asked != 0 {
			t.Fatalf("recording a %s with the budget spent asked GitHub for the commit's pull requests %d times, want 0", verdict, asked)
		}
	}
	testserver.AwaitBackgroundWrites(t, rig.served)
	sent := rig.standIn.Fake.Sent()
	paced := rig.requireAsks(t, rig.handler, "a read with the budget spent", 0)
	testserver.AwaitBackgroundWrites(t, rig.served)
	requests := rig.standIn.Fake.SentSince(sent)
	t.Logf("the read with the budget spent sent GitHub %q", requests)
	for _, request := range requests {
		if strings.HasSuffix(request, "/pulls") || strings.HasSuffix(request, "/installation") || strings.HasSuffix(request, "/access_tokens") {
			t.Fatalf("the read with the budget spent sent GitHub %q, want no request of a commit-pulls read, its installation lookup and token mint included", request)
		}
	}
	if got := passText(apitest.CheckOf(t, paced, "k1").PassStands); got != notKnownPass {
		t.Fatalf("with the budget spent and #98 undiscovered, k1 answers pass_stands %q, want %q", got, notKnownPass)
	}
	if until, held := heldUntil(t, rig.database, undiscovered); held {
		t.Fatalf("the paced read stored an answer for #98's head held until %s, want none", until)
	}
	if taken := permitsTaken(t, rig.database); taken != delivery.CommitPullReadsPerHour {
		t.Fatalf("the budget holds %d permits after the paced read, want the %d that spent it", taken, delivery.CommitPullReadsPerHour)
	}
	execHeld(t, rig.database, "give the budget room", `delete from github_send_allowances`)
	found := rig.requireAsks(t, rig.handler, "the first read once the budget has room", 1)
	if want, got := model.PassStandsUnknown+" ("+model.PassStandsReasonPassAndFail+")", passText(apitest.CheckOf(t, found, "k1").PassStands); got != want {
		t.Fatalf("once the read found #98, k1 answers pass_stands %q, want %q", got, want)
	}
}

// A read whose request for the commit's pull requests takes the budget's last permit finishes: it
// asks GitHub for the pull request's commits too, past the budget, which counts that request, and
// credits the pull request; the read after it asks nothing. GitHub receives each request once, as
// from exact main's first read, which has no budget (INFRA-3663).
func TestAReadThatTookTheLastPermitFinishesAndTheNextAsksNothing(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "LAST", true)
	rig.standIn.Fake.Answers(func(repo, _ string) string {
		repoID, pullID := apitest.TestPullIDs(repo, 98)
		return fmt.Sprintf(`[{"id":%d,"number":98,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/98",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/tidy","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, repo, apitest.HeadCommit, repoID, repo, repoID, repo)
	})
	var commitLists atomic.Int32
	rig.standIn.Fake.ListsCommits(func(_, _ string) string {
		commitLists.Add(1)
		return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, apitest.HeadCommit, "fix: tidy the build\n\nDispatch: "+rig.issue.Key)
	})
	leaveTheBudget(t, rig.database, 1)
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "the read that takes the budget's last permit", 1),
		"k1", rig.recorded.Result.ID, "the result at the head of the pull request the read credits", model.CommitAtBasis, false)
	if lists := commitLists.Load(); lists != 1 {
		t.Fatalf("the read that took the budget's last permit asked GitHub for #98's commits %d times, want 1", lists)
	}
	testserver.AwaitBackgroundWrites(t, rig.served)
	if taken := permitsTaken(t, rig.database); taken != delivery.CommitPullReadsPerHour+1 {
		t.Fatalf("the budget holds %d permits after the read sent two requests on its last one, want %d: one for each request",
			taken, delivery.CommitPullReadsPerHour+1)
	}
	rig.requireAsks(t, rig.handler, "the read after the pull request was stored", 0)
	if lists := commitLists.Load(); lists != 1 {
		t.Fatalf("the read after the pull request was stored asked GitHub for #98's commits again: %d in all, want 1", lists)
	}
}

// A budget no permit can be taken from, as when its table is missing while a release rolls out,
// sends no commit-pulls request where the process holds the repository's installation, as the rig's
// does from the read its recorded result made: neither the results read nor the record of a result
// asks GitHub, and nothing is stored. Once the table can be read again, the next read asks
// (INFRA-3663).
func TestABudgetThatCannotBeReadSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "FAIL", true)
	execHeld(t, rig.database, "hide the budget's minutes", `alter table github_send_allowances rename to github_send_allowances_away`)
	rig.requireAsks(t, rig.handler, "a read while the budget cannot be read", 0)
	if until, held := heldUntil(t, rig.database, apitest.HeadCommit); held {
		t.Fatalf("a read with no budget to read stored an answer held until %s, want none", until)
	}
	spent := rig.standIn.Fake.Asks("acme/widgets")
	if response := testserver.RecordResult(t, rig.handler, rig.issue.Key, apitest.ResultBody("k1", "pass", apitest.StrayCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record a result while the budget cannot be read: status=%d body=%s", response.Code, response.Body.String())
	}
	if asked := rig.standIn.Fake.Asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("recording a result while the budget cannot be read asked GitHub for the commit's pull requests %d times, want 0", asked)
	}
	execHeld(t, rig.database, "show the budget's minutes again", `alter table github_send_allowances_away rename to github_send_allowances`)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	if _, asked := rig.Read(t, rig.handler); asked == 0 {
		t.Fatal("the first read once the budget can be read asked GitHub nothing, want its commits asked")
	}
}

// The budget counts each permit in the database's minute, not the reading process's: a process
// whose clock runs two hours ahead charges the minute the database is in (INFRA-3663).
func TestTheBudgetCountsOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "DBCK", true)
	execHeld(t, rig.database, "forget the permits taken", `delete from github_send_allowances`)
	rig.stamps.Set(rig.stamps.Now().Add(2 * time.Hour))
	databaseMinute := func() time.Time {
		t.Helper()
		var minute time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select date_trunc('minute', clock_timestamp())`).Scan(&minute); err != nil {
			t.Fatal(err)
		}
		return minute
	}
	before := databaseMinute()
	rig.requireAsks(t, rig.handler, "a read on a clock two hours ahead", 1)
	after := databaseMinute()
	rows, err := rig.database.Pool.Query(t.Context(), `select minute from github_send_allowances`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	minutes := 0
	for rows.Next() {
		var minute time.Time
		if err := rows.Scan(&minute); err != nil {
			t.Fatal(err)
		}
		minutes++
		if minute.Before(before) || minute.After(after) {
			t.Fatalf("the read charged the minute %s, want the database's, from %s to %s", minute, before, after)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if minutes == 0 {
		t.Fatal("the read that asked charged no minute, want the database's")
	}
}

// A read-only results read writes no row but the budget's, and only for a request it sends: with its
// installation's rate limit held, its read sends nothing and takes no permit; with the limit free,
// its one request takes one permit. No row of the state the results read keeps changes
// (INFRA-3663; the route's read-only contract).
func TestAReadOnlyReadTakesPermitsOnlyForTheRequestsItSends(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "ROBG", true)
	rig.requireAsks(t, rig.handler, "the writer's first read", 1)
	testserver.AwaitBackgroundWrites(t, rig.served)
	testserver.ForgetCommitPullReads(t, rig.served)
	execHeld(t, rig.database, "forget the permits taken", `delete from github_send_allowances`)
	stored := apitest.ParityStored(t, rig.database)

	rig.requireReadOnlyAsks(t, rig.handler, "a read-only read", 1)
	if taken := permitsTaken(t, rig.database); taken != 1 {
		t.Fatalf("a read-only read that sent one request took %d permits, want 1", taken)
	}
	if left := apitest.ParityStored(t, rig.database); left != stored {
		t.Fatalf("a read-only read changed the rows the results read keeps; it found\n%s\nand left\n%s", stored, left)
	}

	if _, err := ratelimit.New(rig.database.Pool).Record(t.Context(), githubapp.InstallationScope(heldRigInstallation), time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("hold the installation's rate limit: %v", err)
	}
	rig.requireReadOnlyAsks(t, rig.handler, "a read-only read while the installation's rate limit is held", 0)
	if taken := permitsTaken(t, rig.database); taken != 1 {
		t.Fatalf("a read-only read that sent nothing left %d permits taken, want the 1 before it", taken)
	}
	if left := apitest.ParityStored(t, rig.database); left != stored {
		t.Fatalf("a read-only read changed the rows the results read keeps; it found\n%s\nand left\n%s", stored, left)
	}
}

// A result at a former head of a pull request whose current row an incomplete write left, crediting
// no issue, is read through: that pull request may be the issue's. GitHub names it at its current
// head, whose commit names the issue, so the read credits it to the issue, the result stands behind
// the issue's head, and the next read asks nothing (INFRA-3663).
func TestAFormerHeadOfAnIncompletePullRequestIsReadThrough(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "FRMI", true)
	apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", "")
	execHeld(t, rig.database, "leave the pull request as an incomplete write leaves it", `
		update pull_request_heads set attribution_complete = false, checked_at = null, event_at = '2026-11-01T00:00:00Z'
		where repo = 'acme/widgets' and number = 97`)
	execHeld(t, rig.database, "store the pull request's former head",
		`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 97, $1)`, apitest.HeadCommit)
	rig.standIn.Fake.Answers(func(repo, _ string) string {
		repoID, pullID := apitest.TestPullIDs(repo, 97)
		return fmt.Sprintf(`[{"id":%d,"number":97,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/97",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/tidy","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, repo, apitest.NewHeadCommit, repoID, repo, repoID, repo)
	})
	rig.standIn.Fake.ListsCommits(func(_, _ string) string {
		return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, apitest.NewHeadCommit, "fix: tidy the build\n\nDispatch: "+rig.issue.Key)
	})
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "a read of a result at a former head of an incomplete pull request", 1),
		"k1", rig.recorded.Result.ID, "the result at a former head of the issue's pull request", model.CommitOtherCommit, false)
	rig.requireAsks(t, rig.handler, "the read after the pull request was credited to the issue", 0)
}

// A complete pull request that shares a former head with an incomplete one answers nothing for the
// incomplete one: the result at that commit is read through, GitHub names both pull requests at
// their current heads, the incomplete one's commit names the issue, and the result stands behind the
// issue's head (INFRA-3663).
func TestAFormerHeadSharedWithAnIncompletePullRequestIsReadThrough(t *testing.T) {
	t.Parallel()
	const unrelatedHead = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	rig := newHeldRig(t, "FRMS", true)
	apitest.WriteHead(t, rig.database, "acme/widgets", 96, unrelatedHead, "open", "")
	apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", "")
	execHeld(t, rig.database, "leave #97 as an incomplete write leaves it", `
		update pull_request_heads set attribution_complete = false, checked_at = null, event_at = '2026-11-01T00:00:00Z'
		where repo = 'acme/widgets' and number = 97`)
	execHeld(t, rig.database, "store the former head both pull requests shared",
		`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 96, $1), ('acme/widgets', 97, $1)`, apitest.HeadCommit)
	rig.standIn.Fake.Answers(func(repo, _ string) string {
		pull := func(number int, title, head string) string {
			repoID, pullID := apitest.TestPullIDs(repo, number)
			return fmt.Sprintf(`{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
				"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
				"head":{"ref":"legion/pull-%d","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
				pullID, number, title, repo, number, number, head, repoID, repo, repoID, repo)
		}
		return "[" + pull(96, "Unrelated work", unrelatedHead) + "," + pull(97, "Tidy the build", apitest.NewHeadCommit) + "]"
	})
	rig.standIn.Fake.ListsCommits(func(_, number string) string {
		if number == "96" {
			return fmt.Sprintf(`[{"sha":%q,"commit":{"message":"chore: unrelated work"}}]`, unrelatedHead)
		}
		return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, apitest.NewHeadCommit, "fix: tidy the build\n\nDispatch: "+rig.issue.Key)
	})
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "a read of a result at a former head two pull requests shared, one of them incomplete", 1),
		"k1", rig.recorded.Result.ID, "the result at a former head of the issue's pull request", model.CommitOtherCommit, false)
	var credited *string
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select issue_key from pull_request_heads where lower(repo) = 'acme/widgets' and number = 97`).Scan(&credited); err != nil {
		t.Fatalf("read #97's stored row: %v", err)
	}
	if credited == nil || *credited != rig.issue.Key {
		t.Fatalf("#97 after the read credits %v, want %s, which its commit names", credited, rig.issue.Key)
	}
	rig.requireAsks(t, rig.handler, "the read after the incomplete pull request was credited to the issue", 0)
}

func TestANewerResultKeepsAnUnexpiredCommitPullAnswer(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "HOLD", true)
	resultAt := rig.stamps.Now()
	answeredAt := resultAt.Add(-25 * time.Hour)
	deadline := answeredAt.Add(48 * time.Hour)
	execHeld(t, rig.database, "seed the earlier answer without a pull request", `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ('acme/widgets', $1, $2, true)
	`, apitest.HeadCommit, deadline)
	execHeld(t, rig.database, "date the same-repository result 25 hours after the answer", `
		update check_results set created_at = $2, commit_repo = 'acme/widgets' where commit_sha = $1
	`, apitest.HeadCommit, resultAt)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "before reading the newer result", deadline)

	other, stamps := rig.other(t)
	rig.standIn.Fake.Answers(behindPullAt(100, rig.issue.Key, apitest.HeadCommit, ""))
	rig.requireAsks(t, other, "a read of the newer result before the hold ends", 0)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after reading the newer result", deadline)

	stamps.Set(deadline)
	apitest.StandsAt(t, rig.requireAsks(t, other, "a read of the newer result when the hold ends", 1),
		"k1", rig.recorded.Result.ID, "the result at the head found once the hold ended", model.CommitAtBasis, false)
}

func TestAResultOfAnotherRepositoryAtTheCommitLeavesTheAnswerHeld(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RERO", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	later := rig.stamps.Now().Add(25 * time.Hour)
	execHeld(t, rig.database, "record a result at the commit of another repository", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at, commit_repo)
		select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor,
			$2, 'upstream/widgets'
		from check_results where commit_sha = $1 limit 1
	`, apitest.HeadCommit, later)
	rig.stamps.Set(later)
	rig.requireAsks(t, rig.handler, "a read after a result of another repository at the commit", 0)
}

func TestAResultsReadFindsAMissedPullRequestAtTheHoldDeadline(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "MISS", true)
	deadline := delivery.CommitPullHeldUntil(apitest.HeadCommit, rig.stamps.Now())
	rig.requireAsks(t, rig.handler, "the first read with no pull request", 1)
	requireHeldUntil(t, rig.database, apitest.HeadCommit, "after the first read", deadline)

	other, stamps := rig.other(t)
	rig.standIn.Fake.Answers(behindPullAt(100, rig.issue.Key, apitest.HeadCommit, ""))
	stamps.Set(deadline.Add(-time.Second))
	rig.requireAsks(t, other, "the read just before the deadline", 0)

	stamps.Set(deadline)
	apitest.StandsAt(t, rig.requireAsks(t, other, "the first read at the deadline", 1),
		"k1", rig.recorded.Result.ID, "the result at the head of the missed pull request", model.CommitAtBasis, false)
	rig.stamps.Set(deadline)
	rig.requireAsks(t, rig.handler, "another process's read after the new head was stored", 0)
}

func TestAStoredFormerHeadDoesNotHideAMissedSecondPullRequest(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "HIDE", true)
	apitest.WriteHead(t, rig.database, "acme/widgets", 97, apitest.NewHeadCommit, "open", "")
	execHeld(t, rig.database, "store the known pull request's former head", `
		insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 97, $1)
	`, apitest.HeadCommit)
	var complete, unseen bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select exists (select from pull_request_heads where lower(repo) = 'acme/widgets' and number = 97 and attribution_complete),
		       not exists (select from pull_request_heads where lower(repo) = 'acme/widgets' and number = 100)
	`).Scan(&complete, &unseen); err != nil || !complete || !unseen {
		t.Fatalf("setup: complete stored pull request=%t, second pull request absent=%t, err=%v", complete, unseen, err)
	}
	if until, held := heldUntil(t, rig.database, apitest.HeadCommit); held {
		t.Fatalf("setup: the result commit already has a hold until %s", until)
	}
	rig.standIn.Fake.Answers(func(repo, sha string) string {
		if sha != apitest.HeadCommit {
			return "[]"
		}
		known := behindPullAt(97, "", apitest.NewHeadCommit, "")(repo, sha)
		missed := behindPullAt(100, rig.issue.Key, apitest.HeadCommit, "")(repo, sha)
		return known[:len(known)-1] + "," + missed[1:]
	})
	apitest.StandsAt(t, rig.requireAsks(t, rig.handler, "a Results read with a missed second pull request", 1),
		"k1", rig.recorded.Result.ID, "the result at the newly found pull request's head", model.CommitAtBasis, false)
	var credited bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select exists (select from pull_request_heads where lower(repo) = 'acme/widgets' and number = 100
			and head_sha = $1 and issue_key = $2)
	`, apitest.HeadCommit, rig.issue.Key).Scan(&credited); err != nil || !credited {
		t.Fatalf("the Results read stored the missed head for the issue: %t, err=%v", credited, err)
	}
}
