package cievents

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

func storeCopyOf(t *testing.T, js natsgo.JetStreamContext, delivery, kind, result string, want uint64) {
	t.Helper()
	data, err := json.Marshal(contracts.Envelope{Source: "github", SourceEventID: delivery, Payload: "{}",
		Topic: contracts.GithubCICopySubject("octo-org", "octo-repo", kind, result), DedupeKey: contracts.GithubCICopyDedupeKey(delivery)})
	if err != nil {
		t.Fatal(err)
	}
	if ack, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo."+kind+"."+result, data); err != nil || ack.Sequence != want {
		t.Fatalf("store the copy of %s at %d: %+v, %v", delivery, want, ack, err)
	}
}

// One query answers several statuses, and each of them keeps the rules of a read of its own. The range
// is read only once the intake has applied what the stream retained when the range was recorded. Then
// one query asks for each context that owes a receipt whose time has come: also for one whose receipt
// stands below the range, for one that an earlier release claimed, and for one where another status of
// the context is claimed. It leaves out a receipt before its time, one whose copy the stream still
// holds, and one that a read of this release claims. It claims each receipt of a context whose time has
// come, and no other.
// Mutants: each of these conditions taken out of the path of the query alone or of what it shares with
// the single read (fails).
func TestAQueryForSeveralStatusesKeepsTheRulesOfASingleRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(3600)
	due := second.Add(sameSecondWait)
	var mu sync.Mutex
	var asked []string
	rig.graphQLAt = func(context string) string {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, context)
		return statusContextAt(context, "failure", second)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	earlier, later := second.Add(-20*time.Minute), second.Add(20*time.Minute)
	for i, r := range []struct {
		delivery, context string
		raw               uint64
		created           time.Time
	}{
		{"one", "ci/one", 5, second},
		{"twice-older", "ci/twice", 5, earlier}, {"twice-newer", "ci/twice", 6, second},
		{"partly-due", "ci/partly", 5, second}, {"partly-early", "ci/partly", 6, later},
		{"early", "ci/early", 5, later},
		{"retained", "ci/retained", 6, second},
		{"below", "ci/below", 2, second},
		{"old-claim", "ci/old-claim", 5, second},
		{"claimed", "ci/claimed", 5, earlier},
		{"next-claimed", "ci/next", 5, earlier}, {"next", "ci/next", 6, second},
	} {
		rig.receipt(r.delivery, r.context, r.raw, r.created, int64(900+i), true)
	}
	rig.loseCopies()
	storeCopyOf(t, rig.js, "retained", "status", "failure", 7)
	exec(`update ci_loss_recovery set first_seq = 4, retained_through = 7`)
	exec(`update ci_receipt_debts set claimed_through = 6, claimed_at = clock_timestamp(), lease_through = 6 where delivery_guid = 'old-claim'`)
	rig.clockAt(due)
	for _, delivery := range []string{"claimed", "next-claimed"} {
		claimed, err := rig.step.claimExpiredReceipt(ctx, rig.debt(delivery).receiptDebt, 6, earlier.Add(sameSecondWait), false)
		if err != nil || !claimed {
			t.Fatalf("claim the receipt of %s: %t, %v", delivery, claimed, err)
		}
	}

	rig.recoverAt(due)
	rig.wantReads("before the intake has applied the copy that the range names", 0)
	exec(`update ci_loss_recovery set retained_through = 6`)
	rig.recoverAt(due)
	rig.wantReads("in the pass after it", 1)
	slices.Sort(asked)
	if want := []string{"ci/below", "ci/next", "ci/old-claim", "ci/one", "ci/partly", "ci/twice"}; !slices.Equal(asked, want) {
		t.Fatalf("the query asked for %q, want %q", asked, want)
	}
	answered := []string{"one", "twice-older", "twice-newer", "partly-due", "below", "old-claim", "next"}
	for _, delivery := range answered {
		if r := rig.row(delivery); r.claimed < r.raw {
			t.Errorf("the query left the receipt of %s unclaimed: %+v", delivery, r)
		}
	}
	for _, delivery := range []string{"partly-early", "early", "retained"} {
		rig.wantOpen("after the query", delivery)
	}
	rig.intake()
	rig.wantSettled("after its answers", answered...)
	for _, delivery := range []string{"partly-early", "early", "retained"} {
		rig.wantOpen("after its answers", delivery)
	}
	if r := rig.row("claimed"); r.answered >= r.raw || r.claimed != 6 {
		t.Errorf("the receipt that another read claims holds %+v, want its claim and no answer", r)
	}
}

