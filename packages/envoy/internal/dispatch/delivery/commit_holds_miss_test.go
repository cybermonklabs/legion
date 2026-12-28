package delivery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoMissesInOneProcessShareOneRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	waits := clocktest.New(missStart)
	misses := newCommitHoldMisses(pool, github.client(), waits)
	const commit, merge = "7070707070707070707070707070707070707070", "7171717171717171717171717171717171717171"
	gate := gateMissTakes(t, ctx, pool, "insert the pair's hold uncommitted, so both misses find none and take it at once", `
		insert into duty_holds (name, holder, token, expires_at, token_write) values ($1, $2, '', now(), $3)
	`, missHoldName(commit, merge), uuid.New(), uuid.New())
	first, second := missAsync(ctx, misses, commit, merge), missAsync(ctx, misses, commit, merge)
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("let both takes through: %v", err)
	}
	compare := github.compareBefore(t, "the compare of the miss that took the pair's hold", first, second)
	awaitOneRead(t, github, waits)
	compare.answers(compareBehind)
	testwait.Until(t, "the taker's answer stored", func() (HoldAnswer, bool) {
		return storedPair(t, ctx, pool, commit, merge)
	})
	waits.Advance(missWait)
	for _, answered := range []missResult{testwait.Receive(t, "the first miss's answer", first), testwait.Receive(t, "the second miss's answer", second)} {
		if answered.answer != Holds || answered.err != nil {
			t.Fatalf("a miss answered %v, %v; want holds", answered.answer, answered.err)
		}
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want one: the two misses of one process share one read", got)
	}
}

func TestCommitHoldMissesShareOneReadAcrossPools(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	ctx := t.Context()
	github := newMissGitHub(t)
	firstWaits, secondWaits := clocktest.New(missStart), clocktest.New(missStart)
	firstProcess := newCommitHoldMisses(database.Pool, github.client(), firstWaits)
	secondProcess := newCommitHoldMisses(other.Pool, github.client(), secondWaits)
	const commit, merge = "7272727272727272727272727272727272727272", "7373737373737373737373737373737373737373"
	first := missAsync(ctx, firstProcess, commit, merge)
	compare := github.compareBefore(t, "the first process's compare", first)
	second := missAsync(ctx, secondProcess, commit, merge)
	awaitMissWait(t, secondWaits, "the second process's wait on the first one's read", missStart.Add(missWait), second)
	compare.answers(compareAhead)
	firstAnswer := testwait.Receive(t, "the first process's answer", first)
	secondWaits.Advance(missWait)
	secondAnswer := testwait.Receive(t, "the second process's answer", second)
	for _, answered := range []missResult{firstAnswer, secondAnswer} {
		if answered.answer != DoesNotHold || answered.err != nil {
			t.Fatalf("a process answered %v, %v; want does not hold", answered.answer, answered.err)
		}
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want one: two processes' misses of one pair share one read", got)
	}
}

func TestAWaiterTakesOverALapsedPendingAttempt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deadProcess := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	ctx := t.Context()
	github := newMissGitHub(t)
	const commit, merge = "7474747474747474747474747474747474747474", "7575757575757575757575757575757575757575"
	dead := newCommitHoldMisses(deadProcess.Pool, github.client(), clocktest.New(missStart))
	deadAnswered := missAsync(ctx, dead, commit, merge)
	deadCompare := github.compareBefore(t, "the dead process's compare", deadAnswered)
	missExec(t, ctx, database.Pool, "let the dead process's hold run past its TTL without a renewal",
		`update duty_holds set expires_at = now() - interval '1 second' where name = $1`, missHoldName(commit, merge))
	token, remaining, err := duty.HoldToken(ctx, database.Pool, missHoldName(commit, merge))
	if err != nil || !strings.HasPrefix(token, "pending:") || remaining > 0 {
		t.Fatalf("the dead process's hold = %q with %s left, %v; want its pending attempt, lapsed", token, remaining, err)
	}
	waiter := newCommitHoldMisses(database.Pool, github.client(), clocktest.New(missStart))
	waited := missAsync(ctx, waiter, commit, merge)
	github.compareBefore(t, "the waiter's compare once it took the lapsed attempt over", waited).answers(compareAhead)
	answered := testwait.Receive(t, "the waiter's answer", waited)
	if answered.answer != DoesNotHold || answered.err != nil {
		t.Fatalf("the waiter answered %v, %v; want does not hold", answered.answer, answered.err)
	}
	if stored, found := storedPair(t, ctx, database.Pool, commit, merge); !found || stored != answered.answer {
		t.Fatalf("the stored answer = %v, %v; want the waiter's %v", stored, found, answered.answer)
	}
	if got := github.compares.Load(); got != 2 {
		t.Fatalf("GitHub was asked %d compares, want two: the dead attempt's and the takeover's", got)
	}
	deadCompare.answers(compareAhead)
	testwait.Receive(t, "the dead process's read to end", deadAnswered)
	if rows := pairRows(t, ctx, database.Pool, commit, merge); rows != 1 {
		t.Fatalf("commit_holds holds %d rows of the pair, want one", rows)
	}
}

func TestTwoWaitersTakeOverALapsedRowOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	const commit, merge = "7676767676767676767676767676767676767676", "7777777777777777777777777777777777777777"
	seedLapsedMissHold(t, ctx, pool, commit, merge, "pending:"+uuid.NewString())
	waits := clocktest.New(missStart)
	misses := newCommitHoldMisses(pool, github.client(), waits)
	gate := gateMissTakes(t, ctx, pool, "lock the lapsed hold, so both waiters find it lapsed and take it at once", `
		select 1 from duty_holds where name = $1 for update
	`, missHoldName(commit, merge))
	first, second := missAsync(ctx, misses, commit, merge), missAsync(ctx, misses, commit, merge)
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("let both takes through: %v", err)
	}
	compare := github.compareBefore(t, "the compare of the waiter that took the lapsed row", first, second)
	awaitOneRead(t, github, waits)
	compare.answers(compareBehind)
	testwait.Until(t, "the taker's answer stored", func() (HoldAnswer, bool) {
		return storedPair(t, ctx, pool, commit, merge)
	})
	waits.Advance(missWait)
	for _, answered := range []missResult{testwait.Receive(t, "the first waiter's answer", first), testwait.Receive(t, "the second waiter's answer", second)} {
		if answered.answer != Holds || answered.err != nil {
			t.Fatalf("a waiter answered %v, %v; want holds", answered.answer, answered.err)
		}
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want one: one waiter takes the lapsed row over", got)
	}
}

func TestAWaiterTakesOverAFailedAttemptItNeverWaitedOn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	const commit, merge = "7878787878787878787878787878787878787878", "7979797979797979797979797979797979797979"
	failed := uuid.New()
	seedAttemptFailure(t, ctx, pool, failed, commit, merge, "GET compare: GitHub answered 502", time.Minute)
	seedLapsedMissHold(t, ctx, pool, commit, merge, "failed:"+failed.String()+":read_failed")
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	answered := missAsync(ctx, misses, commit, merge)
	github.compareBefore(t, "the later request's compare", answered).answers(compareBehind)
	if got := testwait.Receive(t, "the later request's answer", answered); got.answer != Holds || got.err != nil {
		t.Fatalf("a request after a failed attempt it never waited on answered %v, %v; want holds from a read of its own", got.answer, got.err)
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want the later request's one", got)
	}
}

func TestAThirdCallerTakingOverBeforeTheWaiterWakesLeavesItTheFailureItWaitedOn(t *testing.T) {
	t.Parallel()
	run := thirdCallerTakesOver(t, false)
	if run.owner.err == nil {
		t.Fatalf("owner A answered %v; want GitHub's 502", run.owner.answer)
	}
	if run.waiter.answer != HoldUnknown || run.waiter.err == nil || !strings.Contains(run.waiter.err.Error(), run.owner.err.Error()) {
		t.Fatalf("waiter W answered %v, %v; want the failure of attempt a, %q", run.waiter.answer, run.waiter.err, run.owner.err)
	}
	if run.comparesAtWake != 2 {
		t.Fatalf("GitHub had been asked %d compares when W answered, want two: a's and c's, and none of W's", run.comparesAtWake)
	}
	if run.third.answer != Holds || run.third.err != nil {
		t.Fatalf("caller C answered %v, %v; want holds", run.third.answer, run.third.err)
	}
	control := thirdCallerTakesOver(t, true)
	if control.waiter.answer != Holds || control.waiter.err != nil {
		t.Fatalf("with W reading the outcome from the hold's token, W answered %v, %v; want it to wait on attempt c and answer holds, "+
			"or this test cannot tell the two designs apart", control.waiter.answer, control.waiter.err)
	}
}

