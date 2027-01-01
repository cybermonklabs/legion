package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskBoundMergedPullRetriesAfterAReadWithNoBase(t *testing.T) {
	t.Parallel()
	assertTaskBoundMergedPullBaseRetry(t, forkRepo, 8311, "")
}

func TestTaskBoundMergedParentPullRetriesAfterATransientRead(t *testing.T) {
	t.Parallel()
	assertTaskBoundMergedPullBaseRetry(t, parentRepo, 8313, forkRepo)
}

func assertTaskBoundMergedPullBaseRetry(t *testing.T, repo string, number int, readVia string) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	updated := now.Add(-2 * time.Hour)
	checked := now.Add(-time.Minute)
	repositoryID := testRepositoryID(repo)
	knownNumber := number + 1

	issue := seedHeadIssue(t, ctx, pool, number)
	knownIssue := seedHeadIssue(t, ctx, pool, knownNumber)
	seed := func(n int, base, boundIssue string) {
		t.Helper()
		head := withReadInputs(PullRequestHead{
			Repo: repo, Number: n, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
			Title: "The work", HeadRef: "work", HeadSHA: fmt.Sprintf("%040x", n),
			State: "merged", BaseRef: base, MergeCommitSHA: fmt.Sprintf("%040x", 10000+n),
			EventAt: &updated, MergedAt: &updated, CheckedAt: &checked, ReadVia: readVia,
			AttributionSource: string(sourceNone), AttributionComplete: true,
			PullRepositoryID: repositoryID, PullRequestID: testPullRequestID(repo, n),
			VerifiedHeadRepository: forkRepo, PullRequestAuthor: "octocat",
		})
		if readVia != "" {
			head.HeldRepositoryID = testRepositoryID(readVia)
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("seed the checked merged pull %s#%d: %v", repo, n, err)
		}
		stored := readHead(t, ctx, pool, repo, n)
		if stored.State != "merged" || stored.BaseRef != base || stored.IssueKey != nil || stored.CheckedAt == nil ||
			!stored.CheckedAt.Equal(checked) || stored.attributionRule != AttributionRuleVersion {
			t.Fatalf("fixture premise: %s#%d = %+v, want a checked current-rule unbound merge with base %q", repo, n, stored, base)
		}
		requirePullProviderIDs(t, ctx, pool, repo, n, repositoryID, head.PullRequestID)
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatalf("start the binding of %s#%d: %v", repo, n, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_author, original_branch, original_repository_id, original_pull_request_id)
			values ($1, $2, $3, 'produce', $4, $5, $6, $7)`,
			repo, n, boundIssue, head.PullRequestAuthor, head.HeadRef, repositoryID, head.PullRequestID); err != nil {
			t.Fatalf("insert the exact binding of %s#%d: %v", repo, n, err)
		}
		if _, err := RecordTaskPullAttribution(ctx, tx, nil, repo, n, boundIssue); err != nil {
			t.Fatalf("record task attribution of %s#%d: %v", repo, n, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the binding of %s#%d: %v", repo, n, err)
		}
	}
	seed(number, "", issue)
	seed(knownNumber, "main", knownIssue)
	if err := settleItemMarks(ctx, pool); err != nil {
		t.Fatalf("settle the claims of the seeded pulls: %v", err)
	}

	assertStored := func(n int, base, boundIssue string) {
		t.Helper()
		head := readHead(t, ctx, pool, repo, n)
		row, held := readParentRow(t, ctx, pool, repo, n)
		if !held || head.BaseRef != base || row.state != "merged" || row.headSHA != fmt.Sprintf("%040x", n) ||
			row.mergeCommit != fmt.Sprintf("%040x", 10000+n) || row.mergedAt == nil || !row.mergedAt.Equal(updated) ||
			creditedTo(row.issueKey) != boundIssue || row.source != string(sourceTaskBinding) || !row.complete || row.readViaText() != readVia {
			t.Fatalf("stored %s#%d: base %q, row %+v, held %t; want base %q on the same canonical merge bound to %s via %q", repo, n, head.BaseRef, row, held, base, boundIssue, readVia)
		}
		requirePullProviderIDs(t, ctx, pool, repo, n, repositoryID, testPullRequestID(repo, n))
		var sameBinding bool
		err := pool.QueryRow(ctx, `select issue_key = $3 and task_key = 'produce'
			and original_repository_id = $4 and original_pull_request_id = $5
			from workflow_task_pull_requests where repo = $1 and number = $2`,
			repo, n, boundIssue, repositoryID, testPullRequestID(repo, n)).Scan(&sameBinding)
		if err != nil || !sameBinding {
			t.Fatalf("the standing binding of %s#%d to %s changed: match %t, error %v", repo, n, boundIssue, sameBinding, err)
		}
	}
	assertStored(number, "", issue)
	assertStored(knownNumber, "main", knownIssue)
	knownKey := fmt.Sprintf("%s#%d", repo, knownNumber)
	knownVersion := rowVersions(t, ctx, pool)[knownKey]

	fake := newFakeGitHub(t)
	if readVia != "" {
		fake.answerInstallation(repo, http.StatusNotFound)
	}
	pullGET := fmt.Sprintf("GET /repos/%s/pulls/%d", repo, number)
	var baseAvailable, mainServed, replayBlank atomic.Bool
	var beforeReply atomic.Pointer[func()]
	fake.handle(pullGET, func(w http.ResponseWriter, r *http.Request) {
		if got := installationIDFromToken(r); got != fake.installID {
			t.Errorf("exact pull read used installation %d, want %d", got, fake.installID)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		base := ""
		if baseAvailable.Load() {
			base = "main"
		} else if readVia != "" && !replayBlank.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Temporary pull read failure"}`)
			return
		}
		payload := parentPullJSON(number, "The work", "work", fmt.Sprintf("%040x", number), "closed")
		payload["id"] = testPullRequestID(repo, number)
		payload["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
		payload["merged"], payload["merge_commit_sha"] = true, fmt.Sprintf("%040x", 10000+number)
		payload["updated_at"], payload["merged_at"] = updated, updated
		payload["user"] = map[string]any{"login": "octocat"}
		payload["base"] = map[string]any{"ref": base, "repo": repositoryJSON(repo, repositoryID)}
		if advance := beforeReply.Swap(nil); advance != nil {
			(*advance)()
		}
		mustEncode(t, w, payload)
		if base == "main" {
			mainServed.Store(true)
		}
	})
	client, sent := recordedClient(t, fake)
	reconcile := NewReconcile(pool, client, nil, NewAttributor())
	run, retryAfter := reconcile.reconcilePullRequestHeads, ReconcileInterval
	if readVia != "" {
		run, retryAfter = reconcile.ReadParentPullRequests, ParentPullRequestReadEvery
	}
	exactReads := func() []string {
		return slices.DeleteFunc(sent(), func(request string) bool {
			path, get := strings.CutPrefix(request, "GET ")
			return !get || !fakePullPath.MatchString(path)
		})
	}

	first, firstAttempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	if err := run(first, now); err != nil {
		t.Fatalf("fixture premise: first reconciliation returned %v", err)
	}
	if got := exactReads(); !slices.Equal(got, []string{pullGET}) {
		t.Fatalf("fixture premise: first reconciliation made exact pull requests %v, want [%s]", got, pullGET)
	}
	if reached, failed, cause := firstAttempt.Outcome(); !reached || failed != (readVia != "") ||
		(readVia != "" && !strings.Contains(cause, "Temporary pull read failure")) {
		t.Fatalf("fixture premise: first exact read sent=%t, failed=%t, cause=%q; want the configured blank-base or transient response", reached, failed, cause)
	}
	assertStored(number, "", issue)
	assertAcceptedRead := func() {
		t.Helper()
		if observed := readHead(t, ctx, pool, repo, number).CheckedAt; observed == nil || !observed.Equal(checked) {
			t.Fatalf("the unsettled retry changed checked_at: %v, want the accepted observation at %s", observed, checked)
		}
	}
	assertAcceptedRead()

	baseAvailable.Store(true)
	if err := run(ctx, now.Add(retryAfter-time.Microsecond)); err != nil {
		t.Fatalf("reconcile before the retry is due: %v", err)
	}
	if got := exactReads(); !slices.Equal(got, []string{pullGET}) || mainServed.Load() {
		t.Fatalf("the provider was read before the retry is due: requests %v, served main %t", got, mainServed.Load())
	}
	assertAcceptedRead()
	assertStored(number, "", issue)
	if err := run(ctx, now.Add(retryAfter+time.Second)); err != nil {
		t.Fatalf("reconcile after the ordinary retry period: %v", err)
	}
	if got := exactReads(); !slices.Equal(got, []string{pullGET, pullGET}) || !mainServed.Load() {
		t.Fatalf("second reconciliation did not fetch main from the exact pull: requests %v, served main %t, want two reads of %s", got, mainServed.Load(), pullGET)
	}
	assertStored(number, "main", issue)
	settled := readHead(t, ctx, pool, repo, number)
	if settled.CheckedAt == nil {
		t.Fatal("the settled merge has no accepted checked_at")
	}
	overtakenAt := now.Add(retryAfter + 2*time.Second)
	overtaken := PullRequestHead{
		Repo: repo, Number: number, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		Title: "The work", HeadRef: "work", HeadSHA: fmt.Sprintf("%040x", number), State: "merged",
		MergeCommitSHA: fmt.Sprintf("%040x", 10000+number), EventAt: &updated, MergedAt: &updated, CheckedAt: &overtakenAt,
		PullRepositoryID: repositoryID, PullRequestID: testPullRequestID(repo, number), ReadVia: readVia,
		AttributionSource: string(sourceNone), AttributionComplete: false,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, overtaken); err != nil {
		t.Fatalf("store an overtaken blank observation of the already settled merge: %v", err)
	}
	afterOvertaken := readHead(t, ctx, pool, repo, number)
	overtakenRow, rowHeld := readParentRow(t, ctx, pool, repo, number)
	if !rowHeld || afterOvertaken.BaseRef != "main" || !overtakenRow.complete ||
		afterOvertaken.CheckedAt == nil || !afterOvertaken.CheckedAt.Equal(*settled.CheckedAt) {
		t.Errorf("the overtaken blank changed the accepted observation before its provider replay: %+v, row %+v", afterOvertaken, overtakenRow)
	}
	baseAvailable.Store(false)
	replayBlank.Store(true)
	if err := reconcile.attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, repo, number, now.Add(retryAfter+2*time.Second)); err != nil {
		t.Fatalf("read a late blank response for the same merged pull: %v", err)
	}
	if got := exactReads(); !slices.Equal(got, []string{pullGET, pullGET, pullGET}) {
		t.Fatalf("the equal-event blank refresh did not read the exact pull: requests %v", got)
	}
	assertStored(number, "main", issue)
	if observed := readHead(t, ctx, pool, repo, number).CheckedAt; observed == nil || !observed.Equal(*settled.CheckedAt) {
		t.Fatalf("equal-event blank observations changed the settled checked_at: %v, want %s", observed, settled.CheckedAt)
	}
	assertLegacyAcknowledgment := func(readAt time.Time, wantBefore int) {
		t.Helper()
		if err := run(ctx, readAt); err != nil {
			t.Fatalf("reconcile the due legacy read: %v", err)
		}
		got := exactReads()
		if len(got) != wantBefore+1 || got[wantBefore] != pullGET {
			t.Fatalf("the due legacy pass did not make one exact blank pull request: %v", got)
		}
		assertStored(number, "main", issue)
		ack := readHead(t, ctx, pool, repo, number)
		if ack.CheckedAt == nil || !ack.CheckedAt.Equal(readAt) || ack.attributionRule != AttributionRuleVersion {
			t.Fatalf("legacy blank did not settle the validated read: %+v, want current rule checked at %s", ack, readAt)
		}
		if err := run(ctx, readAt.Add(time.Second)); err != nil {
			t.Fatalf("reconcile after the legacy acknowledgment: %v", err)
		}
		if next := exactReads(); !slices.Equal(next, got) {
			t.Fatalf("the settled legacy read was offered again: before %v, after %v", got, next)
		}
	}
	legacyAt := now.Add(retryAfter + 4*time.Second)
	if err := reconcile.attributor.LeaveLinkedHeadsUnread(ctx, pool, []string{overtaken.URL}); err != nil {
		t.Fatalf("leave the bound pull unread after the issue link changed: %v", err)
	}
	if unread := readHead(t, ctx, pool, repo, number); unread.CheckedAt != nil {
		t.Fatalf("fixture premise: the linked pull is still checked at %s", unread.CheckedAt)
	}
	assertLegacyAcknowledgment(legacyAt, 3)
	if readVia == "" {
		if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
			repo, number, AttributionRuleVersion-1); err != nil {
			t.Fatalf("prepare the former ordinary attribution rule: %v", err)
		}
		assertLegacyAcknowledgment(legacyAt.Add(2*time.Second), 4)
	}
	accepted := readHead(t, ctx, pool, repo, number)
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_complete = false where repo = $1 and number = $2`,
		repo, number); err != nil {
		t.Fatalf("prepare a current-rule row whose attribution is incomplete: %v", err)
	}
	incomplete, held := readParentRow(t, ctx, pool, repo, number)
	if !held || incomplete.complete || accepted.CheckedAt == nil || incomplete.checkedAt == nil ||
		!incomplete.checkedAt.Equal(*accepted.CheckedAt) {
		t.Fatalf("fixture premise: current-rule incomplete row lost its accepted check time: %+v", incomplete)
	}
	readsBefore := len(exactReads())
	if err := reconcile.attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, repo, number, legacyAt.Add(4*time.Second)); err != nil {
		t.Fatalf("read the exact bound pull whose stored attribution is incomplete: %v", err)
	}
	if got := exactReads(); len(got) != readsBefore+1 || got[readsBefore] != pullGET {
		t.Fatalf("completion recovery made the wrong pull requests: %v", got)
	}
	assertStored(number, "main", issue)
	if fixed := readHead(t, ctx, pool, repo, number); fixed.CheckedAt == nil || !fixed.CheckedAt.Equal(*accepted.CheckedAt) {
		t.Fatalf("completion recovery changed the settled check time: %+v, want %s", fixed, accepted.CheckedAt)
	}
	if readVia != "" {
		var effectiveHolder int64
		if err := pool.QueryRow(ctx, `select coalesce(held_repository_id, pull_repository_id)
			from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&effectiveHolder); err != nil ||
			effectiveHolder != testRepositoryID(readVia) || effectiveHolder == repositoryID {
			t.Fatalf("fixture premise: the parent pull's held identity is %d, want fork identity %d: %v", effectiveHolder, testRepositoryID(readVia), err)
		}
		envelope := overtaken
		envelope.FromEvent = true
		envelope.ReadVia, envelope.CheckedAt = "", nil
		if err := reconcile.attributor.LeaveLinkedHeadsUnread(ctx, pool, []string{envelope.URL}); err != nil {
			t.Fatalf("make the known-base parent pull due before its direct webhook: %v", err)
		}
		readAt := legacyAt.Add(5 * time.Second)
		type observation struct {
			version string
			err     error
		}
		directWrite := make(chan observation, 1)
		advance := func() {
			err := UpsertPullRequestHead(withReceivedAt(ctx, readAt.Add(time.Second)), pool, nil, envelope)
			var version string
			if err == nil {
				err = pool.QueryRow(ctx, `select xmin::text from pull_request_heads
					where repo = $1 and number = $2 and read_via is null and checked_at is null`, repo, number).Scan(&version)
			}
			directWrite <- observation{version: version, err: err}
		}
		beforeReply.Store(&advance)
		readsBefore := len(exactReads())
		if err := run(ctx, readAt); err != nil {
			t.Fatalf("read the former parent route while the direct webhook applies: %v", err)
		}
		select {
		case committed := <-directWrite:
			if committed.err != nil {
				t.Fatalf("premise: the direct webhook did not leave its own route unread: %v", committed.err)
			}
			key := fmt.Sprintf("%s#%d", repo, number)
			if after := rowVersions(t, ctx, pool)[key]; after != committed.version {
				t.Fatalf("the delayed parent read settled the newer direct observation: version %s became %s", committed.version, after)
			}
		default:
			t.Fatal("premise: the former parent route did not call the provider")
		}
		if got := exactReads(); len(got) != readsBefore+1 || got[readsBefore] != pullGET {
			t.Fatalf("the route race made the wrong pull requests: %v", got)
		}
		direct := readHead(t, ctx, pool, repo, number)
		row, held := readParentRow(t, ctx, pool, repo, number)
		if !held || row.readViaText() != "" || creditedTo(row.issueKey) != issue || !row.complete ||
			direct.BaseRef != "main" || direct.CheckedAt != nil {
			t.Fatalf("the direct parent envelope lost routing or accepted evidence: %+v, row %+v", direct, row)
		}
		var heldRepository *int64
		if err := pool.QueryRow(ctx, `select held_repository_id, coalesce(held_repository_id, pull_repository_id)
			from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&heldRepository, &effectiveHolder); err != nil ||
			heldRepository != nil || effectiveHolder != repositoryID {
			t.Fatalf("the direct parent envelope left a fork-held attribution: held ID %v, effective ID %d, want %d: %v", heldRepository, effectiveHolder, repositoryID, err)
		}
		requirePullProviderIDs(t, ctx, pool, repo, number, repositoryID, testPullRequestID(repo, number))

		// The same event can confirm identity when its route and base are already settled.
		if _, err := pool.Exec(ctx, `insert into pull_request_commit_read_heads (repo, number)
			values (lower($1), $2)`, repo, number); err != nil {
			t.Fatalf("mark the settled head as carrying result-read IDs: %v", err)
		}
		written, err := upsertPullRequestHead(withReceivedAt(ctx, readAt.Add(time.Second)), pool, nil, envelope)
		if err != nil {
			t.Fatalf("replay the exact event against the settled head: %v", err)
		}
		var marked bool
		if err := pool.QueryRow(ctx, `select exists (select from pull_request_commit_read_heads
			where repo = lower($1) and number = $2)`, repo, number).Scan(&marked); err != nil || marked {
			t.Fatalf("the exact settled event did not confirm the stored IDs: mark remains %t, err = %v", marked, err)
		}
		if written.applied || written.overtaken || written.refused {
			t.Fatalf("the settled replay should confirm the stored IDs without applying a head observation: %+v", written)
		}
		requirePullProviderIDs(t, ctx, pool, repo, number, repositoryID, testPullRequestID(repo, number))
	}
	assertStored(knownNumber, "main", knownIssue)
	if after := rowVersions(t, ctx, pool)[knownKey]; after != knownVersion {
		t.Fatalf("the already-known-base pull %s was rewritten by the reconciliations: version %s became %s", knownKey, knownVersion, after)
	}
}

func TestOrdinaryAndParentPullOffersKeepPriorityOverRepositoryProofRecovery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	issue := seedHeadIssue(t, ctx, pool, 831)
	const ordinary, missingBase, parent, firstRecovery = 801, 802, 803, 1001
	if _, err := pool.Exec(ctx, `
		with numbers as (
			select n from generate_series($1::integer, $1 + $2::integer - 1) n
			union all select unnest(array[801, 802, 803])
		), heads as (
			insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, checked_at, event_at, issue_key,
				 attribution_rule, attribution_source, attribution_complete, pull_repository_id,
				 pull_request_id, merge_commit_sha, read_via, verified_head_repository,
				 verified_repository_head_sha, verified_repository_event_at)
			select $3, n, lpad(to_hex(n), 40, '0'), 'work', case when n = 802 then '' else 'main' end,
			       'merged', $4, $4, $5, case when n in (801, 803) then 1 else $6 end, 'task_binding', true,
			       $7, 100000 + n, repeat('b', 40), case when n = 803 then $8 end,
			       $3, lpad(to_hex(n), 40, '0'), $4
			from numbers returning repo, number, issue_key, pull_repository_id, pull_request_id
		)
		insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		select repo, number, issue_key, 'produce', pull_repository_id, pull_request_id from heads`,
		firstRecovery, RejudgedHeadsPerPass, deliveryRepo, now.Add(-2*ParentPullRequestReadEvery),
		issue, AttributionRuleVersion, testRepositoryID(deliveryRepo), forkRepo); err != nil {
		t.Fatal(err)
	}
	got, err := listStalePullRequestHeads(ctx, pool, PullRequestHeadBatch, now, now.Add(-ReconcileInterval/2))
	if err != nil || len(got) != RejudgedHeadsPerPass || got[0].Number != ordinary || got[1].Number != missingBase ||
		!got[1].taskBaseDue || got[0].PullRequestID != 0 || got[1].PullRequestID != 0 {
		t.Fatalf("the recovery population displaced ordinary or missing-base work: %+v, %v", got, err)
	}
	for i, head := range got[2:] {
		if head.Number != firstRecovery+i || head.PullRequestID != int64(100000+head.Number) || head.taskBaseDue {
			t.Fatalf("ordinary recovery slot %d received an unexpected offer: %+v", i, head)
		}
	}
	parents, err := listDueParentPullRequests(ctx, pool, now, ParentPullRequestReadEvery, ParentPullRequestBatch)
	if err != nil || len(parents) != 1 || parents[0].Number != parent || parents[0].Repo != deliveryRepo || parents[0].taskBaseDue {
		t.Fatalf("the ordinary proof population changed the parent worker's offer: %+v, %v", parents, err)
	}

	t.Run("a row becomes checked while offers are selected", func(t *testing.T) {
		changed, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null
			where repo = $1 and number = $2 and checked_at is not null`, deliveryRepo, missingBase)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("make the merged pull unread: changed=%d, err=%v", changed.RowsAffected(), err)
		}
		pause := &pauseAfterQuery{sql: stalePullRequestOffersQuery, paused: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(pause.release) })
		defer release()
		traced := storetest.Traced(t, pool, pause, nil)
		type result struct {
			offers []PullRequestHead
			err    error
		}
		done := make(chan result, 1)
		go func() {
			offers, err := listStalePullRequestHeads(ctx, traced, PullRequestHeadBatch, now, now.Add(-ReconcileInterval/2))
			done <- result{offers: offers, err: err}
		}()
		testwait.Receive(t, "selection to read the still unread pull", pause.paused)
		changed, err = pool.Exec(ctx, `update pull_request_heads set checked_at = $3
			where repo = $1 and number = $2 and checked_at is null`, deliveryRepo, missingBase, now)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("complete the ordinary read after the query takes its snapshot: changed=%d, err=%v", changed.RowsAffected(), err)
		}
		release()
		offerModes := func(offers []PullRequestHead) []bool {
			var modes []bool
			for _, offer := range offers {
				if offer.Repo == deliveryRepo && offer.Number == missingBase {
					modes = append(modes, offer.taskBaseDue)
				}
			}
			return modes
		}
		selection := testwait.Receive(t, "selection that overlapped the completed read", done)
		if modes := offerModes(selection.offers); selection.err != nil || !slices.Equal(modes, []bool{false}) {
			t.Errorf("the overlapping selection offered one pull in base-read modes %v, err=%v, want one ordinary read", modes, selection.err)
		}
		next, err := listStalePullRequestHeads(ctx, pool, PullRequestHeadBatch, now, now.Add(-ReconcileInterval/2))
		if modes := offerModes(next); err != nil || !slices.Equal(modes, []bool{true}) {
			t.Fatalf("the next selection offered base-read modes %v, err=%v, want one base recovery", modes, err)
		}
	})

	t.Run("recover a sparse proof while ordinary work stays due", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, checked_at, attribution_rule)
			select $1, n, lpad(to_hex(n), 40, '0'), 'main', 'merged', $2, 1
			from generate_series(2001, 2000 + $3::integer) n`,
			deliveryRepo, now, RejudgedHeadsPerPass); err != nil {
			t.Fatal(err)
		}
		for reading := range 2 {
			at := now.Add(time.Duration(reading) * time.Minute)
			offers, err := listStalePullRequestHeads(ctx, pool, PullRequestHeadBatch, at, at.Add(-ReconcileInterval/2))
			if err != nil || len(offers) != RejudgedHeadsPerPass {
				t.Fatalf("pass %d gave %d offers, %v, want the rejudge cap", reading, len(offers), err)
			}
			for _, ordinary := range offers[:len(offers)-1] {
				if ordinary.PullRequestID != 0 || ordinary.taskBaseDue || ordinary.Number == parent {
					t.Fatalf("pass %d displaced ordinary work with %+v", reading, ordinary)
				}
			}
			proof := offers[len(offers)-1]
			if proof.Number != firstRecovery || proof.PullRequestID != 100000+firstRecovery || proof.taskBaseDue {
				t.Fatalf("pass %d ended with %+v, want one original repository proof offer", reading, proof)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $2
				where repo = $1 and number >= 2001`, deliveryRepo, at); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("reserve one proof and one checked read beside 199 unread pulls", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			update pull_request_heads set attribution_rule = $3, task_base_refresh_after = 'infinity'
			where repo = $1 and (number = $2 or number between 2001 and 2050)`,
			deliveryRepo, missingBase, AttributionRuleVersion); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state)
			select $1, n, lpad(to_hex(n), 40, '0'), 'main', 'merged'
			from generate_series(3001, 3199) n`, deliveryRepo); err != nil {
			t.Fatal(err)
		}
		for reading := range 2 {
			at := now.Add(time.Duration(reading) * time.Minute)
			offers, err := listStalePullRequestHeads(ctx, pool, PullRequestHeadBatch, at, at.Add(-ReconcileInterval/2))
			if err != nil || len(offers) != PullRequestHeadBatch {
				t.Fatalf("pass %d gave %d offers, %v, want %d", reading, len(offers), err, PullRequestHeadBatch)
			}
			for i, offer := range offers[:198] {
				if offer.Repo != deliveryRepo || offer.Number != 3001+i || offer.PullRequestID != 0 {
					t.Fatalf("pass %d unread offer %d = %+v", reading, i, offer)
				}
			}
			if head, proof := offers[198], offers[199]; head.Number != ordinary || head.PullRequestID != 0 ||
				proof.Number != firstRecovery || proof.PullRequestID != 100000+firstRecovery || proof.taskBaseDue {
				t.Fatalf("pass %d ends with %+v and %+v, want the higher priority %d and the proof for %d", reading, head, proof, ordinary, firstRecovery)
			}
		}
	})
	t.Run("reserve a delayed identity retry beside due proofs", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			update pull_request_heads set state = 'open', attribution_rule = $3,
				read_inputs_digest = '', facts_at = event_at, base_sha_head = head_sha,
				base_sha_unordered = false, pull_repository_id = null, pull_request_id = null
			where repo = $1 and number = $2`, deliveryRepo, ordinary, AttributionRuleVersion); err != nil {
			t.Fatal(err)
		}
		offers, err := listStalePullRequestHeads(ctx, pool, PullRequestHeadBatch, now, now.Add(-ReconcileInterval/2))
		if err != nil || len(offers) != PullRequestHeadBatch {
			t.Fatalf("offered %d pulls, %v, want %d", len(offers), err, PullRequestHeadBatch)
		}
		for i, offer := range offers[:198] {
			if offer.Repo != deliveryRepo || offer.Number != 3001+i || offer.PullRequestID != 0 {
				t.Fatalf("unread offer %d = %+v", i, offer)
			}
		}
		want := map[int]int64{ordinary: 0, firstRecovery: 100000 + firstRecovery}
		for _, offer := range offers[198:] {
			id, expected := want[offer.Number]
			if !expected || offer.Repo != deliveryRepo || offer.PullRequestID != id || offer.taskBaseDue {
				t.Fatalf("checked offers %+v must include delayed retry #%d and proof for #%d", offers[198:], ordinary, firstRecovery)
			}
			delete(want, offer.Number)
		}
	})
}