// A list of a commit keeps the same rules for each object that it shows, as far as they are of an
// object with a number: no such receipt waits for a time, or names a version. GitHub's list holds six
// check runs. The pass takes from it the two that are owed, one of them by a receipt below the range,
// and settles both receipts of the other. It takes neither the one whose copy the stream still holds,
// nor the one that another read claims, nor the two that nobody owes.
// Mutants: as above, in the path of the list.
func TestAListOfACommitKeepsTheRulesOfASingleRead(t *testing.T) {
	t.Parallel()
	sha := headSHA(771)
	var lost []listedObject
	var listed []githubObject
	for n := range 6 {
		listed = append(listed, checkAt(sha, int64(1000+n)))
		if n < 4 {
			lost = append(lost, listedObject{contracts.GithubCheckRun, listed[n]})
		}
	}
	rig := newListRig(t, sha, lost)
	rig.set(checksPage(sha, 1), listOf("check_runs", listed, len(listed)))
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
			raw_seq, received_at, receipt_seq, raw_stream)
		select repo, repository_id, head_sha, kind, object_id, context, attempt, 'again', stream_epoch, 4, received_at, 4, raw_stream
		from ci_receipt_debts where delivery_guid = 'lost-2'`)
	rig.exec(`update ci_receipt_debts set claimed_through = 5, claimed_at = clock_timestamp(), lease_through = 5 where delivery_guid = 'lost-4'`)
	storeCopyOf(t, rig.js, "lost-3", "check_run", "completed", 6)
	rig.exec(`update ci_loss_recovery set first_seq = 2, retained_through = 6`)
	if got := rig.passAt(mins(29), time.Minute); len(got) != 0 {
		t.Fatalf("before the intake has applied the copy that the range names the pass asked for %q, want nothing", got)
	}
	rig.exec(`update ci_loss_recovery set retained_through = 5`)
	if got := rig.passAt(mins(34), time.Minute); !slices.Equal(got, []string{checksPage(sha, 1)}) {
		t.Fatalf("the pass asked for %q, want the commit's list alone\n%s", got, rig.logs)
	}
	rig.applyWithReceipts()
	deliveries, err := collect(t.Context(), rig.pool, `select delivery_guid from ci_receipt_debts where answered_through >= raw_seq order by 1`,
		func(delivery *string) []any { return []any{delivery} })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(deliveries, " "); got != "again lost-1 lost-2" {
		t.Errorf("the list settled %q, want the receipts of the two owed check runs alone", got)
	}
	if n := rig.count(`select count(*) from ci_receipt_debts where delivery_guid = 'lost-3' and claimed_through = 0 and not recovery_checked`); n != 1 {
		t.Errorf("the receipt whose copy the stream holds is claimed or closed to the scan, want it left to the intake")
	}
	if n := rig.count(`select count(*) from ci_check_runs`); n != 2 {
		t.Errorf("%d check runs are stored, want the two owed ones", n)
	}
}

// A read that settles nothing leaves its receipt to a later one only where GitHub named no status. An
// answer with a status older than the receipt's holds the claim for good: GitHub would give it again.
// A server error, or an answer without the context, holds it for the lease of a claim, and then the
// context is asked about once more. A rate limit gives the claim back at once.
// Mutants: the older answer gives its claim back, or its lease lapses (it is asked about again; fails);
// the claim of an error or of an answer without the context never lapses (it is never asked about
// again; fails); the claim stays after a rate limit (fails).
func TestAReceiptIsAskedAboutAgainOnlyWhereGitHubNamedNoStatus(t *testing.T) {
	t.Parallel()
	second := stamp(3600)
	const nothing = `{"data":{"repository":{"object":{"status":{"context":null}}}}}`
	for _, row := range []struct {
		name          string
		answer        string
		refuse        func(http.ResponseWriter) bool
		claims, again bool
	}{
		{name: "an older status", answer: statusContextAt("ci/x", "success", second.Add(-time.Minute)), claims: true},
		{name: "no status of the context", answer: nothing, claims: true, again: true},
		{name: "a server error", claims: true, again: true, refuse: func(w http.ResponseWriter) bool {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}},
		{name: "a rate limit", refuse: func(w http.ResponseWriter) bool {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
			return true
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newVersionRig(t)
			rig.graphQLAt, rig.refuse = func(string) string { return row.answer }, row.refuse
			rig.receipt("lost", "ci/x", 6, second, 102, true)
			rig.loseCopies()
			due := second.Add(sameSecondWait)
			rig.pass(due)
			sent := rig.graphQL.Load()
			if sent == 0 {
				t.Fatal("control: the first pass asked for nothing")
			}
			if r := rig.row("lost"); r.answered >= r.raw || (r.claimed != 0) != row.claims {
				t.Fatalf("after the first pass the receipt holds %+v, want no answer and a claim %t", r, row.claims)
			}
			if !row.claims {
				return
			}
			rig.pass(due.Add(5 * time.Minute))
			if n := rig.graphQL.Load(); n != sent {
				t.Fatalf("the next pass sent %d more reads while the claim stands, want none", n-sent)
			}
			if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set claimed_at = claimed_at - $1::bigint * interval '1 microsecond',
				answer_after = answer_after - $1::bigint * interval '1 microsecond' where claimed_at < 'infinity'`,
				(CIRepairClaimLease + time.Minute).Microseconds()); err != nil {
				t.Fatal(err)
			}
			if err := rig.step.releaseLapsedClaims(t.Context()); err != nil {
				t.Fatal(err)
			}
			rig.pass(due.Add(CIRepairClaimLease + time.Minute))
			if n := rig.graphQL.Load(); (n > sent) != row.again {
				t.Fatalf("once the lease is over the pass sent %d more reads, want one more ask %t", n-sent, row.again)
			}
		})
	}
}