func TestAttemptOutcomesOlderThanTenMinutesAreDeletedByTheNextFailure(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	const commit, merge = "8282828282828282828282828282828282828282", "8383838383838383838383838383838383838383"
	old, recent := uuid.New(), uuid.New()
	seedAttemptFailure(t, ctx, pool, old, "8484848484848484848484848484848484848484", merge, "an outcome eleven minutes old", 11*time.Minute)
	seedAttemptFailure(t, ctx, pool, recent, "8585858585858585858585858585858585858585", merge, "an outcome nine minutes old", 9*time.Minute)
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	answered := missAsync(ctx, misses, commit, merge)
	github.compareBefore(t, "the failing miss's compare", answered).answers(compareBadGateway)
	if got := testwait.Receive(t, "the failing miss's answer", answered); got.err == nil {
		t.Fatalf("a miss GitHub answered 502 answered %v; want the failure", got.answer)
	}
	attempts := attemptIDs(t, ctx, pool)
	if len(attempts) != 2 || slices.Contains(attempts, old) || !slices.Contains(attempts, recent) {
		t.Fatalf("commit_hold_attempts holds %v; want the nine-minute outcome %s and the new failure, and not the eleven-minute one %s", attempts, recent, old)
	}
}

func TestACancelledWaiterLeavesTheOwnersReadRunning(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	waits := clocktest.New(missStart)
	misses := newCommitHoldMisses(pool, github.client(), waits)
	const commit, merge = "8686868686868686868686868686868686868686", "8787878787878787878787878787878787878787"
	ownerCtx, cancelOwner := context.WithCancel(ctx)
	defer cancelOwner()
	waiterCtx, cancelWaiter := context.WithCancel(ctx)
	defer cancelWaiter()
	owner := missAsync(ownerCtx, misses, commit, merge)
	compare := github.compareBefore(t, "the owner's compare", owner)
	waiter := missAsync(waiterCtx, misses, commit, merge)
	awaitMissWait(t, waits, "the waiter's wait on the owner's read", missStart.Add(missWait), waiter)
	cancelWaiter()
	if got := testwait.Receive(t, "the cancelled waiter's answer", waiter); got.answer != HoldUnknown || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the cancelled waiter answered %v, %v; want its cancellation", got.answer, got.err)
	}
	cancelOwner()
	if got := testwait.Receive(t, "the cancelled owner's answer", owner); got.answer != HoldUnknown || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the cancelled owner answered %v, %v; want its cancellation", got.answer, got.err)
	}
	compare.answers(compareBehind)
	stored := testwait.Until(t, "the owner's read to store GitHub's answer after both its callers went", func() (HoldAnswer, bool) {
		return storedPair(t, ctx, pool, commit, merge)
	})
	if stored != Holds {
		t.Fatalf("the stored answer = %v, want holds", stored)
	}
	if answer, err := misses.Answer(ctx, missRepo, commit, merge); answer != Holds || err != nil {
		t.Fatalf("a later miss answered %v, %v; want the stored holds", answer, err)
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want the owner's one", got)
	}
}

func TestAStoredAnswerThatRacesANewReaderIsReadNotAsked(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	const commit, merge = "8888888888888888888888888888888888888888", "8989898989898989898989898989898989898989"
	missExec(t, ctx, pool, "store the answer as the new reader takes the pair's hold", `
		create function store_the_racing_answer() returns trigger language plpgsql as $$
		begin
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			values ('`+missRepo+`', '`+commit+`', '`+merge+`', false, now())
			on conflict do nothing;
			return new;
		end $$`)
	missExec(t, ctx, pool, "fire it on the take", `
		create trigger store_the_racing_answer before insert on duty_holds
		for each row execute function store_the_racing_answer()`)
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	answer, err := misses.Answer(ctx, missRepo, commit, merge)
	if answer != DoesNotHold || err != nil {
		t.Fatalf("the reader answered %v, %v; want the answer stored as it took the hold, does not hold", answer, err)
	}
	if got := github.sent.Load(); got != 0 {
		t.Fatalf("GitHub was sent %d requests, want none: the answer stored before the read is read, not asked", got)
	}
}

func TestAWaiterReturnsTheFailureOfTheAttemptItWaitedOn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	waits := clocktest.New(missStart)
	misses := newCommitHoldMisses(pool, github.client(), waits)
	const commit, merge = "9090909090909090909090909090909090909090", "9191919191919191919191919191919191919191"
	owner := missAsync(ctx, misses, commit, merge)
	compare := github.compareBefore(t, "the owner's compare", owner)
	waiter := missAsync(ctx, misses, commit, merge)
	awaitMissWait(t, waits, "the waiter's wait on the owner's read", missStart.Add(missWait), waiter)
	compare.answers(compareBadGateway)
	owned := testwait.Receive(t, "the owner's answer", owner)
	waits.Advance(missWait)
	waited := testwait.Receive(t, "the waiter's answer", waiter)
	if owned.answer != HoldUnknown || owned.err == nil {
		t.Fatalf("the owner answered %v, %v; want GitHub's 502", owned.answer, owned.err)
	}
	if waited.answer != HoldUnknown || waited.err == nil || !strings.Contains(waited.err.Error(), owned.err.Error()) {
		t.Fatalf("the waiter answered %v, %v; want the owner's failure, %q", waited.answer, waited.err, owned.err)
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want one: both requests fail on one send", got)
	}
	if _, found := storedPair(t, ctx, pool, commit, merge); found {
		t.Fatal("a failed read stored an answer")
	}
	if count := unreadPairs(t, ctx, pool, missRepo, commit, merge); count != 0 {
		t.Fatalf("commit_holds_unread holds %d rows of the pair, want none: a results read stores no unread row", count)
	}
}

func TestAMissPastItsShareSendsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	for send := range 60 {
		if err := misses.Permit(ctx); err != nil {
			t.Fatalf("permit %d of the hour's 60: %v", send+1, err)
		}
	}
	const commit, merge = "9292929292929292929292929292929292929292", "9393939393939393939393939393939393939393"
	answer, err := misses.Answer(ctx, missRepo, commit, merge)
	var spent *AllowanceSpentError
	if answer != HoldUnknown || !errors.Is(err, ErrComparisonShareSpent) || !errors.As(err, &spent) {
		t.Fatalf("a miss past its share answered %v, %v; want %v wrapping the share's refusal", answer, err, ErrComparisonShareSpent)
	}
	if got := github.sent.Load(); got != 0 {
		t.Fatalf("GitHub was sent %d requests, want none past the share", got)
	}
	if _, found := storedPair(t, ctx, pool, commit, merge); found {
		t.Fatal("a refused miss stored an answer")
	}
	if token, _, err := duty.HoldToken(ctx, pool, missHoldName(commit, merge)); token != "" || err != nil {
		t.Fatalf("the pair's hold = %q, %v after a refused miss; want it released", token, err)
	}
}

// A miss GitHub answers 403 stores no answer of the pair, since GitHub proved nothing about it, and
// stores GitHub's refusal in commit_holds_unread (repository_unreadable), so the next read names it
// and sends nothing.
func TestAMissOfAnUnreadableRepositoryStoresNoNo(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	const commit, merge = "9494949494949494949494949494949494949494", "9595959595959595959595959595959595959595"
	answered := missAsync(ctx, misses, commit, merge)
	github.compareBefore(t, "the miss's compare", answered).answers(compareForbidden)
	got := testwait.Receive(t, "the miss's answer", answered)
	if got.answer != HoldUnknown || !RepositoryUnreadable(got.err) {
		t.Fatalf("a miss GitHub answered 403 answered %v, %v; want the repository unreadable", got.answer, got.err)
	}
	if answer, found := storedPair(t, ctx, pool, commit, merge); found {
		t.Fatalf("a miss of a repository the App cannot read stored %v", answer)
	}
	pair := MissingFact{Kind: FactHolds, Repo: missRepo, Commit: commit, Merge: merge}
	if refusal := refusalIfStored(t, ctx, pool, pair); refusal != string(RefusedRepositoryUnreadable) {
		t.Fatalf("commit_holds_unread holds the refusal %q of the pair, want %s", refusal, RefusedRepositoryUnreadable)
	}
	if got := github.compares.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d compares, want one", got)
	}
}

// A compare GitHub answers 404 is read once more as the repository, and that read takes a permit of
// the share as each send does. Where the share refuses it, the miss proved nothing: it answers the
// share's refusal (ErrComparisonShareSpent), stores no refusal and no answer, and sends nothing more.
func TestAMissWhoseRepositoryReadThePermitRefusesStoresNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	var probes atomic.Int32
	github.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		mustEncode(t, w, map[string]any{"full_name": missRepo, "default_branch": "main"})
	})
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	const commit, merge = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a", "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"
	answered := missAsync(ctx, misses, commit, merge)
	held := github.compareBefore(t, "the miss's compare", answered)
	for send := 0; ; send++ {
		if err := misses.Permit(ctx); err != nil {
			break
		}
		if send > ResultsComparisonSendsPerHour {
			t.Fatalf("the share admitted %d sends past the compare, want at most its hour's %d", send, ResultsComparisonSendsPerHour)
		}
	}
	held.answers(compareAnswer{http.StatusNotFound, `{"message":"Not Found"}`})
	got := testwait.Receive(t, "the miss's answer", answered)
	var spent *AllowanceSpentError
	if got.answer != HoldUnknown || !errors.Is(got.err, ErrComparisonShareSpent) || !errors.As(got.err, &spent) {
		t.Fatalf("a miss whose read of the repository the share refused answered %v, %v; want %v wrapping the share's refusal",
			got.answer, got.err, ErrComparisonShareSpent)
	}
	if answer, found := storedPair(t, ctx, pool, commit, merge); found {
		t.Fatalf("a refused miss stored %v", answer)
	}
	if count := unreadPairs(t, ctx, pool, missRepo, commit, merge); count != 0 {
		t.Fatalf("commit_holds_unread holds %d rows of the pair, want none: a refused permit proves nothing", count)
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("GitHub was sent %d reads of the repository, want none past the share", got)
	}
}

// A miss takes the pair's hold after its caller looked for a stored refusal. Another read can store
// GitHub's refusal of the pair in between (an overlapping GET whose hold lapsed), so under the hold
// the miss reads commit_holds_unread again: it names the stored refusal, sends GitHub nothing, and
// releases the hold.
func TestAMissNamesARefusalStoredBeforeItTookTheHold(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	misses := newCommitHoldMisses(pool, github.client(), clocktest.New(missStart))
	const commit, merge = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c", "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	pair := MissingFact{Kind: FactHolds, Repo: missRepo, Commit: commit, Merge: merge}
	cause := "GitHub answered 403 for " + missRepo
	if err := storeUnansweredFact(WithReadID(ctx, "an-overlapping-get"), pool, pair, ReadRefused, "an-overlapping-get", &cause, RefusedRepositoryUnreadable); err != nil {
		t.Fatalf("store the other read's refusal of the pair: %v", err)
	}
	answered := missAsync(ctx, misses, commit, merge)
	got := testwait.Until(t, "the miss's answer, or its compare", func() (missResult, bool) {
		select {
		case held := <-github.arrived:
			held.answers(compareBehind)
			t.Fatalf("a miss of a pair whose refusal is stored sent GitHub its compare")
		case got := <-answered:
			return got, true
		default:
		}
		return missResult{}, false
	})
	if got.answer != HoldUnknown || got.err == nil || !strings.Contains(got.err.Error(), string(RefusedRepositoryUnreadable)) {
		t.Fatalf("the miss answered %v, %v; want the stored refusal, %s", got.answer, got.err, RefusedRepositoryUnreadable)
	}
	if sent := github.sent.Load(); sent != 0 {
		t.Fatalf("GitHub was sent %d requests, want none", sent)
	}
	if refusal := refusalIfStored(t, ctx, pool, pair); refusal != string(RefusedRepositoryUnreadable) {
		t.Fatalf("commit_holds_unread holds the refusal %q of the pair, want the other read's %s", refusal, RefusedRepositoryUnreadable)
	}
	if token, _, err := duty.HoldToken(ctx, pool, missHoldName(commit, merge)); token != "" || err != nil {
		t.Fatalf("the pair's hold = %q, %v after the miss named a stored refusal; want it released", token, err)
	}
}

const (
	missRepo = "acme/widgets"
	missWait = 200 * time.Millisecond
)

var missStart = time.Date(2026, time.December, 25, 6, 0, 0, 0, time.UTC)

type compareAnswer struct {
	status int
	body   string
}

var (
	compareBehind     = compareAnswer{http.StatusOK, `{"status":"behind"}`}
	compareAhead      = compareAnswer{http.StatusOK, `{"status":"ahead"}`}
	compareBadGateway = compareAnswer{http.StatusBadGateway, `{"message":"Bad Gateway"}`}
	compareForbidden  = compareAnswer{http.StatusForbidden, `{"message":"Resource not accessible by integration"}`}
)

type heldCompare struct {
	answer chan compareAnswer
}

func (c *heldCompare) answers(answer compareAnswer) { c.answer <- answer }

type missGitHub struct {
	*fakeGitHub
	sent     atomic.Int32
	compares atomic.Int32
	arrived  chan *heldCompare
	stop     chan struct{}
	stopOnce sync.Once
}

func newMissGitHub(t *testing.T) *missGitHub {
	t.Helper()
	g := &missGitHub{fakeGitHub: newFakeGitHub(t), arrived: make(chan *heldCompare, 8), stop: make(chan struct{})}
	g.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		g.compares.Add(1)
		held := &heldCompare{answer: make(chan compareAnswer, 1)}
		select {
		case g.arrived <- held:
		case <-g.stop:
			return
		}
		select {
		case answer := <-held.answer:
			w.WriteHeader(answer.status)
			_, _ = io.WriteString(w, answer.body)
		case <-r.Context().Done():
		case <-g.stop:
		}
	})
	return g
}

func (g *missGitHub) client() *githubapp.Client {
	g.t.Helper()
	client := newAppClient(g.t, githubtest.Spec{Record: func(*http.Request) { g.sent.Add(1) }, Handle: g.mux.ServeHTTP})
	g.t.Cleanup(func() { g.stopOnce.Do(func() { close(g.stop) }) })
	return client
}

func (g *missGitHub) compareBefore(t *testing.T, what string, answered ...<-chan missResult) *heldCompare {
	t.Helper()
	return testwait.Until(t, what, func() (*heldCompare, bool) {
		select {
		case held := <-g.arrived:
			return held, true
		default:
		}
		for _, done := range answered {
			select {
			case got := <-done:
				t.Fatalf("a miss answered %v, %v before %s", got.answer, got.err, what)
			default:
			}
		}
		return nil, false
	})
}

func gateMissTakes(t *testing.T, ctx context.Context, pool *store.Pool, what, statement string, args ...any) pgx.Tx {
	t.Helper()
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return gate
}

func awaitOneRead(t *testing.T, github *missGitHub, waits *clocktest.Fake) {
	t.Helper()
	compares := testwait.Until(t, "the other request's wait on the read, or a second compare", func() (int32, bool) {
		compares := github.compares.Load()
		return compares, compares > 1 || slices.ContainsFunc(waits.Armed(), missStart.Add(missWait).Equal)
	})
	if compares != 1 {
		t.Fatalf("GitHub was asked %d compares, want one: both requests took the pair's hold", compares)
	}
}

func awaitMissWait(t *testing.T, waits *clocktest.Fake, what string, at time.Time, answered <-chan missResult) {
	t.Helper()
	testwait.Until(t, what, func() ([]time.Time, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the waiter answered %v, %v before %s", got.answer, got.err, what)
		default:
		}
		armed := waits.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func newCommitHoldMisses(pool *store.Pool, client *githubapp.Client, waits clock.Clock) *CommitHoldMisses {
	share := &SendAllowance{Pool: pool, Name: ResultsComparisonAllowance, PerHour: 60}
	return &CommitHoldMisses{
		Pool: pool, GitHub: client, Clock: waits,
		Permit: share.Permit,
	}
}

type missResult struct {
	answer HoldAnswer
	err    error
}

func missAsync(ctx context.Context, misses *CommitHoldMisses, commit, merge string) <-chan missResult {
	done := make(chan missResult, 1)
	go func() {
		answer, err := misses.Answer(ctx, missRepo, commit, merge)
		done <- missResult{answer: answer, err: err}
	}()
	return done
}

type thirdCallerRun struct {
	owner, waiter, third missResult
	comparesAtWake       int32
}

func thirdCallerTakesOver(t *testing.T, outcomeFromToken bool) thirdCallerRun {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	github := newMissGitHub(t)
	waits := clocktest.New(missStart)
	misses := newCommitHoldMisses(pool, github.client(), waits)
	misses.outcomeFromToken = outcomeFromToken
	const commit, merge = "9696969696969696969696969696969696969696", "9797979797979797979797979797979797979797"
	var run thirdCallerRun
	owner := missAsync(ctx, misses, commit, merge)
	ownerCompare := github.compareBefore(t, "owner A's compare", owner)
	waiter := missAsync(ctx, misses, commit, merge)
	awaitMissWait(t, waits, "waiter W's wait on attempt a", missStart.Add(missWait), waiter)
	ownerCompare.answers(compareBadGateway)
	run.owner = testwait.Receive(t, "owner A's answer", owner)
	third := missAsync(ctx, misses, commit, merge)
	thirdCompare := github.compareBefore(t, "caller C's compare once it took the lapsed row over", third)
	waits.Advance(missWait)
	if outcomeFromToken {
		awaitMissWait(t, waits, "W's wait on attempt c", missStart.Add(2*missWait), waiter)
		run.comparesAtWake = github.compares.Load()
		thirdCompare.answers(compareBehind)
		run.third = testwait.Receive(t, "caller C's answer", third)
		waits.Advance(missWait)
		run.waiter = testwait.Receive(t, "waiter W's answer", waiter)
		return run
	}
	run.waiter = testwait.Receive(t, "waiter W's answer", waiter)
	run.comparesAtWake = github.compares.Load()
	thirdCompare.answers(compareBehind)
	run.third = testwait.Receive(t, "caller C's answer", third)
	return run
}

func missHoldName(commit, merge string) string {
	return "results-pair:" + missRepo + ":" + commit + ":" + merge
}

func missExec(t *testing.T, ctx context.Context, pool *store.Pool, what, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func seedLapsedMissHold(t *testing.T, ctx context.Context, pool *store.Pool, commit, merge, token string) {
	t.Helper()
	missExec(t, ctx, pool, "seed the pair's lapsed hold", `
		insert into duty_holds (name, holder, token, expires_at, token_write)
		values ($1, $2, $3, now() - interval '1 second', $4)
	`, missHoldName(commit, merge), uuid.New(), token, uuid.New())
}

func seedAttemptFailure(t *testing.T, ctx context.Context, pool *store.Pool, attempt uuid.UUID, commit, merge, cause string, ago time.Duration) {
	t.Helper()
	missExec(t, ctx, pool, "seed a failed attempt's outcome", `
		insert into commit_hold_attempts (attempt, repo, commit_sha, merge_sha, kind, cause, ended_at)
		values ($1, $2, $3, $4, 'read_failed', $5, now() - make_interval(secs => $6))
	`, attempt, missRepo, commit, merge, cause, ago.Seconds())
}

func storedPair(t *testing.T, ctx context.Context, pool *store.Pool, commit, merge string) (HoldAnswer, bool) {
	t.Helper()
	answer, found, err := StoredCommitHolds(ctx, pool, missRepo, commit, merge)
	if err != nil {
		t.Fatalf("read the stored answer of %.7s and %.7s: %v", commit, merge, err)
	}
	return answer, found
}

func pairRows(t *testing.T, ctx context.Context, pool *store.Pool, commit, merge string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `
		select count(*) from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3
	`, missRepo, commit, merge).Scan(&rows); err != nil {
		t.Fatalf("count the stored answers of the pair: %v", err)
	}
	return rows
}

func attemptIDs(t *testing.T, ctx context.Context, pool *store.Pool) []uuid.UUID {
	t.Helper()
	rows, err := pool.Query(ctx, `select attempt::text from commit_hold_attempts order by ended_at`)
	if err != nil {
		t.Fatalf("read the attempts' outcomes: %v", err)
	}
	defer rows.Close()
	var attempts []uuid.UUID
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("read an attempt's outcome: %v", err)
		}
		attempt, err := uuid.Parse(text)
		if err != nil {
			t.Fatalf("parse the attempt %q: %v", text, err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts' outcomes: %v", err)
	}
	return attempts
}
